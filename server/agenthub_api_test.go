package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestAgentHubDisabledByDefault(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "0"); err != nil {
		t.Fatal(err)
	}
	code, _ := do("GET", "/api/agenthub/connections", nil)
	if code != 503 {
		t.Fatalf("agent_platforms.enabled=0 must 503, got %d", code)
	}
	code, _ = do("POST", "/api/agenthub/connections", map[string]any{
		"label": "x", "adapter_kind": "openai-chat", "base_url": "https://api.example.com", "token": "t",
	})
	if code != 503 {
		t.Fatalf("create while disabled must 503, got %d", code)
	}
}

func TestAgentHubConnectionCreateEncryptsAndNeverEchoes(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	label := "hub-" + serverUniqueSuffix()
	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": label, "adapter_kind": "openai-chat",
		"base_url": "https://api.deepseek.example", "model": "deepseek-chat",
		"token": "sk-secret-9876",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "sk-secret-9876") {
		t.Fatal("token echoed in create response")
	}
	code, list := do("GET", "/api/agenthub/connections", nil)
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	raw, _ = json.Marshal(list)
	if strings.Contains(string(raw), "sk-secret-9876") || strings.Contains(string(raw), "credential_enc") {
		t.Fatalf("list must not leak token/ciphertext: %s", raw)
	}
	id := int64(out["id"].(float64))
	c, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.CredentialEnc, "v1:") || strings.Contains(c.CredentialEnc, "sk-secret-9876") {
		t.Fatalf("credential not encrypted at rest: %q", c.CredentialEnc)
	}
	if c.CredentialHint != "9876" {
		t.Fatalf("hint should be last 4 chars, got %q", c.CredentialHint)
	}
	box, err := s.platformBox()
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := box.Decrypt(c.CredentialEnc); err != nil || tok != "sk-secret-9876" {
		t.Fatalf("decrypt roundtrip: %q %v", tok, err)
	}
}

func TestAgentHubBaseURLValidation(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	suffix := serverUniqueSuffix()
	mk := func(label, base string, isLocal bool) (int, map[string]any) {
		return do("POST", "/api/agenthub/connections", map[string]any{
			"label": label, "adapter_kind": "openai-chat",
			"base_url": base, "model": "m", "token": "t", "is_local_endpoint": isLocal,
		})
	}
	// 回环 http 未勾选本地端点 → 400
	if code, _ := mk("loop-"+suffix, "http://127.0.0.1:11434/v1", false); code != 400 {
		t.Fatalf("loopback http without local flag must 400, got %d", code)
	}
	// 勾选后放行
	code, out := mk("loop2-"+suffix, "http://127.0.0.1:11434/v1", true)
	if code != 200 {
		t.Fatalf("loopback http with local flag must 200, got %d %v", code, out)
	}
	// 非法 scheme
	if code, _ := mk("ftp-"+suffix, "ftp://api.example.com", true); code != 400 {
		t.Fatalf("ftp scheme must 400, got %d", code)
	}
	// 公网 https 直接放行
	if code, _ := mk("pub-"+suffix, "https://api.example.com/v1", false); code != 200 {
		t.Fatalf("public https must 200, got %d", code)
	}
	// 解析不出 host
	if code, _ := mk("bad-"+suffix, "not-a-url", false); code != 400 {
		t.Fatalf("bad url must 400, got %d", code)
	}
}

func TestAgentHubProbeOpenAIChat(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	// 恒定 401 的假端点：探活必须把状态写成 error 且错误码可读。
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" && r.Header.Get("Authorization") == "Bearer sk-good" {
			w.Write([]byte(`{"data":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer fake.Close()

	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "probe-" + serverUniqueSuffix(), "adapter_kind": "openai-chat",
		"base_url": fake.URL, "model": "m", "token": "sk-good", "is_local_endpoint": true,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	code, out = do("POST", fmt.Sprintf("/api/agenthub/connections/%d/test", id), nil)
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("probe good: %d %v", code, out)
	}

	code, out = do("POST", "/api/agenthub/connections", map[string]any{
		"label": "probe-bad-" + serverUniqueSuffix(), "adapter_kind": "openai-chat",
		"base_url": fake.URL, "model": "m", "token": "sk-bad", "is_local_endpoint": true,
	})
	if code != 200 {
		t.Fatalf("create bad: %d %v", code, out)
	}
	badID := int64(out["id"].(float64))
	code, out = do("POST", fmt.Sprintf("/api/agenthub/connections/%d/test", badID), nil)
	if code != 200 || out["status"] != "error" || out["error_code"] != "http_401" {
		t.Fatalf("probe bad: %d %v", code, out)
	}
	// 状态回写
	c, err := s.m.pg.AgentConnectionByID(badID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "error" || c.LastErrorCode != "http_401" {
		t.Fatalf("check writeback: %+v", c)
	}
}

func TestAgentHubDisableAndUnknownKind(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	suffix := serverUniqueSuffix()
	code, _ := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "k1-" + suffix, "adapter_kind": "grpc-x", "base_url": "https://a.example.com", "token": "t",
	})
	if code != 400 {
		t.Fatalf("unknown adapter_kind must 400, got %d", code)
	}
	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "k2-" + suffix, "adapter_kind": "openai-chat", "base_url": "https://a.example.com", "token": "t",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	code, _ = do("POST", fmt.Sprintf("/api/agenthub/connections/%d/disable", id), nil)
	if code != 200 {
		t.Fatalf("disable: %d", code)
	}
	// 禁用后再探活应 400（agentHubConn 拒绝 disabled）。
	code, _ = do("POST", fmt.Sprintf("/api/agenthub/connections/%d/test", id), nil)
	if code != 400 {
		t.Fatalf("probe disabled must 400, got %d", code)
	}
}

func TestAgentHubCredentialRefResolution(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_HUB_TEST_KEY", "sk-from-env-1234")
	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "ref-" + serverUniqueSuffix(), "adapter_kind": "anthropic",
		"base_url": "https://api.anthropic.example", "model": "m",
		"credential_ref": "env:AGENT_HUB_TEST_KEY",
	})
	if code != 200 {
		t.Fatalf("create with ref: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	// ref 凭据不入 credential_enc。
	c, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.CredentialEnc != "" || c.CredentialRef != "env:AGENT_HUB_TEST_KEY" {
		t.Fatalf("ref stored wrong: %+v", c)
	}
	conn, _, err := s.agentHubConn(id)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if conn.CredentialPlain != "sk-from-env-1234" {
		t.Fatalf("env ref not resolved: %q", conn.CredentialPlain)
	}
}

// CLI 型智能体连接注册校验（Task 2）：command 必填/拒引号/LookPath；
// env_json 必须是字符串映射对象；timeout_ms 有界；API 型凭据校验不变。
func TestAHConnectionCLICreateValidation(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	create := func(body map[string]any) (int, map[string]any) {
		return do("POST", "/api/agenthub/connections", body)
	}
	label := func() string { return "cli-api-" + serverUniqueSuffix() }

	// 合法：CLI 型只需 command（shell 内置也允许，go 是必然存在的可执行）
	code, out := create(map[string]any{"label": label(), "adapter_kind": "claude-cli",
		"command": "go version", "bypass_perms": true, "timeout_ms": 600000})
	if code != 200 {
		t.Fatalf("CLI 创建应成功: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })

	// 缺 command
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "claude-cli"}); code != 400 {
		t.Fatalf("缺 command 应 400, got %d", code)
	}
	// 引号参数拒绝
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "custom-cli", "command": `echo "a b"`}); code != 400 {
		t.Fatalf("引号参数应 400, got %d", code)
	}
	// 不可执行命令
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "custom-cli", "command": "definitely-not-a-cmd-xyz --run"}); code != 400 {
		t.Fatalf("LookPath 失败应 400, got %d", code)
	}
	// 未知 kind
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "pi-cli"}); code != 400 {
		t.Fatalf("未知 kind 应 400, got %d", code)
	}
	// env_json 非对象
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "claude-cli", "command": "go version", "env_json": `["x"]`}); code != 400 {
		t.Fatalf("env_json 数组应 400, got %d", code)
	}
	// env_json 非字符串值
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "claude-cli", "command": "go version", "env_json": `{"A":1}`}); code != 400 {
		t.Fatalf("env_json 非字符串值应 400, got %d", code)
	}
	// timeout 越界
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "claude-cli", "command": "go version", "timeout_ms": 86400001}); code != 400 {
		t.Fatalf("timeout 越界应 400, got %d", code)
	}
	// API 型现状回归：无凭据仍 400
	if code, _ := create(map[string]any{"label": label(), "adapter_kind": "openai-chat", "base_url": "https://x.example"}); code != 400 {
		t.Fatalf("API 型无凭据应 400, got %d", code)
	}
	// 列表回传 CLI 字段
	code, list := do("GET", "/api/agenthub/connections", nil)
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	found := false
	for _, item := range list["items"].([]any) {
		row := item.(map[string]any)
		if int64(row["id"].(float64)) == id {
			found = true
			if row["command"] != "go version" || row["bypass_perms"] != true || row["timeout_ms"].(float64) != 600000 {
				t.Fatalf("列表字段不符: %v", row)
			}
			if _, ok := row["env_json"]; ok {
				t.Fatal("env_json 不得回传")
			}
		}
	}
	if !found {
		t.Fatal("列表缺少新建连接")
	}
}

// CLI 型连接编辑：command 可更新，未传 bypass_perms 保留原值。
func TestAHConnectionCLIUpdate(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	code, out := do("POST", "/api/agenthub/connections", map[string]any{
		"label": "cli-upd-" + serverUniqueSuffix(), "adapter_kind": "custom-cli",
		"command": "go version", "bypass_perms": false, "timeout_ms": 1000,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	code, out = do("PUT", fmt.Sprintf("/api/agenthub/connections/%d", id), map[string]any{
		"label": "cli-upd2", "adapter_kind": "custom-cli", "command": "go env",
	})
	if code != 200 {
		t.Fatalf("update: %d %v", code, out)
	}
	c, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Command != "go env" || c.TimeoutMs != 1000 || c.BypassPerms {
		t.Fatalf("更新语义不符: %+v", c)
	}
}

func TestAHConnectionSelfTestExecutionLocationGuard(t *testing.T) {
	dsn, err := url.Parse(os.Getenv("CTF_PG_DSN"))
	if err != nil || dsn.Path != "/ctftutor_selftest_guard_test" {
		t.Skip("requires dedicated ctftutor_selftest_guard_test database")
	}
	s, _ := newCTFTestServer(t)
	for _, location := range []string{"container", "linux_vm", "windows_connector", "server_local", "unknown_backend"} {
		t.Run(location, func(t *testing.T) {
			if location == "unknown_backend" {
				// Only the isolated test database is relaxed to exercise a future/invalid stored value.
				var definition string
				if err := s.m.pg.QueryRow(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
					WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_execution_location_check'`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				if _, err := s.m.pg.Exec(`ALTER TABLE agent_connections DROP CONSTRAINT agent_connections_execution_location_check`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := s.m.pg.Exec(`ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_execution_location_check ` + definition); err != nil {
						t.Error(err)
					}
				})
			}
			f := seedIsolatedFixture(t, s, location)
			// ParseCommand rejects quotes, so even the unfixed handler cannot spawn a host process.
			if _, err := s.m.pg.Exec(`UPDATE agent_connections SET command=$2 WHERE id=$1`, f.ConnectionID, `invalid-host-command "never-run"`); err != nil {
				t.Fatal(err)
			}
			if err := s.m.pg.SetAgentConnectionCheck(f.ConnectionID, "error", "previous_check"); err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/api/agenthub/connections/%d/test", f.ConnectionID)
			check := func(token string, wantStatus int, wantCode, wantError string) {
				t.Helper()
				before, err := s.m.pg.AgentConnectionByID(f.ConnectionID)
				if err != nil {
					t.Fatal(err)
				}
				status, out := connectorCall(t, s, token, "POST", path, nil)
				if status != wantStatus || (wantCode != "" && out["code"] != wantCode) || (wantError != "" && out["error"] != wantError) {
					t.Errorf("self-test: got %d %v, want %d code=%q error=%q", status, out, wantStatus, wantCode, wantError)
				}
				after, err := s.m.pg.AgentConnectionByID(f.ConnectionID)
				if err != nil {
					t.Fatal(err)
				}
				if before.Status != after.Status || before.LastErrorCode != after.LastErrorCode || before.LastCheckAt == nil || after.LastCheckAt == nil || !before.LastCheckAt.Equal(*after.LastCheckAt) {
					t.Error("rejected self-test changed connection check state")
				}
			}
			switch location {
			case "server_local":
				check(f.OwnerToken, 400, "", "command 不支持引号参数（空格分词、argv 直构）")
			case "windows_connector":
				check(f.OwnerToken, 409, "", "Windows 连接的可用性由本机连接器验证，平台侧不代为启动进程")
			default:
				check(f.OwnerToken, 409, "isolated_selftest_requires_executor", "")
			}
			if location == "container" || location == "linux_vm" || location == "windows_connector" {
				check(connectorOwner(t, s), 404, "", "")
			}
			if err := s.m.pg.SetAgentConnectionStatus(f.ConnectionID, "disabled"); err != nil {
				t.Fatal(err)
			}
			check(f.OwnerToken, 400, "", "连接已禁用")
		})
	}
}

// CLI 探活分流：成功回 ok；命令非零退出回 cli_selftest（不依赖真 claude）。
func TestAHConnectionCLITestEndpoint(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	mk := func(cmd string) int64 {
		code, out := do("POST", "/api/agenthub/connections", map[string]any{
			"label": "cli-test-" + serverUniqueSuffix(), "adapter_kind": "custom-cli", "command": cmd})
		if code != 200 {
			t.Fatalf("create %q: %d %v", cmd, code, out)
		}
		id := int64(out["id"].(float64))
		t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
		return id
	}
	okID := mk("go version")
	if code, out := do("POST", fmt.Sprintf("/api/agenthub/connections/%d/test", okID), nil); code != 200 || out["status"] != "ok" {
		t.Fatalf("探活应 ok: %d %v", code, out)
	}
	badID := mk("go") // 无子命令时 go 打印帮助并非零退出
	if code, out := do("POST", fmt.Sprintf("/api/agenthub/connections/%d/test", badID), nil); code != 200 || out["status"] != "error" || out["error_code"] != "cli_selftest" {
		t.Fatalf("探活应 cli_selftest: %d %v", code, out)
	}
}
