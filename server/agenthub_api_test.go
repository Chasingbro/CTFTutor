package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
