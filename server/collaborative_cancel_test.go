package server

import (
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 第三轮：取消/收敛/worker_limit 回归（计划 2026-11-24 第三轮）。

// 取消停 planner 释放租约，同题重派可重新激活（不再 planning_epoch=0 卡死）。
func TestStopCollaborativePlannerReleasesLeaseAndRestart(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	useCollabFakeProvider(s, &fakeBudgetProvider{})
	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("planner must acquire lease")
	}
	// 停止：身份匹配，释放租约 + 移除 runtime/started。
	s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID, 1)
	if planningOwner(t, s, fx.sessID) != "" {
		t.Fatal("stop must release the planning lease")
	}
	if s.engine.Started(fx.task.ID) {
		t.Fatal("stop must clear started so re-dispatch can restart")
	}
	// 身份 fencing：不匹配的 session/epoch 不得停掉当前 runtime。
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("re-activate: %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("re-dispatch must re-acquire lease")
	}
	s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID+999, 1) // 错误 session
	if planningOwner(t, s, fx.sessID) == "" {
		t.Fatal("mismatched session stop must not release the active lease")
	}
	s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID, 1)
}

// 取消收敛：running assignment/intent → stopped（不重开），保留已完成态。
func TestStopCollaborativeRunConverges(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	intentID, err := fx.task.Store.AddIntent(map[string]any{"summary": "侦察"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, LeaseTTL: time.Minute}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if n := intentStateCount(t, s, fx.task.ExpID, "running"); n != 1 {
		t.Fatalf("precondition: intent running, got %d", n)
	}
	if _, err := s.m.pg.StopCollaborativeRun(fx.sessID, 1); err != nil {
		t.Fatalf("stop run: %v", err)
	}
	var aState, iState string
	if err := s.m.pg.QueryRow(`SELECT state FROM worker_assignments WHERE session_id=$1`, fx.sessID).Scan(&aState); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1`, intentID).Scan(&iState); err != nil {
		t.Fatal(err)
	}
	if aState != "stopped" || iState != "stopped" {
		t.Fatalf("cancel must converge assignment/intent to stopped (not reopen), got %s/%s", aState, iState)
	}
}

// worker_limit 服务端双保险：slot 超出运行 worker_limit 拒绝（ClaimWork 与 ClaimAnyWork）。
func TestClaimWorkEnforcesWorkerLimit(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker) // worker_limit=1
	intentID, err := fx.task.Store.AddIntent(map[string]any{"summary": "侦察"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// slot 1 超出 worker_limit=1。
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 1, LeaseTTL: time.Minute}); err != db.ErrWorkerSlotInvalid {
		t.Fatalf("ClaimWork slot>=worker_limit must reject, got %v", err)
	}
	if _, err := s.m.pg.ClaimAnyWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, WorkerSlot: 1, LeaseTTL: time.Minute}); err != db.ErrWorkerSlotInvalid {
		t.Fatalf("ClaimAnyWork slot>=worker_limit must reject, got %v", err)
	}
	// slot 0 合法。
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, LeaseTTL: time.Minute}); err != nil {
		t.Fatalf("ClaimWork slot 0 within limit must succeed: %v", err)
	}
}

// 同槽防御：一槽已有活跃 assignment 时再领拒绝（即便另一意图、slot 编号合法）。
func TestClaimWorkSameSlotBusy(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	a, err := fx.task.Store.AddIntent(map[string]any{"summary": "甲"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	b, err := fx.task.Store.AddIntent(map[string]any{"summary": "乙"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: a, WorkerSlot: 0, LeaseTTL: time.Minute}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: b, WorkerSlot: 0, LeaseTTL: time.Minute}); err != db.ErrWorkerSlotBusy {
		t.Fatalf("same slot second active claim must reject, got %v", err)
	}
}

// 停止屏障：运行已请求停止（executor_run_starts stopping）后禁止新领取。
func TestClaimRejectedAfterStopRequest(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	intentID, err := fx.task.Store.AddIntent(map[string]any{"summary": "侦察"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	var ownerID int64
	if err := s.m.pg.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	dev, err := s.m.pg.CreateAgentConnector(db.AgentConnectorUpsert{OwnerID: ownerID, Label: "stop-barrier", Hostname: "h", OS: "windows", Version: "v", DeploymentFingerprint: "fp", TokenSHA256: "sha-" + serverUniqueSuffix(), TokenHint: "hint"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO executor_run_starts(connector_id,connection_id,session_id,task_id,owner_id,epoch,status)
		VALUES($1,(SELECT id FROM agent_connections ORDER BY id LIMIT 1),$2,$3,$4,1,'stopping')`, dev.ID, fx.sessID, mustParseInt64(fx.task.ID), ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, LeaseTTL: time.Minute}); err != db.ErrRunStopping {
		t.Fatalf("claim after stop request must reject, got %v", err)
	}
	if _, err := s.m.pg.ClaimAnyWork(db.ClaimWorkRequest{SessionID: fx.sessID, Epoch: 1, WorkerSlot: 0, LeaseTTL: time.Minute}); err != db.ErrRunStopping {
		t.Fatalf("ClaimAnyWork after stop request must reject, got %v", err)
	}
}

// Run/Stop 并发压力：无 panic、无死锁，停止后 started  cleared，可重派。
func TestRunStopCollaborativeConcurrent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx, _ := setupPlannerBudgetRun(t, s, `{"max_requests":10,"max_tokens":1000000,"max_output_tokens":1000}`)
	useCollabFakeProvider(s, &fakeBudgetProvider{})
	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	done := make(chan struct{})
	// 真并发：多 goroutine 同时 Run/Stop，验证 collabMu 屏障无死锁、无丢失启动。
	for g := 0; g < 4; g++ {
		go func() {
			for i := 0; i < 25; i++ {
				_ = s.activateCollaborativePlanner(taskID, card)
				s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID, 1)
			}
			done <- struct{}{}
		}()
	}
	for g := 0; g < 4; g++ {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("Run/Stop concurrent loop deadlocked")
		}
	}
	// 最终可干净重派。
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("final re-activate: %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("final re-dispatch must acquire lease")
	}
	s.engine.StopCollaborativePlanner(fx.task.ID, fx.sessID, 1)
}