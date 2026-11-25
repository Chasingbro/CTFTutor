package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// U7/KTD2：规划写入事务级守卫——守卫拒绝则写节点失败，放行则成功。
func TestExplorationStorePlanningGuard(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("guard", "goal")
	if err != nil {
		t.Fatal(err)
	}
	store := d.Exploration(expID)

	store.SetPlanningGuard(func(tx *sql.Tx) error { return ErrRunStopped })
	if _, err := store.AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner"); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("guard must reject write in-tx: %v", err)
	}

	store.SetPlanningGuard(func(tx *sql.Tx) error { return nil })
	if _, err := store.AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner"); err != nil {
		t.Fatalf("passing guard must allow write: %v", err)
	}
}

// U7：启动孤儿预留扫描——会话终态或超宽限的 reserved 释放，宽限内活预留保留。
func TestRecoverOrphanReservations(t *testing.T) {
	_, l, sess := setupBudgetFixture(t, `{"max_tokens":1000000,"max_output_tokens":100}`)
	if _, err := reserveWorker(l, sess, 0, "c1", 1, 400); err != nil {
		t.Fatal(err)
	}
	// 宽限内的新鲜预留不回收。
	n, err := l.RecoverOrphanReservations(time.Hour)
	if err != nil || n != 0 {
		t.Fatalf("fresh reservation must not be recovered: %d %v", n, err)
	}
	// 置旧后超宽限回收。
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls DISABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`UPDATE run_model_calls SET updated_at=now()-interval '2 hours' WHERE session_id=$1`, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls ENABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	n, err = l.RecoverOrphanReservations(time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("stale orphan must be recovered: %d %v", n, err)
	}
}

// P1-A：WithPlanningGuard 派生句柄固定绑定不可变守卫，不污染基础 ExplorationStore，
// 后续派生新句柄也绝不会使已失租的旧句柄恢复写权限。
func TestWithPlanningGuardImmutableIsolation(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	suffix := time.Now().Format("150405.000000")
	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "pg-guard-" + suffix, AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	task, err := d.CreateTask("guard-isolation-"+suffix, "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	baseStore := d.Exploration(task.ExplorationID)
	goalID, err := baseStore.AddGoal(map[string]any{"text": "get flag"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	factID, err := baseStore.AddNode(KindFact, map[string]any{"summary": "seed fact"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Run 1：取得规划租约并派生 store1。
	sess1, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "exec-1", RequestID: "req1-" + suffix,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateCollaborativeRun(CollaborativeRun{
		SessionID: sess1, Strategy: StrategyPlannerWorker, WorkerLimit: 1,
	}); err != nil {
		t.Fatal(err)
	}
	ok, err := d.AcquirePlanningLease(sess1, "planner-1", 1, 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire run1 lease: %v %v", ok, err)
	}
	store1 := baseStore.WithPlanningGuard(PlanningGuardFor(sess1, "planner-1", 1))
	if _, err := store1.AddIntentWithLineage(map[string]any{"summary": "run1-live"}, 5, nil, nil, "planner"); err != nil {
		t.Fatalf("store1 live write must succeed: %v", err)
	}

	// 关闭 Run 1 并释放租约；紧接着为同题创建 Run 2、取得新租约并派生 store2。
	if _, err := d.ReleasePlanningLease(sess1, "planner-1", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CloseAgentRun(sess1, "exec-1", 1, "canceled", "user_stop"); err != nil {
		t.Fatal(err)
	}

	sess2, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "exec-2", RequestID: "req2-" + suffix,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateCollaborativeRun(CollaborativeRun{
		SessionID: sess2, Strategy: StrategyPlannerWorker, WorkerLimit: 1,
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = d.AcquirePlanningLease(sess2, "planner-2", 1, 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire run2 lease: %v %v", ok, err)
	}
	store2 := baseStore.WithPlanningGuard(PlanningGuardFor(sess2, "planner-2", 1))

	// 核心不变量：即便 Run 2 已活跃且 store2 可写，旧句柄 store1 仍绑定已失效的 Run 1 身份，
	// 其所有图/证据/范围写操作均被确定性拒绝，绝不借用 store2 的守卫。
	if _, err := store1.AddIntentWithLineage(map[string]any{"summary": "stale-intent"}, 5, nil, nil, "planner"); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 AddIntentWithLineage must fail with ErrRunStopped, got %v", err)
	}
	if err := store1.ProveGoal(goalID, factID); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 ProveGoal must fail with ErrRunStopped, got %v", err)
	}
	if err := store1.Link(factID, RelProves, goalID); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 Link must fail with ErrRunStopped, got %v", err)
	}
	if err := store1.SetNodeState(goalID, "met"); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 SetNodeState must fail with ErrRunStopped, got %v", err)
	}
	if _, err := store1.RecordFinding(context.Background(), RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID,
		VulnClass: "RCE", Name: "stale", Severity: "high", Summary: "stale finding", Worker: "planner",
	}); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 RecordFinding must fail with ErrRunStopped, got %v", err)
	}
	if _, err := d.Assets().AddAgentScopeGuarded(task.ID, "ip", "127.0.0.1", "stale", "agent", store1.CheckPlanningGuard); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 AddAgentScopeGuarded must fail with ErrRunStopped, got %v", err)
	}
	if _, _, _, _, _, err := d.Companies().UpsertCompanyAndAddScopeGuarded("stale-co-"+suffix, "", []string{"127.0.0.1"}, "stale", store1.CheckPlanningGuard); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stale store1 UpsertCompanyAndAddScopeGuarded must fail with ErrRunStopped, got %v", err)
	}

	// 新运行 store2 与未污染的 baseStore 均正常工作。
	if _, err := store2.AddIntentWithLineage(map[string]any{"summary": "run2-live"}, 5, nil, nil, "planner"); err != nil {
		t.Fatalf("live store2 AddIntentWithLineage must succeed: %v", err)
	}
	if _, err := baseStore.AddGoal(map[string]any{"text": "bootstrap goal on base store"}, "planner"); err != nil {
		t.Fatalf("baseStore must remain unguarded for host/bootstrap paths: %v", err)
	}
}
