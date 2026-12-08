package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func mcpPost(t *testing.T, s *Server, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	b, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "/api/platform/mcp", bytes.NewReader(b))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestLegacyMCPAdminRoutesStillRequireJWT(t *testing.T) {
	s, _ := newCTFTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/mcp"}, {"POST", "/api/mcp"}, {"DELETE", "/api/mcp/1"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != 401 {
			t.Fatalf("%s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}
}

func createGrantForTest(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any), scopes []string) string {
	t.Helper()
	code, out := do("POST", "/api/mcp/grants", map[string]any{"name": "g-" + serverUniqueSuffix(), "scopes": scopes})
	if code != 200 {
		t.Fatalf("create grant: %d %v", code, out)
	}
	return out["token"].(string)
}

func TestMCPProtocolSubset(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "1")
	token := createGrantForTest(t, s, do, []string{"tasks:read", "challenges:read", "probes:read", "writeups:read"})

	code, out := mcpPost(t, s, token, "initialize", map[string]any{})
	if code != 200 {
		t.Fatalf("initialize: %d", code)
	}
	res := out["result"].(map[string]any)
	if res["protocolVersion"] != mcpProtocolVersion {
		t.Fatalf("protocol: %v", res)
	}
	_, out = mcpPost(t, s, token, "tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 7 {
		t.Fatalf("tools=%d", len(tools))
	}
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{
		"ctftutor_whoami", "ctftutor_list_tasks", "ctftutor_get_challenge",
		"ctftutor_get_probe_status", "ctftutor_export_writeup",
		"ctftutor_submit_flag", "ctftutor_get_hint",
	} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}
	_, out = mcpPost(t, s, token, "nope", nil)
	if out["error"].(map[string]any)["code"] != float64(-32601) {
		t.Fatalf("unknown method: %v", out)
	}
	// GET 不支持
	r := httptest.NewRequest("GET", "/api/platform/mcp", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 405 {
		t.Fatalf("GET mcp = %d, want 405", rec.Code)
	}
	// 调用审计落表且参数只存哈希
	var n int
	_ = s.m.pg.QueryRow(`SELECT count(*) FROM mcp_grant_calls`).Scan(&n)
	if n < 2 {
		t.Fatalf("grant calls not recorded: %d", n)
	}
}

func TestGrantAuthAndSwitchReversible(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "1")
	token := createGrantForTest(t, s, do, []string{"tasks:read"})

	if code, _ := mcpPost(t, s, "", "initialize", nil); code != 401 {
		t.Fatalf("no auth: %d", code)
	}
	if code, _ := mcpPost(t, s, "ctfg_bogus", "initialize", nil); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	// 撤销 → 401
	var grantID int64
	var revokedBefore *string
	_ = s.m.pg.QueryRow(`SELECT id FROM mcp_grants ORDER BY id DESC LIMIT 1`).Scan(&grantID)
	code, _ := do("POST", fmt.Sprintf("/api/mcp/grants/%d/revoke", grantID), nil)
	if code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _ := mcpPost(t, s, token, "initialize", nil); code != 401 {
		t.Fatalf("revoked token must 401, got %d", code)
	}
	// 开关关闭 → 503，且 revoked_at 不被改写（本行本就 revoked，另建一行验证）
	token2 := createGrantForTest(t, s, do, []string{"tasks:read"})
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "0")
	if code, _ := mcpPost(t, s, token2, "initialize", nil); code != 503 {
		t.Fatalf("disabled inbound: %d", code)
	}
	var revoked2 *string
	_ = s.m.pg.QueryRow(`SELECT revoked_at::text FROM mcp_grants WHERE name LIKE 'g-%' ORDER BY id DESC LIMIT 1`).Scan(&revoked2)
	if revoked2 != nil {
		t.Fatal("switch off must not write revoked_at")
	}
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "1")
	if code, _ := mcpPost(t, s, token2, "initialize", nil); code != 200 {
		t.Fatalf("switch back must restore: %d", code)
	}
	_ = revokedBefore
}

func TestGrantViewerScoping(t *testing.T) {
	s, _ := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("mcp.inbound_enabled", "1")
	u, err := s.m.pg.CreateUser(db.User{Username: "trainee3-" + serverUniqueSuffix(), DisplayName: "t3", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	own, err := s.m.CreateTaskWithOptions("trainee 自己的题", "goal", db.TaskCreateOptions{Name: "自己的题"})
	if err != nil {
		t.Fatal(err)
	}
	ownID := mustParseInt64(own.ID)
	mode := "solve"
	card := db.ChallengeCard{Category: "web", HintBudget: 5}
	if err := s.m.pg.SetTaskChallengeMeta(ownID, &card, &mode, &u.ID); err != nil {
		t.Fatal(err)
	}
	other, err := s.m.CreateTaskWithOptions("别人的题", "goal", db.TaskCreateOptions{Name: "别人的题"})
	if err != nil {
		t.Fatal(err)
	}
	otherID := mustParseInt64(other.ID)
	if err := s.m.pg.SetTaskChallengeMeta(otherID, &card, &mode, nil); err != nil {
		t.Fatal(err)
	}
	// trainee grant：手动建 token，scopes 只有 tasks:read（用于测 scope 不足）
	rawToken := "ctfg_trainee_" + serverUniqueSuffix()
	sum := sha256.Sum256([]byte(rawToken))
	if _, err := s.m.pg.CreateMCPGrant("trainee-grant", hex.EncodeToString(sum[:]), u.ID, []string{"tasks:read"}, nil); err != nil {
		t.Fatal(err)
	}
	// 跨 owner：get_challenge 别人的题（scope 不足优先 → 先给 challenges:read）
	sum2 := sha256.Sum256([]byte(rawToken + "2"))
	if _, err := s.m.pg.CreateMCPGrant("trainee-grant2", hex.EncodeToString(sum2[:]), u.ID, []string{"tasks:read", "challenges:read"}, nil); err != nil {
		t.Fatal(err)
	}
	_, out := mcpPost(t, s, rawToken+"2", "tools/call", map[string]any{
		"name": "ctftutor_get_challenge", "arguments": map[string]any{"task_id": otherID},
	})
	res := out["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("cross-owner must be error: %v", out)
	}
	_, out = mcpPost(t, s, rawToken+"2", "tools/call", map[string]any{
		"name": "ctftutor_get_challenge", "arguments": map[string]any{"task_id": ownID},
	})
	res = out["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("own task must be readable: %v", out)
	}
	// scope 不足 → -32003
	_, out = mcpPost(t, s, rawToken, "tools/call", map[string]any{
		"name": "ctftutor_get_challenge", "arguments": map[string]any{"task_id": ownID},
	})
	if out["error"].(map[string]any)["code"] != float64(-32003) {
		t.Fatalf("scope miss: %v", out)
	}
}
