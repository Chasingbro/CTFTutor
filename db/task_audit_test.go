package db

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// seedAuditTask 建一条最小 exploration + task，作为审计持久化用例的归属。
func seedAuditTask(t *testing.T, d *DB, ownerID *int64) (expID, taskID int64) {
	t.Helper()
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('audit test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,owner_id)
		VALUES($1,'audit','audit',$2,$3) RETURNING id`,
		"audit-"+uniqueSuffix(), expID, ownerID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM activity WHERE exploration_id=$1`, expID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return expID, taskID
}

func insertAuditRow(t *testing.T, d *DB, expID, id int64, kind string, isErr bool, summary string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO activity(id, exploration_id, kind, is_error, summary)
		VALUES($1,$2,$3,$4,$5)`, id, expID, kind, isErr, summary); err != nil {
		t.Fatal(err)
	}
}

func auditEntry(taskID, minID, maxID int64, digest string, count int) TaskRuntimeAuditEntry {
	return TaskRuntimeAuditEntry{
		TaskID:        taskID,
		EvidenceID:    TaskAuditRuleToolFailure,
		RuleVersion:   TaskAuditRuleVersion,
		RuleID:        TaskAuditRuleToolFailure,
		Reason:        TaskAuditReasonToolError,
		Count:         count,
		Coverage:      TaskAuditCoverageComplete,
		SourceEventID: maxID,
		WindowMinID:   minID,
		WindowMaxID:   maxID,
		WindowSize:    100,
		WindowDigest:  digest,
	}
}

func TestTaskAuditReserveModelCallIsAtomicAndCapped(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()

	for i := 1; i <= TaskAuditMaxModelCalls; i++ {
		used, ok, err := d.TaskAuditReserveModelCall(ctx, taskID, TaskAuditMaxModelCalls)
		if err != nil {
			t.Fatalf("reserve #%d: %v", i, err)
		}
		if !ok || used != i {
			t.Fatalf("reserve #%d = used %d ok %v, want used %d ok true", i, used, ok, i)
		}
	}
	used, ok, err := d.TaskAuditReserveModelCall(ctx, taskID, TaskAuditMaxModelCalls)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("reserve beyond cap must fail, got used %d", used)
	}
	_, state, err := d.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if state.ModelCallsUsed != TaskAuditMaxModelCalls {
		t.Fatalf("persisted model calls = %d, want %d", state.ModelCallsUsed, TaskAuditMaxModelCalls)
	}
}

func TestTaskAuditCommitSnapshotIsIdempotentAndOverwrites(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()
	gen, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	st := TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete, WindowMinID: 10, WindowMaxID: 12, WindowSize: 100, WindowDigest: "d1"}

	res, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen, []TaskRuntimeAuditEntry{auditEntry(taskID, 10, 12, "d1", 2)}, st)
	if err != nil || !res.Changed {
		t.Fatalf("first commit changed=%v err=%v, want true", res.Changed, err)
	}
	res, err = d.TaskAuditCommitSnapshot(ctx, taskID, gen, []TaskRuntimeAuditEntry{auditEntry(taskID, 10, 12, "d1", 2)}, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("identical snapshot must not report a change")
	}
	// 快照计数下降必须覆盖（不能跨窗口累加）。
	res, err = d.TaskAuditCommitSnapshot(ctx, taskID, gen, []TaskRuntimeAuditEntry{auditEntry(taskID, 11, 12, "d2", 1)}, st)
	if err != nil || !res.Changed {
		t.Fatalf("shrunk snapshot changed=%v err=%v, want true", res.Changed, err)
	}
	entries, _, err := d.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Count != 1 || entries[0].WindowDigest != "d2" {
		t.Fatalf("snapshot must overwrite, got %+v", entries)
	}
}

func TestTaskAuditCommitSnapshotIsAtomicAndDropsStaleRules(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()
	gen, _, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	st := TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete}
	perm := TaskRuntimeAuditEntry{
		TaskID: taskID, EvidenceID: TaskAuditRulePermissionBlock, RuleVersion: TaskAuditRuleVersion,
		RuleID: TaskAuditRulePermissionBlock, Reason: TaskAuditReasonPlatformBlock, Count: 1,
		Coverage: TaskAuditCoverageComplete, SourceEventID: 5, WindowMinID: 5, WindowMaxID: 5, WindowSize: 10, WindowDigest: "x",
	}
	if _, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen, []TaskRuntimeAuditEntry{perm}, st); err != nil {
		t.Fatal(err)
	}
	// 新快照只剩工具失败：权限拦截行应被删除，ledger 始终代表最新快照。
	if _, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen, []TaskRuntimeAuditEntry{auditEntry(taskID, 6, 6, "y", 1)}, st); err != nil {
		t.Fatal(err)
	}
	entries, _, err := d.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].RuleID != TaskAuditRuleToolFailure {
		t.Fatalf("stale rule not dropped: %+v", entries)
	}
}

func TestTaskAuditCommitFencing(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()

	gen1, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok {
		t.Fatalf("claim1 ok=%v err=%v", ok, err)
	}
	if _, err := d.Exec(`UPDATE task_runtime_audit_state SET last_processed_at=now()-interval '2 minutes' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	gen2, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok || gen2 <= gen1 {
		t.Fatalf("claim2 gen=%d ok=%v err=%v, want > %d", gen2, ok, err, gen1)
	}
	st := TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete}
	_, err = d.TaskAuditCommitSnapshot(ctx, taskID, gen1, []TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "z", 1)}, st)
	if !errors.Is(err, ErrTaskAuditFenced) {
		t.Fatalf("stale generation commit err=%v, want fenced", err)
	}
	entries, _, _ := d.TaskRuntimeAudit(ctx, taskID)
	if len(entries) != 0 {
		t.Fatalf("fenced commit must write nothing, got %d entries", len(entries))
	}
	if _, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen2, []TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "z", 1)}, st); err != nil {
		t.Fatalf("current generation commit: %v", err)
	}
}

func TestTaskAuditClaimHonorsCooldown(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()

	if _, ok, err := d.TaskAuditClaim(ctx, taskID, time.Minute); err != nil || !ok {
		t.Fatalf("first claim ok=%v err=%v", ok, err)
	}
	if _, ok, err := d.TaskAuditClaim(ctx, taskID, time.Minute); err != nil || ok {
		t.Fatalf("claim inside cooldown ok=%v err=%v, want false", ok, err)
	}
	if _, err := d.Exec(`UPDATE task_runtime_audit_state
		SET last_processed_at = now() - interval '2 minutes' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.TaskAuditClaim(ctx, taskID, time.Minute); err != nil || !ok {
		t.Fatalf("claim after cooldown ok=%v err=%v", ok, err)
	}
}

func TestTaskAuditScanWindowBoundedLookback(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	expID, _ := seedAuditTask(t, d, nil)
	ctx := context.Background()
	base := int64(9_000_000_000) + time.Now().UnixNano()%900_000_000
	insertAuditRow(t, d, expID, base+1, "tool_result", true, "Command timed out")
	insertAuditRow(t, d, expID, base+2, "tool_use", false, "")
	insertAuditRow(t, d, expID, base+3, "result", true, "boom")

	win, err := d.TaskAuditScanWindow(ctx, expID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if win.Total != 3 || !win.Truncated {
		t.Fatalf("total=%d truncated=%v, want 3 true", win.Total, win.Truncated)
	}
	if len(win.Rows) != 2 || win.Rows[0].ID != base+2 || win.Rows[1].ID != base+3 {
		t.Fatalf("window rows = %+v, want newest two ascending", win.Rows)
	}
	if win.MinID != base+2 || win.MaxID != base+3 || win.Digest != auditWindowDigest([]int64{base + 2, base + 3}) {
		t.Fatalf("window bounds/digest = %d..%d %q", win.MinID, win.MaxID, win.Digest)
	}
}

func TestTaskAuditCandidatesFairnessAndTerminalSkip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	// never：从未扫描；old：10 分钟前；recent：5 分钟前（均超出 60s 冷却）。
	mk := func(status string, lastAgo time.Duration, setLast bool) (taskID, expID int64) {
		expID, taskID = seedAuditTask(t, d, nil)
		base := int64(8_000_000_000) + time.Now().UnixNano()%800_000_000 + taskID
		insertAuditRow(t, d, expID, base, "tool_use", false, "")
		if _, err := d.Exec(`INSERT INTO task_runtime_audit_state
			(task_id, last_processed_at, coverage, window_digest, task_status, rule_version)
			VALUES($1,$2,'complete',$3,$4,$5)`, taskID,
			func() any {
				if !setLast {
					return nil
				}
				return time.Now().Add(-lastAgo)
			}(), auditWindowDigest([]int64{base}), status, TaskAuditRuleVersion); err != nil {
			t.Fatal(err)
		}
		if status != "" {
			if _, err := d.Exec(`UPDATE tasks SET status=$2 WHERE id=$1`, taskID, status); err != nil {
				t.Fatal(err)
			}
		}
		return taskID, expID
	}

	neverA, _ := mk("running", 0, false)
	oldB, _ := mk("running", 10*time.Minute, true)
	recentC, _ := mk("running", 5*time.Minute, true)

	// 已完成且窗口 digest 未变 → 排除；digest 变化 → 保留。
	doneSame, _ := mk("done", 10*time.Minute, true)
	doneChanged, _ := mk("done", 10*time.Minute, true)
	if _, err := d.Exec(`UPDATE task_runtime_audit_state SET window_digest='stale' WHERE task_id=$1`, doneChanged); err != nil {
		t.Fatal(err)
	}

	got, err := d.ListTaskAuditCandidates(ctx, time.Minute, 200, 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]int{}
	for i, c := range got {
		seen[c.TaskID] = i
	}
	for _, id := range []int64{neverA, oldB, recentC, doneChanged} {
		if _, ok := seen[id]; !ok {
			t.Fatalf("task %d missing from candidates %v", id, seen)
		}
	}
	if _, ok := seen[doneSame]; ok {
		t.Fatalf("done+unchanged task %d must be excluded", doneSame)
	}
	if !(seen[neverA] < seen[oldB] && seen[oldB] < seen[recentC]) {
		t.Fatalf("fairness order wrong: never=%d old=%d recent=%d", seen[neverA], seen[oldB], seen[recentC])
	}
}

func TestTaskAuditScanWindowTruncatesSummary(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	expID, _ := seedAuditTask(t, d, nil)
	base := int64(8_900_000_000) + time.Now().UnixNano()%800_000_000
	long := strings.Repeat("A", 5000)
	insertAuditRow(t, d, expID, base, "tool_result", true, long)

	win, err := d.TaskAuditScanWindow(context.Background(), expID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(win.Rows) != 1 || len(win.Rows[0].Summary) != taskAuditSummaryMaxRunes {
		t.Fatalf("summary not bounded: rows=%d len=%d", len(win.Rows), func() int {
			if len(win.Rows) == 0 {
				return -1
			}
			return len(win.Rows[0].Summary)
		}())
	}
}

func TestTaskAuditScanWindowObservedLowerBound(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	expID, _ := seedAuditTask(t, d, nil)
	base := int64(8_800_000_000) + time.Now().UnixNano()%800_000_000
	for i := int64(0); i < 5; i++ {
		insertAuditRow(t, d, expID, base+i, "tool_use", false, "")
	}

	win, err := d.TaskAuditScanWindow(context.Background(), expID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !win.Truncated || win.Total != 3 || len(win.Rows) != 2 {
		t.Fatalf("truncated=%v total=%d rows=%d, want true/3(window+1)/2 (not full count 5)",
			win.Truncated, win.Total, len(win.Rows))
	}
}

// TestTaskAuditCandidateSingleSignalReincludes 逐一改动单一信号（暂停/规则版本/
// 覆盖/状态），确认终态任务各信号都能独立触发重新纳入（表驱动，最小变量）。
func TestTaskAuditCandidateSingleSignalReincludes(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	cases := []struct {
		name   string
		mutate func(taskID int64, base int64) error
	}{
		{"paused", func(taskID, _ int64) error {
			_, err := d.Exec(`UPDATE tasks SET paused=true WHERE id=$1`, taskID)
			return err
		}},
		{"rule_version", func(taskID, _ int64) error {
			_, err := d.Exec(`UPDATE task_runtime_audit_state SET rule_version='runtime-audit-v0' WHERE task_id=$1`, taskID)
			return err
		}},
		{"coverage", func(taskID, _ int64) error {
			_, err := d.Exec(`UPDATE task_runtime_audit_state SET coverage='partial' WHERE task_id=$1`, taskID)
			return err
		}},
		{"status", func(taskID, _ int64) error {
			_, err := d.Exec(`UPDATE tasks SET status='failed' WHERE id=$1`, taskID)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expID, taskID := seedAuditTask(t, d, nil)
			base := int64(8_600_000_000) + time.Now().UnixNano()%800_000_000 + int64(len(tc.name))*1000
			insertAuditRow(t, d, expID, base, "tool_use", false, "")
			if _, err := d.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, taskID); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Exec(`INSERT INTO task_runtime_audit_state
				(task_id, last_processed_at, coverage, window_digest, task_status, rule_version)
				VALUES($1, now()-interval '10 minutes', 'complete', $2, 'done', $3)`,
				taskID, auditWindowDigest([]int64{base}), TaskAuditRuleVersion); err != nil {
				t.Fatal(err)
			}
			has := func() bool {
				got, err := d.ListTaskAuditCandidates(ctx, time.Minute, 200, 500)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range got {
					if c.TaskID == taskID {
						return true
					}
				}
				return false
			}
			if has() {
				t.Fatal("baseline matching snapshot must be excluded")
			}
			if err := tc.mutate(taskID, base); err != nil {
				t.Fatal(err)
			}
			if !has() {
				t.Fatalf("%s change must re-include the task", tc.name)
			}
		})
	}
}

func TestTaskAuditCommitRejectsSoftDeletedTask(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()
	gen, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if _, err := d.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	_, err = d.TaskAuditCommitSnapshot(ctx, taskID, gen,
		[]TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "z", 1)},
		TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete})
	if !errors.Is(err, ErrTaskAuditTaskGone) {
		t.Fatalf("commit after soft delete err=%v, want ErrTaskAuditTaskGone", err)
	}
	entries, _, _ := d.TaskRuntimeAudit(ctx, taskID)
	if len(entries) != 0 {
		t.Fatalf("soft-deleted task must not publish evidence, got %d", len(entries))
	}
}

func TestTaskAuditAuthorizedReadConsistencyAndPermission(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()
	ownerA, err := d.CreateUser(User{Username: "audit-auth-a-" + uniqueSuffix(), DisplayName: "a", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	ownerB, err := d.CreateUser(User{Username: "audit-auth-b-" + uniqueSuffix(), DisplayName: "b", PassHash: "x", Role: RoleCoach})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM users WHERE id=ANY($1)`, []int64{ownerA.ID, ownerB.ID})
	})

	_, taskID := seedAuditTask(t, d, &ownerA.ID)
	gen, _, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen,
		[]TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "z", 1)},
		TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete}); err != nil {
		t.Fatal(err)
	}

	if entries, _, found, err := d.TaskRuntimeAuditAuthorized(ctx, taskID, ownerA.ID); err != nil || !found || len(entries) != 1 {
		t.Fatalf("owner A read found=%v entries=%d err=%v", found, len(entries), err)
	}
	if _, _, found, err := d.TaskRuntimeAuditAuthorized(ctx, taskID, ownerB.ID); err != nil || found {
		t.Fatalf("owner B must not read A's task: found=%v err=%v", found, err)
	}
	// 换主：旧 owner 立即不可读，新 owner 可读同一份一致快照。
	if err := d.SetTaskOwner(taskID, ownerB.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, found, _ := d.TaskRuntimeAuditAuthorized(ctx, taskID, ownerA.ID); found {
		t.Fatal("old owner must lose access after ownership change")
	}
	if _, _, found, _ := d.TaskRuntimeAuditAuthorized(ctx, taskID, ownerB.ID); !found {
		t.Fatal("new owner must gain access")
	}
	// 软删除：任何 owner 都读不到。
	if _, err := d.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, _, found, _ := d.TaskRuntimeAuditAuthorized(ctx, taskID, ownerB.ID); found {
		t.Fatal("soft-deleted task must not be readable")
	}
}

func TestTaskAuditClaimConcurrentOnlyOne(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)
	ctx := context.Background()

	var wins atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok, err := d.TaskAuditClaim(ctx, taskID, time.Minute); err == nil && ok {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent claims succeeded %d times, want exactly 1", wins.Load())
	}
}

// TestTaskAuditAuthorizedReadInterleavedConsistentSnapshot 用受控双事务实际交错：
// 在授权读通过 owner 校验之后、读取 state/ledger 之前，另一事务原子提交新旧两份
// 账本/状态。授权读必须看到一致的旧快照（不得混读），随后新读看到一致的新快照。
func TestTaskAuditAuthorizedReadInterleavedConsistentSnapshot(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()
	owner, err := d.CreateUser(User{Username: "audit-interleave-" + uniqueSuffix(), DisplayName: "o", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	_, taskID := seedAuditTask(t, d, &owner.ID)

	gen, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if _, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen,
		[]TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "d1", 1)},
		TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete}); err != nil {
		t.Fatal(err)
	}

	// 受控并发提交：账本与 state 在同一事务里原子替换为新代。
	commitNewGeneration := func() {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_runtime_audit SET count=9, coverage='partial', window_digest='d2' WHERE task_id=$1`, taskID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_runtime_audit_state SET coverage='partial', window_digest='d2' WHERE task_id=$1`, taskID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	entries, state, found, err := d.taskRuntimeAuditAuthorized(ctx, taskID, owner.ID, commitNewGeneration)
	if err != nil || !found {
		t.Fatalf("authorized read found=%v err=%v", found, err)
	}
	// 交错提交发生在读取中：必须整体看到旧快照，不能 count 新而 coverage 旧。
	if len(entries) != 1 || entries[0].Count != 1 || state.Coverage != TaskAuditCoverageComplete {
		t.Fatalf("mixed read: entries=%+v state=%+v", entries, state)
	}

	// 紧随其后的新读看到原子提交后的整体新快照。
	entries, state, found, err = d.TaskRuntimeAuditAuthorized(ctx, taskID, owner.ID)
	if err != nil || !found {
		t.Fatalf("fresh authorized read found=%v err=%v", found, err)
	}
	if len(entries) != 1 || entries[0].Count != 9 || state.Coverage != TaskAuditCoveragePartial {
		t.Fatalf("new generation not visible atomically: entries=%+v state=%+v", entries, state)
	}
}

// waitForBlockedLock 等待出现至少一个未授予的锁（隔离库内只有本用例制造等待）。
// 用条件轮询而不是固定 sleep；超时即失败。
func waitForBlockedLock(t *testing.T, d *DB) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("audit commit did not block on the task row lock")
}

// TestTaskAuditCommitWaitsForTaskRowLockAndDoesNotOvertakeArchive 用合成行模拟归档
// 冷存事务的锁序：归档先 FOR UPDATE 锁住任务行，审计提交的 FOR SHARE 必须等待；
// 归档在同一事务内按 db/task_archives_restore.go:121-126 的同一活跃谓词软删除
// (archived_at/deleted_at=now()) 并提交后，审计不得越过发布任何证据。
// 局限：这里只验证数据库谓词与行锁序，不运行真实归档服务/任务调度。
func TestTaskAuditCommitWaitsForTaskRowLockAndDoesNotOvertakeArchive(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()
	_, taskID := seedAuditTask(t, d, nil)
	gen, ok, err := d.TaskAuditClaim(ctx, taskID, 0)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}

	archiveTx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archiveTx.Rollback() }()
	// 与 db/task_archives_restore.go:45-48 相同：归档先获得任务行锁。
	var locked int64
	if err := archiveTx.QueryRowContext(ctx,
		`SELECT id FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, taskID).Scan(&locked); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := d.TaskAuditCommitSnapshot(ctx, taskID, gen,
			[]TaskRuntimeAuditEntry{auditEntry(taskID, 1, 1, "z", 1)},
			TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageComplete})
		done <- err
	}()
	<-started
	waitForBlockedLock(t, d)

	// 归档路径同一活跃谓词：软删除并提交。
	if _, err := archiveTx.ExecContext(ctx,
		`UPDATE tasks SET archived_at=now(), deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if err := archiveTx.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := <-done; !errors.Is(err, ErrTaskAuditTaskGone) {
		t.Fatalf("audit commit err=%v, want ErrTaskAuditTaskGone (must not overtake archive)", err)
	}
	entries, _, _ := d.TaskRuntimeAudit(ctx, taskID)
	if len(entries) != 0 {
		t.Fatalf("audit must not publish evidence after archive retired the task, got %d", len(entries))
	}
}

func TestTaskRuntimeAuditReadDefaultsToUnknown(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	_, taskID := seedAuditTask(t, d, nil)

	entries, state, err := d.TaskRuntimeAudit(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("want empty entries, got %d", len(entries))
	}
	if state.TaskID != taskID || state.Coverage != TaskAuditCoverageUnknown {
		t.Fatalf("state = %+v, want task %d coverage unknown", state, taskID)
	}
}
