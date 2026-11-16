package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/selfupdate"
)

// newRoleToken 建一个指定角色的真实用户并签发 token。角色以数据库里的用户行为准：
// requireAuth 会按 claims.UID 回查账号，停用或不存在都会被拒。
func newRoleToken(t *testing.T, s *Server, username, role string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: username, DisplayName: username, PassHash: "x", Role: role,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 测试库跨次运行保留，不清理的话第二次跑会撞 username 唯一约束。
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// doAsToken 用指定 token 打一次 s.Handler()，只关心状态码。
func doAsToken(s *Server, tok, method, path string, body any) int {
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec.Code
}

// TestAdminRoutesRequireOwner 覆盖管理后台的写接口：trainee 必须 403，
// owner 必须能过闸门（通常是 400/409，因为请求体故意留空）。
func TestAdminRoutesRequireOwner(t *testing.T) {
	s, doOwner := newCTFTestServer(t)

	// POST /api/update/apply 为 owner 放行后会去查 GitHub（20s 上限）。测试里换成
	// 固定失败的上游，既保持离线也让断言稳定；结束时还原全局缓存。
	origCache := relCache
	relCache = newTestCache(func(context.Context, *http.Client) (*selfupdate.Release, error) {
		return nil, errors.New("离线测试")
	})
	t.Cleanup(func() { relCache = origCache })

	trainee := newRoleToken(t, s, "rbac-trainee", db.RoleTrainee)

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"putSettings", "PUT", "/api/settings", map[string]any{}},
		{"testCustomTool", "POST", "/api/tools/custom/test", map[string]any{"kind": "command", "exec": map[string]any{}}},
		{"saveAgentPrompt", "PUT", "/api/agents/worker/prompt", map[string]any{"prompt": "x"}},
		{"resetAgentPrompt", "POST", "/api/agents/worker/prompt/reset", map[string]any{}},
		{"createSkill", "POST", "/api/skills", map[string]any{"name": "x", "description": "x"}},
		{"writeSkillFile", "PUT", "/api/skills/x/files/a.txt", map[string]any{"content": "x"}},
		{"saveMCP", "POST", "/api/mcp", map[string]any{}},
		{"createNotifyChannel", "POST", "/api/notify/channels", map[string]any{}},
		{"setLLM", "POST", "/api/llm", map[string]any{}},
		{"saveLLMProfile", "POST", "/api/llm/profiles", map[string]any{}},
		{"updateApply", "POST", "/api/update/apply", map[string]any{}},
		{"gc", "POST", "/api/gc", map[string]any{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code := doAsToken(s, trainee, c.method, c.path, c.body); code != http.StatusForbidden {
				t.Fatalf("trainee %s %s = %d, want 403", c.method, c.path, code)
			}
			if code, _ := doOwner(c.method, c.path, c.body); code == http.StatusForbidden {
				t.Fatalf("owner %s %s = 403, want anything else", c.method, c.path)
			}
		})
	}

	// 读接口对所有已认证角色保留：前端每个角色都要用它们渲染页面。
	for _, path := range []string{"/api/settings", "/api/llm/profiles"} {
		if code := doAsToken(s, trainee, "GET", path, nil); code != http.StatusOK {
			t.Fatalf("trainee GET %s = %d, want 200", path, code)
		}
	}
}
