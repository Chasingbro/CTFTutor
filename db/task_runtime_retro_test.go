package db

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// seedRetroTask 建一条最小 exploration + task，并设置状态/暂停与归属。
func seedRetroTask(t *testing.T, d *DB, ownerID *int64, status string, paused bool) (taskID, expID int64) {
	t.Helper()
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,owner_id,status,paused)
		VALUES($1,'retro','retro',$2,$3,$4,$5) RETURNING id`,
		"retro-"+uniqueSuffix(), expID, ownerID, status, paused).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return taskID, expID
}

// seedRetroEvidence 直接写审计 ledger（不依赖审计实现内部 helper，避免并发改动耦合）。
// 同时把 state 元数据写成与当前任务一致，模拟一次正常的审计快照。
func seedRetroEvidence(t *testing.T, d *DB, taskID int64, ruleID, evidenceID string, count int, coverage string) {
	t.Helper()
	if _, err := d.Exec(`
INSERT INTO task_runtime_audit
    (task_id, evidence_id, rule_version, rule_id, reason, count, coverage, source_event_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (task_id, evidence_id) DO UPDATE SET
    reason          = EXCLUDED.reason,
    count           = EXCLUDED.count,
    coverage        = EXCLUDED.coverage,
    source_event_id = EXCLUDED.source_event_id`,
		taskID, evidenceID, TaskAuditRuleVersion, ruleID, TaskAuditReasonToolError, count, coverage, int64(count)+100); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}
	if _, err := d.Exec(`
INSERT INTO task_runtime_audit_state(task_id, coverage, task_status, task_paused, rule_version)
SELECT id, $2, status, paused, $3 FROM tasks WHERE id=$1
ON CONFLICT (task_id) DO UPDATE SET
    coverage=EXCLUDED.coverage, task_status=EXCLUDED.task_status,
    task_paused=EXCLUDED.task_paused, rule_version=EXCLUDED.rule_version`,
		taskID, coverage, TaskAuditRuleVersion); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func countRetroReports(t *testing.T, d *DB, taskID int64) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM task_runtime_retro_reports WHERE task_id=$1`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRuntimeRetroCreateIdempotentAndVersioned(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 2, TaskAuditCoverageComplete)
	ctx := context.Background()

	first, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("first create id=%d created=%v err=%v", first, created, err)
	}
	again, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || created || again != first {
		t.Fatalf("second create id=%d created=%v err=%v, want id=%d existing", again, created, err, first)
	}
	if n := countRetroReports(t, d, taskID); n != 1 {
		t.Fatalf("reports=%d, want 1", n)
	}

	old, err := d.GetTaskRuntimeRetro(ctx, first, 1)
	if err != nil || old == nil {
		t.Fatalf("get first err=%v", err)
	}
	if old.EvidenceState != RuntimeRetroEvidenceAvailable || len(old.Evidence) != 1 || old.Evidence[0].Count != 2 {
		t.Fatalf("first snapshot = %+v", old)
	}
	if len(old.Recommendations) != 1 || old.Recommendations[0].Key != "tool_reliability" {
		t.Fatalf("recommendations = %+v", old.Recommendations)
	}

	// 证据变化 → 新摘要 → 新版本报告；旧报告不被改写。
	seedRetroEvidence(t, d, taskID, TaskAuditRuleRunInterrupted, "run_interrupted:9", 1, TaskAuditCoverageComplete)
	next, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created || next == first {
		t.Fatalf("changed snapshot id=%d created=%v err=%v, want new report", next, created, err)
	}
	oldAfter, err := d.GetTaskRuntimeRetro(ctx, first, 1)
	if err != nil || oldAfter == nil {
		t.Fatal(err)
	}
	if len(oldAfter.Evidence) != 1 || oldAfter.Evidence[0].Category != TaskAuditRuleToolFailure {
		t.Fatalf("first snapshot must be immutable, got %+v", oldAfter.Evidence)
	}
}

func TestRuntimeRetroConcurrentCreateSameReport(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "done", false)
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 1, TaskAuditCoverageComplete)

	const n = 8
	var wg sync.WaitGroup
	ids := make([]int64, n)
	errs := make([]error, n)
	created := make([]bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], created[i], errs[i] = d.CreateTaskRuntimeRetro(context.Background(), taskID, 1)
		}(i)
	}
	wg.Wait()

	creates := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent create %d: %v", i, err)
		}
		if created[i] {
			creates++
		}
		if ids[i] != ids[0] {
			t.Fatalf("concurrent ids diverge: %v", ids)
		}
	}
	if creates != 1 {
		t.Fatalf("created count=%d, want exactly 1", creates)
	}
	if got := countRetroReports(t, d, taskID); got != 1 {
		t.Fatalf("reports=%d, want 1", got)
	}
}

func TestRuntimeRetroRejectsIneligibleAndResume(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	runningID, _ := seedRetroTask(t, d, nil, "running", false)
	if _, _, err := d.CreateTaskRuntimeRetro(ctx, runningID, 1); !errors.Is(err, ErrRuntimeRetroIneligible) {
		t.Fatalf("running task err=%v, want ineligible", err)
	}
	if n := countRetroReports(t, d, runningID); n != 0 {
		t.Fatalf("ineligible must not write reports, got %d", n)
	}

	pausedID, _ := seedRetroTask(t, d, nil, "paused", true)
	if _, created, err := d.CreateTaskRuntimeRetro(ctx, pausedID, 1); err != nil || !created {
		t.Fatalf("paused create err=%v created=%v", err, created)
	}
	if _, err := d.Exec(`UPDATE tasks SET status='running', paused=false WHERE id=$1`, pausedID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.CreateTaskRuntimeRetro(ctx, pausedID, 1); !errors.Is(err, ErrRuntimeRetroIneligible) {
		t.Fatalf("resumed task err=%v, want ineligible", err)
	}
	if n := countRetroReports(t, d, pausedID); n != 1 {
		t.Fatalf("resume must not add reports, got %d", n)
	}
}

func TestRuntimeRetroOwnerAndDeletedIsolation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	owner, err := d.CreateUser(User{Username: "retro-owner-" + uniqueSuffix(), DisplayName: "o", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })

	taskID, _ := seedRetroTask(t, d, &owner.ID, "paused", true)
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 1, TaskAuditCoverageComplete)

	// 非属主提交/读取一律不可见。
	if _, _, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID+1); !errors.Is(err, ErrRuntimeRetroNotFound) {
		t.Fatalf("cross-user create err=%v, want not found", err)
	}
	reportID, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID)
	if err != nil || !created {
		t.Fatalf("owner create err=%v created=%v", err, created)
	}
	if got, _ := d.GetTaskRuntimeRetro(ctx, reportID, owner.ID+1); got != nil {
		t.Fatal("cross-user report must be hidden")
	}
	if list, _ := d.ListTaskRuntimeRetros(ctx, owner.ID+1); len(list) != 0 {
		t.Fatalf("cross-user list len=%d, want 0", len(list))
	}
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, owner.ID+1, "tool_reliability", "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateNotFound {
		t.Fatalf("cross-user patch outcome=%q err=%v", outcome, err)
	}

	// 任务软删后：创建/读取/列表都不再暴露。
	if _, err := d.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.CreateTaskRuntimeRetro(ctx, taskID, owner.ID); !errors.Is(err, ErrRuntimeRetroNotFound) {
		t.Fatalf("deleted create err=%v, want not found", err)
	}
	if got, _ := d.GetTaskRuntimeRetro(ctx, reportID, owner.ID); got != nil {
		t.Fatal("deleted task report must be hidden")
	}
	if list, _ := d.ListTaskRuntimeRetros(ctx, owner.ID); len(list) != 0 {
		t.Fatalf("deleted task list len=%d, want 0", len(list))
	}
}

func TestRuntimeRetroInsufficientEvidence(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "failed", false)
	ctx := context.Background()

	reportID, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("create err=%v created=%v", err, created)
	}
	rep, err := d.GetTaskRuntimeRetro(ctx, reportID, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if rep.EvidenceState != RuntimeRetroEvidenceInsufficient || len(rep.Evidence) != 0 {
		t.Fatalf("evidence=%+v state=%q, want insufficient/empty", rep.Evidence, rep.EvidenceState)
	}
	// 缺证据时规则版本保持未知（空），不得冒充已观察到某个规则版本。
	if rep.EvidenceVersion != "" {
		t.Fatalf("insufficient evidence_version=%q, want empty (unknown)", rep.EvidenceVersion)
	}
	if len(rep.Recommendations) != 0 {
		t.Fatalf("no evidence must not produce recommendations, got %+v", rep.Recommendations)
	}
}

func TestRuntimeRetroPartialCoverageRecommendation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	// ledger 未落 observation_gap 行，仅覆盖状态为 partial，也必须显式标注覆盖缺口。
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 1, TaskAuditCoveragePartial)
	if _, err := d.Exec(`INSERT INTO task_runtime_audit_state(task_id, coverage) VALUES($1,'partial')
		ON CONFLICT (task_id) DO UPDATE SET coverage='partial'`, taskID); err != nil {
		t.Fatal(err)
	}
	reportID, created, err := d.CreateTaskRuntimeRetro(context.Background(), taskID, 1)
	if err != nil || !created {
		t.Fatalf("create err=%v created=%v", err, created)
	}
	rep, err := d.GetTaskRuntimeRetro(context.Background(), reportID, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if rep.Coverage != TaskAuditCoveragePartial {
		t.Fatalf("coverage=%q, want partial", rep.Coverage)
	}
	found := false
	for _, rec := range rep.Recommendations {
		if rec.Key == "evidence_coverage" {
			found = true
		}
	}
	if !found {
		t.Fatalf("partial coverage must surface evidence_coverage recommendation, got %+v", rep.Recommendations)
	}
}

func TestRuntimeRetroRecommendationStateMachine(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 1, TaskAuditCoverageComplete)
	ctx := context.Background()
	reportID, _, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil {
		t.Fatal(err)
	}
	key := "tool_reliability"

	// 未采纳直接验证 → conflict，且不落库。
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, key, "verification", RuntimeRetroVerificationVerified); err != nil || outcome != RuntimeRetroUpdateConflict {
		t.Fatalf("verify-before-adopt outcome=%q err=%v", outcome, err)
	}
	// 采纳后可验证。
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, key, "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateUpdated {
		t.Fatalf("adopt outcome=%q err=%v", outcome, err)
	}
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, key, "verification", RuntimeRetroVerificationVerified); err != nil || outcome != RuntimeRetroUpdateUpdated {
		t.Fatalf("verify outcome=%q err=%v", outcome, err)
	}
	// 取消采纳 → 验证重置。
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, key, "adoption", RuntimeRetroAdoptionRejected); err != nil || outcome != RuntimeRetroUpdateUpdated {
		t.Fatalf("unadopt outcome=%q err=%v", outcome, err)
	}
	rep, err := d.GetTaskRuntimeRetro(ctx, reportID, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if got := rep.Recommendations[0]; got.AdoptionState != RuntimeRetroAdoptionRejected || got.VerificationState != RuntimeRetroVerificationUnverified {
		t.Fatalf("after unadopt = %+v, want rejected/unverified", got)
	}
	// 再次验证被拒绝。
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, key, "verification", RuntimeRetroVerificationVerified); err != nil || outcome != RuntimeRetroUpdateConflict {
		t.Fatalf("verify-after-reject outcome=%q err=%v", outcome, err)
	}
	// 未知建议键 → not_found。
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, reportID, 1, "nope", "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateNotFound {
		t.Fatalf("unknown key outcome=%q err=%v", outcome, err)
	}
}

func TestRuntimeRetroOwnerFallbackToLegacyOwner(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "paused", true) // owner_id NULL → 约定 id=1
	seedRetroEvidence(t, d, taskID, TaskAuditRuleToolFailure, "tool_failure:1", 1, TaskAuditCoverageComplete)
	if _, created, err := d.CreateTaskRuntimeRetro(context.Background(), taskID, 1); err != nil || !created {
		t.Fatalf("legacy owner create err=%v created=%v", err, created)
	}
	if _, _, err := d.CreateTaskRuntimeRetro(context.Background(), taskID, 2); !errors.Is(err, ErrRuntimeRetroNotFound) {
		t.Fatalf("non-legacy owner err=%v, want not found", err)
	}
}
