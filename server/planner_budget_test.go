package server

import (
	"context"
	"errors"
	"iter"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// useCollabFakeProvider 把 fake provider 注入协作 profile 选择链（collabRoleProvider
// 优先于 global，故预算单测须从协作路径注入 fake，而非仅设 globalProvider）。
// Retry 负值与 collabProviderForProfile 一致：重试由受管预算层逐 attempt 负责。
func useCollabFakeProvider(s *Server, prov llm.Provider) {
	s.collabProviderOverride = func(int64) (llm.Provider, agent.Config, bool) {
		return prov, agent.Config{Retry: agent.RetryConfig{ConnectAttempts: -1, EmptyAttempts: -1, StreamAttempts: -1}}, true
	}
}

// U7 / C3：协作运行预算的生产接线测试（计划 2026-11-23 Model Relay Contract「预算与 key」）。
// 全部走独立测试库 + fake provider：不启动真实容器/VM，也不调用真实模型。

// setupPlannerBudgetRun 在协作运行上补 planner 快照与 budget 声明，返回运行身份。
func setupPlannerBudgetRun(t *testing.T, s *Server, budget string) (collabFixture, int64) {
	t.Helper()
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	profileID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "u7c3-" + serverUniqueSuffix(), Format: "openai", BaseURL: "http://127.0.0.1:1",
		APIKey: "test-key", Model: "fake-model", ContextWindowK: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteProfile(profileID) })
	if _, err := s.m.pg.Exec(`UPDATE collaborative_runs SET planner_profile_id=$2, budget=$3 WHERE session_id=$1`,
		fx.sessID, profileID, budget); err != nil {
		t.Fatal(err)
	}
	return fx, profileID
}

// collabRunRefFor 返回该 fixture 的运行身份（AdmitCLIRun 的租约代次为 1）。
func collabRunRefFor(fx collabFixture) *collabRunRef {
	return &collabRunRef{SessionID: fx.sessID, Epoch: 1}
}

// budgetRows 统计本运行的模型调用行数。
func budgetRows(t *testing.T, s *Server, sessID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM run_model_calls WHERE session_id=$1`, sessID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// budgetStatusCount 统计本运行某个状态的调用行数。
func budgetStatusCount(t *testing.T, s *Server, sessID int64, status string) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM run_model_calls WHERE session_id=$1 AND status=$2`,
		sessID, status).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 协作运行的 planner runtime 调用计入本轮账本：role=planner、slot=-1、profile 取运行快照，
// Complete 与 Stream 都按可信 usage 结算（R9）。
func TestPlannerBudgetAccountsCollaborativePlannerCalls(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, profileID := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	fake := &fakeBudgetProvider{}
	s.llmOn, s.llmProv = true, fake
	useCollabFakeProvider(s, fake)

	planner := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	if _, _, _, err := planner.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("planner complete: %v", err)
	}
	for _, err := range planner.Stream(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}) {
		if err != nil {
			t.Fatalf("planner stream: %v", err)
		}
	}

	rows, err := s.m.pg.Query(`SELECT role, worker_slot, profile_id, status FROM run_model_calls WHERE session_id=$1 ORDER BY id`, fx.sessID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var role, status string
		var slot int
		var profile int64
		if err := rows.Scan(&role, &slot, &profile, &status); err != nil {
			t.Fatal(err)
		}
		count++
		if role != "planner" || slot != -1 || profile != profileID || status != db.ModelCallSettled {
			t.Fatalf("planner 调用必须记账 role=planner slot=-1 profile=%d settled，得到 %s %d %d %s",
				profileID, role, slot, profile, status)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 2 || fake.calls != 2 {
		t.Fatalf("Complete+Stream 应各记一笔，rows=%d provider calls=%d", count, fake.calls)
	}
}

// coach/kb-extract/mainagent 复用同一 taskLLMRuntime 入口但不计入本轮预算，
// 也不被已耗尽的运行预算阻断（R9 分别记账）。
func TestPlannerBudgetSkipsNonBudgetRoles(t *testing.T) {
	for _, agentKey := range []string{"coach", "kb-extract", "mainagent"} {
		t.Run(agentKey, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":1,"max_tokens":1000000,"max_output_tokens":1000}`)
			fake := &fakeBudgetProvider{}
			s.llmOn, s.llmProv = true, fake
			useCollabFakeProvider(s, fake)

			// 先烧掉唯一的请求额度：预算已耗尽。
			planner := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
			if _, _, _, err := planner.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
				t.Fatalf("planner complete: %v", err)
			}
			if _, _, _, err := planner.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); !errors.Is(err, db.ErrModelBudgetExhausted) {
				t.Fatalf("planner 第二次调用应耗尽预算，得到 %v", err)
			}

			other := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: agentKey}
			if _, _, _, err := other.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
				t.Fatalf("%s 调用不得被运行预算阻断: %v", agentKey, err)
			}
			if n := budgetRows(t, s, fx.sessID); n != 1 {
				t.Fatalf("%s 不得到计入本轮预算，rows=%d", agentKey, n)
			}
		})
	}
}

// dropAfterDeltaProvider 先交付一段文本（已提交），随后断流；用于「在途断流保留预留」。
type dropAfterDeltaProvider struct{ calls int }

func (d *dropAfterDeltaProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		d.calls++
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "部分输出"}, nil) {
			return
		}
		yield(llm.StreamEvent{}, errors.New("unexpected EOF mid-stream"))
	}
}

func (d *dropAfterDeltaProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return accumulateStreamForTest(ctx, d.Stream, req)
}

// 断流（无 usage）不能按零用量结算，也不能立即释放：预留保留在原状态等宽限回收。
func TestPlannerBudgetKeepsReservationOnDroppedStream(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	drop := &dropAfterDeltaProvider{}
	s.llmOn, s.llmProv = true, drop
	useCollabFakeProvider(s, drop)

	planner := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	var streamErr error
	for _, err := range planner.Stream(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}) {
		if err != nil {
			streamErr = err
		}
	}
	if streamErr == nil {
		t.Fatal("断流必须冒泡给调用方")
	}
	if drop.calls != 1 {
		t.Fatalf("已提交输出后不得重试，attempts=%d", drop.calls)
	}
	if n := budgetStatusCount(t, s, fx.sessID, db.ModelCallReserved); n != 1 {
		t.Fatalf("断流预留必须保留为 reserved，得到 %d 条", n)
	}
	if n := budgetStatusCount(t, s, fx.sessID, db.ModelCallSettled); n != 0 {
		t.Fatalf("无 usage 不得结算，settled=%d", n)
	}
}

// reservePlannerCall 直接落一条 planner 预留，供回收测试构造陈旧/新鲜样本。
func reservePlannerCall(t *testing.T, s *Server, sessID int64, callID string) {
	t.Helper()
	ledger := db.NewBudgetLedger(s.m.pg, 8*1000)
	if _, err := ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: db.ModelCallRef{SessionID: sessID, Epoch: 1, WorkerSlot: -1, CallID: callID, AttemptNo: 1},
		Role:         "planner", MaxOutputTokens: 1000,
	}); err != nil {
		t.Fatal(err)
	}
}

// ageReserve 把一条预留的 updated_at 人为置旧（禁用自动触发器，模拟断流后的陈旧预留）。
func ageReserve(t *testing.T, s *Server, sessID int64, callID string) {
	t.Helper()
	if _, err := s.m.pg.Exec(`ALTER TABLE run_model_calls DISABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE run_model_calls SET updated_at=now()-interval '2 hours'
		WHERE session_id=$1 AND call_id=$2`, sessID, callID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`ALTER TABLE run_model_calls ENABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
}

// 宽限回收：只释放超出宽限的陈旧预留，宽限内的在途预留不误释（C3）。
func TestPlannerBudgetReclaimRespectsGrace(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	reservePlannerCall(t, s, fx.sessID, "pc-stale")
	reservePlannerCall(t, s, fx.sessID, "pc-fresh")
	ageReserve(t, s, fx.sessID, "pc-stale")

	if n := s.engine.reclaimRunBudget(collabRunRefFor(fx), time.Hour); n != 1 {
		t.Fatalf("宽限回收应只释放 1 条陈旧预留，得到 %d", n)
	}
	if n := budgetStatusCount(t, s, fx.sessID, db.ModelCallReserved); n != 1 {
		t.Fatalf("宽限内的在途预留不得释放，剩余 reserved=%d", n)
	}
	var status, redacted string
	if err := s.m.pg.QueryRow(`SELECT status, error_redacted FROM run_model_calls
		WHERE session_id=$1 AND call_id='pc-stale'`, fx.sessID).Scan(&status, &redacted); err != nil {
		t.Fatal(err)
	}
	if status != db.ModelCallUnsettledReleased || redacted != "grace_expired" {
		t.Fatalf("陈旧预留应留审计，得到 %q %q", status, redacted)
	}
}

// 运行结束/取消时回收本运行预留：会话落终态后孤儿预留被释放，活运行不受影响。
func TestPlannerBudgetRecoversFinishedRun(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	reservePlannerCall(t, s, fx.sessID, "pc-orphan")

	// 运行仍活跃：结束回收不得释放在途预留。
	if n := s.engine.recoverRunBudget(collabRunRefFor(fx)); n != 0 {
		t.Fatalf("活运行不得回收，得到 %d", n)
	}
	if _, err := s.m.pg.CloseAgentRun(fx.sessID, fx.owner, 1, "canceled", "user_canceled"); err != nil {
		t.Fatal(err)
	}
	if n := s.engine.recoverRunBudget(collabRunRefFor(fx)); n != 1 {
		t.Fatalf("运行结束后应释放 1 条孤儿预留，得到 %d", n)
	}
	var status, redacted string
	if err := s.m.pg.QueryRow(`SELECT status, error_redacted FROM run_model_calls
		WHERE session_id=$1 AND call_id='pc-orphan'`, fx.sessID).Scan(&status, &redacted); err != nil {
		t.Fatal(err)
	}
	if status != db.ModelCallUnsettledReleased || redacted != "dead_epoch_recovered" {
		t.Fatalf("孤儿预留应留审计，得到 %q %q", status, redacted)
	}
}

// 生产周期回收点：规划租约心跳在无规划轮的情况下也会释放超宽限的陈旧预留（C3 主缺口）。
func TestCollaborativeHeartbeatReclaimsStaleBudget(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	reservePlannerCall(t, s, fx.sessID, "pc-stale-loop")
	ageReserve(t, s, fx.sessID, "pc-stale-loop")
	s.engine.planningLeaseTTLValue = 1200 * time.Millisecond
	s.engine.planningLeaseRenewalValue = 200 * time.Millisecond
	s.engine.budgetGraceValue = time.Hour

	s.engine.Run(s.ctx, fx.task)

	if !waitUntil(t, 10*time.Second, func() bool {
		return budgetStatusCount(t, s, fx.sessID, db.ModelCallUnsettledReleased) == 1
	}) {
		t.Fatal("规划租约心跳必须在运行期回收超宽限的无 usage 预留")
	}
}
