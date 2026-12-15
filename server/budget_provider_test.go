package server

import (
	"context"
	"encoding/json"
	"github.com/Autumn-27/norma/compaction"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

func TestObservedUsage(t *testing.T) {
	req := llm.CompletionRequest{System: []string{"系统"}, Messages: []llm.Message{
		llm.UserText("unknown"), llm.SkillInvocationMessage("demo", "local", "sample"),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("text"), {Type: llm.BlockThinking, Thinking: "private"}}},
		{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: llm.BlockToolResult, Content: []llm.ContentBlock{llm.TextBlock("result")}}}}},
	}
	u := observedUsage(req, llm.Usage{InputTokens: 7, OutputTokens: 2, CacheReadTokens: 8}, 12*time.Millisecond)
	o := u.Observation
	if u.TotalTokens() != 9 || o.LatencyMS != 12 || o.System != 6 || o.History != 4 || o.Other != 7 || o.Tools != 6 || o.Skills == 0 || o.Compaction != nil {
		t.Fatalf("bad counters %+v", o)
	}
	b, _ := json.Marshal(u)
	for _, s := range []string{"private", "sample", "result", "unknown", "系统"} {
		if strings.Contains(string(b), s) {
			t.Error("unexpected message text")
		}
	}
}

func TestCompactionSample(t *testing.T) {
	c := compaction.New(compaction.Config{}, func(context.Context, []llm.Message) (string, error) { return "short", nil })
	var msgs []llm.Message
	for i := 0; i < 30; i++ {
		msgs = append(msgs, llm.UserText(strings.Repeat("x", 2048)))
	}
	out, ok := c.Reactive(context.Background(), msgs)
	if !ok {
		t.Fatal("expected summary")
	}
	sample := c.TakeCompactionSample()
	if sample.Count != 1 || sample.Before != compaction.EstimateTokens(msgs) || sample.After != compaction.EstimateTokens(llm.MessagesForAPI(out)) || c.TakeCompactionSample().Count != 0 {
		t.Fatalf("unexpected sample %+v", sample)
	}
}

// fakeBudgetProvider 是返回固定产出的 llm.Provider，用于预算记账测试。
type fakeBudgetProvider struct{ calls int }

func (f *fakeBudgetProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	f.calls++
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "stop",
		llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
}

func (f *fakeBudgetProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		f.calls++
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "ok"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "stop", Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}, nil)
	}
}

// setupBudgetRun 建一个带预算的协作运行，返回 sessionID。
func setupBudgetRun(t *testing.T, s *Server, budget string) int64 {
	t.Helper()
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "budget-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("budget", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "budget-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{
		SessionID: sessID, Strategy: db.StrategyPlannerWorker, WorkerLimit: 2, Budget: json.RawMessage(budget),
	}); err != nil {
		t.Fatal(err)
	}
	return sessID
}

// U4：planner 预算 decorator 逐调用记账（role=planner, slot=-1），预算耗尽拒绝。
func TestPlannerBudgetDecoratorAccountsAndExhausts(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sessID := setupBudgetRun(t, s, `{"max_requests":1,"max_tokens":1000000,"max_output_tokens":1000}`)
	fake := &fakeBudgetProvider{}
	prov := WrapPlannerBudget(fake, s.m.pg, sessID, 1, 0, 200*1024, 1000)

	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("first planner call: %v", err)
	}
	var role, status string
	var slot int
	if err := s.m.pg.QueryRow(`SELECT role, worker_slot, status FROM run_model_calls WHERE session_id=$1`, sessID).Scan(&role, &slot, &status); err != nil {
		t.Fatal(err)
	}
	if role != "planner" || slot != -1 || status != "settled" {
		t.Fatalf("planner call must account role=planner slot=-1 settled: %q %d %q", role, slot, status)
	}
	// max_requests=1：第二次耗尽。
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err == nil {
		t.Fatal("second call must exhaust budget")
	}
}

// U4：coach/kb-extract 不包装 decorator → 不计入本轮预算（R9 分别记账）。
func TestUnwrappedProviderNotAccounted(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sessID := setupBudgetRun(t, s, `{"max_requests":5,"max_tokens":1000000,"max_output_tokens":1000}`)
	fake := &fakeBudgetProvider{}
	// 直接用未包装 provider（模拟 coach runtime）：不写本轮账本。
	if _, _, _, err := fake.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM run_model_calls WHERE session_id=$1`, sessID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unwrapped (coach) call must not account to run budget, got %d rows", n)
	}
}

// U4：Stream decorator 结算 usage。
func TestPlannerBudgetDecoratorStreamSettles(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sessID := setupBudgetRun(t, s, `{"max_requests":5,"max_tokens":1000000,"max_output_tokens":1000}`)
	fake := &fakeBudgetProvider{}
	prov := WrapPlannerBudget(fake, s.m.pg, sessID, 1, 0, 200*1024, 1000)
	for _, err := range prov.Stream(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM run_model_calls WHERE session_id=$1`, sessID).Scan(&status); err != nil || status != "settled" {
		t.Fatalf("stream planner call must settle: %q %v", status, err)
	}
}
