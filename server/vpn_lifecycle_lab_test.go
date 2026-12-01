package server

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/vpn"
)

// TestVPNLifecycleLab 是本机 docker 靶场的生命周期集成演练（设计稿 §8 P2 断线演练），
// 默认 skip：CTF_VPN_LAB=1 且 CTF_PG_DSN 指向独立测试库时才跑。全程本地容器、
// 临时密钥，不触真实平台/第三方资产。演练三条裁决路径并核对 platform_runs 事件：
//
//	A 容器死亡 → health error → 同 tick 自动重连 running（出口再次可用）
//	C refcount>0 的 stopped 连接 → 自动 start（refcount 经活跃提交派生）
//	B refcount=0 且空闲超阈值 → idle 回收 stop（登记保留）
func TestVPNLifecycleLab(t *testing.T) {
	if os.Getenv("CTF_VPN_LAB") != "1" {
		t.Skip("靶场演练默认关闭：CTF_VPN_LAB=1 + 独立测试库 CTF_PG_DSN 时运行")
	}
	dsn, err := db.TestDSN()
	if err != nil {
		t.Skipf("独立测试库不可用: %v", err)
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	// Close 必须最后跑：defer 会先于 t.Cleanup 执行，导致清理 SQL 落在已关闭的库上。
	t.Cleanup(func() { d.Close() })

	image := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
	if image == "" {
		image = vpnSidecarImageDefault
	}
	if out, e := exec.Command("docker", "image", "inspect", image).CombinedOutput(); e != nil {
		t.Fatalf("sidecar 镜像 %s 不可用: %v: %s", image, e, out)
	}

	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	srvName := "vpnlab-srv-" + suffix
	tgtName := "vpnlab-tgt-" + suffix

	dockerRun := func(args ...string) string {
		t.Helper()
		out, e := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if e != nil {
			t.Fatalf("docker %v: %v: %s", args, e, out)
		}
		return strings.TrimSpace(string(out))
	}
	wgKey := func(gen string, stdin string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--entrypoint", "wg", image, gen)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("wg %s: %v: %s", gen, e, out)
		}
		return strings.TrimSpace(string(out))
	}

	srvPriv := wgKey("genkey", "")
	srvPub := wgKey("pubkey", srvPriv)
	cliPriv := wgKey("genkey", "")
	cliPub := wgKey("pubkey", cliPriv)

	// wg 服务端 + 回显源 IP 的目标（共享 netns），与 scripts/vpn-lab.sh 同拓扑。
	dockerRun("run", "-d", "--name", srvName, "--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"-e", "SRV_PRIV="+srvPriv, "-e", "CLI_PUB="+cliPub, "--entrypoint", "sh", image, "-c", `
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
	srvIP := dockerRun("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", srvName)
	dockerRun("run", "-d", "--name", tgtName, "--network", "container:"+srvName, "--entrypoint", "python", "python:3.12-slim", "-c", `
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("REMOTE_ADDR=%s\n" % self.client_address[0]).encode()
        self.send_response(200); self.send_header("Content-Length",str(len(body))); self.end_headers()
        self.wfile.write(body)
    def log_message(self,*a): pass
HTTPServer(("10.99.0.1",8080),H).serve_forever()
`)

	sup := &vpnSupervisor{
		pg: d, secretsDir: filepath.ToSlash(t.TempDir()), image: image,
		idle: map[int64]time.Time{}, backoff: map[int64]*vpnRetry{}, idleThreshold: 2 * time.Second,
	}

	acctID, err := d.CreatePlatformAccount("vpn-lab-"+suffix, "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	connID, err := d.CreateVPNConnection(acctID, "wireguard", "lab", "wg0.conf", []string{"10.99.0.0/24"}, 0)
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", vpnContainerName(connID), srvName, tgtName).Run()
		_, _ = d.Exec(`DELETE FROM vpn_connections WHERE id=$1`, connID)
		_, _ = d.Exec(`DELETE FROM platform_runs WHERE account_id=$1`, acctID)
		_, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID)
	})

	cfgDir := sup.configDir(connID)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.99.0.3/32\n[Peer]\nPublicKey = %s\nEndpoint = %s:51820\nAllowedIPs = 0.0.0.0/0\n", cliPriv, srvPub, srvIP)
	if err := os.WriteFile(filepath.Join(cfgDir, "wg0.conf"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	egressOK := func(socksAddr string) bool {
		hc, e := vpn.HTTPClient(socksAddr)
		if e != nil {
			return false
		}
		hc.Timeout = 8 * time.Second
		resp, e := hc.Get("http://10.99.0.1:8080/")
		if e != nil {
			t.Logf("[lab] egress err: %v", e)
			return false
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return strings.Contains(string(body), "REMOTE_ADDR=10.99.0.3")
	}
	waitEgress := func(socksAddr string) {
		t.Helper()
		for i := 0; i < 90; i++ {
			if egressOK(socksAddr) {
				return
			}
			time.Sleep(1 * time.Second)
		}
		for _, n := range []string{vpnContainerName(connID), srvName, tgtName} {
			out, _ := exec.Command("docker", "logs", "--tail", "15", n).CombinedOutput()
			t.Logf("[lab] logs %s:\n%s", n, out)
		}
		out, _ := exec.Command("docker", "exec", vpnContainerName(connID), "wg", "show").CombinedOutput()
		t.Logf("[lab] wg show:\n%s", out)
		t.Fatalf("经 SOCKS %s 的靶场出口始终不可用", socksAddr)
	}

	conn, err := d.VPNConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}
	conn, err = sup.Start(ctx, conn)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitEgress(conn.SocksAddr)
	t.Logf("[lab] 初始 running，出口源 IP ∈ 10.99.0.0/24（socks=%s）", conn.SocksAddr)

	runs := func() []string {
		rows, e := d.Query(`SELECT operation || ':' || error_code FROM platform_runs WHERE account_id=$1 ORDER BY id`, acctID)
		if e != nil {
			t.Fatalf("query runs: %v", e)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	hasRun := func(want string) bool {
		for _, r := range runs() {
			if r == want {
				return true
			}
		}
		return false
	}

	// --- A 容器死亡 → error → 同 tick 自动重连 running ---
	dockerRun("stop", vpnContainerName(connID))
	sup.tick(ctx)
	got, _ := d.VPNConnectionByID(connID)
	if got.Status != db.VPNStateRunning {
		t.Fatalf("断线后应自动重连 running，实际 %s（last_error=%s）", got.Status, got.LastErrorCode)
	}
	waitEgress(got.SocksAddr)
	if !hasRun("vpn_health:health_error") || !hasRun("vpn_connect:") {
		t.Fatalf("platform_runs 缺少 health_error/vpn_connect 事件: %v", runs())
	}
	t.Logf("[lab] PASS A 容器死亡→自动重连 running，事件 %v", runs())

	// --- C refcount>0 的 stopped 连接自动 start ---
	if err := sup.Stop(ctx, got); err != nil {
		t.Fatalf("stop: %v", err)
	}
	task, err := d.CreateTask("vpn lab lifecycle", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	var chalID, subID int64
	if err := d.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,raw_payload,payload_sha256)
		VALUES ($1,'g','c',$2,'{}'::jsonb,'sha') RETURNING id`, acctID, "rk-"+suffix).Scan(&chalID); err != nil {
		t.Fatalf("challenge: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_challenges WHERE id=$1`, chalID) })
	if err := d.QueryRow(`INSERT INTO platform_submissions(task_id,platform_challenge_id,flag_hmac,state,idempotency_key)
		VALUES ($1,$2,'hmac','intent',$3) RETURNING id`, task.ID, chalID, "idem-"+suffix).Scan(&subID); err != nil {
		t.Fatalf("submission: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_submissions WHERE id=$1`, subID) })

	sup.tick(ctx)
	got, _ = d.VPNConnectionByID(connID)
	if got.Status != db.VPNStateRunning || got.Refcount != 1 {
		t.Fatalf("活跃提交应自动 start（refcount=1），实际 status=%s refcount=%d", got.Status, got.Refcount)
	}
	t.Logf("[lab] PASS C refcount=1 自动 start")

	// --- B 任务终态 + 空闲超阈值 → idle 回收 stop ---
	if _, err := d.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	sup.lifeMu.Lock()
	sup.idle[connID] = time.Now().Add(-3 * time.Second) // 阈值 2s，回拨空闲起点
	sup.lifeMu.Unlock()
	sup.tick(ctx)
	got, _ = d.VPNConnectionByID(connID)
	if got.Status != db.VPNStateStopped || got.Refcount != 0 {
		t.Fatalf("空闲应回收 stop（登记保留），实际 status=%s refcount=%d", got.Status, got.Refcount)
	}
	if out, e := exec.Command("docker", "inspect", vpnContainerName(connID)).CombinedOutput(); e == nil {
		t.Fatalf("idle 回收后 sidecar 容器应已移除: %s", out)
	}
	if !hasRun("vpn_stop:") {
		t.Fatalf("platform_runs 缺少 vpn_stop 事件: %v", runs())
	}
	t.Logf("[lab] PASS B idle 回收 stop，事件 %v", runs())
	t.Log("[lab] ALL PASS")
}
