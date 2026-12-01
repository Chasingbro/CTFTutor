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

// TestVPNOpenVPNLab 是 OpenVPN 路径的本机靶场验收（设计稿 §8 P2-e），默认 skip：
// CTF_VPN_LAB=1 + 独立测试库。用 static-key 模式（免 PKI）自建 openvpn 服务端 +
// 回显源 IP 靶机，证明：sidecar 经 tun0 出站源 IP ∈ 登记网段；route-nopull + 配置剥离
// 后只装登记网段（配置里故意埋 redirect-gateway 与无关 route）；出口围栏拒绝未登记网段。
func TestVPNOpenVPNLab(t *testing.T) {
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
	srvName := "vpnlab-ovpn-srv-" + suffix
	tgtName := "vpnlab-ovpn-tgt-" + suffix

	dockerRun := func(args ...string) string {
		t.Helper()
		out, e := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if e != nil {
			t.Fatalf("docker %v: %v: %s", args, e, out)
		}
		return strings.TrimSpace(string(out))
	}

	keyOut, e := exec.CommandContext(ctx, "docker", "run", "--rm", "--entrypoint", "openvpn", image, "--genkey", "secret", "/dev/stdout").CombinedOutput()
	if e != nil {
		t.Fatalf("openvpn genkey: %v: %s", e, keyOut)
	}
	staticKey := string(keyOut)

	// 服务端：static-key 点对点，10.98.0.1 ↔ 10.98.0.2。
	dockerRun("run", "-d", "--name", srvName, "--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"-e", "STATIC_KEY="+staticKey, "--entrypoint", "sh", image, "-c", `
printf '%s' "$STATIC_KEY" > /run/static.key
chmod 600 /run/static.key
exec openvpn --dev tun --ifconfig 10.98.0.1 10.98.0.2 --secret /run/static.key --cipher AES-256-CBC --port 1194 --proto udp`)
	srvIP := dockerRun("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", srvName)
	dockerRun("run", "-d", "--name", tgtName, "--network", "container:"+srvName, "--entrypoint", "python", "python:3.12-slim", "-c", `
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("REMOTE_ADDR=%s\n" % self.client_address[0]).encode()
        self.send_response(200); self.send_header("Content-Length",str(len(body))); self.end_headers()
        self.wfile.write(body)
    def log_message(self,*a): pass
HTTPServer(("10.98.0.1",8080),H).serve_forever()
`)

	sup := &vpnSupervisor{
		pg: d, secretsDir: filepath.ToSlash(t.TempDir()), image: image,
		idle: map[int64]time.Time{}, backoff: map[int64]*vpnRetry{}, idleThreshold: vpnIdleThresholdDefault,
	}
	acctID, err := d.CreatePlatformAccount("vpn-ovpn-lab-"+suffix, "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	connID, err := d.CreateVPNConnection(acctID, "openvpn", "lab-ovpn", "client.ovpn", []string{"10.98.0.0/24"}, 0)
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", vpnContainerName(connID), srvName, tgtName).Run()
		_, _ = d.Exec(`DELETE FROM vpn_connections WHERE id=$1`, connID)
		_, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID)
	})

	cfgDir := sup.configDir(connID)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "static.key"), []byte(staticKey), 0o600); err != nil {
		t.Fatal(err)
	}
	// 故意埋 redirect-gateway 与无关 route：entrypoint 必须剥离，路由表只留登记网段。
	cfg := fmt.Sprintf("dev tun\nproto udp\nremote %s 1194 udp\nifconfig 10.98.0.2 10.98.0.1\nsecret /vpn/static.key\ncipher AES-256-CBC\nredirect-gateway def1\nroute 10.77.0.0 255.255.255.0\n", srvIP)
	if err := os.WriteFile(filepath.Join(cfgDir, "client.ovpn"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	conn, err := d.VPNConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}
	conn, err = sup.Start(ctx, conn)
	if err != nil {
		out, _ := exec.Command("docker", "logs", "--tail", "25", vpnContainerName(connID)).CombinedOutput()
		t.Fatalf("openvpn start: %v\nsidecar logs:\n%s", err, out)
	}
	t.Cleanup(func() { _ = sup.Stop(context.Background(), conn) })

	hc, err := vpn.HTTPClient(conn.SocksAddr)
	if err != nil {
		t.Fatal(err)
	}
	hc.Timeout = 8 * time.Second
	var body string
	for i := 0; i < 90; i++ {
		resp, e := hc.Get("http://10.98.0.1:8080/")
		if e == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			resp.Body.Close()
			body = string(b)
			if strings.Contains(body, "REMOTE_ADDR=10.98.0.2") {
				break
			}
		}
		time.Sleep(1 * time.Second)
	}
	if !strings.Contains(body, "REMOTE_ADDR=10.98.0.2") {
		out, _ := exec.Command("docker", "logs", "--tail", "25", vpnContainerName(connID)).CombinedOutput()
		t.Fatalf("OpenVPN 出口源 IP 应为 10.98.0.2，实际 %q\nsidecar logs:\n%s", body, out)
	}
	t.Logf("[lab] PASS OpenVPN 出口源 IP ∈ 10.98.0.0/24（%s）", strings.TrimSpace(body))

	// 路由防污染：tun0 只承载登记网段；无默认路由、无被剥离的 10.77 网段。
	routes := dockerRun("exec", vpnContainerName(connID), "ip", "route")
	if strings.Contains(routes, "default") && strings.Contains(routes, "tun0") {
		for _, line := range strings.Split(routes, "\n") {
			if strings.HasPrefix(line, "default") && strings.Contains(line, "tun0") {
				t.Fatalf("tun0 出现默认路由（污染）: %s", line)
			}
		}
	}
	if strings.Contains(routes, "10.77.0.0") {
		t.Fatalf("配置里的无关 route 未被剥离: %s", routes)
	}
	if !strings.Contains(routes, "10.98.0.0/24") {
		t.Fatalf("登记网段未装入路由表: %s", routes)
	}
	t.Logf("[lab] PASS 路由只装登记网段，redirect-gateway/无关 route 已剥离")

	// 出口围栏负例：未登记网段不可达。
	if resp, e := hc.Get("http://10.88.0.1:8080/"); e == nil {
		resp.Body.Close()
		t.Fatal("未登记网段 10.88.0.1 竟可达（围栏失效）")
	}
	t.Log("[lab] PASS 未登记网段被出口围栏拒绝")
	t.Log("[lab] ALL PASS")
}
