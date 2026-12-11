package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestKBGlobalSearch_RequiresAuth 全局知识库检索必须登录。
func TestKBGlobalSearch_RequiresAuth(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m}
	mux := http.NewServeMux()
	s.registerKBPackRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/kb/search?q=zip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-token kb/search = %d, want 401", rec.Code)
	}
}

// TestKBGlobalSearch_MergesSkills 全局检索不带任务 id，能同时返回 skills 命中（A2 合流）。
func TestKBGlobalSearch_MergesSkills(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	_, tok := spOwner(t, s, "kbsearch")

	// 造一个 skills 目录里的 ctf-web playbook。
	webDir := filepath.Join(s.skillDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "## SSTI 模板注入\nJinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 绕过黑名单过滤。\n"
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := spCall(t, s, tok, "GET", "/api/kb/search?q=Jinja2&limit=5", nil)
	if code != http.StatusOK {
		t.Fatalf("kb/search = %d %v", code, out)
	}
	skills, ok := out["skills"].([]any)
	if !ok {
		t.Fatalf("response missing skills array: %v", out)
	}
	if len(skills) == 0 {
		t.Fatalf("expected skills hit for Jinja2, got none: %v", out)
	}
	// nodes/steps 即使为空也应是数组，不能是 null。
	if _, ok := out["nodes"].([]any); !ok {
		t.Fatalf("nodes should be an array, got %T", out["nodes"])
	}
	if _, ok := out["steps"].([]any); !ok {
		t.Fatalf("steps should be an array, got %T", out["steps"])
	}
}
