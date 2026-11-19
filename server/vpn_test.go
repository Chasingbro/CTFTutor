package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestVPNContainerName(t *testing.T) {
	if got := vpnContainerName(42); got != "ctftutor-vpn-42" {
		t.Fatalf("name = %q", got)
	}
}

func TestParseDockerPort(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:32768\n":                  "32768",
		"0.0.0.0:32768\n127.0.0.1:32768\n":   "32768",
		"  127.0.0.1:1080  \n":               "1080",
	}
	for in, want := range cases {
		got, err := parseDockerPort(in)
		if err != nil || got != want {
			t.Fatalf("parseDockerPort(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "no-port-here", "127.0.0.1:", "abc:def"} {
		if _, err := parseDockerPort(bad); err == nil {
			t.Fatalf("parseDockerPort(%q) should fail", bad)
		}
	}
}

func TestVPNResolveConfigRejectsTraversal(t *testing.T) {
	sup := &vpnSupervisor{secretsDir: t.TempDir()}
	conn := db.VPNConnection{ID: 7, ConfigRef: "wg0.conf"}
	got, err := sup.resolveConfig(conn)
	if err != nil || got != filepath.Join(sup.configDir(7), "wg0.conf") {
		t.Fatalf("resolveConfig = %q, %v", got, err)
	}
	for _, bad := range []string{"", "../escape.conf", "sub/wg0.conf", "a\\b.conf", "/etc/passwd"} {
		if _, err := sup.resolveConfig(db.VPNConnection{ID: 7, ConfigRef: bad}); err == nil {
			t.Fatalf("config_ref %q must be rejected", bad)
		}
	}
}

func TestVPNStartCheck(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "wg0.conf")
	if err := os.WriteFile(cfg, []byte("[Interface]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := db.VPNConnection{ID: 1, Kind: "wireguard", ConfigRef: "wg0.conf", AllowedCIDRs: []string{"10.99.0.0/24"}}

	if err := vpnStartCheck(base, nil, cfg); err != nil {
		t.Fatalf("valid start check failed: %v", err)
	}
	// kind 限定：wireguard/openvpn 走 sidecar 检查；host 走 startHostLocked，此处拒绝。
	ovpn := db.VPNConnection{ID: 1, Kind: "openvpn", ConfigRef: "wg0.conf", AllowedCIDRs: []string{"10.0.0.0/24"}}
	if err := vpnStartCheck(ovpn, nil, cfg); err != nil {
		t.Fatalf("openvpn kind should be supported in P2: %v", err)
	}
	host := db.VPNConnection{ID: 1, Kind: "host", ConfigRef: "wg0.conf", AllowedCIDRs: []string{"10.0.0.0/24"}}
	if err := vpnStartCheck(host, nil, cfg); err == nil {
		t.Fatal("host kind must use startHostLocked, not the sidecar start check")
	}
	// 空白名单
	empty := base
	empty.AllowedCIDRs = nil
	if err := vpnStartCheck(empty, nil, cfg); err == nil {
		t.Fatal("empty allowed_cidrs must be rejected")
	}
	// 非法 CIDR
	badCIDR := base
	badCIDR.AllowedCIDRs = []string{"not-a-cidr"}
	if err := vpnStartCheck(badCIDR, nil, cfg); err == nil {
		t.Fatal("invalid cidr must be rejected")
	}
	// 配置文件缺失
	if err := vpnStartCheck(base, nil, filepath.Join(dir, "missing.conf")); err == nil {
		t.Fatal("missing config must be rejected")
	}
	// 与活动连接网段重叠 → 拒绝
	active := []db.VPNConnection{{ID: 2, AllowedCIDRs: []string{"10.99.0.128/25"}}}
	if err := vpnStartCheck(base, active, cfg); err == nil || !strings.Contains(err.Error(), "重叠") {
		t.Fatalf("overlapping active connection must be rejected, got %v", err)
	}
	// 不重叠的活动连接 → 放行
	disjoint := []db.VPNConnection{{ID: 2, AllowedCIDRs: []string{"10.88.0.0/24"}}}
	if err := vpnStartCheck(base, disjoint, cfg); err != nil {
		t.Fatalf("disjoint active connection should pass: %v", err)
	}
	// 自身（同 ID）不算重叠
	if err := vpnStartCheck(base, []db.VPNConnection{base}, cfg); err != nil {
		t.Fatalf("self must not count as overlap: %v", err)
	}
}

// 宿主栈：mountSource 与 configDir 一致；容器栈：hostDir 覆盖挂载源（daemon 宿主路径），
// 写入目录仍是 secretsDir（容器内路径），两者文件名部分相同。
func TestVPNMountSourceHostOverride(t *testing.T) {
	write := t.TempDir()
	sup := &vpnSupervisor{secretsDir: write}
	if got := sup.mountSource(9); got != sup.configDir(9) {
		t.Fatalf("no hostDir: mountSource %q != configDir %q", got, sup.configDir(9))
	}
	sup.hostDir = filepath.Join("D:", "host", "secrets", "vpn")
	want := filepath.Join(sup.hostDir, "9")
	if got := sup.mountSource(9); got != want {
		t.Fatalf("hostDir override: mountSource = %q, want %q", got, want)
	}
	if got := sup.configDir(9); got != filepath.Join(write, "9") {
		t.Fatalf("configDir must stay on write dir: %q", got)
	}
}