package server

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// 协作派题 planner 激活接线回归（修复计划 2026-11-24-fix-collaborative-planner-activation）。
// 既往 E2E 用手工 AddIntent 绕过自主 planner，从未覆盖「派题激活 planner」；本组测试
// 不手工种意图，验证 activateCollaborativePlanner bootstrap goal + fail-closed 拉起
// planner-only（取得规划租约、planner 真正跑模型轮），且不启宿主 worker。

// fresh 协作任务无 open goal；激活须 bootstrap goal + 取得规划租约 + planner 跑模型轮。
func TestCollaborativeActivationBootstrapsGoalAndPlanner(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	if open, _ := fx.task.Store.HasOpenGoal(); open {
		t.Fatal("precondition: fresh task must have no open goal")
	}
	var calls atomic.Int64
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	pl := agent.NewPlanner(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("规划完成，无新意图")}}, "end_turn", llm.Usage{}, nil
	}}, "test-planner", s.m.dir, tx, 10000, 1)
	pl.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return pl, nil })

	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("activate collaborative planner: %v", err)
	}
	if open, _ := fx.task.Store.HasOpenGoal(); !open {
		t.Fatal("activation must bootstrap an open goal")
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("planner must acquire the planning lease")
	}
	if !waitUntil(t, 5*time.Second, func() bool { return calls.Load() > 0 }) {
		t.Fatal("planner loop must run a model round after activation (not just acquire lease)")
	}
	if n := intentStateCount(t, s, fx.task.ExpID, "running"); n != 0 {
		t.Fatalf("host worker must not claim intents in planner_worker mode, got %d running", n)
	}
}

// 幂等：重复激活不双启（started 按 task 去重），仍只取得一份规划租约。
func TestCollaborativeActivationIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	var calls atomic.Int64
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	pl := agent.NewPlanner(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{}, nil
	}}, "test-planner", s.m.dir, tx, 10000, 1)
	pl.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return pl, nil })
	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	for i := 0; i < 3; i++ {
		if err := s.activateCollaborativePlanner(taskID, card); err != nil {
			t.Fatalf("activate #%d: %v", i, err)
		}
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("planner must acquire the planning lease")
	}
	if open, _ := fx.task.Store.HasOpenGoal(); !open {
		t.Fatal("goal must exist")
	}
	var goals int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='goal'`, fx.task.ExpID).Scan(&goals); err != nil {
		t.Fatal(err)
	}
	if goals != 1 {
		t.Fatalf("repeated activation must not duplicate the bootstrap goal, got %d", goals)
	}
}

// fail-closed：ref=nil 必须报错，绝不回退宿主 worker 池。
func TestRunCollaborativeFailClosed(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	if err := s.engine.RunCollaborative(s.ctx, fx.task, nil); err == nil {
		t.Fatal("RunCollaborative must fail closed on nil ref (no host fallback)")
	}
	if s.engine.Started(fx.task.ID) {
		t.Fatal("nil-ref activation must not start any runtime")
	}
}

// 无 global provider 时，协作 planner 的 provider 选择链须从 collaborative_runs.planner_profile_id
// 解析（生产场景：任务无 task 级 LLM 绑定、无 global）。resolver 协作感知 planner-only，
// current() 选中协作 profile，调用经预算链 role=planner 落账。
func TestCollaborativePlannerProviderSelection(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, profileID := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	fake := &fakeBudgetProvider{}
	useCollabFakeProvider(s, fake)
	// 关键：不设 global provider（s.llmOn 保持 false），模拟生产协作任务无宿主 LLM。
	if s.llmOn {
		t.Fatal("precondition: no global provider")
	}
	// planner 角色可解析（协作 profile），worker 角色不可（guest 持有，平台无）。
	if !s.taskRuntimeAvailable(fx.task, "planner") {
		t.Fatal("collaborative planner must resolve via planner profile without global LLM")
	}
	if _, _, ok, _ := s.collabRoleProvider(fx.task.ID, "worker"); ok {
		t.Fatal("worker role must not resolve a collaborative platform provider")
	}
	// current() 选中协作 profile provider。
	rt := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	sel, err := rt.current()
	if err != nil {
		t.Fatalf("current() must resolve collaborative planner provider: %v", err)
	}
	if sel.provider == nil {
		t.Fatal("collaborative planner selection must have a provider")
	}
	// 调用经预算链 role=planner 落账。
	if _, _, _, err := rt.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("planner complete: %v", err)
	}
	var role string
	var slot int
	var profile int64
	if err := s.m.pg.QueryRow(`SELECT role, worker_slot, profile_id FROM run_model_calls WHERE session_id=$1 ORDER BY id DESC LIMIT 1`, fx.sessID).Scan(&role, &slot, &profile); err != nil {
		t.Fatal(err)
	}
	if role != "planner" || slot != -1 || profile != profileID {
		t.Fatalf("call must account role=planner slot=-1 profile=%d, got %s %d %d", profileID, role, slot, profile)
	}
}

// P1 fail-closed：有活跃协作运行但 provider 构造失败时，current() 必须报错，
// 绝不回退宿主 global provider（避免账本登记协作 profile 却实际调用宿主）。
func TestCollaborativeProviderFailClosedOnConstructionFailure(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	// 协作 profile 构造失败。
	s.collabProviderOverride = func(int64) (llm.Provider, agent.Config, bool) {
		return nil, agent.Config{}, false
	}
	// 宿主 global 可用——但协作运行存在时不得回退到它。
	s.llmOn, s.llmProv = true, &fakeBudgetProvider{}
	rt := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	if _, err := rt.current(); err == nil {
		t.Fatal("collaborative provider construction failure must fail closed, not fall back to global")
	}
	if s.taskRuntimeAvailable(fx.task, "planner") {
		t.Fatal("planner must be unavailable when collaborative provider fails closed")
	}
}

// P1 优先级：有 global 时协作 planner 仍选协作 profile（而非 global），身份一致。
func TestCollaborativeProviderWinsOverGlobal(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	collabFake := &fakeBudgetProvider{}
	useCollabFakeProvider(s, collabFake)
	globalFake := &fakeBudgetProvider{}
	s.llmOn, s.llmProv = true, globalFake
	rt := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	sel, err := rt.current()
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if sel.provider != collabFake {
		t.Fatal("collaborative planner must select the collaborative profile provider, not global")
	}
}

// P1 优先级：planner agent binding 存在时，协作 planner 仍用运行绑定的协作 profile，
// 绕过 binding/pool（避免账本身份与实际调用不符、隐藏重试）。
func TestCollaborativeProviderWinsOverBinding(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	bindingID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "bind-" + serverUniqueSuffix(), Format: "openai", BaseURL: "http://127.0.0.1:1",
		APIKey: "test-key", Model: "binding-model", ContextWindowK: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteProfile(bindingID) })
	if _, err := s.m.pg.Exec(`UPDATE agents SET llm_profile_id=$1 WHERE key='planner'`, bindingID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`UPDATE agents SET llm_profile_id=NULL WHERE key='planner'`) })
	// 确认 binding 已生效（普通模式会选它）。
	if _, _, ok := s.agentBindingProvider("planner"); !ok {
		t.Fatal("precondition: planner binding must be set")
	}
	collabFake := &fakeBudgetProvider{}
	useCollabFakeProvider(s, collabFake)
	rt := &taskLLMRuntime{s: s, taskID: fx.task.ID, agentKey: "planner"}
	sel, err := rt.current()
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if sel.provider != collabFake {
		t.Fatal("collaborative planner must bypass agent binding and use the run's collaborative profile")
	}
}