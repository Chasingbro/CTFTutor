package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// draftCall 用指定 token 发一次请求；raw 为空表示没有请求体。
// 与 newCTFTestServer 的 do 分开，是为了用第二个用户的 token 验证越权。
func draftCall(t *testing.T, s *Server, token, method, path, raw string) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if raw != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(raw))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func draftBody(t *testing.T, body any) string {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func draftCount(t *testing.T, s *Server, query string) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func draftIssues(t *testing.T, out map[string]any, key string) []map[string]any {
	t.Helper()
	raw, _ := out[key].([]any)
	issues := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m != nil {
			issues = append(issues, m)
		}
	}
	return issues
}

func hasDraftIssue(issues []map[string]any, code string) bool {
	for _, it := range issues {
		if it["code"] == code {
			return true
		}
	}
	return false
}

func TestChallengeDraftCreateGetAndOwnerIsolation(t *testing.T) {
	s, do := newCTFTestServer(t)
	ownerTok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}

	code, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name":            "回显测试",
		"description":     "题面正文",
		"goal":            "拿到 flag",
		"mode":            "solve",
		"category":        "web",
		"verify_mode":     "manual",
		"connection_info": "http://127.0.0.1:8080",
		"origins":         map[string]string{"name": "user"},
	})
	if code != 201 {
		t.Fatalf("create draft = %d %v", code, created)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft missing id: %v", created)
	}
	if rev, _ := created["revision"].(float64); rev != 1 {
		t.Fatalf("new draft revision = %v, want 1", created["revision"])
	}

	code, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if code != 200 {
		t.Fatalf("get draft = %d %v", code, got)
	}
	input, _ := got["input"].(map[string]any)
	if input["name"] != "回显测试" || input["category"] != "web" {
		t.Fatalf("draft input roundtrip mismatch: %v", got["input"])
	}
	if got["id"] != id {
		t.Fatalf("draft id mismatch: %v", got["id"])
	}

	// 他人草稿与不存在一律 404，不泄漏存在性。第二个用户用教练角色，才能穿过
	// 「owner / 教练可写」的门槛走到归属校验。
	other, err := s.m.pg.CreateUser(db.User{
		Username: fmt.Sprintf("draft_other_%d", time.Now().UnixNano()),
		PassHash: "x", Role: db.RoleCoach,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherTok, err := signJWTFor(s.jwtKey, other)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := draftCall(t, s, otherTok, "GET", "/api/ctf/drafts/"+id, ""); code != 404 {
		t.Fatalf("other user read = %d, want 404", code)
	}
	if code, _ := draftCall(t, s, ownerTok, "GET", "/api/ctf/drafts/no-such-draft", ""); code != 404 {
		t.Fatalf("missing draft read = %d, want 404", code)
	}
	if code, _ := draftCall(t, s, otherTok, "PUT", "/api/ctf/drafts/"+id,
		draftBody(t, map[string]any{"revision": 1, "input": map[string]any{"name": "x"}})); code != 404 {
		t.Fatalf("other user update = %d, want 404", code)
	}

	// 非法 JSON 直接 400，不落库。
	if code, _ := draftCall(t, s, ownerTok, "POST", "/api/ctf/drafts", "{"); code != 400 {
		t.Fatalf("invalid json create = %d, want 400", code)
	}
}

func TestChallengeDraftUpdateRevision(t *testing.T) {
	_, do := newCTFTestServer(t)

	_, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name": "第一版", "description": "题面", "mode": "solve", "category": "pwn",
	})
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft failed: %v", created)
	}
	path := "/api/ctf/drafts/" + id

	code, updated := do("PUT", path, map[string]any{
		"revision": 1,
		"input":    map[string]any{"name": "第二版", "description": "题面", "mode": "solve", "category": "pwn"},
	})
	if code != 200 {
		t.Fatalf("update draft = %d %v", code, updated)
	}
	if rev, _ := updated["revision"].(float64); rev != 2 {
		t.Fatalf("updated revision = %v, want 2", updated["revision"])
	}
	if in, _ := updated["input"].(map[string]any); in["name"] != "第二版" {
		t.Fatalf("updated input not persisted: %v", updated["input"])
	}

	// 旧 revision 再提交必须 409，且不覆盖已保存内容。
	code, out := do("PUT", path, map[string]any{
		"revision": 1,
		"input":    map[string]any{"name": "过期覆盖", "description": "题面"},
	})
	if code != 409 {
		t.Fatalf("stale revision update = %d %v, want 409", code, out)
	}
	_, got := do("GET", path, nil)
	if in, _ := got["input"].(map[string]any); in["name"] != "第二版" {
		t.Fatalf("stale update leaked into draft: %v", got["input"])
	}
	if rev, _ := got["revision"].(float64); rev != 2 {
		t.Fatalf("revision after stale update = %v, want 2", got["revision"])
	}
}

func TestChallengeDraftPreviewBlockingAndNoSideEffects(t *testing.T) {
	s, do := newCTFTestServer(t)

	// 空名称 + 非法 mode/verify_mode 组合：预览给出阻塞项但不写任何执行数据。
	_, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name": "", "description": "题面", "mode": "coach", "verify_mode": "auto",
		"category": "misc",
	})
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft failed: %v", created)
	}

	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	sessionsBefore := draftCount(t, s, "SELECT count(*) FROM agent_sessions")
	scopesBefore := draftCount(t, s, "SELECT count(*) FROM task_scope")

	code, preview := do("POST", "/api/ctf/drafts/"+id+"/preview", map[string]any{"revision": 1})
	if code != 200 {
		t.Fatalf("preview = %d %v", code, preview)
	}
	if preview["draft_id"] != id {
		t.Fatalf("preview draft_id = %v", preview["draft_id"])
	}
	blocking := draftIssues(t, preview, "blocking_errors")
	if len(blocking) == 0 {
		t.Fatalf("empty name must be blocking: %v", preview)
	}
	var named, autoIssue bool
	for _, it := range blocking {
		if it["field"] == "name" {
			named = true
		}
		if it["field"] == "verify_mode" {
			autoIssue = true
		}
	}
	if !named {
		t.Fatalf("blocking_errors missing name issue: %v", blocking)
	}
	if !autoIssue {
		t.Fatalf("coach + auto verify must be blocking: %v", blocking)
	}
	if _, ok := preview["warnings"].([]any); !ok {
		t.Fatalf("preview warnings must be an array: %v", preview["warnings"])
	}
	if _, ok := preview["origins"].(map[string]any); !ok {
		t.Fatalf("preview origins must be an object: %v", preview["origins"])
	}

	tasksAfter := draftCount(t, s, "SELECT count(*) FROM tasks")
	sessionsAfter := draftCount(t, s, "SELECT count(*) FROM agent_sessions")
	scopesAfter := draftCount(t, s, "SELECT count(*) FROM task_scope")
	if tasksAfter != tasksBefore || sessionsAfter != sessionsBefore || scopesAfter != scopesBefore {
		t.Fatalf("preview side effects: tasks %d→%d, sessions %d→%d, scope %d→%d",
			tasksBefore, tasksAfter, sessionsBefore, sessionsAfter, scopesBefore, scopesAfter)
	}
	// 预览不推进 revision：否则旧预览永远对不上。
	_, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if rev, _ := got["revision"].(float64); rev != 1 {
		t.Fatalf("preview bumped revision to %v", got["revision"])
	}

	// 版本不一致的预览请求直接 409。
	if code, out := do("POST", "/api/ctf/drafts/"+id+"/preview", map[string]any{"revision": 2}); code != 409 {
		t.Fatalf("stale preview = %d %v, want 409", code, out)
	}
}

func TestChallengeDraftPreviewTargetAuthorization(t *testing.T) {
	s, do := newCTFTestServer(t)

	remoteInput := map[string]any{
		"name": "远程题", "description": "题面", "mode": "solve", "category": "web",
		"connection_info": "http://203.0.113.10:8080",
	}
	_, created := do("POST", "/api/ctf/drafts", remoteInput)
	remoteID, _ := created["id"].(string)
	code, preview := do("POST", "/api/ctf/drafts/"+remoteID+"/preview", map[string]any{"revision": 1})
	if code != 200 {
		t.Fatalf("remote preview = %d %v", code, preview)
	}
	target, _ := preview["target"].(map[string]any)
	if target["host"] != "203.0.113.10" {
		t.Fatalf("remote target host = %v", target["host"])
	}
	if loop, _ := target["loopback"].(bool); loop {
		t.Fatalf("remote target must not be loopback: %v", target)
	}
	if need, _ := target["needs_authorization"].(bool); !need {
		t.Fatalf("remote target must need authorization: %v", target)
	}
	if !hasDraftIssue(draftIssues(t, preview, "warnings"), "needs_authorization") {
		t.Fatalf("remote preview missing needs_authorization warning: %v", preview["warnings"])
	}
	if len(draftIssues(t, preview, "blocking_errors")) != 0 {
		t.Fatalf("remote target must not be blocking: %v", preview["blocking_errors"])
	}

	loopInput := map[string]any{
		"name": "本机题", "description": "题面", "mode": "solve", "category": "web",
		"connection_info": "http://127.0.0.1:8080",
	}
	_, created = do("POST", "/api/ctf/drafts", loopInput)
	loopID, _ := created["id"].(string)
	code, preview = do("POST", "/api/ctf/drafts/"+loopID+"/preview", map[string]any{"revision": 1})
	if code != 200 {
		t.Fatalf("loopback preview = %d %v", code, preview)
	}
	target, _ = preview["target"].(map[string]any)
	if loop, _ := target["loopback"].(bool); !loop {
		t.Fatalf("loopback target must be loopback: %v", target)
	}
	if need, _ := target["needs_authorization"].(bool); need {
		t.Fatalf("loopback target must not need authorization: %v", target)
	}
	if hasDraftIssue(draftIssues(t, preview, "warnings"), "needs_authorization") {
		t.Fatalf("loopback preview must not warn: %v", preview["warnings"])
	}

	// 禁用的连接只产生警告，不阻塞预览。
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label:       fmt.Sprintf("disabled-draft-conn-%d", time.Now().UnixNano()),
		AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetAgentConnectionStatus(connID, "disabled"); err != nil {
		t.Fatal(err)
	}
	code, updated := do("PUT", "/api/ctf/drafts/"+loopID, map[string]any{
		"revision":      1,
		"input":         loopInput,
		"connection_id": connID,
	})
	if code != 200 {
		t.Fatalf("bind connection = %d %v", code, updated)
	}
	code, preview = do("POST", "/api/ctf/drafts/"+loopID+"/preview", map[string]any{"revision": 2})
	if code != 200 {
		t.Fatalf("disabled connection preview = %d %v", code, preview)
	}
	conn, _ := preview["connection"].(map[string]any)
	if available, _ := conn["available"].(bool); available {
		t.Fatalf("disabled connection must be unavailable: %v", conn)
	}
	if !hasDraftIssue(draftIssues(t, preview, "warnings"), "connection_unavailable") {
		t.Fatalf("disabled connection missing warning: %v", preview["warnings"])
	}
	if len(draftIssues(t, preview, "blocking_errors")) != 0 {
		t.Fatalf("disabled connection must not block: %v", preview["blocking_errors"])
	}

	// connection_id 省略时保留已绑定连接，只有显式 null 才清空。
	code, updated = do("PUT", "/api/ctf/drafts/"+loopID, map[string]any{
		"revision": 2, "input": loopInput,
	})
	if code != 200 {
		t.Fatalf("update without connection_id = %d %v", code, updated)
	}
	if got, _ := updated["connection_id"].(float64); int64(got) != connID {
		t.Fatalf("connection_id not preserved: %v", updated["connection_id"])
	}
	code, updated = do("PUT", "/api/ctf/drafts/"+loopID, map[string]any{
		"revision": 3, "input": loopInput, "connection_id": nil,
	})
	if code != 200 {
		t.Fatalf("clear connection = %d %v", code, updated)
	}
	if updated["connection_id"] != nil {
		t.Fatalf("connection_id not cleared: %v", updated["connection_id"])
	}
}

func TestChallengeDraftCommittedLocksUpdate(t *testing.T) {
	s, do := newCTFTestServer(t)

	_, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name": "已建题", "description": "题面", "mode": "solve", "category": "misc",
	})
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft failed: %v", created)
	}

	task, err := s.m.CreateTaskWithOptions("已建题", "拿到 flag", db.TaskCreateOptions{Name: "已建题"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustParseInt64(task.ID)
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(taskID) })
	if err := s.m.pg.SetChallengeDraftTask(id, 1, taskID); err != nil {
		t.Fatal(err)
	}

	code, out := do("PUT", "/api/ctf/drafts/"+id, map[string]any{
		"revision": 1,
		"input":    map[string]any{"name": "改不动", "description": "题面"},
	})
	if code != 409 {
		t.Fatalf("committed draft update = %d %v, want 409", code, out)
	}

	// 建题后仍可读取，前端靠 task_id 跳转。
	code, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if code != 200 {
		t.Fatalf("committed draft read = %d %v", code, got)
	}
	if tid, _ := got["task_id"].(float64); int64(tid) != taskID {
		t.Fatalf("committed draft task_id = %v, want %d", got["task_id"], taskID)
	}
}
