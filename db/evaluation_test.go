package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// 固定评测的调度语义：批次状态/截止/并发上限是领取的前置条件，挂接零行必须
// 明确失败，重启要能收掉未过期的旧租约，旧 epoch 不能改写终态（R8–R10）。

// seedEvalBatch 直接落一条批次与 items 个待运行题项。连接与模板题用 NULL：
// 这里只验证调度与归属，不涉及真实客户端。
func seedEvalBatch(t *testing.T, d *DB, status string, maxConc, items int) int64 {
	t.Helper()
	var id int64
	err := d.QueryRow(`INSERT INTO evaluation_batches(owner_id,title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,batch_deadline_at)
		VALUES (NULL,'t',$1,NULL,'claude',$2,1,60,now()+interval '10 minutes') RETURNING id`,
		status, maxConc).Scan(&id)
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	for i := 1; i <= items; i++ {
		if _, err := d.Exec(`INSERT INTO evaluation_items(batch_id,ordinal,name) VALUES ($1,$2,$3)`,
			id, i, fmt.Sprintf("item-%d", i)); err != nil {
			t.Fatalf("建题项失败: %v", err)
		}
	}
	return id
}

func dropEvalBatch(t *testing.T, d *DB, id int64) {
	t.Helper()
	if _, err := d.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, id); err != nil {
		t.Errorf("清理批次 %d 失败: %v", id, err)
	}
}

// 领取守卫：并发上限、截止与批次状态都在同一事务里判定。
func TestClaimEvaluationAttemptGuards(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	t.Run("并发上限", func(t *testing.T) {
		batchID := seedEvalBatch(t, d, "running", 1, 2)
		defer dropEvalBatch(t, d, batchID)
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			ok     int
			others []error
		)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := d.ClaimEvaluationAttempt(batchID)
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					ok++
					return
				}
				others = append(others, err)
			}()
		}
		wg.Wait()
		if ok != 1 {
			t.Fatalf("并发上限 1，成功领取 %d 次", ok)
		}
		for _, err := range others {
			if !errors.Is(err, ErrBatchNotRunnable) {
				t.Fatalf("超限领取应返回 ErrBatchNotRunnable，got %v", err)
			}
		}
	})

	t.Run("截止后拒绝", func(t *testing.T) {
		batchID := seedEvalBatch(t, d, "running", 1, 1)
		defer dropEvalBatch(t, d, batchID)
		if _, err := d.Exec(`UPDATE evaluation_batches SET batch_deadline_at = now() - interval '1 second'
			WHERE id=$1`, batchID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.ClaimEvaluationAttempt(batchID); !errors.Is(err, ErrBatchNotRunnable) {
			t.Fatalf("截止后应拒绝领取，got %v", err)
		}
	})

	t.Run("终态批次拒绝", func(t *testing.T) {
		for _, status := range []string{"canceled", "completed", "interrupted", "blocked"} {
			batchID := seedEvalBatch(t, d, status, 1, 1)
			if _, _, err := d.ClaimEvaluationAttempt(batchID); !errors.Is(err, ErrBatchNotRunnable) {
				t.Fatalf("批次 %s 不应被领取，got %v", status, err)
			}
			dropEvalBatch(t, d, batchID)
		}
	})

	t.Run("无待运行题项", func(t *testing.T) {
		batchID := seedEvalBatch(t, d, "running", 1, 0)
		defer dropEvalBatch(t, d, batchID)
		if _, _, err := d.ClaimEvaluationAttempt(batchID); !errors.Is(err, ErrBatchNotRunnable) {
			t.Fatalf("无题项应返回 ErrBatchNotRunnable，got %v", err)
		}
	})
}

// 挂接零行说明尝试已不在 running，必须返回明确错误而不是静默成功。
func TestAttachAttemptTaskZeroRowsRejected(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	batchID := seedEvalBatch(t, d, "running", 1, 1)
	defer dropEvalBatch(t, d, batchID)
	attempt, _, err := d.ClaimEvaluationAttempt(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.FinishEvaluationAttempt(attempt.ID, "canceled", "test"); err != nil {
		t.Fatal(err)
	}
	if err := d.AttachAttemptTask(attempt.ID, 1, 1); !errors.Is(err, ErrAttemptNotRunning) {
		t.Fatalf("零行挂接应返回 ErrAttemptNotRunning，got %v", err)
	}
}

// 重启回收：其它实例持有的 running 批次一律 interrupted，自己名下的不动；
// 会话的未过期旧实例租约同样要收掉。
func TestStartupRecoveryInterruptsForeignLeases(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	foreign := seedEvalBatch(t, d, "running", 1, 1)
	self := seedEvalBatch(t, d, "running", 1, 1)
	expired := seedEvalBatch(t, d, "running", 1, 1)
	if _, err := d.Exec(`UPDATE evaluation_batches SET scheduler_owner='inst-old',
		lease_expires_at=now()+interval '1 hour' WHERE id=$1`, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE evaluation_batches SET scheduler_owner='inst-new',
		lease_expires_at=now()+interval '1 hour' WHERE id=$1`, self); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE evaluation_batches SET scheduler_owner='inst-old',
		lease_expires_at=now()-interval '1 hour' WHERE id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	ids, err := d.InterruptForeignEvaluationBatches("inst-new")
	if err != nil {
		t.Fatal(err)
	}
	if !containsID(ids, foreign) {
		t.Fatalf("未回收其它实例的未过期批次: %v", ids)
	}
	if containsID(ids, self) {
		t.Fatalf("不应回收本实例批次: %v", ids)
	}
	if containsID(ids, expired) {
		t.Fatalf("已过期批次交给过期回收，不该重复报告: %v", ids)
	}
	if got := batchStatus(t, d, foreign); got != "interrupted" {
		t.Fatalf("其它实例批次状态 = %s", got)
	}
	if got := batchStatus(t, d, self); got != "running" {
		t.Fatalf("本实例批次状态被改为 %s", got)
	}
	expiredIDs, err := d.InterruptExpiredEvaluationBatches()
	if err != nil {
		t.Fatal(err)
	}
	if !containsID(expiredIDs, expired) {
		t.Fatalf("未回收过期批次: %v", expiredIDs)
	}
	if got := batchStatus(t, d, expired); got != "interrupted" {
		t.Fatalf("过期批次状态 = %s", got)
	}
	for _, id := range []int64{foreign, self, expired} {
		dropEvalBatch(t, d, id)
	}

	// 会话侧：未过期的旧实例租约同样不能静默续跑。
	connID := seedLeaseConnection(t, d)
	defer func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) }()
	foreignSess := seedLeaseSession(t, d, connID, "inst-old", time.Hour)
	selfSess := seedLeaseSession(t, d, connID, "inst-new", time.Hour)
	legacySess := seedLeaseSession(t, d, connID, "", 0)
	sessIDs, err := d.InterruptForeignCLIRuns("inst-new")
	if err != nil {
		t.Fatal(err)
	}
	if !containsID(sessIDs, foreignSess) {
		t.Fatalf("未回收其它实例的会话: %v", sessIDs)
	}
	if containsID(sessIDs, selfSess) || containsID(sessIDs, legacySess) {
		t.Fatalf("误伤本实例或无 owner 的会话: %v", sessIDs)
	}
	sess, err := d.AgentSessionByID(foreignSess)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != "interrupted" || sess.TerminalReason != "lease_lost_instance" {
		t.Fatalf("会话回收结果 = %s/%s", sess.Status, sess.TerminalReason)
	}
}

// 旧 epoch 的终态写入必须被拒：迟到的退出回调不能覆盖新运行。
func TestOldEpochTerminalWriteRejected(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	connID := seedLeaseConnection(t, d)
	defer func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) }()
	sessID := seedLeaseSession(t, d, connID, "inst-a", time.Hour)

	if won, err := d.CloseAgentRun(sessID, "inst-a", 1, "failed", "old_epoch"); err != nil || won {
		t.Fatalf("旧 epoch 写入应被拒: won=%v err=%v", won, err)
	}
	if won, err := d.CloseAgentRun(sessID, "inst-a", 2, "canceled", "current_epoch"); err != nil || !won {
		t.Fatalf("当前 epoch 写入应成功: won=%v err=%v", won, err)
	}
	if won, err := d.CloseAgentRun(sessID, "inst-a", 2, "done", "second_write"); err != nil || won {
		t.Fatalf("终态只写一次: won=%v err=%v", won, err)
	}
}

// 建批即冻结策略与协作参数：planner_worker 的 worker 上限/角色快照/预算随批次落库，
// 详情、列表与本实例在途列表三处读取口径一致；direct_cli 走库默认值。
func TestCreateEvaluationBatchStrategy(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner, err := d.CreateUser(User{Username: "eval-strategy-" + uniqueSuffix(), DisplayName: "eval", Role: RoleOwner})
	if err != nil {
		t.Fatalf("建 owner 失败: %v", err)
	}
	defer func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) }()
	connID := seedLeaseConnection(t, d)
	defer func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) }()

	roleSnapshot := json.RawMessage(`{"planner":{"profile_id":11},"worker":{"profile_id":12}}`)
	budget := json.RawMessage(`{"max_requests":5,"max_tokens":100000,"max_output_tokens":512}`)
	batchID, err := d.CreateEvaluationBatch(CreateEvaluationBatchReq{
		OwnerID: owner.ID, Title: "planner", ConnectionID: connID, RuntimeKind: "builtin_worker",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Strategy: "planner_worker", WorkerLimit: 2, RoleSnapshot: roleSnapshot, Budget: budget,
	})
	if err != nil {
		t.Fatalf("建 planner_worker 批次失败: %v", err)
	}
	defer dropEvalBatch(t, d, batchID)
	ownerIDs := []int64{owner.ID}

	got, err := d.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatalf("读批次失败: %v", err)
	}
	assertPlannerBatchFrozen(t, "EvaluationBatchByID", got)

	list, err := d.ListEvaluationBatches(ownerIDs)
	if err != nil {
		t.Fatalf("列批次失败: %v", err)
	}
	var listed *EvaluationBatch
	for i := range list {
		if list[i].ID == batchID {
			listed = &list[i]
		}
	}
	if listed == nil {
		t.Fatalf("ListEvaluationBatches 未返回批次 %d", batchID)
	}
	assertPlannerBatchFrozen(t, "ListEvaluationBatches", *listed)

	if ok, err := d.ClaimEvaluationBatch(batchID, "inst-strategy", DefaultEvaluationLeaseTTL); err != nil || !ok {
		t.Fatalf("claim 批次失败: ok=%v err=%v", ok, err)
	}
	owned, err := d.ListOwnedRunningBatches("inst-strategy")
	if err != nil {
		t.Fatalf("读在途批次失败: %v", err)
	}
	var running *EvaluationBatch
	for i := range owned {
		if owned[i].ID == batchID {
			running = &owned[i]
		}
	}
	if running == nil {
		t.Fatalf("ListOwnedRunningBatches 未返回批次 %d", batchID)
	}
	assertPlannerBatchFrozen(t, "ListOwnedRunningBatches", *running)
	if running.Status != "running" {
		t.Fatalf("在途批次状态 = %q", running.Status)
	}

	defID, err := d.CreateEvaluationBatch(CreateEvaluationBatchReq{
		OwnerID: owner.ID, Title: "default", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
	})
	if err != nil {
		t.Fatalf("建 direct_cli 批次失败: %v", err)
	}
	defer dropEvalBatch(t, d, defID)
	def, err := d.EvaluationBatchByID(defID)
	if err != nil {
		t.Fatalf("读默认批次失败: %v", err)
	}
	if def.Strategy != "direct_cli" || def.WorkerLimit != 0 {
		t.Fatalf("direct_cli 默认值错误: strategy=%q worker_limit=%d", def.Strategy, def.WorkerLimit)
	}
	if string(bytes.TrimSpace(def.RoleSnapshot)) != "{}" || string(bytes.TrimSpace(def.Budget)) != "{}" {
		t.Fatalf("direct_cli 快照/预算应为空对象: role=%s budget=%s", def.RoleSnapshot, def.Budget)
	}
}

func assertPlannerBatchFrozen(t *testing.T, source string, b EvaluationBatch) {
	t.Helper()
	if b.Strategy != "planner_worker" || b.WorkerLimit != 2 || b.RuntimeKind != "builtin_worker" {
		t.Fatalf("%s: 策略/上限/运行类型错误: %+v", source, b)
	}
	var roles map[string]struct {
		ProfileID int64 `json:"profile_id"`
	}
	if err := json.Unmarshal(b.RoleSnapshot, &roles); err != nil {
		t.Fatalf("%s: 角色快照不可解析: %v (%s)", source, err, b.RoleSnapshot)
	}
	if roles["planner"].ProfileID != 11 || roles["worker"].ProfileID != 12 {
		t.Fatalf("%s: 角色快照错误: %s", source, b.RoleSnapshot)
	}
	var budget RunBudget
	if err := json.Unmarshal(b.Budget, &budget); err != nil {
		t.Fatalf("%s: 预算不可解析: %v (%s)", source, err, b.Budget)
	}
	if budget.MaxRequests != 5 || budget.MaxTokens != 100000 || budget.MaxOutputTokens != 512 {
		t.Fatalf("%s: 预算错误: %+v", source, budget)
	}
}

func containsID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func batchStatus(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var status string
	if err := d.QueryRow(`SELECT status FROM evaluation_batches WHERE id=$1`, id).Scan(&status); err != nil {
		t.Fatalf("读取批次 %d 失败: %v", id, err)
	}
	return status
}

func seedLeaseConnection(t *testing.T, d *DB) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command,status)
		VALUES ($1,'claude-cli','echo hi','unverified') RETURNING id`, "lease-"+uniqueSuffix()).Scan(&id); err != nil {
		t.Fatalf("建连接失败: %v", err)
	}
	return id
}

// seedLeaseSession 直接落一条带租约的 cli 会话（lease_epoch=2 便于验证旧 epoch）。
func seedLeaseSession(t *testing.T, d *DB, connID int64, owner string, ttl time.Duration) int64 {
	t.Helper()
	var id int64
	err := d.QueryRow(`INSERT INTO agent_sessions(connection_id,kind,title,runtime_kind,
			execution_owner,lease_epoch,lease_expires_at,started_at)
		VALUES ($1,'cli','lease','claude',$2,2,
			CASE WHEN $3 > 0 THEN now()+make_interval(secs => $3) ELSE NULL END, now()) RETURNING id`,
		connID, owner, int(ttl.Seconds())).Scan(&id)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	return id
}
