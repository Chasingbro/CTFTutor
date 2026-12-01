package server

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

// TestPlatformRunsHasNoURLColumn 是防未来的自己：任何人给 platform_runs 加
// URL/请求体明文列都会立刻红（签名式认证的 query 含 sign，入库即泄漏）。
func TestPlatformRunsHasNoURLColumn(t *testing.T) {
	s, _ := newCTFTestServer(t)
	rows, err := s.m.pg.Query(`SELECT column_name FROM information_schema.columns WHERE table_name = 'platform_runs'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		switch strings.ToLower(name) {
		case "url", "request_url", "query", "query_string", "raw_url", "body", "request_body":
			t.Fatalf("platform_runs 不得新增 URL/请求体明文列: %s", name)
		}
	}
}

// TestAdapterAPIResponsesNeverContainCredentials 覆盖「凭据明文不出现在任何响应里」。
func TestAdapterAPIResponsesNeverContainCredentials(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	// 用 credential_ref 建账号：这条路径不需要 master.key（测试进程的 keyDir 是临时目录，
	// 而库里可能已有别的账号），但它同样能验证「响应不回显凭据指向」。
	const marker = "LEAKTEST_TOKEN_REF"
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "leak-" + serverUniqueSuffix(), "identity_kind": "api_token", "credential_ref": "env:" + marker,
	})
	if code != 200 {
		t.Fatalf("创建账号失败: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })

	for _, path := range []string{"/api/platform/accounts", "/api/platform/adapters"} {
		code, body := do("GET", path, nil)
		if code != 200 {
			t.Fatalf("%s: %d %v", path, code, body)
		}
		raw := strings.TrimSpace(string(mustJSON(body)))
		if strings.Contains(raw, marker) {
			t.Fatalf("%s 泄漏凭据指向", path)
		}
	}
}

// TestPlatformAccountUpdateResponseNeverContainsCredentials 覆盖更新路径：
// 请求里的 token 与库里的 ref/密文都不得出现在任一响应或列表中。
func TestPlatformAccountUpdateResponseNeverContainsCredentials(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	seedPlatformKey(t, s)
	const marker = "LEAKTEST_UPDATE_TOKEN"
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "leak-upd-" + serverUniqueSuffix(), "identity_kind": "agent", "token": marker,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })

	code, out = do("PUT", "/api/platform/accounts/"+strconv.FormatInt(id, 10), map[string]any{"token": marker + "_NEW"})
	if code != 200 {
		t.Fatalf("update: %d %v", code, out)
	}
	responses := []map[string]any{out}
	code, list := do("GET", "/api/platform/accounts", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, list)
	}
	responses = append(responses, list)
	for _, body := range responses {
		raw := strings.TrimSpace(string(mustJSON(body)))
		for _, needle := range []string{marker, "credential_enc", "credential_ref", "v1:"} {
			if strings.Contains(raw, needle) {
				t.Fatalf("响应泄漏 %q: %s", needle, raw)
			}
		}
	}
}

// 智能体连接列表不得回显 env_json / mcp_token_enc / 密文（CLI 型字段上线后）。
func TestAgentHubConnectionListHidesSecrets(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("agent_platforms.enabled", "1")
	const envMarker = "LEAKTEST_ENV_VALUE"
	id, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "leak-cli-" + serverUniqueSuffix(), AdapterKind: "claude-cli", Command: "echo hi",
		EnvJSON: `{"SECRET_TOKEN":"` + envMarker + `"}`,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	code, body := do("GET", "/api/agenthub/connections", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, body)
	}
	raw := strings.TrimSpace(string(mustJSON(body)))
	for _, needle := range []string{envMarker, "env_json", "mcp_token_enc", "credential_enc"} {
		if strings.Contains(raw, needle) {
			t.Fatalf("连接列表泄漏 %q: %s", needle, raw)
		}
	}
}

func TestSnippetRedactsEveryCredentialValue(t *testing.T) {
	raw := []byte(`{"a":"SECRET-ONE","b":"SECRET-TWO","nested":{"c":"SECRET-ONE"}}`)
	got := platform.Snippet(raw, 4096, map[string]string{"x": "SECRET-ONE", "y": "SECRET-TWO"})
	if strings.Contains(got, "SECRET-ONE") || strings.Contains(got, "SECRET-TWO") {
		t.Fatalf("脱敏不彻底: %q", got)
	}
}

// spec 适配器的 APIError 必须映射成自己的错误码，而不是 transport_error。
func TestPlatformErrCodeUnderstandsSpecAPIError(t *testing.T) {
	if got := platformErrCode(&spec.APIError{HTTPStatusVal: 401, Code: "credential_invalid"}); got != "credential_invalid" {
		t.Fatalf("got %q", got)
	}
	if got := platformErrCode(&spec.APIError{HTTPStatusVal: 503, RetryableVal: true}); got != "http_503" {
		t.Fatalf("got %q", got)
	}
	if got := platformErrCode(errors.New("boom")); got != "transport_error" {
		t.Fatalf("got %q", got)
	}
}
