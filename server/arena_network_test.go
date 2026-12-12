package server

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
)

// Task 8 网络通道的单元/登记层测试：不碰 docker，验证参数推导、凭据落点与
// 收口链的登记清理。真容器版本在 arena_network_lab_test.go（门禁开）。

func TestArenaSocksProxyURL(t *testing.T) {
	cases := []struct {
		name    string
		ep      platform.SOCKS5Endpoint
		want    string
		wantErr bool
	}{
		{"带认证", platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 1080, Username: "arena-fixture-user", Password: "arena-fixture-pass"},
			"socks5://arena-fixture-user:arena-fixture-pass@10.8.0.1:1080", false},
		{"口令含特殊字符按 URL 转义", platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 1081, Username: "u", Password: "p@ss:word/1"},
			"socks5://u:p%40ss%3Aword%2F1@10.8.0.1:1081", false},
		{"无认证", platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 1080},
			"socks5://10.8.0.1:1080", false},
		{"缺 host", platform.SOCKS5Endpoint{Port: 1080}, "", true},
		{"端口非法", platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 0}, "", true},
		{"只有口令没有用户名", platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 1080, Password: "arena-fixture-pass"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := arenaSocksProxyURL(tc.ep)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望报错，得到 %q", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q err %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestArenaWireGuardCIDRs(t *testing.T) {
	cases := []struct {
		addr    string
		want    []string
		wantErr bool
	}{
		{"10.99.0.3/24", []string{"10.99.0.0/24"}, false},
		{"10.99.0.3/32", []string{"10.0.0.0/8"}, false},
		{"172.20.5.2/32", []string{"172.16.0.0/12"}, false},
		{"192.168.7.9/32", []string{"192.168.0.0/16"}, false},
		{"fd00::2/128", []string{"fd00::/8"}, false},
		{"203.0.113.7/32", nil, true},
		{"not-a-cidr", nil, true},
		{"", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			got, err := arenaWireGuardCIDRs(platform.WireGuardConfig{Address: tc.addr})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望报错，得到 %v", got)
				}
				return
			}
			if err != nil || strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("got %v err %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestArenaWireGuardRejectsConfigInjection(t *testing.T) {
	wg := platform.WireGuardConfig{
		Endpoint:   "10.8.0.1:51820",
		PublicKey:  "pub\nPostUp = rm -rf /",
		Address:    "10.8.0.2/32",
		PrivateKey: "priv",
	}
	if err := arenaValidateWireGuard(wg); err == nil {
		t.Fatal("含换行的 public_key 必须被拒绝：配置文件逐行解析，换行即注入额外配置行")
	}
}

// TestArenaSocksChannelRegistrationAndClose 覆盖 SOCKS5 通道的登记与收口：
// 凭据只进 gitignored 文件、入库的只有端点与文件名；任务解析出带凭据的出口；
// close 后登记清零、文件删除，重复 close 幂等。
func TestArenaSocksChannelRegistrationAndClose(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-net-socks",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1", "unique_code": "UC-NET"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		t.Fatal(err)
	}

	const (
		socksUser = "arena-fixture-socks-user"
		socksPass = "arena-fixture-socks-pass"
	)
	ep := platform.SOCKS5Endpoint{Host: "10.8.0.1", Port: 1080, Username: socksUser, Password: socksPass}
	// 没有任何通道时解析出空视图：容器直连，与未绑定 attempt 的任务一致。
	if net, nerr := s.arenaNetworkForTask(context.Background(), taskID); nerr != nil || net.ProxyURL != "" || net.Sidecar != "" {
		t.Fatalf("无通道时应为空视图：%+v %v", net, nerr)
	}
	if err := s.prepareArenaSocksChannel(att, ep); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	// 重复准备幂等：同一 attempt 同一 kind 只有一行。
	if err := s.prepareArenaSocksChannel(att, ep); err != nil {
		t.Fatalf("prepare socks channel (repeat): %v", err)
	}
	var channelRows int
	var endpoint string
	var rowText string
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID).Scan(&channelRows); err != nil {
		t.Fatal(err)
	}
	if channelRows != 1 {
		t.Fatalf("通道登记行数 = %d, want 1", channelRows)
	}
	if err := s.m.pg.QueryRow(`SELECT endpoint, arena_channels::text FROM arena_channels WHERE attempt_id=$1`, attemptID).
		Scan(&endpoint, &rowText); err != nil {
		t.Fatal(err)
	}
	if endpoint != "10.8.0.1:1080" {
		t.Fatalf("端点 = %q", endpoint)
	}
	for _, banned := range []string{socksPass, socksUser} {
		if strings.Contains(rowText, banned) {
			t.Fatalf("通道表泄露凭据 %q: %s", banned, rowText)
		}
	}
	if strings.Contains(endpoint, socksPass) {
		t.Fatal("端点列不得包含口令")
	}

	// 凭据只在 attempt 的 secrets 目录里，且只有本进程可读。
	secretPath := filepath.Join(s.arenaSecretsDir(attemptID), arenaSocksSecretFile)
	b, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("读出口文件失败: %v", err)
	}
	if !strings.Contains(string(b), socksPass) {
		t.Fatal("出口文件应包含带凭据的 URL")
	}
	if runtime.GOOS != "windows" {
		if st, serr := os.Stat(secretPath); serr != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("出口文件权限 = %v, %v", st, serr)
		}
	}

	net, err := s.arenaNetworkForTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	wantProxy := "socks5://" + socksUser + ":" + socksPass + "@10.8.0.1:1080"
	if net.ProxyURL != wantProxy || net.Sidecar != "" || net.Kind() != db.ArenaChannelSocks5 {
		t.Fatalf("任务解析出的通道 = %+v, want proxy %q", net, wantProxy)
	}

	// close：登记清零、凭据文件删除。
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/close"
	code, out = do("POST", path, nil)
	if code != 200 {
		t.Fatalf("close: %d (%v)", code, out)
	}
	if _, warned := out["warning"]; warned {
		t.Fatalf("close 不应有 warning: %v", out)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID).Scan(&channelRows); err != nil {
		t.Fatal(err)
	}
	if channelRows != 0 {
		t.Fatalf("close 后通道登记残留 %d 行", channelRows)
	}
	if _, err := os.Stat(s.arenaSecretsDir(attemptID)); !os.IsNotExist(err) {
		t.Fatalf("close 后凭据目录应已删除: %v", err)
	}

	// 重复 close 幂等：仍是 200，登记与目录都保持清零。
	code, out = do("POST", path, nil)
	if code != 200 {
		t.Fatalf("重复 close: %d (%v)", code, out)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID).Scan(&channelRows); err != nil {
		t.Fatal(err)
	}
	if channelRows != 0 {
		t.Fatalf("重复 close 后通道登记残留 %d 行", channelRows)
	}
}

// TestArenaPrepareNetworkIgnoresEmptyAccess 覆盖「access 什么都没下发」：
// 不登记通道、不碰 docker，解析结果为空视图。
func TestArenaPrepareNetworkIgnoresEmptyAccess(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-net-empty",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		t.Fatal(err)
	}
	net, err := s.prepareArenaNetwork(context.Background(), att, platform.AttemptAccess{})
	if err != nil || net.ProxyURL != "" || net.Sidecar != "" {
		t.Fatalf("空 access 应返回空视图：%+v %v", net, err)
	}
	var rows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("空 access 登记了 %d 条通道", rows)
	}
}
