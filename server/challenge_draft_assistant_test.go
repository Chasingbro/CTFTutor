package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/norma/llm"
)

// newDraftAssistantFakeLLM 起一个只回固定内容的 OpenAI 兼容假服务，返回 base URL。
// 每个测试各起一个，避免共用包级变量在并行/失败重跑时串味。
func newDraftAssistantFakeLLM(t *testing.T, reply string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` +
			mustJSONString(reply) + `}}],"model":"m","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func applyDraftAssistantLLM(t *testing.T, s *Server, baseURL string) {
	t.Helper()
	if err := s.applyLLM(agent.Config{Format: llm.FormatOpenAI, BaseURL: baseURL, APIKey: "k", Model: "m"}); err != nil {
		t.Fatalf("applyLLM: %v", err)
	}
}

func createAssistantTestDraft(t *testing.T, do func(method, path string, body any) (int, map[string]any)) string {
	t.Helper()
	code, created := do("POST", "/api/ctf/drafts", map[string]any{
		"name": "原始题名", "description": "原始题面", "mode": "solve", "category": "web",
	})
	if code != 201 {
		t.Fatalf("create draft = %d %v", code, created)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft missing id: %v", created)
	}
	return id
}

func TestChallengeDraftAssistantTextReplyKeepsDraft(t *testing.T) {
	s, do := newCTFTestServer(t)
	applyDraftAssistantLLM(t, s, newDraftAssistantFakeLLM(t, `{"assistant_text":"已按描述整理题目信息",
		"questions":["附件里有源码吗？"],"proposed_patch":{"name":"回显题","category":"web","difficulty":"easy"}}`))

	id := createAssistantTestDraft(t, do)
	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	sessionsBefore := draftCount(t, s, "SELECT count(*) FROM agent_sessions")
	auditBefore := draftCount(t, s, "SELECT count(*) FROM platform_audit")

	code, out := do("POST", "/api/ctf/drafts/"+id+"/messages", map[string]any{
		"text": "这是一道 PHP 回显题，页面直接打印输入", "revision": 1,
	})
	if code != 200 {
		t.Fatalf("send message = %d %v", code, out)
	}
	if out["assistant_text"] != "已按描述整理题目信息" {
		t.Fatalf("assistant_text = %v", out["assistant_text"])
	}
	questions, _ := out["questions"].([]any)
	if len(questions) != 1 || questions[0] != "附件里有源码吗？" {
		t.Fatalf("questions = %v", questions)
	}
	patch, _ := out["proposed_patch"].(map[string]any)
	if patch["name"] != "回显题" || patch["category"] != "web" {
		t.Fatalf("proposed_patch = %v", patch)
	}
	if rejected, _ := out["rejected_fields"].([]any); len(rejected) != 0 {
		t.Fatalf("合法提案不应有 rejected_fields: %v", rejected)
	}
	if rev, _ := out["revision"].(float64); int64(rev) != 1 {
		t.Fatalf("revision = %v, want 1", out["revision"])
	}

	// 助手只给提案：草稿本体与版本都不动。
	_, got := do("GET", "/api/ctf/drafts/"+id, nil)
	input, _ := got["input"].(map[string]any)
	if input["name"] != "原始题名" || input["description"] != "原始题面" {
		t.Fatalf("assistant mutated draft input: %v", got["input"])
	}
	if rev, _ := got["revision"].(float64); rev != 1 {
		t.Fatalf("assistant bumped revision to %v", got["revision"])
	}

	// 对话可读且按时间序；user 在前、assistant 在后。
	code, msgs := do("GET", "/api/ctf/drafts/"+id+"/messages", nil)
	if code != 200 {
		t.Fatalf("list messages = %d %v", code, msgs)
	}
	items, _ := msgs["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("messages = %v, want user+assistant", items)
	}
	first, _ := items[0].(map[string]any)
	second, _ := items[1].(map[string]any)
	if first["role"] != "user" || second["role"] != "assistant" {
		t.Fatalf("message order = %v", items)
	}
	if second["content"] != "已按描述整理题目信息" {
		t.Fatalf("assistant message content = %v", second["content"])
	}

	// 助手路径不建任务、不建会话、不碰平台接口。
	if now := draftCount(t, s, "SELECT count(*) FROM tasks"); now != tasksBefore {
		t.Fatalf("assistant created tasks: %d → %d", tasksBefore, now)
	}
	if now := draftCount(t, s, "SELECT count(*) FROM agent_sessions"); now != sessionsBefore {
		t.Fatalf("assistant created sessions: %d → %d", sessionsBefore, now)
	}
	if now := draftCount(t, s, "SELECT count(*) FROM platform_audit"); now != auditBefore {
		t.Fatalf("assistant touched platform: %d → %d", auditBefore, now)
	}
}

func TestChallengeDraftAssistantRejectsForbiddenPatch(t *testing.T) {
	s, do := newCTFTestServer(t)
	applyDraftAssistantLLM(t, s, newDraftAssistantFakeLLM(t, `{"assistant_text":"整理完毕",
		"questions":[],"proposed_patch":{"name":"合法名","owner_id":"1","flag":"flag{secret}",
		"checkpoints":[{"id":"x"}],"token":"sk-leak"}}`))

	id := createAssistantTestDraft(t, do)
	code, out := do("POST", "/api/ctf/drafts/"+id+"/messages", map[string]any{"text": "补充题名"})
	if code != 200 {
		t.Fatalf("send message = %d %v", code, out)
	}
	patch, _ := out["proposed_patch"].(map[string]any)
	if patch["name"] != "合法名" {
		t.Fatalf("合法字段必须保留: %v", patch)
	}
	for _, bad := range []string{"owner_id", "flag", "checkpoints", "token"} {
		if _, exists := patch[bad]; exists {
			t.Fatalf("越界字段 %s 不得进入 proposed_patch: %v", bad, patch)
		}
	}
	rejected, _ := out["rejected_fields"].([]any)
	got := map[string]bool{}
	for _, item := range rejected {
		key, _ := item.(string)
		got[key] = true
	}
	for _, bad := range []string{"owner_id", "flag", "checkpoints", "token"} {
		if !got[bad] {
			t.Fatalf("rejected_fields 缺少 %s: %v", bad, rejected)
		}
	}
	// 值绝不回显：响应里不能出现被拒字段的内容。
	body := string(mustJSON(out))
	for _, leak := range []string{"flag{secret}", "sk-leak"} {
		if strings.Contains(body, leak) {
			t.Fatalf("响应泄漏被拒字段的值 %q: %s", leak, body)
		}
	}
}

func TestChallengeDraftAssistantStaleRevision(t *testing.T) {
	s, do := newCTFTestServer(t)
	applyDraftAssistantLLM(t, s, newDraftAssistantFakeLLM(t, `{"assistant_text":"不该被调用"}`))

	id := createAssistantTestDraft(t, do)
	code, out := do("POST", "/api/ctf/drafts/"+id+"/messages", map[string]any{
		"text": "版本过期的请求", "revision": 2,
	})
	if code != 409 {
		t.Fatalf("stale revision = %d %v, want 409", code, out)
	}
	// 409 不得落库：既不留用户发言，也不留助手回复。
	_, msgs := do("GET", "/api/ctf/drafts/"+id+"/messages", nil)
	if items, _ := msgs["items"].([]any); len(items) != 0 {
		t.Fatalf("stale request wrote messages: %v", items)
	}
	_, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if rev, _ := got["revision"].(float64); rev != 1 {
		t.Fatalf("stale request bumped revision to %v", got["revision"])
	}
}

func TestChallengeDraftAssistant503WithoutLLM(t *testing.T) {
	_, do := newCTFTestServer(t) // 测试 server 不配 LLM
	id := createAssistantTestDraft(t, do)
	code, out := do("POST", "/api/ctf/drafts/"+id+"/messages", map[string]any{"text": "整理一下"})
	if code != 503 {
		t.Fatalf("无 LLM 应 503, got %d %v", code, out)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "LLM") {
		t.Fatalf("必须说明缺 LLM: %s", msg)
	}
}

func TestChallengeDraftAssistantRejectsImages(t *testing.T) {
	_, do := newCTFTestServer(t)
	id := createAssistantTestDraft(t, do)
	code, out := do("POST", "/api/ctf/drafts/"+id+"/messages", map[string]any{
		"text": "看这张图", "image_ids": []string{"img_1"},
	})
	if code != 400 {
		t.Fatalf("图片通道未启用应 400, got %d %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "图片通道尚未启用") {
		t.Fatalf("错误文案不符: %v", out)
	}
}
