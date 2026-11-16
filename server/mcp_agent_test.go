package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// mcpPost 直接打 /mcp（不走 JWT）；hdr 为完整 Authorization 头值。
func agentMCPPost(t *testing.T, s *Server, body string, hdr string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("POST", "/mcp", bytes.NewReader([]byte(body)))
	if hdr != "" {
		r.Header.Set("Authorization", hdr)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func createTestCLISession(t *testing.T, s *Server) int64 {
	t.Helper()
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-sess-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "echo hi"})
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := s.m.pg.CreateAgentSession(connID, 0, "cli", "测试会话", "", 0)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	return sessID
}

func TestAgentMCPAuthAndHandshake(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	if code, _ := agentMCPPost(t, s, init, ""); code != 401 {
		t.Fatalf("无令牌应 401, got %d", code)
	}
	if code, _ := agentMCPPost(t, s, init, "Bearer deadbeef"); code != 404 {
		t.Fatalf("坏令牌应 404, got %d", code)
	}
	sessID := createTestCLISession(t, s)
	tok := s.issueAgentToken(sessID)
	hdr := "Bearer " + tok

	code, resp := agentMCPPost(t, s, init, hdr)
	if code != 200 || resp["error"] != nil {
		t.Fatalf("initialize: %d %v", code, resp)
	}
	code, resp = agentMCPPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, hdr)
	if code != 200 {
		t.Fatalf("tools/list: %d", code)
	}
	result, _ := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) != 7 {
		t.Fatalf("应有 7 个工具, got %d", len(tools))
	}
	// notifications/initialized → 202
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, hdr); code != 202 {
		t.Fatalf("initialized 应 202, got %d", code)
	}
	// 未知工具 → isError=true，不中断连接
	code, resp = agentMCPPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}`, hdr)
	if code != 200 {
		t.Fatalf("tools/call: %d", code)
	}
	res, _ := resp["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("未知工具应 isError: %v", resp)
	}
	// 会话 done 后令牌失效
	if err := s.m.pg.SetAgentSessionStatus(sessID, "done", ""); err != nil {
		t.Fatal(err)
	}
	if code, _ := agentMCPPost(t, s, `{"jsonrpc":"2.0","id":4,"method":"ping"}`, hdr); code != 404 {
		t.Fatalf("done 会话令牌应 404, got %d", code)
	}
}

func TestAgentTokenRevokeAndExpiry(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sessID := createTestCLISession(t, s)
	tok := s.issueAgentToken(sessID)
	if _, ok := s.consumeAgentToken(tok); !ok {
		t.Fatal("新令牌应可用")
	}
	s.revokeAgentToken(sessID)
	if _, ok := s.consumeAgentToken(tok); ok {
		t.Fatal("撤销后令牌应失效")
	}
	// 过期令牌
	tok2 := s.issueAgentToken(sessID)
	s.agentTokensMu.Lock()
	e := s.agentTokens[tok2]
	e.expires = e.expires.Add(-48 * 3600 * 1e9)
	s.agentTokens[tok2] = e
	s.agentTokensMu.Unlock()
	if _, ok := s.consumeAgentToken(tok2); ok {
		t.Fatal("过期令牌应失效")
	}
	_ = fmt.Sprint()
}
