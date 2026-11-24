package db

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// setupClaimFixture 建一个协作运行 + 一个 open 意图，返回 (db, sessionID, expID, intentID)。
func setupClaimFixture(t *testing.T) (*DB, int64, int64, int64) {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	stamp := time.Now().UnixNano()
	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: fmt.Sprintf("claim-%d", stamp), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := d.CreateTask("claim fixture", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: fmt.Sprintf("claim-req-%d", stamp),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateCollaborativeRun(CollaborativeRun{SessionID: sessID, Strategy: StrategyPlannerWorker, WorkerLimit: 3}); err != nil {
		t.Fatal(err)
	}
	es := d.Exploration(task.ExplorationID)
	intentID, err := es.AddIntent(map[string]any{"summary": "enumerate"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	return d, sessID, task.ExplorationID, intentID
}

// AE1：同意图两 slot 并发竞争只有一个赢家。
func TestClaimWorkSingleWinner(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	var wg sync.WaitGroup
	results := make([]error, 2)
	assigns := make([]*WorkerAssignment, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			a, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: slot})
			assigns[slot], results[slot] = a, err
		}(i)
	}
	wg.Wait()
	wins := 0
	for i := 0; i < 2; i++ {
		if results[i] == nil {
			wins++
		} else if !errors.Is(results[i], ErrIntentNotOpen) {
			t.Fatalf("slot %d unexpected error: %v", i, results[i])
		}
	}
	if wins != 1 {
		t.Fatalf("expected exactly 1 winner, got %d (%v)", wins, results)
	}
}

// operation_id 幂等：同 ID 同正文返回原结果，异正文冲突。
func TestClaimWorkOperationIdempotency(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	req := ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, OperationID: "op-1"}
	a1, err := d.ClaimWork(req)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := d.ClaimWork(req)
	if err != nil || a2.ID != a1.ID {
		t.Fatalf("idempotent replay must return same assignment: %v %v", a2, err)
	}
	// 异正文（不同 slot）同 operation_id → 冲突。
	req2 := req
	req2.WorkerSlot = 1
	if _, err := d.ClaimWork(req2); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("different body same operation_id must conflict, got %v", err)
	}
}

// 代次 fencing：完成→重开→换代领取；旧代次校验失效。
func TestClaimWorkGenerationFencing(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	a1, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0})
	if err != nil || a1.Generation != 1 {
		t.Fatalf("first claim gen1: %v %v", a1, err)
	}
	ok, err := d.CompleteWork(sessID, 1, intentID, 0, 1, "blocked", "", "")
	if err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	// 旧代次领取已 stopped。
	if _, err := d.ValidateWork(sessID, 1, intentID, 0, 1); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("stopped generation must validate as stopped, got %v", err)
	}
	// 重开后换代领取。
	if _, err := d.Exploration(d.expIDOf(t, sessID)).ReopenIntent(intentID); err != nil {
		t.Fatal(err)
	}
	a2, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0})
	if err != nil || a2.Generation != 2 {
		t.Fatalf("re-claim must gen2: %v %v", a2, err)
	}
}

// 跨题意图不可领取。
func TestClaimWorkCrossChallengeRejected(t *testing.T) {
	d, sessID, _, _ := setupClaimFixture(t)
	otherExp, err := d.CreateExploration("other", "goal")
	if err != nil {
		t.Fatal(err)
	}
	otherIntent, err := d.Exploration(otherExp).AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: otherIntent, WorkerSlot: 0}); !errors.Is(err, ErrIntentNotOpen) {
		t.Fatalf("cross-challenge intent must be rejected, got %v", err)
	}
}

// AE4：取消（会话终态）后迟到领取被拒。
func TestClaimWorkAfterCancelRejected(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.CloseAgentRun(sessID, "o", 1, "canceled", "user_cancel"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("claim after cancel must be stopped, got %v", err)
	}
}

// 控制下发 + 停止确认：stopping→stopped，意图随之 stopped。
func TestSetWorkControlAndConfirmStop(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	seq, err := d.SetWorkControl(sessID, 1, intentID, 0, 1, true)
	if err != nil || seq != 1 {
		t.Fatalf("set stop control: %v %v", seq, err)
	}
	// 停止未确认前不可换代重派（意图仍 running）。
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 1}); !errors.Is(err, ErrIntentNotOpen) {
		t.Fatalf("must not re-claim before stop confirmed, got %v", err)
	}
	ok, err := d.ConfirmSlotStop(sessID, 1, intentID, 0, 1)
	if err != nil || !ok {
		t.Fatalf("confirm stop: %v %v", ok, err)
	}
	var st string
	if err := d.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1`, intentID).Scan(&st); err != nil || st != "stopped" {
		t.Fatalf("intent must be stopped after confirm: %q %v", st, err)
	}
}

// 跨运行回收：死代次领取关闭、意图回 open，新代次可领取。
func TestRecoverDeadEpoch(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	n, err := d.RecoverDeadEpoch(sessID, 1)
	if err != nil || n != 1 {
		t.Fatalf("recover must reopen 1 intent: %d %v", n, err)
	}
	a, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0})
	if err != nil || a.Generation != 2 {
		t.Fatalf("re-claim after recovery must gen2: %v %v", a, err)
	}
}

// claim-any：领取任一 open 意图；队列空返回 ErrNoWork；两 slot 领不同意图。
func TestClaimAnyWork(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	es := d.Exploration(expID)
	intent2, err := es.AddIntent(map[string]any{"summary": "second"}, 3, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	a1, err := d.ClaimAnyWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, WorkerSlot: 0})
	if err != nil {
		t.Fatalf("claim any: %v", err)
	}
	a2, err := d.ClaimAnyWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, WorkerSlot: 1})
	if err != nil {
		t.Fatalf("claim any second: %v", err)
	}
	if a1.IntentID == a2.IntentID {
		t.Fatalf("two slots must claim different intents: %d %d", a1.IntentID, a2.IntentID)
	}
	claimed := map[int64]bool{a1.IntentID: true, a2.IntentID: true}
	if !claimed[intentID] || !claimed[intent2] {
		t.Fatalf("must claim both open intents: %v", claimed)
	}
	// 队列空 → ErrNoWork。
	if _, err := d.ClaimAnyWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, WorkerSlot: 2}); !errors.Is(err, ErrNoWork) {
		t.Fatalf("empty queue must return ErrNoWork, got %v", err)
	}
}

// Critical 2：过期领取不可校验/续租（expiry fencing）。
func TestClaimWorkExpiryFencing(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	// 把领取置为过期。
	if _, err := d.Exec(`UPDATE worker_assignments SET expiry=now()-interval '1 second' WHERE session_id=$1`, sessID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ValidateWork(sessID, 1, intentID, 0, 1); !errors.Is(err, ErrStaleAssignment) {
		t.Fatalf("expired assignment must be stale, got %v", err)
	}
	if _, err := d.RenewWork(sessID, 1, intentID, 0, 1, 0, 30*time.Second); !errors.Is(err, ErrStaleAssignment) {
		t.Fatalf("expired assignment must not renew, got %v", err)
	}
}

// Critical 4：complete_intent operation_id 幂等 + summary 落库。
func TestCompleteWorkIdempotencyAndSummary(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ok, err := d.CompleteWork(sessID, 1, intentID, 0, 1, "done", "complete-op-1", "solved it")
	if err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	// 同 operation 同正文重放返回原结果。
	ok2, err := d.CompleteWork(sessID, 1, intentID, 0, 1, "done", "complete-op-1", "solved it")
	if err != nil || !ok2 {
		t.Fatalf("idempotent replay: %v %v", ok2, err)
	}
	// 异正文同 operation 冲突。
	if _, err := d.CompleteWork(sessID, 1, intentID, 0, 1, "done", "complete-op-1", "different"); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("different body same op must conflict, got %v", err)
	}
	// summary 落库。
	var summary string
	if err := d.QueryRow(`SELECT payload->>'summary' FROM exploration_nodes WHERE id=$1`, intentID).Scan(&summary); err != nil || summary != "solved it" {
		t.Fatalf("summary must persist: %q %v", summary, err)
	}
}

// Critical 4：并发同 operation_id 同正文完成全部返回 true（行锁串行化幂等），无冲突。
func TestCompleteWorkConcurrentReplay(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	const n = 8
	results := make([]bool, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ok, err := d.CompleteWork(sessID, 1, intentID, 0, 1, "done", "concurrent-op", "same summary")
			results[i], errs[i] = ok, err
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d error: %v", i, errs[i])
		}
		if !results[i] {
			t.Fatalf("goroutine %d must return completed=true via idempotency, got false", i)
		}
	}
}

// expIDOf 取会话对应任务的 exploration_id（测试助手）。
func (d *DB) expIDOf(t *testing.T, sessID int64) int64 {
	t.Helper()
	var expID int64
	if err := d.QueryRow(`SELECT t.exploration_id FROM agent_sessions s JOIN tasks t ON t.id=s.task_id WHERE s.id=$1`, sessID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	return expID
}