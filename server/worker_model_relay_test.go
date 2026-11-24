package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// fakeOpenAIComplete 起一个返回固定 completion 的 OpenAI 兼容端点。
func fakeOpenAIComplete(t *testing.T, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-fake",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": content},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// setupRelayFixture 建 profile + 协作运行 + 已领取意图 + worker_model 能力。
func setupRelayFixture(t *testing.T, s *Server, baseURL string) (WorkerCapability, int64, int64) {
	t.Helper()
	pid, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "relay-" + serverUniqueSuffix(), Format: "openai", BaseURL: baseURL,
		Model: "test-model", APIKey: "test-key-notreal", Streaming: true, ContextWindowK: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "relay-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("relay", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "relay-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := db.RoleProfileSnapshot{
		ProfileID: pid, ConfigDigest: profileConfigDigest("openai", "test-model", baseURL, ""),
		Format: "openai", Model: "test-model",
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{
		SessionID: sessID, Strategy: db.StrategyPlannerWorker, WorkerProfileID: pid,
		WorkerSnapshot: snap, WorkerLimit: 2, Budget: json.RawMessage(`{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`),
	}); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(task.ExplorationID).AddIntent(map[string]any{"summary": "i"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	tok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudWorkerModel, SessionID: sessID, Epoch: 1, Owner: "o", Slot: 0, Deadline: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	cap, err := s.ConsumeWorkerCapability(tok, AudWorkerModel)
	if err != nil {
		t.Fatal(err)
	}
	return cap, intentID, sessID
}

func relayRequest() executor.CompletionRequestDTO {
	return executor.CompletionRequestDTO{
		ProtocolVersion: executor.ModelProtocolVersion,
		CallID:          "call-1", AttemptNo: 1, MaxTokens: 100,
		Messages: []executor.ModelMessageDTO{{Role: "user", Content: []executor.ModelContentBlockDTO{{Type: "text", Text: "hi"}}}},
	}
}

// U4：中继经真实 adapter 调 fake provider，回传 DTO 且预算结算；不执行工具。
func TestWorkerModelRelayCompleteAndBudget(t *testing.T) {
	s, _ := newCTFTestServer(t)
	srv := fakeOpenAIComplete(t, "hello world")
	cap, intentID, sessID := setupRelayFixture(t, s, srv.URL)

	r := httptest.NewRequest("POST", "/worker/model", nil)
	out, err := s.relayComplete(r, cap, relayRequest(), intentID, 1)
	if err != nil {
		t.Fatalf("relay complete: %v", err)
	}
	if out.Message.Role != "assistant" || len(out.Message.Content) == 0 || out.Message.Content[0].Text != "hello world" {
		t.Fatalf("relay must return model output: %+v", out.Message)
	}
	if out.Usage.OutputTokens != 5 {
		t.Fatalf("usage must settle from provider: %+v", out.Usage)
	}
	// 预算账本已结算。
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM run_model_calls WHERE session_id=$1 AND call_id='call-1'`, sessID).Scan(&status); err != nil || status != "settled" {
		t.Fatalf("budget must settle: %q %v", status, err)
	}
}

// U4：profile 轮换（配置摘要不一致）拒绝，不静默换供应商。
func TestWorkerModelRelayProfileRotationRejected(t *testing.T) {
	s, _ := newCTFTestServer(t)
	srv := fakeOpenAIComplete(t, "x")
	cap, intentID, sessID := setupRelayFixture(t, s, srv.URL)
	// 篡改快照摘要模拟轮换。
	if _, err := s.m.pg.Exec(`UPDATE collaborative_runs SET worker_snapshot=jsonb_set(worker_snapshot,'{config_digest}','"sha256:rotated"') WHERE session_id=$1`, sessID); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/worker/model", nil)
	if _, err := s.relayComplete(r, cap, relayRequest(), intentID, 1); err == nil {
		t.Fatal("rotated profile must be rejected")
	}
}

// U4：旧代次/停止后中继拒绝（fencing）。
func TestWorkerModelRelayStaleGenerationRejected(t *testing.T) {
	s, _ := newCTFTestServer(t)
	srv := fakeOpenAIComplete(t, "x")
	cap, intentID, _ := setupRelayFixture(t, s, srv.URL)
	r := httptest.NewRequest("POST", "/worker/model", nil)
	if _, err := s.relayComplete(r, cap, relayRequest(), intentID, 99); err == nil {
		t.Fatal("stale generation must be rejected")
	}
}

// fakeOpenAIStream 起一个返回 SSE 增量块的 OpenAI 兼容流式端点。
func fakeOpenAIStream(t *testing.T, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"%s\"},\"finish_reason\":null}]}\n\n", content)
		f.Flush()
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
		f.Flush()
		fmt.Fprintf(w, "data: [DONE]\n\n")
		f.Flush()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// U4：Stream 路径经真实 adapter 回传 SSE DTO 帧（seq 单调）且预算结算。
func TestWorkerModelRelayStream(t *testing.T) {
	s, _ := newCTFTestServer(t)
	srv := fakeOpenAIStream(t, "hello")
	cap, intentID, sessID := setupRelayFixture(t, s, srv.URL)
	r := httptest.NewRequest("POST", "/worker/model?stream=1", nil)
	rec := httptest.NewRecorder()
	s.relayStream(rec, r, cap, relayRequest(), intentID, 1)
	body := rec.Body.String()
	if !strings.Contains(body, "text_delta") || !strings.Contains(body, "hello") {
		t.Fatalf("stream must carry text_delta frames: %s", body)
	}
	if !strings.Contains(body, "data: ") {
		t.Fatalf("stream must be SSE framed: %s", body)
	}
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM run_model_calls WHERE session_id=$1 AND call_id='call-1'`, sessID).Scan(&status); err != nil || status != "settled" {
		t.Fatalf("stream usage must settle: %q %v", status, err)
	}
}