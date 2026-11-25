package server

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

type scriptedPlannerProvider struct {
	mu       sync.Mutex
	complete func(callNo int, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
	calls    int
}

func (p *scriptedPlannerProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	fn := p.complete
	p.mu.Unlock()
	return fn(n, req)
}

func (p *scriptedPlannerProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, usage, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		for _, b := range msg.Content {
			if b.Type == llm.BlockText && b.Text != "" {
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text}, nil) {
					return
				}
			}
		}
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop, Usage: usage}, nil)
	}
}

func newCollabSessionOnTask(t *testing.T, s *Server, taskID int64, profileID int64, budget string) (sessID int64, owner string) {
	t.Helper()
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "fencing-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	owner = "fencing-owner-" + serverUniqueSuffix()
	sessID, err = s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: owner, RequestID: "fencing-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{
		SessionID: sessID, Strategy: db.StrategyPlannerWorker,
		PlannerProfileID: profileID, WorkerLimit: 1,
		Budget: json.RawMessage(budget),
	}); err != nil {
		t.Fatal(err)
	}
	return sessID, owner
}

// P1-A 核心确定性交错回归（闭合 GPT 第七轮审查残留窗口）：
//  1. Run 1 planner 已进入 add_intent 工具处理函数，在即将调 AddIntentWithLineage（尚未取任何 DB 锁/事务）处确定性挂起；
//  2. Run 1 规划租约过期并触发心跳退役（retireCollaborativeRuntime），会话关闭；
//  3. 同题重派启动 Run 2，取得新规划租约，且 Run 2 自己的 planner 成功写入 "fresh-run2-intent"；
//  4. 放行挂起在 add_intent 内的旧 Run 1 工具：其持有的私有不可变 ExplorationStore 仍校验
//     Run 1 的 (sess1, owner, epoch=1) 身份，写入被事务级守卫确定性拒绝（0 条 stale 节点落库），
//     且旧 Run 1 后续模型调用因绑定 sess1 也被拒绝，绝不串扣 Run 2 的 run_model_calls 预算账本。
func TestStalePlannerInFlightAddIntentPausedBeforeAddNodeRejectedAfterNewRun(t *testing.T) {
	s, _ := newCTFTestServer(t)
	s.engine.debounce = 10 * time.Millisecond
	s.engine.planningLeaseTTLValue = 1200 * time.Millisecond
	s.engine.planningLeaseRenewalValue = 150 * time.Millisecond

	task, err := s.m.CreateTask("p1a-toctou-"+serverUniqueSuffix(), "拿到 flag", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.engine.StopTask(task.ID)
		_, _ = s.m.DeleteTask(task.ID, DeleteTaskOptions{})
	})
	taskID := mustParseInt64(task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)

	prof1, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "p1a-r1-" + serverUniqueSuffix(), Format: "openai", BaseURL: "http://127.0.0.1:1",
		APIKey: "k1", Model: "m1", ContextWindowK: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteProfile(prof1) })

	prof2, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "p1a-r2-" + serverUniqueSuffix(), Format: "openai", BaseURL: "http://127.0.0.1:1",
		APIKey: "k2", Model: "m2", ContextWindowK: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteProfile(prof2) })

	prov1 := &scriptedPlannerProvider{
		complete: func(callNo int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			if callNo == 1 {
				return llm.Message{
					Role: llm.RoleAssistant,
					Content: []llm.ContentBlock{{
						Type:  llm.BlockToolUse,
						ID:    "run1-add-intent",
						Name:  "add_intent",
						Input: json.RawMessage(`{"summary":"stale-run1-intent"}`),
					}},
				}, "tool_use", llm.Usage{InputTokens: 20, OutputTokens: 10}, nil
			}
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{llm.TextBlock("run1 done")},
			}, "end_turn", llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
		},
	}
	prov2 := &scriptedPlannerProvider{
		complete: func(callNo int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			if callNo == 1 {
				return llm.Message{
					Role: llm.RoleAssistant,
					Content: []llm.ContentBlock{{
						Type:  llm.BlockToolUse,
						ID:    "run2-add-intent",
						Name:  "add_intent",
						Input: json.RawMessage(`{"summary":"fresh-run2-intent"}`),
					}},
				}, "tool_use", llm.Usage{InputTokens: 25, OutputTokens: 12}, nil
			}
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{llm.TextBlock("run2 done")},
			}, "end_turn", llm.Usage{InputTokens: 12, OutputTokens: 6}, nil
		},
	}

	nonStreamCfg := agent.Config{
		Stream: false,
		Retry:  agent.RetryConfig{ConnectAttempts: -1, EmptyAttempts: -1, StreamAttempts: -1},
	}
	s.collabProviderOverride = func(id int64) (llm.Provider, agent.Config, bool) {
		switch id {
		case prof1:
			return prov1, nonStreamCfg, true
		case prof2:
			return prov2, nonStreamCfg, true
		default:
			return nil, agent.Config{}, false
		}
	}

	sess1, owner1 := newCollabSessionOnTask(t, s, taskID, prof1, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)

	enteredRun1AddIntent := make(chan struct{})
	releaseRun1AddIntent := make(chan struct{})
	finishedRun1AddIntent := make(chan struct{})
	var hookOnce sync.Once

	s.engine.SetCollaborativePlannerResolver(func(tk *Task, ref *collabRunRef, owner string) *agent.Planner {
		pl := s.collaborativePlannerFor(tk, ref, owner)
		if pl != nil && ref.SessionID == sess1 {
			pl.SetBeforeAddIntentHook(func() {
				hookOnce.Do(func() {
					close(enteredRun1AddIntent)
					<-releaseRun1AddIntent
				})
			})
		}
		return pl
	})

	// 1. 激活 Run 1 并等待其进入 add_intent 工具内部（AddIntentWithLineage 调用前）挂起。
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("activate run1: %v", err)
	}
	select {
	case <-enteredRun1AddIntent:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for run1 planner to enter add_intent before AddNode")
	}

	// 2. 使 Run 1 规划租约过期并关闭 sess1；等待心跳自动退役旧 runtime（此时旧 add_intent 协程仍挂在屏障内）。
	if _, err := s.m.pg.Exec(`UPDATE collaborative_runs SET planning_expiry=now()-interval '5 seconds' WHERE session_id=$1`, sess1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.CloseAgentRun(sess1, owner1, 1, "failed", "lease_lost_in_test"); err != nil {
		t.Fatal(err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return !s.engine.Started(task.ID) }) {
		t.Fatal("heartbeat must retire collaborative runtime after run1 lease expires")
	}

	// 3. 在同一道题上启动新的协作运行 Run 2，并等待 Run 2 取得租约且写入 "fresh-run2-intent"。
	sess2, _ := newCollabSessionOnTask(t, s, taskID, prof2, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("activate run2: %v", err)
	}
	intentCountBySummary := func(summary string) int {
		var n int
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND payload->>'summary'=$2`,
			task.ExpID, summary).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !waitUntil(t, 8*time.Second, func() bool { return intentCountBySummary("fresh-run2-intent") == 1 }) {
		t.Fatal("run2 planner must acquire lease and persist fresh-run2-intent")
	}

	// 4. 在 Run 2 活跃持有新规划租约期间，放行挂起在 add_intent 里的旧 Run 1 工具，等其落完并退出当前规划轮。
	go func() {
		// 等待 inflight 归零代表旧 Run 1 挂起的那一轮与 Run 2 首轮均已结束。
		close(releaseRun1AddIntent)
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if s.engine.inflightCount(task.ID) == 0 {
				close(finishedRun1AddIntent)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	select {
	case <-finishedRun1AddIntent:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for resumed stale run1 planner round to finish")
	}

	// 断言 1：旧 Run 1 的迟到意图写入被其自身不可变守卫确定性拒绝，0 条入图。
	if got := intentCountBySummary("stale-run1-intent"); got != 0 {
		t.Fatalf("stale run1 in-flight add_intent MUST be rejected, got %d row(s) in exploration_nodes", got)
	}
	// 断言 2：新 Run 2 的意图写入正常保留。
	if got := intentCountBySummary("fresh-run2-intent"); got != 1 {
		t.Fatalf("fresh run2 intent must remain intact, got %d", got)
	}
	// 断言 3：Run 2 预算账本只记录 Run 2 自己的 2 次模型调用（tool_use + end_turn），绝未被旧 Run 1 借扣。
	if rows2 := budgetRows(t, s, sess2); rows2 != 2 {
		t.Fatalf("run2 budget ledger must only contain run2's 2 calls, got %d", rows2)
	}
	// 断言 4：旧 Run 1 在 sess1 已关闭后不能再向 sess1 新增第 2 笔模型预留。
	if rows1 := budgetRows(t, s, sess1); rows1 != 1 {
		t.Fatalf("run1 budget ledger must stay at its single pre-stop call, got %d", rows1)
	}

	s.engine.StopCollaborativePlanner(task.ID, sess2, 1)
}

// 回归测试：停止上一轮协作运行后，共享 Task.Store 不残留死守卫；若旧目标已删除/达成，
// 同题重派 activateCollaborativePlanner 在 bootstrap 新 open goal 时必须成功。
func TestRedispatchBootstrapGoalSucceedsAfterPreviousCollaborativeStop(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, profileID := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	var calls atomic.Int64
	s.collabProviderOverride = func(int64) (llm.Provider, agent.Config, bool) {
		return &scriptedPlannerProvider{
			complete: func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				calls.Add(1)
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{InputTokens: 5, OutputTokens: 3}, nil
			},
		}, agent.Config{Stream: false, Retry: agent.RetryConfig{ConnectAttempts: -1, EmptyAttempts: -1, StreamAttempts: -1}}, true
	}

	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("first activate: %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("first run must acquire lease")
	}
	s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID, 1)
	if _, err := s.m.pg.CloseAgentRun(fx.sessID, fx.owner, 1, "canceled", "stop"); err != nil {
		t.Fatal(err)
	}

	// 清空 open goal，使重派必须经过 activateCollaborativePlanner 里的 t.Store.AddGoal。
	goals, err := fx.task.Store.ListByKind(db.KindGoal, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goals {
		if err := fx.task.Store.DeleteGoal(g.ID); err != nil {
			t.Fatal(err)
		}
	}
	if open, _ := fx.task.Store.HasOpenGoal(); open {
		t.Fatal("precondition: no open goal before re-dispatch")
	}

	sess2, _ := newCollabSessionOnTask(t, s, taskID, profileID, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("re-dispatch activate with goal bootstrap must succeed (base Task.Store unpolluted): %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, sess2) != "" }) {
		t.Fatal("second run must acquire lease")
	}
	s.engine.StopCollaborativePlanner(fx.task.ID, sess2, 1)
}

// 全通道围栏回归：旧运行派生的私有 Planner、GuardedRemoteWorkControl 与 ExplorationStore
// 在失租且同题新运行上线后，无法通过 prove_goal / goal_met / report_finding / kill_work /
// steer_work / add_task_scope 篡改图、证据或新运行 worker 槽位。
func TestStaleCollaborativeCapabilitiesCannotMutateGoalFindingOrWorkControl(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx1, profileID := setupPlannerBudgetRun(t, s, `{"max_requests":20,"max_tokens":1000000,"max_output_tokens":1000}`)
	taskID := mustParseInt64(fx1.task.ID)

	goalID, err := fx1.task.Store.AddGoal(map[string]any{"text": "capture flag"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	factID, err := fx1.task.Store.AddNode(db.KindFact, map[string]any{"summary": "confirmed clue"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent1, err := fx1.task.Store.AddIntent(map[string]any{"summary": "run1-intent"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{
		SessionID: fx1.sessID, Epoch: 1, IntentID: intent1, WorkerSlot: 0, LeaseTTL: time.Minute,
	}); err != nil {
		t.Fatal(err)
	}

	// Run 1 取得规划租约并构造其不可变私有能力集。
	owner := s.engine.planningOwner
	ref1 := &collabRunRef{SessionID: fx1.sessID, Epoch: 1}
	ok, err := s.m.pg.AcquirePlanningLease(ref1.SessionID, owner, ref1.Epoch, 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire run1 lease: %v %v", ok, err)
	}

	// 模拟一个已通过首轮模型调用、正在本地执行多个写工具的旧 Run 1 Planner。
	staleToolProv := &scriptedPlannerProvider{
		complete: func(callNo int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			if callNo > 1 {
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("end")}}, "end_turn", llm.Usage{InputTokens: 5, OutputTokens: 5}, nil
			}
			proveArgs, _ := json.Marshal(map[string]any{"goal_id": goalID, "evidence_id": factID, "reason": "stale"})
			killArgs, _ := json.Marshal(map[string]any{"intent_id": intent1})
			steerArgs, _ := json.Marshal(map[string]any{"intent_id": intent1, "message": "stale steer"})
			findingArgs, _ := json.Marshal(map[string]any{"vulnclass": "SQLi", "name": "stale", "severity": "high", "summary": "stale finding", "evidence": "poc"})
			scopeArgs, _ := json.Marshal(map[string]any{"kind": "ip", "value": "127.0.0.1", "reason": "stale scope"})
			return llm.Message{
				Role: llm.RoleAssistant,
				Content: []llm.ContentBlock{
					{Type: llm.BlockToolUse, ID: "c1", Name: "prove_goal", Input: proveArgs},
					{Type: llm.BlockToolUse, ID: "c2", Name: "goal_met", Input: json.RawMessage(`{"reason":"stale met"}`)},
					{Type: llm.BlockToolUse, ID: "c3", Name: "kill_work", Input: killArgs},
					{Type: llm.BlockToolUse, ID: "c4", Name: "steer_work", Input: steerArgs},
					{Type: llm.BlockToolUse, ID: "c5", Name: "report_finding", Input: findingArgs},
					{Type: llm.BlockToolUse, ID: "c6", Name: "add_task_scope", Input: scopeArgs},
				},
			}, "tool_use", llm.Usage{InputTokens: 20, OutputTokens: 20}, nil
		},
	}
	s.collabProviderOverride = func(int64) (llm.Provider, agent.Config, bool) {
		return staleToolProv, agent.Config{
			Stream: false,
			Retry:  agent.RetryConfig{ConnectAttempts: -1, EmptyAttempts: -1, StreamAttempts: -1},
		}, true
	}

	stalePlanner := s.collaborativePlannerFor(fx1.task, ref1, owner)
	if stalePlanner == nil {
		t.Fatal("collaborativePlannerFor(ref1) must construct while run1 lease is live")
	}
	// 用独立 provider 驱动单轮工具执行，以隔离测试工具层在模型返回 tool_use 后租约失守的窗口。
	guard1 := db.PlanningGuardFor(ref1.SessionID, owner, ref1.Epoch)
	staleStore := fx1.task.Store.WithPlanningGuard(guard1)
	staleRWC := NewGuardedRemoteWorkControl(s.m.pg, s.CollabService(), ref1.SessionID, ref1.Epoch, guard1)

	directStalePlanner := agent.NewPlanner(staleToolProv, "stale-test", s.m.dir, nil, 8*1024, 2)
	directStalePlanner.SetNonStreaming(func() bool { return true })
	directStalePlanner.SetFindingRecorder(s.evidenceStore())
	directStalePlanner.SetRestrictHostTools(true)
	directStalePlanner.SetKillWork(staleRWC.Kill)
	directStalePlanner.SetSteerWork(staleRWC.Steer)

	// 场景 A（同 session 租约被新 owner 接管，session 与 running assignment 仍存活）：
	// 旧 owner 的 GuardedRemoteWorkControl 与 staleStore 必须全部被事务级守卫拒绝。
	if _, err := s.m.pg.ReleasePlanningLease(ref1.SessionID, owner, ref1.Epoch); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.m.pg.AcquirePlanningLease(ref1.SessionID, owner+"-takeover", ref1.Epoch, 30*time.Second); err != nil || !ok {
		t.Fatalf("takeover lease on sess1: %v %v", ok, err)
	}

	// 直接调用旧 GuardedRemoteWorkControl 也必须被事务守卫拒绝。
	if err := staleRWC.Steer(intent1, "late steer"); !errors.Is(err, db.ErrRunStopped) {
		t.Fatalf("stale guarded Steer must fail with ErrRunStopped, got %v", err)
	}
	if err := staleRWC.Kill(intent1); !errors.Is(err, db.ErrRunStopped) {
		t.Fatalf("stale guarded Kill must fail with ErrRunStopped, got %v", err)
	}

	// 执行携带 staleStore + staleRWC 的规划轮，验证全部写工具与 GoalMet 返回值均被阻断。
	met, _, _ := directStalePlanner.Plan(context.Background(), taskID, s.m.assets, staleStore, fx1.task.Goal, nil, nil)
	if met {
		t.Fatal("stale planner must NOT report met=true after losing planning lease")
	}

	goalNode, err := fx1.task.Store.GetNode(goalID)
	if err != nil || goalNode == nil || goalNode.State != "open" {
		t.Fatalf("goal must remain open, got %+v err=%v", goalNode, err)
	}
	var findingsCount int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='finding'`, fx1.task.ExpID).Scan(&findingsCount); err != nil || findingsCount != 0 {
		t.Fatalf("stale report_finding must not persist finding nodes, got %d (%v)", findingsCount, err)
	}
	var steerCount int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND payload->>'steer'='true'`, fx1.task.ExpID).Scan(&steerCount); err != nil || steerCount != 0 {
		t.Fatalf("stale steer_work must not persist steer facts, got %d (%v)", steerCount, err)
	}
	a1, err := s.m.pg.ActiveAssignmentForIntent(fx1.sessID, 1, intent1)
	if err != nil || a1.State != "running" || a1.ControlSeq != 0 {
		t.Fatalf("stale kill/steer must leave assignment untouched: %+v (%v)", a1, err)
	}
	scopes, err := s.m.assets.ListTaskScope(taskID)
	if err != nil || len(scopes) != 0 {
		t.Fatalf("stale add_task_scope must not add scope rows: %+v (%v)", scopes, err)
	}

	// 场景 B（跨 session 重派：关闭 sess1、启动同题新运行 sess2 取得租约）：
	// 绑定 ref1 的 stalePlanner 若发起模型调用，会核对 ref1 已停止并直接报错，绝不串扣 sess2 预算。
	if _, err := s.m.pg.CloseAgentRun(fx1.sessID, fx1.owner, 1, "canceled", "stop"); err != nil {
		t.Fatal(err)
	}
	sess2, _ := newCollabSessionOnTask(t, s, taskID, profileID, `{"max_requests":20,"max_tokens":1000000,"max_output_tokens":1000}`)
	if ok, err := s.m.pg.AcquirePlanningLease(sess2, owner, 1, 30*time.Second); err != nil || !ok {
		t.Fatalf("acquire run2 lease: %v %v", ok, err)
	}
	if _, _, err := stalePlanner.Plan(context.Background(), taskID, s.m.assets, staleStore, fx1.task.Goal, nil, nil); err == nil {
		t.Fatal("stale collaborativePlannerFor(ref1) must fail closed on model call after lease loss")
	}
	if rows2 := budgetRows(t, s, sess2); rows2 != 0 {
		t.Fatalf("stale planner must not touch run2 budget ledger, got %d row(s)", rows2)
	}
}
