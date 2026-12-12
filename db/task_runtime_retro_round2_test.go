package db

import (
	"context"
	"strings"
	"testing"
)

// TestRuntimeRetroLegacyObservationGapNormalized 覆盖历史 JSON：旧版把回退的
// ledger 行号当 event_id 写进 observation_gap；读回仅在内存正则化为 null，
// 冻结 JSONB 字节保持不变。
func TestRuntimeRetroLegacyObservationGapNormalized(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	owner, err := d.CreateUser(User{Username: "retro-legacy-gap-" + uniqueSuffix(), DisplayName: "o", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	taskID, _ := seedRetroTask(t, d, &owner.ID, "paused", true)

	legacyJSON := `[{"event_id": 987654321, "category": "observation_gap", "count": 2}]`
	var reportID int64
	if err := d.QueryRow(`
INSERT INTO task_runtime_retro_reports
    (task_id, owner_id, task_status, evidence_state, evidence_version, evidence_digest, coverage, evidence)
VALUES ($1,$2,'paused','available','runtime-audit-v1','legacy-gap-digest','partial',$3::jsonb)
RETURNING id`, taskID, owner.ID, legacyJSON).Scan(&reportID); err != nil {
		t.Fatal(err)
	}

	rep, err := d.GetTaskRuntimeRetro(ctx, reportID, owner.ID)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if len(rep.Evidence) != 1 {
		t.Fatalf("evidence = %+v", rep.Evidence)
	}
	if rep.Evidence[0].EventID != nil {
		t.Fatalf("legacy observation_gap event_id = %d, want in-memory null", *rep.Evidence[0].EventID)
	}
	if rep.Evidence[0].EvidenceID != TaskAuditRuleObservationGap || rep.Evidence[0].Category != TaskAuditRuleObservationGap {
		t.Fatalf("legacy observation_gap identity = %+v", rep.Evidence[0])
	}

	var stored string
	if err := d.QueryRow(`SELECT evidence::text FROM task_runtime_retro_reports WHERE id=$1`, reportID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, "987654321") || strings.Contains(stored, "evidence_id") {
		t.Fatalf("frozen legacy JSON must be untouched: %s", stored)
	}
}

// TestRuntimeRetroPatchVsOwnershipTransferLockOrder 在受控事务交错下验证：
// 转移归属的事务持有 tasks 行锁时，旧 owner 的 PATCH 不会先于转移生效；提交后
// PATCH 按新 owner 判定为 not_found，旧 owner 更新无效。
func TestRuntimeRetroPatchVsOwnershipTransferLockOrder(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	a, err := d.CreateUser(User{Username: "retro-lock-a-" + uniqueSuffix(), DisplayName: "A", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.CreateUser(User{Username: "retro-lock-b-" + uniqueSuffix(), DisplayName: "B", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, id := range []int64{a.ID, b.ID} {
			_, _ = d.Exec(`DELETE FROM users WHERE id=$1`, id)
		}
	})

	taskID, _ := seedRetroTask(t, d, &a.ID, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 1, TaskAuditCoverageComplete, 41, 1, 2, 2, "w1")
	reportID, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, a.ID)
	if err != nil || !created {
		t.Fatalf("create err=%v created=%v", err, created)
	}

	// 持有 tasks 行排他锁的事务模拟「正在转移归属」。
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var locked int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&locked); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	type patchResult struct {
		outcome string
		err     error
	}
	resCh := make(chan patchResult, 1)
	go func() {
		close(started)
		outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, a.ID, "tool_reliability", "adoption", RuntimeRetroAdoptionAdopted)
		resCh <- patchResult{outcome: outcome, err: err}
	}()
	<-started

	// 转移在持有锁的事务内完成并提交；PATCH 只能看到提交后的新归属。
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET owner_id=$2 WHERE id=$1`, taskID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	res := <-resCh
	if res.err != nil {
		t.Fatalf("old-owner patch error: %v", res.err)
	}
	if res.outcome != RuntimeRetroUpdateNotFound {
		t.Fatalf("old-owner patch outcome=%q, want not_found after transfer", res.outcome)
	}

	var adoption string
	if err := d.QueryRow(`SELECT adoption_state FROM task_runtime_retro_recommendations
		WHERE report_id=$1 AND rec_key='tool_reliability'`, reportID).Scan(&adoption); err != nil {
		t.Fatal(err)
	}
	if adoption != RuntimeRetroAdoptionPending {
		t.Fatalf("recommendation adoption=%q, want untouched pending", adoption)
	}
}

// TestRuntimeRetroAuditCommitInterleavesWithCreate 验证单语句快照：审计事务把
// ledger+state 一起改但未提交时，报告创建只读到完整的旧窗口；提交后再次创建
// 得到完整的新窗口，绝不出现新旧混合。
func TestRuntimeRetroAuditCommitInterleavesWithCreate(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	owner, err := d.CreateUser(User{Username: "retro-interleave-" + uniqueSuffix(), DisplayName: "o", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	taskID, _ := seedRetroTask(t, d, &owner.ID, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 1, TaskAuditCoverageComplete, 41, 100, 105, 6, "w-old")

	r1, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID)
	if err != nil || !created {
		t.Fatalf("first create err=%v created=%v", err, created)
	}

	// 审计端把 ledger+state 一起改写，但暂不提交。
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
UPDATE task_runtime_audit SET count=7, source_event_id=99, window_digest='w-new' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE task_runtime_audit_state SET coverage='partial', window_digest='w-new' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}

	// 交错读取：看到完整旧窗（同快照已存在 → existing）。
	again, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID)
	if err != nil || created || again != r1 {
		t.Fatalf("interleaved create id=%d created=%v err=%v, want existing old snapshot", again, created, err)
	}
	old, err := d.GetTaskRuntimeRetro(ctx, r1, owner.ID)
	if err != nil || old == nil {
		t.Fatal(err)
	}
	if len(old.Evidence) != 1 || old.Evidence[0].Count != 1 || old.WindowDigest != "w-old" || old.Coverage != TaskAuditCoverageComplete {
		t.Fatalf("interleaved read mixed old/new: %+v", old)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 提交后：完整新窗 → 新报告版本。
	r2, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID)
	if err != nil || !created || r2 == r1 {
		t.Fatalf("after commit id=%d created=%v err=%v, want new report", r2, created, err)
	}
	newRep, err := d.GetTaskRuntimeRetro(ctx, r2, owner.ID)
	if err != nil || newRep == nil {
		t.Fatal(err)
	}
	if len(newRep.Evidence) != 1 || newRep.Evidence[0].Count != 7 || newRep.WindowDigest != "w-new" || newRep.Coverage != TaskAuditCoveragePartial {
		t.Fatalf("new snapshot mixed: %+v", newRep)
	}
	if newRep.Evidence[0].EventID == nil || *newRep.Evidence[0].EventID != 99 {
		t.Fatalf("new snapshot event = %+v, want 99", newRep.Evidence[0])
	}
}

// TestRuntimeRetroSnapshotImmutableAcrossAnnotations 裁决：快照不可变由应用边界
// 保证（无 DB UPDATE 触发器）；标注前后证据、摘要、窗口逐字节不变。
func TestRuntimeRetroSnapshotImmutableAcrossAnnotations(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 2, TaskAuditCoverageComplete, 41, 10, 20, 5, "w-immutable")
	reportID, _, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil {
		t.Fatal(err)
	}

	type frozen struct {
		Evidence        string
		Digest          string
		WindowMin       int64
		WindowMax       int64
		WindowSize      int
		WindowDigest    string
		Coverage        string
		EvidenceVersion string
	}
	readFrozen := func() frozen {
		t.Helper()
		var f frozen
		if err := d.QueryRow(`
SELECT evidence::text, evidence_digest, window_min_id, window_max_id, window_size, window_digest, coverage, evidence_version
FROM task_runtime_retro_reports WHERE id=$1`, reportID).Scan(
			&f.Evidence, &f.Digest, &f.WindowMin, &f.WindowMax, &f.WindowSize, &f.WindowDigest, &f.Coverage, &f.EvidenceVersion); err != nil {
			t.Fatal(err)
		}
		return f
	}
	before := readFrozen()

	for _, step := range []struct {
		field, value string
	}{
		{"adoption", RuntimeRetroAdoptionAdopted},
		{"verification", RuntimeRetroVerificationVerified},
		{"adoption", RuntimeRetroAdoptionRejected},
	} {
		if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, "tool_reliability", step.field, step.value); err != nil || outcome != RuntimeRetroUpdateUpdated {
			t.Fatalf("annotate %s=%s outcome=%q err=%v", step.field, step.value, outcome, err)
		}
	}

	after := readFrozen()
	if before != after {
		t.Fatalf("snapshot mutated by annotations:\nbefore=%+v\nafter=%+v", before, after)
	}
	var adopt, verify string
	if err := d.QueryRow(`SELECT adoption_state, verification_state FROM task_runtime_retro_recommendations
		WHERE report_id=$1 AND rec_key='tool_reliability'`, reportID).Scan(&adopt, &verify); err != nil {
		t.Fatal(err)
	}
	if adopt != RuntimeRetroAdoptionRejected || verify != RuntimeRetroVerificationUnverified {
		t.Fatalf("annotation states = %s/%s, want rejected/unverified", adopt, verify)
	}
}

// TestRuntimeRetroOldSchemaMigrationOwnerScope 用旧版正常 DDL 建表后重放当前
// schema：旧 (task_id, evidence_digest) 唯一键被替换为 (owner_id, task_id,
// evidence_digest)。旧约束天然比新约束更严，旧库数据全部满足新约束，因此无需
// 删除或清洗真实重复数据；迁移与重放均幂等。
func TestRuntimeRetroOldSchemaMigrationOwnerScope(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	schema := "retro_mig_" + uniqueSuffix()
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	// 旧版（6A 首版）正常 DDL：无窗口列，唯一键为 (task_id, evidence_digest)。
	if _, err := tx.ExecContext(ctx, `
CREATE TABLE task_runtime_retro_reports (
    id               BIGSERIAL PRIMARY KEY,
    task_id          BIGINT NOT NULL,
    owner_id         BIGINT NOT NULL,
    task_status      TEXT NOT NULL,
    evidence_state   TEXT NOT NULL,
    evidence_version TEXT NOT NULL,
    evidence_digest  TEXT NOT NULL,
    coverage         TEXT NOT NULL DEFAULT 'unknown',
    evidence         JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, evidence_digest)
)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO task_runtime_retro_reports(task_id,owner_id,task_status,evidence_state,evidence_version,evidence_digest)
VALUES (1,1,'paused','insufficient','','d1')`); err != nil {
		t.Fatal(err)
	}
	// 期望失败的语句必须用 SAVEPOINT 隔离，否则会中止整个事务。
	expectReject := func(query string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, "SAVEPOINT retro_expect"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, query); err == nil {
			t.Fatal("expected unique violation, got success")
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT retro_expect"); err != nil {
			t.Fatal(err)
		}
	}
	// 旧约束下不同 owner 不能写同 (task, digest)。
	expectReject(`
INSERT INTO task_runtime_retro_reports(task_id,owner_id,task_status,evidence_state,evidence_version,evidence_digest)
VALUES (1,2,'paused','insufficient','','d1')`)

	// 应用当前 schema 两次（迁移 + 幂等重放）。
	for i := 0; i < 2; i++ {
		if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
			t.Fatalf("apply schema pass %d: %v", i+1, err)
		}
	}

	var oldConstraint int
	if err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM pg_constraint
WHERE conrelid = $1::regclass AND conname = 'task_runtime_retro_reports_task_id_evidence_digest_key'`,
		schema+".task_runtime_retro_reports").Scan(&oldConstraint); err != nil {
		t.Fatal(err)
	}
	if oldConstraint != 0 {
		t.Fatal("old (task_id, evidence_digest) constraint must be dropped")
	}
	var newIndex int
	if err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM pg_indexes
WHERE schemaname=$1 AND indexname='uq_task_runtime_retro_reports_owner_snapshot'`, schema).Scan(&newIndex); err != nil {
		t.Fatal(err)
	}
	if newIndex != 1 {
		t.Fatal("owner-scoped unique index must exist after migration")
	}
	// 旧数据保留且满足新约束（无需清洗）。
	var kept int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM task_runtime_retro_reports`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("old row count=%d after migration, want 1", kept)
	}
	// 新约束允许 B 写同快照。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO task_runtime_retro_reports(task_id,owner_id,task_status,evidence_state,evidence_version,evidence_digest)
VALUES (1,2,'paused','insufficient','','d1')`); err != nil {
		t.Fatalf("owner-scoped uniqueness must allow second owner: %v", err)
	}
	// 同 owner 重复仍被拒绝。
	expectReject(`
INSERT INTO task_runtime_retro_reports(task_id,owner_id,task_status,evidence_state,evidence_version,evidence_digest)
VALUES (1,2,'paused','insufficient','','d1')`)
	// 窗口列已补齐。
	var winCols int
	if err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM information_schema.columns
WHERE table_schema=$1 AND table_name='task_runtime_retro_reports'
  AND column_name IN ('window_min_id','window_max_id','window_size','window_digest')`, schema).Scan(&winCols); err != nil {
		t.Fatal(err)
	}
	if winCols != 4 {
		t.Fatalf("window columns=%d, want 4", winCols)
	}
}
