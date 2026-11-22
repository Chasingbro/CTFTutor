package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// vpnTestConfig 含一个哨兵私钥串：它只允许出现在 secrets 落盘文件里，
// 绝不允许出现在任何 API 响应或数据库列中。
const vpnTestConfig = "[Interface]\nPrivateKey = VPN-SECRET-KEY-abc123\nAddress = 10.99.0.2/32\n\n[Peer]\nPublicKey = peerpub\nEndpoint = 127.0.0.1:51820\nAllowedIPs = 0.0.0.0/0\n"
const vpnSecretMarker = "VPN-SECRET-KEY-abc123"

func vpnTestAccount(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any)) int64 {
	t.Helper()
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "vpn-acct-" + serverUniqueSuffix(), "identity_kind": "api_token", "credential_ref": "env:VPNTEST_REF",
	})
	if code != 200 {
		t.Fatalf("create account: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })
	return id
}

func vpnCreateConn(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), acct int64) int64 {
	t.Helper()
	code, out := do("POST", "/api/platform/vpn/connections", map[string]any{
		"account_id": acct, "kind": "wireguard", "label": "lab",
		"allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig,
	})
	if code != 200 {
		t.Fatalf("create connection: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id) })
	return id
}

func TestVPNConnectionAPIOwnerOnly(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	taskID := seedChallenge(t, s, seedOpts{Mode: "coach", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s, taskID)
	cases := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/platform/vpn/connections", nil},
		{"POST", "/api/platform/vpn/connections", map[string]any{"account_id": acct, "allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig}},
		{"POST", "/api/platform/vpn/connections/1/start", nil},
	}
	for _, c := range cases {
		if code, _ := doAs(t, s, tok, c.method, c.path, c.body); code != 403 {
			t.Fatalf("%s %s as trainee = %d, want 403", c.method, c.path, code)
		}
	}
}

func TestVPNConnectionAPICredentialGovernance(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	id := vpnCreateConn(t, s, do, acct)

	// 创建响应不得含配置正文 / config_ref / container_name。
	conn, err := s.m.pg.VPNConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(conn)
	for _, bad := range []string{vpnSecretMarker, "PrivateKey", "config_ref", "container_name"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("serialized connection leaks %q: %s", bad, raw)
		}
	}
	// 配置正文确实落盘到连接专属 secrets 目录。
	cfgPath := filepath.Join(s.keyDir, "secrets", "vpn", strconv.FormatInt(id, 10), "wg0.conf")
	b, err := os.ReadFile(cfgPath)
	if err != nil || !strings.Contains(string(b), vpnSecretMarker) {
		t.Fatalf("config not written to secrets: %v", err)
	}
	// 库里只存文件名引用，不存正文。
	if conn.ConfigRef != "wg0.conf" {
		t.Fatalf("config_ref = %q, want wg0.conf", conn.ConfigRef)
	}
	var leak int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM vpn_connections WHERE id=$1 AND config_ref LIKE '%VPN-SECRET%'`, id).Scan(&leak); err != nil || leak != 0 {
		t.Fatalf("secret leaked into DB: leak=%d err=%v", leak, err)
	}
	// 列表同样不泄漏。
	_, list := do("GET", "/api/platform/vpn/connections", nil)
	lraw, _ := json.Marshal(list)
	if strings.Contains(string(lraw), vpnSecretMarker) || strings.Contains(string(lraw), "config_ref") {
		t.Fatalf("list leaks config: %s", lraw)
	}
}

func TestVPNConnectionAPIValidation(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	post := func(body any) int { code, _ := do("POST", "/api/platform/vpn/connections", body); return code }

	if code := post(map[string]any{"account_id": acct, "allowed_cidrs": []string{}, "config": vpnTestConfig}); code != 422 {
		t.Fatalf("empty cidrs = %d, want 422", code)
	}
	if code := post(map[string]any{"account_id": acct, "kind": "host", "allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig}); code != 422 {
		t.Fatalf("host with config = %d, want 422 (host 不接受服务端配置)", code)
	}
	if code := post(map[string]any{"account_id": acct, "kind": "openvpn", "allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig}); code != 422 {
		t.Fatalf("openvpn kind with wg config = %d, want 422 (缺 remote 行)", code)
	}
	if code := post(map[string]any{"account_id": 999999999, "allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig}); code != 404 {
		t.Fatalf("missing account = %d, want 404", code)
	}
	if code := post(map[string]any{"account_id": acct, "allowed_cidrs": []string{"10.99.0.0/24"}, "config": "not-a-wg-config"}); code != 422 {
		t.Fatalf("invalid config = %d, want 422", code)
	}
	id := vpnCreateConn(t, s, do, acct)
	_ = id
	if code := post(map[string]any{"account_id": acct, "allowed_cidrs": []string{"10.99.0.0/24"}, "config": vpnTestConfig}); code != 409 {
		t.Fatalf("duplicate account binding = %d, want 409", code)
	}
}

func TestVPNConnectionAPIOpenVPNAccepted(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	ovpnCfg := "client\ndev tun\nproto udp\nremote 127.0.0.1 1194\n<ca>\n" + vpnSecretMarker + "\n</ca>\n"
	code, out := do("POST", "/api/platform/vpn/connections", map[string]any{
		"account_id": acct, "kind": "openvpn", "label": "ovpn-lab",
		"allowed_cidrs": []string{"10.99.0.0/24"}, "config": ovpnCfg,
	})
	if code != 200 {
		t.Fatalf("create openvpn connection: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, id) })
	if out["kind"] != "openvpn" {
		t.Fatalf("kind = %v, want openvpn", out["kind"])
	}
	// 凭据治理：config_ref/container_name 带 json:"-"，正文 marker 绝不回显。
	if _, ok := out["config_ref"]; ok {
		t.Fatal("config_ref 不应出现在 API 响应")
	}
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), vpnSecretMarker) {
		t.Fatal("配置正文 marker 泄漏进 API 响应")
	}
	// 落盘文件名按 kind 为 client.ovpn，正文含 marker（只在 secrets 里）。
	cfgPath := filepath.Join(s.keyDir, "secrets", "vpn", strconv.FormatInt(id, 10), "client.ovpn")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("openvpn 配置落盘缺失: %v", err)
	}
	if !strings.Contains(string(data), vpnSecretMarker) {
		t.Fatal("落盘配置应含正文（secrets 内）")
	}
}

func TestVPNConnectionAPIUpdateRunningRejected(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	id := vpnCreateConn(t, s, do, acct)
	if err := s.m.pg.SetVPNConnectionStatus(id, db.VPNStateRunning, "socks5://127.0.0.1:1080", "ctftutor-vpn-x", ""); err != nil {
		t.Fatal(err)
	}
	code, _ := do("PUT", "/api/platform/vpn/connections/"+strconv.FormatInt(id, 10), map[string]any{"allowed_cidrs": []string{"10.88.0.0/24"}})
	if code != 409 {
		t.Fatalf("update while running = %d, want 409", code)
	}
}

func TestVPNConnectionAPIDeleteRemovesConfig(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	id := vpnCreateConn(t, s, do, acct)
	cfgDir := filepath.Join(s.keyDir, "secrets", "vpn", strconv.FormatInt(id, 10))
	if _, err := os.Stat(cfgDir); err != nil {
		t.Fatalf("config dir missing before delete: %v", err)
	}
	if code, _ := do("DELETE", "/api/platform/vpn/connections/"+strconv.FormatInt(id, 10), nil); code != 200 {
		t.Fatalf("delete = %d, want 200", code)
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("config dir not removed: %v", err)
	}
	if _, err := s.m.pg.VPNConnectionByID(id); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("row not deleted: %v", err)
	}
}

func TestVPNClientForAccountFailClosed(t *testing.T) {
	s, do := newCTFTestServer(t)
	acct := vpnTestAccount(t, s, do)
	// 无连接 → (nil,nil) 直连，存量账号不受影响。
	if hc, err := s.vpnClientForAccount(acct); err != nil || hc != nil {
		t.Fatalf("no connection should be nil,nil; got %v %v", hc, err)
	}
	id := vpnCreateConn(t, s, do, acct)
	// 有连接但 stopped → 报错，绝不静默直连本应走 VPN 的目标。
	if _, err := s.vpnClientForAccount(acct); err == nil {
		t.Fatal("stopped connection must error, not silent direct-dial")
	}
	// running + socks → 注入客户端，复刻 60s 超时。
	if err := s.m.pg.SetVPNConnectionStatus(id, db.VPNStateRunning, "socks5://127.0.0.1:1080", "c", ""); err != nil {
		t.Fatal(err)
	}
	hc, err := s.vpnClientForAccount(acct)
	if err != nil || hc == nil {
		t.Fatalf("running should yield client: %v %v", hc, err)
	}
	if hc.Timeout != 60*time.Second {
		t.Fatalf("client timeout = %v, want 60s", hc.Timeout)
	}
}
