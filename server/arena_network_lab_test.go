package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
)

// Task 8 的容器化验收：SOCKS5 出口、WireGuard sidecar netns、interactive worker
// 全链路，全部本地 fixture（假靶场 + 假 solver 面 + 假模型出口），不触真实 Arena。
//
// 门禁：CTF_ARENA_LAB=1（SOCKS5 / interactive）与 CTF_VPN_LAB=1（WireGuard），
// 两者都还需要独立测试库（CTF_PG_DSN）。镜像缺失直接 fail，不静默 skip。

const (
	arenaLabDockerHost = "host.docker.internal"
	arenaLabSocksUser  = "arena-lab-socks-user"
	arenaLabSocksPass  = "arena-lab-socks-pass"
)

// requireArenaDocker 判活 docker daemon 并返回工具镜像名。
func requireArenaDocker(t *testing.T) string {
	t.Helper()
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		t.Fatalf("docker daemon 不可用: %v: %s", err, out)
	}
	image := strings.TrimSpace(os.Getenv("CTF_ARENA_LAB_IMAGE"))
	if image == "" {
		image = benchmarkToolImage() // 默认 ctf-toolbox-slim:local：自带 curl
	}
	if out, err := exec.Command("docker", "image", "inspect", image).CombinedOutput(); err != nil {
		t.Fatalf("工具镜像 %s 不可用: %v: %s", image, err, out)
	}
	return image
}

// dualURLServer 监听 0.0.0.0，同时给出宿主侧与容器侧两个基址：测试进程用前者，
// 容器用 host.docker.internal 访问同一端口。
func dualURLServer(t *testing.T, h http.Handler) (localURL, dockerURL string) {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
	srv.Start()
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	port := u.Port()
	return "http://127.0.0.1:" + port, "http://" + arenaLabDockerHost + ":" + port
}

func dockerRunOutput(t *testing.T, ctx context.Context, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "docker", args...)
	if extraEnv != nil {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func dockerMust(t *testing.T, ctx context.Context, args ...string) string {
	t.Helper()
	out, err := dockerRunOutput(t, ctx, nil, args...)
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func dockerRemove(t *testing.T, names ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := append([]string{"rm", "-f"}, names...)
	_, _ = dockerRunOutput(t, ctx, nil, args...)
}

// ---------- SOCKS5 fixture（RFC 1928 + 用户名/口令认证 RFC 1929） ----------

type socks5Fixture struct {
	port int
	// dialTo 是真实目标（宿主回环地址）：容器内的 host.docker.internal 在宿主进程
	// 里不可解析，fixture 统一转发到这里，同时记录容器请求的目标串做断言。
	dialTo string

	mu      sync.Mutex
	auths   []string
	targets []string
	trace   []string
}

func (f *socks5Fixture) recordTrace(s string) {
	f.mu.Lock()
	f.trace = append(f.trace, s)
	f.mu.Unlock()
}

func (f *socks5Fixture) traceLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.trace...)
}

func newSocks5Fixture(t *testing.T, user, pass string) *socks5Fixture {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("socks5 listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &socks5Fixture{port: ln.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn, user, pass)
		}
	}()
	return f
}

func (f *socks5Fixture) recordAuth(s string) {
	f.mu.Lock()
	f.auths = append(f.auths, s)
	f.mu.Unlock()
}

func (f *socks5Fixture) recordTarget(s string) {
	f.mu.Lock()
	f.targets = append(f.targets, s)
	f.mu.Unlock()
}

func (f *socks5Fixture) seen() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auths...), append([]string(nil), f.targets...)
}

// serve 处理一次 SOCKS5 会话：强制用户名/口令认证，只接受 CONNECT。
func (f *socks5Fixture) serve(conn net.Conn, user, pass string) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	offersUserPass := false
	for _, m := range methods {
		if m == 0x02 {
			offersUserPass = true
		}
	}
	if !offersUserPass {
		_, _ = conn.Write([]byte{5, 0xff})
		return
	}
	if _, err := conn.Write([]byte{5, 0x02}); err != nil {
		return
	}
	// RFC 1929：ver(1) ulen user plen pass
	ah := make([]byte, 2)
	if _, err := io.ReadFull(conn, ah); err != nil || ah[0] != 1 {
		return
	}
	u := make([]byte, int(ah[1]))
	if _, err := io.ReadFull(conn, u); err != nil {
		return
	}
	pl := make([]byte, 1)
	if _, err := io.ReadFull(conn, pl); err != nil {
		return
	}
	p := make([]byte, int(pl[0]))
	if _, err := io.ReadFull(conn, p); err != nil {
		return
	}
	f.recordAuth(string(u) + ":" + string(p))
	if string(u) != user || string(p) != pass {
		_, _ = conn.Write([]byte{1, 1})
		return
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return
	}

	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil || req[0] != 5 || req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			return
		}
		b := make([]byte, int(l[0]))
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		host = string(b)
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(conn, pb); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(pb))
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	f.recordTarget(addr)

	// 容器内解析出的目标地址在宿主进程里不一定可达（host.docker.internal 的
	// docker 网关 IP 就是这样）：fixture 统一把流量转给真实目标地址。
	dialAddr := f.dialTo
	if dialAddr == "" {
		dialAddr = addr
	}
	upstream, err := net.DialTimeout("tcp", dialAddr, 5*time.Second)
	if err != nil {
		f.recordTrace("dial " + dialAddr + ": " + err.Error())
		_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	done := make(chan struct{}, 1)
	go func() {
		_, _ = io.Copy(upstream, conn)
		done <- struct{}{}
	}()
	_, _ = io.Copy(conn, upstream)
	<-done
}

// targetFixture 是假靶场：记录请求路径与 Authorization 头，回固定正文。
type targetFixture struct {
	mu    sync.Mutex
	paths []string
	auths []string
}

func (f *targetFixture) handler() http.Handler { return http.HandlerFunc(f.serveHTTP) }

func (f *targetFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, "arena-target-ok")
}

func (f *targetFixture) seen() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...), append([]string(nil), f.auths...)
}

// TestArenaSocksLabEgress：本地 SOCKS5（带认证）+ 假靶场，容器经 ALL_PROXY 出站，
// 断言靶场收到的路径与 SOCKS5 侧使用的凭据。
func TestArenaSocksLabEgress(t *testing.T) {
	if os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("容器化验收默认关闭：CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	image := requireArenaDocker(t)
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-lab-socks",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-lab", "unique_code": "UC-LAB-SOCKS"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		t.Fatal(err)
	}

	socks := newSocks5Fixture(t, arenaLabSocksUser, arenaLabSocksPass)
	target := &targetFixture{}
	targetLocalURL, targetDockerURL := dualURLServer(t, target.handler())
	if u, perr := url.Parse(targetLocalURL); perr == nil {
		socks.dialTo = u.Host
	}

	ep := platform.SOCKS5Endpoint{
		Host: arenaLabDockerHost, Port: socks.port,
		Username: arenaLabSocksUser, Password: arenaLabSocksPass,
	}
	if err := s.prepareArenaSocksChannel(att, ep); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	net, err := s.arenaNetworkForTask(context.Background(), taskID)
	if err != nil || net.ProxyURL == "" || net.Sidecar != "" {
		t.Fatalf("任务通道 = %+v, %v", net, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out2, err := dockerRunOutput(t, ctx, []string{"ALL_PROXY=" + net.ProxyURL, "all_proxy=" + net.ProxyURL},
		"run", "--rm", "--add-host", arenaLabDockerHost+":host-gateway",
		"-e", "ALL_PROXY", "-e", "all_proxy",
		"--entrypoint", "curl", image, "-sS", "--max-time", "20", targetDockerURL+"/flag")
	if err != nil {
		t.Fatalf("容器经 ALL_PROXY 出站失败: %v: %s (trace %v)", err, out2, socks.traceLog())
	}
	if !strings.Contains(out2, "arena-target-ok") {
		t.Fatalf("靶场正文未回: %q", out2)
	}
	paths, _ := target.seen()
	if len(paths) != 1 || paths[0] != "/flag" {
		t.Fatalf("靶场请求路径 = %v, want [/flag]", paths)
	}
	auths, targets := socks.seen()
	if len(auths) == 0 || auths[0] != arenaLabSocksUser+":"+arenaLabSocksPass {
		t.Fatalf("SOCKS5 认证凭据 = %v", auths)
	}
	if len(targets) == 0 {
		t.Fatal("SOCKS5 未收到 CONNECT 目标")
	}
	targetPort := ""
	if u, perr := url.Parse(targetLocalURL); perr == nil {
		targetPort = u.Port()
	}
	if !strings.HasSuffix(targets[0], ":"+targetPort) {
		t.Fatalf("SOCKS5 CONNECT 目标 = %v, want 端口 %s", targets, targetPort)
	}
	t.Logf("[arena-lab] PASS SOCKS5：容器经 ALL_PROXY 命中 %s，SOCKS 凭据 %q 已使用", paths[0], "username:password")
}

// TestArenaWireGuardLab：照 TestVPNLifecycleLab 拓扑（dockerized WG server peer +
// 靶场挂其 netns），断言 sidecar 握手非零、容器共享 netns 后可达靶场，close 收回。
func TestArenaWireGuardLab(t *testing.T) {
	if os.Getenv("CTF_VPN_LAB") != "1" {
		t.Skip("WireGuard 演练默认关闭：CTF_VPN_LAB=1 + 独立测试库时运行")
	}
	toolImage := requireArenaDocker(t)
	sidecarImage := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
	if sidecarImage == "" {
		sidecarImage = vpnSidecarImageDefault
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if out, err := dockerRunOutput(t, ctx, nil, "image", "inspect", sidecarImage); err != nil {
		t.Fatalf("sidecar 镜像 %s 不可用: %v: %s", sidecarImage, err, out)
	}

	suffix := serverUniqueSuffix()
	srvName := "arena-wglab-srv-" + suffix
	tgtName := "arena-wglab-tgt-" + suffix
	dockerRemove(t, srvName, tgtName)
	t.Cleanup(func() { dockerRemove(t, srvName, tgtName) })

	wgKey := func(gen, stdin string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--entrypoint", "wg", sidecarImage, gen)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wg %s: %v: %s", gen, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	srvPriv := wgKey("genkey", "")
	srvPub := wgKey("pubkey", srvPriv)
	cliPriv := wgKey("genkey", "")
	cliPub := wgKey("pubkey", cliPriv)

	dockerMust(t, ctx, "run", "-d", "--name", srvName, "--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"-e", "SRV_PRIV="+srvPriv, "-e", "CLI_PUB="+cliPub, "--entrypoint", "sh", sidecarImage, "-c", `
set -e
cat > /run/wg0.conf <<EOF
[Interface]
PrivateKey = $SRV_PRIV
Address = 10.99.0.1/24
ListenPort = 51820
[Peer]
PublicKey = $CLI_PUB
AllowedIPs = 10.99.0.3/32
EOF
wg-quick up /run/wg0.conf
exec sleep infinity`)
	srvIP := dockerMust(t, ctx, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", srvName)
	dockerMust(t, ctx, "run", "-d", "--name", tgtName, "--network", "container:"+srvName, "--entrypoint", "python", "python:3.12-slim", "-c", `
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("REMOTE_ADDR=%s\n" % self.client_address[0]).encode()
        self.send_response(200); self.send_header("Content-Length",str(len(body))); self.end_headers()
        self.wfile.write(body)
    def log_message(self,*a): pass
HTTPServer(("10.99.0.1",8080),H).serve_forever()
`)

	s, _, _, accountID := newArenaTestServer(t)
	att, err := s.m.pg.InsertAttempt(db.ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-lab-wg",
		AttemptRef: "att-lab-wg-" + suffix, Mode: "interactive",
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	t.Cleanup(func() { _ = s.teardownArenaChannels(context.Background(), att.ID) })

	net, err := s.prepareArenaNetwork(ctx, att, platform.AttemptAccess{
		WireGuard: &platform.WireGuardConfig{
			Endpoint: srvIP + ":51820", PublicKey: srvPub,
			Address: "10.99.0.3/32", PrivateKey: cliPriv,
		},
	})
	if err != nil {
		t.Fatalf("prepare wireguard channel: %v", err)
	}
	if net.Sidecar == "" {
		t.Fatalf("通道视图缺少 sidecar: %+v", net)
	}
	t.Cleanup(func() { dockerRemove(t, net.Sidecar) })

	// 握手：wg show 的 last-handshake 必须非零（对照 vpn_lifecycle_lab 的同款断言）。
	handshakeOK := false
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		out, err := dockerRunOutput(t, ctx, nil, "exec", net.Sidecar, "wg", "show", "wg0", "latest-handshakes")
		if err == nil {
			if ts := parseHandshakeTimestamp(out); ts > 0 {
				handshakeOK = true
				break
			}
		}
		time.Sleep(time.Second)
	}
	if !handshakeOK {
		logs, _ := dockerRunOutput(t, ctx, nil, "logs", "--tail", "20", net.Sidecar)
		t.Fatalf("WireGuard 始终未建立握手；sidecar 日志:\n%s", logs)
	}

	// 容器内 curl：与 interactive worker 同一种共享 netns 的形态。
	// 靶场 python 进程与隧道路由都要时间，按固定间隔重试到超时。
	probeErr := ""
	probeDeadline := time.Now().Add(120 * time.Second)
	for {
		out, err := dockerRunOutput(t, ctx, nil, "run", "--rm", "--network", "container:"+net.Sidecar,
			"--entrypoint", "curl", toolImage, "-sS", "--max-time", "10", "http://10.99.0.1:8080/")
		if err == nil && strings.Contains(out, "REMOTE_ADDR=10.99.0.3") {
			t.Logf("[arena-lab] 靶场回显: %s", strings.TrimSpace(out))
			break
		}
		probeErr = fmt.Sprintf("%v: %s", err, strings.TrimSpace(out))
		if time.Now().After(probeDeadline) {
			logs, _ := dockerRunOutput(t, ctx, nil, "logs", "--tail", "20", tgtName)
			t.Fatalf("容器内访问靶场失败（%s）；靶场日志:\n%s", probeErr, logs)
		}
		time.Sleep(2 * time.Second)
	}
	t.Log("[arena-lab] PASS WireGuard：握手非零，共享 netns 的容器可达 10.99.0.1:8080")

	// close 收回：sidecar 停、配置删除、登记清零；重复 close 幂等。
	cfgDir := s.vpnSup().configDir(mustArenaChannelVPNID(t, s, att.ID))
	revoked, err := s.closeArenaAttemptChain(context.Background(), att.ID)
	if err != nil {
		t.Fatalf("close chain: %v", err)
	}
	_ = revoked
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", net.Sidecar); err == nil {
		t.Fatalf("close 后 sidecar 仍在: %s", out)
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("close 后 sidecar 配置目录仍存在: %v", err)
	}
	assertArenaChannelsCleared(t, s, att.ID)
	closed, err := s.m.pg.GetAttempt(att.ID)
	if err != nil || closed.Status != db.ArenaAttemptClosed {
		t.Fatalf("attempt 状态 = %+v, %v", closed, err)
	}
	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("重复 close: %v", err)
	}
	assertArenaChannelsCleared(t, s, att.ID)
}

// TestArenaWireGuardPrepareFailureRecoveryLab 覆盖 F1：经生产 prepare 入口（含
// vpnSupervisor.Start）注入 sidecar 启动失败 → 登记/配置先落地的残留可被识别 →
// 不 close 时重试在同一行上重建 sidecar 并恢复可用 → close 后残留清零、
// 终态 attempt 拒绝再准备。
func TestArenaWireGuardPrepareFailureRecoveryLab(t *testing.T) {
	if os.Getenv("CTF_VPN_LAB") != "1" {
		t.Skip("WireGuard 演练默认关闭：CTF_VPN_LAB=1 + 独立测试库时运行")
	}
	requireArenaDocker(t)
	sidecarImage := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
	if sidecarImage == "" {
		sidecarImage = vpnSidecarImageDefault
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := dockerRunOutput(t, ctx, nil, "image", "inspect", sidecarImage); err != nil {
		t.Fatalf("sidecar 镜像 %s 不可用: %v: %s", sidecarImage, err, out)
	}
	// wg-quick 只接受合法 base64 私钥：用 sidecar 镜像自带的 wg 生成。
	key := func(gen, stdin string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--entrypoint", "wg", sidecarImage, gen)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wg %s: %v: %s", gen, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	srvPriv := key("genkey", "")
	srvPub := key("pubkey", srvPriv)
	cliPriv := key("genkey", "")

	s, _, _, accountID := newArenaTestServer(t)
	att, err := s.m.pg.InsertAttempt(db.ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-lab-wg-recover",
		AttemptRef: "att-lab-wg-recover-" + serverUniqueSuffix(), Mode: "interactive",
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	t.Cleanup(func() { _ = s.teardownArenaChannels(context.Background(), att.ID) })
	access := platform.AttemptAccess{WireGuard: &platform.WireGuardConfig{
		Endpoint: "127.0.0.1:51820", PublicKey: srvPub,
		Address: "10.99.0.3/32", PrivateKey: cliPriv,
	}}

	// 1) docker 不可见 → 生产 prepare 在 vpnSupervisor.Start 内失败（sidecar 启动失败）。
	origPath := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if _, err := s.prepareArenaNetwork(ctx, att, access); err == nil {
		t.Fatal("sidecar 启动失败时 prepare 必须报错")
	}
	t.Setenv("PATH", origPath)
	connID := mustArenaChannelVPNID(t, s, att.ID)
	cfgDir := s.vpnSup().configDir(connID)
	if _, err := os.Stat(filepath.Join(cfgDir, arenaWireGuardConfigFile)); err != nil {
		t.Fatalf("失败后配置文件应作为重试依据保留: %v", err)
	}

	// 2) 不 close 直接重试：同一连接行复用，sidecar 真正起来，通道可用。
	net, err := s.prepareArenaNetwork(ctx, att, access)
	if err != nil {
		t.Fatalf("恢复 prepare: %v", err)
	}
	if net.Sidecar == "" {
		t.Fatalf("恢复后通道视图缺少 sidecar: %+v", net)
	}
	if again := mustArenaChannelVPNID(t, s, att.ID); again != connID {
		t.Fatalf("重试建了新行 %d，want 复用 %d（attempt 唯一索引）", again, connID)
	}
	t.Cleanup(func() { dockerRemove(t, net.Sidecar) })
	running, err := s.m.pg.GetAttempt(att.ID)
	if err != nil || running.Status != db.ArenaAttemptActive {
		t.Fatalf("恢复后 attempt = %+v, %v", running, err)
	}
	if got := mustArenaChannelVPNID(t, s, att.ID); got != connID {
		t.Fatalf("恢复后通道指向 #%d, want %d", got, connID)
	}

	// 3) close：sidecar、配置目录、登记全部清零；终态 attempt 拒绝再准备。
	if _, err := s.closeArenaAttemptChain(ctx, att.ID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", net.Sidecar); err == nil {
		t.Fatalf("close 后 sidecar 仍在: %s", out)
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("close 后配置目录仍存在: %v", err)
	}
	assertArenaChannelsCleared(t, s, att.ID)
	if _, err := s.prepareArenaNetwork(ctx, att, access); !errors.Is(err, db.ErrArenaAttemptClosed) {
		t.Fatalf("终态 attempt 再准备 = %v, want ErrArenaAttemptClosed", err)
	}
}

// TestArenaWireGuardPrepareFailureDirectCloseLab 覆盖 F1 的另一半：prepare 失败后
// 不重试，直接 close 也必须把失败残留清零——已登记的 vpn_connections 行、sidecar
// 配置目录、secrets/arena 出口目录，以及可能已启动的 sidecar 容器，一个都不留；
// close 返回成功并落终态，已关闭的 attempt 不能复活恢复。
func TestArenaWireGuardPrepareFailureDirectCloseLab(t *testing.T) {
	if os.Getenv("CTF_VPN_LAB") != "1" {
		t.Skip("WireGuard 演练默认关闭：CTF_VPN_LAB=1 + 独立测试库时运行")
	}
	requireArenaDocker(t)
	sidecarImage := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
	if sidecarImage == "" {
		sidecarImage = vpnSidecarImageDefault
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := dockerRunOutput(t, ctx, nil, "image", "inspect", sidecarImage); err != nil {
		t.Fatalf("sidecar 镜像 %s 不可用: %v: %s", sidecarImage, err, out)
	}
	key := func(gen, stdin string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--entrypoint", "wg", sidecarImage, gen)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wg %s: %v: %s", gen, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	srvPriv := key("genkey", "")
	srvPub := key("pubkey", srvPriv)
	cliPriv := key("genkey", "")

	s, _, _, accountID := newArenaTestServer(t)
	att, err := s.m.pg.InsertAttempt(db.ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-lab-wg-directclose",
		AttemptRef: "att-lab-wg-directclose-" + serverUniqueSuffix(), Mode: "interactive",
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	t.Cleanup(func() {
		// 兜底：用例中途失败时也把 sidecar/配置从本 attempt 名下调走。
		_ = s.teardownArenaChannels(context.Background(), att.ID)
	})

	// 前置：SOCKS5 出口已登记（多次 environment/start 里较早一次成功留下的残留），
	// 随后 WireGuard 准备失败，失败态同时包含两类残留。
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	secretsDir := s.arenaSecretsDir(att.ID)
	if _, err := os.Stat(secretsDir); err != nil {
		t.Fatalf("SOCKS5 出口目录应存在: %v", err)
	}

	access := platform.AttemptAccess{WireGuard: &platform.WireGuardConfig{
		Endpoint: "127.0.0.1:51820", PublicKey: srvPub,
		Address: "10.99.0.3/32", PrivateKey: cliPriv,
	}}
	// docker 不可见 → 生产 prepare 在 vpnSupervisor.Start 内失败。
	origPath := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if _, err := s.prepareArenaNetwork(ctx, att, access); err == nil {
		t.Fatal("sidecar 启动失败时 prepare 必须报错")
	}
	t.Setenv("PATH", origPath)
	connID := mustArenaChannelVPNID(t, s, att.ID)
	cfgDir := s.vpnSup().configDir(connID)
	if _, err := os.Stat(filepath.Join(cfgDir, arenaWireGuardConfigFile)); err != nil {
		t.Fatalf("失败后配置文件应作为重试依据保留: %v", err)
	}
	if _, err := os.Stat(secretsDir); err != nil {
		t.Fatalf("失败后 SOCKS5 出口目录应仍在: %v", err)
	}

	// 不重试，直接 close：失败态残留全部清零，close 返回成功。
	if _, err := s.closeArenaAttemptChain(ctx, att.ID); err != nil {
		t.Fatalf("失败态直接 close 必须成功: %v", err)
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("close 后 sidecar 配置目录仍存在: %v", err)
	}
	if _, err := os.Stat(secretsDir); !os.IsNotExist(err) {
		t.Fatalf("close 后 SOCKS5 出口目录仍存在: %v", err)
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", vpnContainerName(connID)); err == nil {
		t.Fatalf("close 后 sidecar 容器仍在: %s", out)
	}
	assertArenaChannelsCleared(t, s, att.ID)
	closed, err := s.m.pg.GetAttempt(att.ID)
	if err != nil || closed.Status != db.ArenaAttemptClosed {
		t.Fatalf("attempt 状态 = %+v, %v", closed, err)
	}
	// 已关闭 attempt 不允许复活恢复。
	if _, err := s.prepareArenaNetwork(ctx, att, access); !errors.Is(err, db.ErrArenaAttemptClosed) {
		t.Fatalf("终态 attempt 再准备 = %v, want ErrArenaAttemptClosed", err)
	}
}

func mustArenaChannelVPNID(t *testing.T, s *Server, attemptID int64) int64 {
	t.Helper()
	ch, err := s.m.pg.ArenaChannelByKind(attemptID, db.ArenaChannelWireGuard)
	if err != nil || ch.VPNConnectionID <= 0 {
		t.Fatalf("WireGuard 通道登记缺失: %+v %v", ch, err)
	}
	return ch.VPNConnectionID
}

func assertArenaChannelsCleared(t *testing.T, s *Server, attemptID int64) {
	t.Helper()
	var channels int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID).Scan(&channels); err != nil {
		t.Fatal(err)
	}
	if channels != 0 {
		t.Fatalf("通道登记残留 %d 行", channels)
	}
	var conns int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM vpn_connections WHERE arena_attempt_id=$1`, attemptID).Scan(&conns); err != nil {
		t.Fatal(err)
	}
	if conns != 0 {
		t.Fatalf("arena sidecar 登记残留 %d 行", conns)
	}
}

// TestArenaInteractiveLab：fake solver 面 + fake 模型出口 → 本地起 worker 容器 →
// 领题 → LLM → 交 flag → exit 0，且 token 不出现在容器输出里。
func TestArenaInteractiveLab(t *testing.T) {
	if os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("容器化验收默认关闭：CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	requireArenaDocker(t)
	image := buildArenaWorkerLabImage(t)

	s, do, fake, accountID := newArenaTestServer(t)
	const (
		solverToken = "arena-lab-solver-token"
		uniqueCode  = "UC-LAB-INTERACTIVE"
		wantFlag    = "flag{arena_lab_interactive}"
	)
	fake.mu.Lock()
	fake.accessOverride = map[string]any{"attempt_id": "att-1"} // 无 WG / SOCKS5：容器直连
	fake.solverCode = uniqueCode
	fake.solverCorrect = wantFlag
	fake.mu.Unlock()

	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-lab-interactive",
		"mode": "interactive",
		"bindings": []map[string]any{{
			"task_id": taskID, "challenge_id": "ch-lab", "unique_code": uniqueCode,
		}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	t.Setenv("CTF_ARENA_LAB_SOLVER_TOKEN", solverToken)
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET solver_token_ref=$2 WHERE id=$1`,
		attemptID, "env:CTF_ARENA_LAB_SOLVER_TOKEN"); err != nil {
		t.Fatal(err)
	}
	// 题卡走 solve + 自动验证：interactive 入口只接受 solve 模式。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET mode='solve', challenge_card=jsonb_set(COALESCE(challenge_card,'{}'::jsonb),'{verify_mode}', to_jsonb('auto'::text)) WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}

	// solver 面与模型出口都要从容器可达：用 host.docker.internal 的端口。
	fakeURLPort := ""
	if u, err := url.Parse(fakeServerURL(fake)); err == nil {
		fakeURLPort = u.Port()
	}
	if fakeURLPort == "" {
		t.Fatal("无法解析 fake arena 端口")
	}
	dockerBase := "http://" + arenaLabDockerHost + ":" + fakeURLPort
	t.Setenv("CTF_ARENA_SOLVER_BASE_URL", dockerBase)
	t.Setenv("CTF_ARENA_WORKER_IMAGE", image)

	modelText := "Solved. The flag is " + wantFlag
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeFrame := func(v any) {
			raw, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeFrame(map[string]any{"choices": []map[string]any{{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": modelText}, "finish_reason": nil,
		}}})
		writeFrame(map[string]any{
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 21, "completion_tokens": 9},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(model.Close)
	modelURL, err := url.Parse(model.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARENA_MODEL_PROXY_URL", "http://"+arenaLabDockerHost+":"+modelURL.Port()+"/v1")
	t.Setenv("ARENA_MODEL_PROXY_MODEL", "arena-lab-model")

	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/interactive/start"
	code, out = do("POST", path, map[string]any{"task_id": taskID})
	if code != 201 {
		t.Fatalf("interactive start: %d (%v)", code, out)
	}
	container, _ := out["container"].(string)
	if container == "" {
		t.Fatalf("响应缺少 container: %v", out)
	}
	t.Cleanup(func() { dockerRemove(t, container) })
	if _, leaked := out["token"]; leaked {
		t.Fatalf("响应回显了 token 字段: %v", out)
	}
	if body, _ := json.Marshal(out); strings.Contains(string(body), solverToken) {
		t.Fatalf("响应回显了 token 值: %s", body)
	}

	// 等容器自行退出（solver 链路完成即退出）。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	exitCode := -1
	for {
		running, code, ok := arenaInteractiveContainerStatus(ctx, taskID)
		if ok && !running {
			exitCode = code
			break
		}
		if ctx.Err() != nil {
			logs, _ := dockerRunOutput(t, ctx, nil, "logs", "--tail", "40", container)
			t.Fatalf("interactive worker 未在时限内退出；日志:\n%s", logs)
		}
		time.Sleep(time.Second)
	}
	logsRaw, err := dockerRunOutput(t, context.Background(), nil, "logs", container)
	if err != nil {
		t.Fatalf("读容器日志失败: %v: %s", err, logsRaw)
	}
	if exitCode != 0 {
		t.Fatalf("interactive worker 退出码 = %d, want 0；日志:\n%s", exitCode, logsRaw)
	}
	if strings.Contains(logsRaw, solverToken) {
		t.Fatalf("token 出现在容器日志里:\n%s", logsRaw)
	}
	if !strings.Contains(logsRaw, `event=solve.mode mode="interactive"`) {
		t.Fatalf("ARENA_INTERACTIVE 契约未生效（日志缺 solve.mode=interactive）:\n%s", logsRaw)
	}
	if !strings.Contains(logsRaw, "event=flag.accepted") {
		t.Fatalf("未看到交 flag 成功事件:\n%s", logsRaw)
	}

	fake.mu.Lock()
	headers := append([]string(nil), fake.solverHeaders...)
	submits := append([]string(nil), fake.solverSubmits...)
	closes := fake.solverCloses
	fake.mu.Unlock()
	if len(headers) == 0 || headers[0] != solverToken {
		t.Fatalf("solver 面收到的 BENCHMARK_TOKEN 不符")
	}
	if len(submits) != 1 || submits[0] != wantFlag {
		t.Fatalf("提交的 flag = %v", submits)
	}
	if closes != 1 {
		t.Fatalf("关闭环境调用 = %d, want 1", closes)
	}
	t.Log("[arena-lab] PASS interactive：领题 → LLM → 交 flag → exit 0，token 未外泄")
}

// fakeServerURL 取 fake arena 的基址（测试账号的 base_url 就是它）。
func fakeServerURL(f *fakeArena) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.baseURL
}

// buildArenaWorkerLabImage 用本机交叉编译的 worker 二进制做一个最小镜像：
// 从工具镜像复制（自带 shell/curl、无需联网拉依赖），入口即 worker 二进制。
func buildArenaWorkerLabImage(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skipf("交叉编译未覆盖的平台: %s", runtime.GOOS)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "ctftutor-worker")
	build := exec.Command("go", "build", "-o", bin, "../cmd/ctftutor-worker")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("交叉编译 worker 失败: %v: %s", err, out)
	}
	base := strings.TrimSpace(os.Getenv("CTF_ARENA_LAB_IMAGE"))
	if base == "" {
		base = benchmarkToolImage()
	}
	dockerfile := fmt.Sprintf("FROM %s\nCOPY ctftutor-worker /opt/arena/ctftutor-worker\nENTRYPOINT [\"/opt/arena/ctftutor-worker\"]\n", base)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatalf("写 Dockerfile: %v", err)
	}
	tag := "arena-worker-lab:" + serverUniqueSuffix()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := dockerRunOutput(t, ctx, nil, "build", "-t", tag, dir); err != nil {
		t.Fatalf("构建 lab worker 镜像失败: %v: %s", err, out)
	}
	t.Cleanup(func() {
		c, cc := context.WithTimeout(context.Background(), 60*time.Second)
		defer cc()
		_, _ = dockerRunOutput(t, c, nil, "rmi", "-f", tag)
	})
	return tag
}

// ---------- R1 修复轮的容器化验收 ----------

// TestArenaToolChainLabEgress 覆盖 F3+N1：全程走生产入口——真实建题、绑 attempt、
// environment/start 准备通道并拉起工具容器（不手工开 benchmark.enabled、不手工
// Ensure），随后 docker_bash 完成请求：靶场流量走 SOCKS5 通道，平台 API 走
// NO_PROXY 直连。收口直接 close，不手工先停工具容器，断言容器随之消失。
func TestArenaToolChainLabEgress(t *testing.T) {
	if os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("容器化验收默认关闭：CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	image := requireArenaDocker(t)
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-r1-toolchain",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-r1", "unique_code": "UC-R1-TOOL"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))

	// 平台 API 就是账号 base_url：另起一份监听 0.0.0.0 的假 Arena，宿主可解析、
	// 容器可经 host.docker.internal 直连，协议面与生产同一份。
	dual := &fakeArena{attemptRef: "att-1"}
	_, platformDockerURL := startDualFakeArena(t, dual)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET base_url=$2 WHERE id=$1`, accountID, platformDockerURL); err != nil {
		t.Fatal(err)
	}

	socks := newSocks5Fixture(t, arenaLabSocksUser, arenaLabSocksPass)
	target := &targetFixture{}
	targetLocalURL, _ := dualURLServer(t, target.handler())
	if u, perr := url.Parse(targetLocalURL); perr == nil {
		socks.dialTo = u.Host
	}
	// access 下发 SOCKS5 通道（容器内的 host.docker.internal 指向宿主 fixture）：
	// 通道准备由 environment/start 的生产入口完成，测试不直接调 prepare。
	dual.mu.Lock()
	dual.accessOverride = map[string]any{
		"attempt_id": "att-1",
		"socks5": []map[string]any{{
			"host": arenaLabDockerHost, "port": socks.port,
			"username": arenaLabSocksUser, "password": arenaLabSocksPass,
		}},
	}
	dual.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container := benchmarkWorkerContainerName(taskID)
	t.Cleanup(func() { dockerRemove(t, container) })
	t.Setenv("CTF_TOOL_IMAGE", image)
	// environment/start 由本进程用账号 base_url 调平台；Docker Desktop 的宿主别名会
	// 被本机代理劫持（502），测试客户端显式直连（与求解面客户端的 Proxy:nil 一致）。
	s.arenaClientFactory = func(baseURL, token string) *arena.Client {
		c := arena.New(baseURL, token, &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		})
		c.MinInterval = 0
		return c
	}

	// 生产准备入口：environment/start 准备通道；派题前的准备入口（与 dispatch 同一
	// 函数）拉起工具容器。题卡没有 benchmark 段，全部依赖 arena 绑定判定。
	envPath := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/environment/start"
	if code, body := do("POST", envPath, map[string]any{"challenge_id": "ch-r1"}); code != 200 {
		t.Fatalf("environment/start: %d (%v)", code, body)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatalf("读题卡: %v", err)
	}
	if !s.benchmarkPreparationNeeded(ctx, taskID, card) {
		t.Fatal("绑定 Arena 通道的题卡未进入准备入口")
	}
	if prompt, perr := s.PrepareBenchmarkContext(ctx, taskID, card); perr != nil {
		t.Fatalf("PrepareBenchmarkContext: %v", perr)
	} else if prompt != "" {
		t.Fatalf("普通 Arena 任务不应产出评测提示词: %q", prompt)
	}
	cfg := s.benchmarkDockerBashConfig(taskID)
	if cfg.Container != container || !cfg.KeepProxy {
		t.Fatalf("工具容器配置 = %+v, want container=%s KeepProxy=true", cfg, container)
	}
	// N1：工具容器带 attempt 标签，close 才能在不依赖任务行的前提下定位它。
	if labels := dockerMust(t, ctx, "inspect", "-f",
		`{{index .Config.Labels "`+arenaAttemptLabelKey+`"}}`, container); labels != strconv.FormatInt(attemptID, 10) {
		t.Fatalf("工具容器的 attempt 标签 = %q, want %d", labels, attemptID)
	}
	tool := agent.NewDockerBash(cfg, nil)
	call := func(command string) (string, error) {
		res, cerr := tool.Call(ctx, json.RawMessage(`{"command":`+strconv.Quote(command)+`,"timeout_ms":30000}`), nil)
		if cerr != nil {
			return "", cerr
		}
		var b strings.Builder
		for _, block := range res.Content {
			b.WriteString(block.Text)
		}
		if res.IsError {
			return b.String(), fmt.Errorf("tool error: %s", b.String())
		}
		return b.String(), nil
	}

	// 靶场：只有 SOCKS5 通道能到（容器内 10.99.99.99 无路由）。
	targetURL := "http://10.99.99.99:8080/flag"
	targetOut, err := call("curl -sS --max-time 20 " + targetURL)
	if err != nil {
		t.Fatalf("docker_bash 调用失败: %v", err)
	}
	if !strings.Contains(targetOut, "arena-target-ok") {
		t.Fatalf("靶场正文未回（输出 %q）", targetOut)
	}
	if paths, _ := target.seen(); len(paths) != 1 || paths[0] != "/flag" {
		t.Fatalf("靶场请求路径 = %v, want [/flag]", paths)
	}
	auths, targets := socks.seen()
	if len(auths) == 0 || auths[0] != arenaLabSocksUser+":"+arenaLabSocksPass {
		t.Fatalf("SOCKS5 认证凭据 = %v", auths)
	}
	if len(targets) == 0 || !strings.HasPrefix(targets[0], "10.99.99.99:") {
		t.Fatalf("SOCKS5 CONNECT 目标 = %v, want 10.99.99.99:8080", targets)
	}

	// 平台 API：经 NO_PROXY 直连（若走 SOCKS 会被 fixture 转给靶场，平台侧就收不到）。
	platformURL := platformDockerURL + "/openapi/v1/challenges"
	codeOut, err := call("curl -sS --max-time 20 -o /dev/null -w '%{http_code}' " + platformURL)
	if err != nil {
		t.Fatalf("平台 API 调用失败: %v", err)
	}
	if strings.TrimSpace(codeOut) != "200" {
		t.Fatalf("平台 API HTTP = %q, want 200（NO_PROXY 直连）", codeOut)
	}
	dual.mu.Lock()
	hits := len(dual.solverHeaders)
	dual.mu.Unlock()
	if hits != 1 {
		t.Fatalf("平台侧收到 %d 次 /openapi/v1/challenges，want 1（直连命中）", hits)
	}
	t.Log("[arena-lab] PASS F3：工具容器经 SOCKS5 到靶场、平台 API 直连")

	// N1：直接 close（不手工先停工具容器），容器必须随之消失且登记清零。
	if _, err := s.closeArenaAttemptChain(ctx, attemptID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", container); err == nil {
		t.Fatalf("close 后工具容器仍在: %s", out)
	}
	assertArenaChannelsCleared(t, s, attemptID)
	t.Log("[arena-lab] PASS N1：close 直接回收带标签的工具容器")
}

// TestArenaInteractiveStopFailureLab 覆盖 F2 的容器侧：真实 interactive 容器在
// docker 停止失败时不许被宣称清掉，恢复后重试必须清零。
func TestArenaInteractiveStopFailureLab(t *testing.T) {
	if os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("容器化验收默认关闭：CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	image := requireArenaDocker(t)
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-r1-stoplab",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-r1", "unique_code": "UC-R1-STOP"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	container := arenaInteractiveContainerName(taskID)
	dockerMust(t, ctx, "run", "-d", "--name", container, "--restart", "no",
		"--label", arenaAttemptLabelKey+"="+strconv.FormatInt(attemptID, 10),
		"--entrypoint", "tail", image, "-f", "/dev/null")
	t.Cleanup(func() { dockerRemove(t, container) })

	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(context.Context, ...string) (string, error) {
		return "", errors.New("injected docker daemon failure")
	}
	if _, err := s.closeArenaAttemptChain(context.Background(), attemptID); err == nil {
		t.Fatal("docker 停止失败时 close 必须报错")
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", "-f", "{{.State.Running}}", container); err != nil || strings.TrimSpace(out) != "true" {
		t.Fatalf("注入失败后容器应仍在运行: %v: %s", err, out)
	}

	arenaDockerRun = orig
	if _, err := s.closeArenaAttemptChain(context.Background(), attemptID); err != nil {
		t.Fatalf("docker 恢复后重试 close: %v", err)
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", container); err == nil {
		t.Fatalf("重试后容器仍在: %s", out)
	}
	t.Log("[arena-lab] PASS F2：停止失败不宣称成功，重试按 attempt 标签清零")
}

// TestArenaDispatchImportChainLab 覆盖 F3 的真实链证据：fake Arena 拉题导入建卡
// （走 Task 5 的 pull/preview + pull/commit 生产入口）→ 绑 attempt →
// environment/start 准备通道 → 真实 dispatch HTTP 请求（/api/tasks/{id}/start，
// 模型用进程内 fixture）拉起工具容器 → 容器内 docker_bash 发请求验证出口 →
// 直接 close 清零。全程不手工改题卡、不直接调用准备 helper：删掉 dispatch 入口里
// 的准备接线，本用例会在「容器不存在」处失败。
func TestArenaDispatchImportChainLab(t *testing.T) {
	if os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("容器化验收默认关闭：CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	image := requireArenaDocker(t)
	s, do, fake, accountID := newArenaTestServer(t)
	if err := s.m.pg.SetSetting("platform.pull_enabled", "1"); err != nil {
		t.Fatal(err)
	}
	const (
		chalID = "ch-r3"
		code   = "UC-R3-DISPATCH"
	)
	fake.mu.Lock()
	fake.challenges = []map[string]any{{
		"id": chalID, "name": "DispatchLab", "description": "拉题导入链的派题验收",
		"category": "web", "difficulty": "easy", "points": 100, "unique_code": code,
	}}
	fake.mu.Unlock()

	// 1) Task 5 真实导入链：preview → commit（solve 模式，不手工改题卡）。
	remoteKey := db.RemoteKey("arena", accountID, "collection", "comp-1", chalID)
	if c, out := do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": accountID, "ground": "comp-1", "challenge_ids": []string{chalID},
	}); c != 200 {
		t.Fatalf("pull preview: %d (%v)", c, out)
	}
	c, out := do("POST", "/api/platform/pull/commit", map[string]any{
		"remote_keys": []string{remoteKey}, "mode": "solve",
	})
	if c != 200 {
		t.Fatalf("pull commit: %d (%v)", c, out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("commit items: %v", out["items"])
	}
	taskID := int64(items[0].(map[string]any)["task_id"].(float64))
	if taskID <= 0 {
		t.Fatalf("导入未建出任务: %v", items[0])
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(strconv.FormatInt(taskID, 10), DeleteTaskOptions{}) })
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || mode != "solve" || card.Arena == nil || card.Arena.ChallengeID != chalID {
		t.Fatalf("导入题卡 = %+v mode=%q err=%v", card.Arena, mode, err)
	}

	// 2) 平台 API 必须容器可达：另起一份监听 0.0.0.0 的同源假 Arena，并把账号
	// base_url 指到容器侧地址。宿主解析 host.docker.internal 走直连（本机代理会劫持）。
	_, platformDockerURL := startDualFakeArena(t, fake)
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET base_url=$2 WHERE id=$1`, accountID, platformDockerURL); err != nil {
		t.Fatal(err)
	}
	s.arenaClientFactory = func(baseURL, token string) *arena.Client {
		cl := arena.New(baseURL, token, &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		})
		cl.MinInterval = 0
		return cl
	}

	// 3) 绑 attempt：平台 access 下发 SOCKS5 出口（容器内走 host.docker.internal）。
	socks := newSocks5Fixture(t, arenaLabSocksUser, arenaLabSocksPass)
	target := &targetFixture{}
	targetLocalURL, _ := dualURLServer(t, target.handler())
	if u, perr := url.Parse(targetLocalURL); perr == nil {
		socks.dialTo = u.Host
	}
	fake.mu.Lock()
	fake.accessOverride = map[string]any{
		"attempt_id": "att-1",
		"socks5": []map[string]any{{
			"host": arenaLabDockerHost, "port": socks.port,
			"username": arenaLabSocksUser, "password": arenaLabSocksPass,
		}},
	}
	fake.mu.Unlock()
	c, out = do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-1",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": chalID, "unique_code": code}},
	})
	if c != 201 {
		t.Fatalf("create attempt: %d (%v)", c, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container := benchmarkWorkerContainerName(taskID)
	t.Cleanup(func() { dockerRemove(t, container) })
	t.Setenv("CTF_TOOL_IMAGE", image)

	// 4) environment/start 准备通道（生产入口；测试不直接调 prepare）。
	envPath := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/environment/start"
	if c, body := do("POST", envPath, map[string]any{"challenge_id": chalID}); c != 200 {
		t.Fatalf("environment/start: %d (%v)", c, body)
	}

	// 5) 真实 dispatch：solve 任务经统一派发入口，模型用进程内 fixture（不触真实模型）。
	s.llmOn, s.llmProv = true, &fakeBudgetProvider{}
	dispatchPath := "/api/tasks/" + strconv.FormatInt(taskID, 10) + "/start"
	c, out = do("POST", dispatchPath, map[string]any{"start_engine": false})
	if c != 200 || out["dispatched"] != true {
		t.Fatalf("dispatch: %d (%v)", c, out)
	}
	// 派发只负责准备好工具容器；本用例不等待规划执行，暂停引擎避免 fixture 空转。
	s.engine.Pause(strconv.FormatInt(taskID, 10), agent.Causef("lab", "arena lab dispatch",
		"本用例只验证派发前的工具容器准备与出口，不等待规划执行"))

	if state := dockerMust(t, ctx, "inspect", "-f", "{{.State.Running}}", container); state != "true" {
		t.Fatalf("dispatch 后工具容器未运行: %q", state)
	}
	if labels := dockerMust(t, ctx, "inspect", "-f",
		`{{index .Config.Labels "`+arenaAttemptLabelKey+`"}}`, container); labels != strconv.FormatInt(attemptID, 10) {
		t.Fatalf("工具容器 attempt 标签 = %q, want %d", labels, attemptID)
	}

	// 6) 容器内 docker_bash 发请求：靶场走 SOCKS5，平台 API 走 NO_PROXY 直连。
	cfg := s.benchmarkDockerBashConfig(taskID)
	if cfg.Container != container || !cfg.KeepProxy {
		t.Fatalf("工具容器配置 = %+v, want container=%s KeepProxy=true", cfg, container)
	}
	tool := agent.NewDockerBash(cfg, nil)
	call := func(command string) (string, error) {
		res, cerr := tool.Call(ctx, json.RawMessage(`{"command":`+strconv.Quote(command)+`,"timeout_ms":30000}`), nil)
		if cerr != nil {
			return "", cerr
		}
		var b strings.Builder
		for _, block := range res.Content {
			b.WriteString(block.Text)
		}
		if res.IsError {
			return b.String(), fmt.Errorf("tool error: %s", b.String())
		}
		return b.String(), nil
	}
	targetOut, err := call("curl -sS --max-time 20 http://10.99.99.99:8080/flag")
	if err != nil {
		t.Fatalf("docker_bash 调用失败: %v", err)
	}
	if !strings.Contains(targetOut, "arena-target-ok") {
		t.Fatalf("靶场正文未回（输出 %q）", targetOut)
	}
	auths, targets := socks.seen()
	if len(auths) == 0 || auths[0] != arenaLabSocksUser+":"+arenaLabSocksPass {
		t.Fatalf("SOCKS5 认证凭据不符: 收到 %d 次认证", len(auths))
	}
	if len(targets) == 0 || !strings.HasPrefix(targets[0], "10.99.99.99:") {
		t.Fatalf("SOCKS5 CONNECT 目标 = %v, want 10.99.99.99:8080", targets)
	}
	platformURL := platformDockerURL + "/openapi/v1/challenges"
	codeOut, err := call("curl -sS --max-time 20 -o /dev/null -w '%{http_code}' " + platformURL)
	if err != nil {
		t.Fatalf("平台 API 调用失败: %v", err)
	}
	if strings.TrimSpace(codeOut) != "200" {
		t.Fatalf("平台 API HTTP = %q, want 200（NO_PROXY 直连）", codeOut)
	}

	// 7) 直接 close：容器与通道清零，不手工先停容器。
	if _, err := s.closeArenaAttemptChain(ctx, attemptID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if out, err := dockerRunOutput(t, ctx, nil, "inspect", container); err == nil {
		t.Fatalf("close 后工具容器仍在: %s", out)
	}
	assertArenaChannelsCleared(t, s, attemptID)
	t.Log("[arena-lab] PASS F3：拉题导入 → 绑定 → 派发 → docker_bash 出口 → close 清零")
}
