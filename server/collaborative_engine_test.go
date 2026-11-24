package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// U7 planner-only 引擎块测试（计划 2026-11-23 U7 / KTD2 / KTD3）。
// 全部走独立测试库 + fake provider：不启动真实容器/VM，也不调用真实模型。

type collabFixture struct {
	task   *Task
	sessID int64
	owner  string
}

// collabRunFixture 建一个带协作运行行的任务。strategy 决定引擎入口：
// planner_worker → planner-only；direct_cli → 宿主引擎按普通模式运行（语义不变）。
func collabRunFixture(t *testing.T, s *Server, strategy string) collabFixture {
	t.Helper()
	task, err := s.m.CreateTask("collab "+serverUniqueSuffix(), "解出题目并拿到 flag", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.engine.StopTask(task.ID)
		_, _ = s.m.DeleteTask(task.ID, DeleteTaskOptions{})
	})
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "collab-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	owner := "collab-owner-" + serverUniqueSuffix()
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: mustParseInt64(task.ID), Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: owner, RequestID: "collab-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{
		SessionID: sessID, Strategy: strategy, WorkerLimit: 1,
	}); err != nil {
		t.Fatal(err)
	}
	return collabFixture{task: task, sessID: sessID, owner: owner}
}

// collabTestWorker 是 fake provider 的宿主 worker：被领取就记一次模型调用。
func collabTestWorker(t *testing.T, s *Server, calls *atomic.Int64) *agent.Worker {
	t.Helper()
	wk := agent.NewWorker(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("侦察完成，无新发现")}}, "end_turn", llm.Usage{}, nil
	}}, "test", s.m.dir, nil, 10000, 1)
	wk.SetNonStreaming(func() bool { return true })
	return wk
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

func intentStateCount(t *testing.T, s *Server, expID int64, state string) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='intent' AND state=$2`, expID, state).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func planningOwner(t *testing.T, s *Server, sessionID int64) string {
	t.Helper()
	var owner string
	if err := s.m.pg.QueryRow(`SELECT planning_owner FROM collaborative_runs WHERE session_id=$1`,
		sessionID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return owner
}

// 协作模式零宿主 worker：planner_worker 运行只取规划租约，不启 workerLoop——
// 开放意图留在 open，等待隔离 guest 领取。
func TestCollaborativeRunStartsNoHostWorker(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	if _, err := fx.task.Store.AddIntent(map[string]any{"summary": "侦察入口点"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	worker := collabTestWorker(t, s, &calls)
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, worker
	})

	s.engine.Run(s.ctx, fx.task)

	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("collaborative planner must acquire the planning lease")
	}
	// workerLoop 起跑即领取；1.5s 足够证伪「宿主池被启动」。
	time.Sleep(1500 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("host worker must not run in planner_worker mode, model calls=%d", n)
	}
	if n := intentStateCount(t, s, fx.task.ExpID, "open"); n != 1 {
		t.Fatalf("open intents must wait for the guest, got %d open", n)
	}
	if n := intentStateCount(t, s, fx.task.ExpID, "running"); n != 0 {
		t.Fatalf("host worker claimed %d intent(s)", n)
	}
}

// 普通模式不变：direct_cli 的协作行不触发 planner-only 入口，宿主 worker 正常领取，
// 也不去取规划租约。
func TestDirectCLIRunKeepsHostWorkerPool(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyDirectCLI)
	if _, err := fx.task.Store.AddIntent(map[string]any{"summary": "侦察入口点"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	worker := collabTestWorker(t, s, &calls)
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, worker
	})

	s.engine.Run(s.ctx, fx.task)

	if !waitUntil(t, 10*time.Second, func() bool { return calls.Load() > 0 }) {
		t.Fatal("direct_cli task must keep the host worker pool")
	}
	if owner := planningOwner(t, s, fx.sessID); owner != "" {
		t.Fatalf("direct_cli task must not take a planning lease, owner=%q", owner)
	}
}

// 规划租约取得与心跳续租：续租不依赖规划轮次；另一引擎在同一运行上取不到租约。
func TestCollaborativePlanningLeaseHeartbeat(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	// db 层租约 TTL 按整秒写入（make_interval(secs)），这里取 1s、200ms 续租。
	s.engine.planningLeaseTTLValue = 1200 * time.Millisecond
	s.engine.planningLeaseRenewalValue = 200 * time.Millisecond

	s.engine.Run(s.ctx, fx.task)
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) == s.engine.planningOwner }) {
		t.Fatalf("planner must acquire the lease, owner=%q", planningOwner(t, s, fx.sessID))
	}
	var firstExpiry time.Time
	if err := s.m.pg.QueryRow(`SELECT planning_expiry FROM collaborative_runs WHERE session_id=$1`, fx.sessID).
		Scan(&firstExpiry); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // 超过三个续租周期
	var renewed time.Time
	if err := s.m.pg.QueryRow(`SELECT planning_expiry FROM collaborative_runs WHERE session_id=$1`, fx.sessID).
		Scan(&renewed); err != nil {
		t.Fatal(err)
	}
	if !renewed.After(firstExpiry) {
		t.Fatalf("lease must be renewed by heartbeat: first=%s renewed=%s", firstExpiry, renewed)
	}
	if owner := planningOwner(t, s, fx.sessID); owner != s.engine.planningOwner {
		t.Fatalf("heartbeat must keep the same owner: %q", owner)
	}

	// 第二个引擎（模拟另一平台进程）在同一运行上不得取得规划租约。
	other := NewEngine(s.m)
	other.SetPlannerWorkerRunLookup(s.plannerWorkerRun)
	other.SetPlanningOwner("planner-other-" + serverUniqueSuffix())
	other.planningLeaseTTLValue = 1200 * time.Millisecond
	other.planningLeaseRenewalValue = 200 * time.Millisecond
	other.Run(s.ctx, fx.task)
	t.Cleanup(func() { other.StopTask(fx.task.ID) })
	time.Sleep(700 * time.Millisecond)
	if owner := planningOwner(t, s, fx.sessID); owner != s.engine.planningOwner {
		t.Fatalf("a second engine must not take over the live lease: owner=%q", owner)
	}
}

// 协作 kill/steer 走远程 work control（不操作宿主 worker）；direct_cli 仍用引擎本地控制。
func TestCollaborativePlannerWorkControlIsRemote(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	intentID, err := fx.task.Store.AddIntent(map[string]any{"summary": "扫目录"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{
		SessionID: fx.sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0,
	}); err != nil {
		t.Fatal(err)
	}

	kill, steer, remote := s.plannerWorkControl(fx.task)
	if !remote || kill == nil || steer == nil {
		t.Fatalf("collaborative task must route planner kill/steer to remote control: remote=%v", remote)
	}
	if err := steer(intentID, "改试 /admin"); err != nil {
		t.Fatalf("remote steer: %v", err)
	}
	var steerFacts int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='fact' AND payload->>'steer'='true'`, fx.task.ExpID).Scan(&steerFacts); err != nil || steerFacts == 0 {
		t.Fatalf("remote steer must persist a steer fact: %d %v", steerFacts, err)
	}
	a, err := s.m.pg.ActiveAssignmentForIntent(fx.sessID, 1, intentID)
	if err != nil || a.ControlSeq != 1 || a.State != "running" {
		t.Fatalf("remote steer must bump control_seq and keep running: %+v %v", a, err)
	}
	if err := kill(intentID); err != nil {
		t.Fatalf("remote kill: %v", err)
	}
	var state string
	if err := s.m.pg.QueryRow(`SELECT state FROM worker_assignments WHERE session_id=$1 AND intent_id=$2`,
		fx.sessID, intentID).Scan(&state); err != nil || state != "stopping" {
		t.Fatalf("remote kill must set stopping: %q %v", state, err)
	}

	// 普通模式（direct_cli）保持引擎本地控制。
	plain := collabRunFixture(t, s, db.StrategyDirectCLI)
	if kill, steer, remote := s.plannerWorkControl(plain.task); remote || kill != nil || steer != nil {
		t.Fatalf("direct_cli must keep host work control, remote=%v", remote)
	}
}

// 协作模式不启 agent/compaction.go 的后台 cold compactor：planner 轮次不再推进
// 探索图的 round_no（compactor.maintain 的唯一同步副作用）；普通模式仍推进。
func TestCollaborativePlannerSkipsColdCompactor(t *testing.T) {
	s, _ := newCTFTestServer(t)
	roundNo := func(expID int64) int64 {
		var n int64
		if err := s.m.pg.QueryRow(`SELECT round_no FROM explorations WHERE id=$1`, expID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	runPlan := func(task *Task) error {
		b := s.agentsForTask(task)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// 未配置 LLM：Plan 在去模型调用前就返回错误；这里只看 compactor 的同步副作用。
		_, _, err := b.pl.Plan(ctx, mustParseInt64(task.ID), s.m.assets, task.Store, task.Goal, nil, nil)
		return err
	}

	collabTask := collabRunFixture(t, s, db.StrategyPlannerWorker).task
	if err := runPlan(collabTask); err == nil {
		t.Fatal("planner round without an LLM provider must fail")
	}
	if n := roundNo(collabTask.ExpID); n != 0 {
		t.Fatalf("collaborative planner must not run the cold compactor, round_no=%d", n)
	}

	plainTask := collabRunFixture(t, s, db.StrategyDirectCLI).task
	if err := runPlan(plainTask); err == nil {
		t.Fatal("planner round without an LLM provider must fail")
	}
	if n := roundNo(plainTask.ExpID); n != 1 {
		t.Fatalf("host planner must keep the cold compactor, round_no=%d", n)
	}
}

// restore 跳过隔离协作任务：绑定活跃 planner_worker 运行的任务不重置 running 意图、
// 也不恢复宿主引擎；direct_cli/已结束运行不在跳过范围内。
func TestRestoreSkipsIsolatedCollaborativeTask(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	plain := collabRunFixture(t, s, db.StrategyDirectCLI)

	if !s.isolatedCollaborativeTask(fx.task.ID) {
		t.Fatal("active planner_worker run must be skipped by restore")
	}
	if s.isolatedCollaborativeTask(plain.task.ID) {
		t.Fatal("direct_cli task must keep the existing restore path")
	}
	if s.engine.collaborativeRun(plain.task) != nil {
		t.Fatal("direct_cli task must not enter the planner-only entry")
	}
	// 运行结束后（会话终态）恢复语义回到普通路径，任务不会永久孤儿。
	if _, err := s.m.pg.CloseAgentRun(fx.sessID, fx.owner, 1, "done", "test"); err != nil {
		t.Fatal(err)
	}
	if s.isolatedCollaborativeTask(fx.task.ID) {
		t.Fatal("closed collaborative run must not keep blocking restore")
	}
}

// 同一任务从宿主运行切到协作运行时，缓存的宿主 agent bundle 不能带进新运行。
func TestCollaborativeRunDropsCachedHostBundle(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyDirectCLI)
	_ = s.agentsForTask(fx.task) // 宿主运行留下的缓存 bundle
	if _, ok := s.taskAgents[fx.task.ID]; !ok {
		t.Fatal("precondition: host bundle must be cached")
	}
	if _, err := s.m.pg.Exec(`UPDATE collaborative_runs SET strategy=$2 WHERE session_id=$1`,
		fx.sessID, db.StrategyPlannerWorker); err != nil {
		t.Fatal(err)
	}
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, new(agent.Worker)
	})
	s.engine.Run(s.ctx, fx.task)
	if _, ok := s.taskAgents[fx.task.ID]; ok {
		t.Fatal("collaborative run must drop the bundle cached by the host run")
	}
}
