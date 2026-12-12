package db

import (
	"context"
	"strings"
	"testing"
)

// seedRetroWindow 写一条带真实规则版本与窗口身份的 ledger 行及对应 state。
func seedRetroWindow(t *testing.T, d *DB, taskID int64, evidenceID, ruleID, version string, count int, coverage string, sourceEvent, minID, maxID int64, size int, digest string) {
	t.Helper()
	if _, err := d.Exec(`
INSERT INTO task_runtime_audit
    (task_id, evidence_id, rule_version, rule_id, reason, count, coverage, source_event_id,
     window_min_id, window_max_id, window_size, window_digest)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (task_id, evidence_id) DO UPDATE SET
    rule_version=EXCLUDED.rule_version, count=EXCLUDED.count, coverage=EXCLUDED.coverage,
    source_event_id=EXCLUDED.source_event_id, window_min_id=EXCLUDED.window_min_id,
    window_max_id=EXCLUDED.window_max_id, window_size=EXCLUDED.window_size,
    window_digest=EXCLUDED.window_digest`,
		taskID, evidenceID, version, ruleID, TaskAuditReasonToolError, count, coverage, sourceEvent,
		minID, maxID, size, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`
INSERT INTO task_runtime_audit_state
    (task_id, coverage, task_status, task_paused, rule_version,
     window_min_id, window_max_id, window_size, window_digest)
SELECT id, $2, status, paused, $3, $4, $5, $6, $7 FROM tasks WHERE id=$1
ON CONFLICT (task_id) DO UPDATE SET
    coverage=EXCLUDED.coverage, task_status=EXCLUDED.task_status,
    task_paused=EXCLUDED.task_paused, rule_version=EXCLUDED.rule_version,
    window_min_id=EXCLUDED.window_min_id, window_max_id=EXCLUDED.window_max_id,
    window_size=EXCLUDED.window_size, window_digest=EXCLUDED.window_digest`,
		taskID, coverage, version, minID, maxID, size, digest); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeRetroFreezesWindowIdentityAndRealVersion(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 2, TaskAuditCoverageComplete, 41, 100, 105, 6, "win-aaa")
	ctx := context.Background()

	first, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("create err=%v created=%v", err, created)
	}
	rep, err := d.GetTaskRuntimeRetro(ctx, first, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if rep.EvidenceVersion != TaskAuditRuleVersion {
		t.Fatalf("evidence_version=%q, want current rule version", rep.EvidenceVersion)
	}
	if rep.WindowMinID != 100 || rep.WindowMaxID != 105 || rep.WindowSize != 6 || rep.WindowDigest != "win-aaa" {
		t.Fatalf("window identity = %+v", rep)
	}
	if rep.Evidence[0].EventID == nil || *rep.Evidence[0].EventID != 41 || rep.Evidence[0].EvidenceID != "tool_failure" {
		t.Fatalf("evidence = %+v", rep.Evidence[0])
	}

	// 计数与代表事件不变、仅窗口摘要变化 → 必须生成一个新报告版本。
	if _, err := d.Exec(`UPDATE task_runtime_audit_state SET window_digest='win-bbb' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	second, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created || second == first {
		t.Fatalf("window change id=%d created=%v err=%v, want new report", second, created, err)
	}
	// 旧报告窗口身份不被改写。
	old, err := d.GetTaskRuntimeRetro(ctx, first, 1)
	if err != nil || old == nil {
		t.Fatal(err)
	}
	if old.WindowDigest != "win-aaa" {
		t.Fatalf("old window digest=%q, want win-aaa", old.WindowDigest)
	}
	// 同窗口再提交仍是 existing。
	again, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || created || again != second {
		t.Fatalf("same window again id=%d created=%v err=%v, want existing", again, created, err)
	}
}

func TestRuntimeRetroEventIDNullAndLegacyRead(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	// observation_gap 无具体原始事件：event_id 必须为 null，不得借用 ledger 主键。
	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, taskID, "observation_gap", TaskAuditRuleObservationGap,
		TaskAuditRuleVersion, 1, TaskAuditCoveragePartial, 0, 10, 20, 5, "win-gap")
	reportID, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("create err=%v created=%v", err, created)
	}
	rep, err := d.GetTaskRuntimeRetro(ctx, reportID, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if len(rep.Evidence) != 1 || rep.Evidence[0].EventID != nil {
		t.Fatalf("observation_gap event_id = %+v, want null", rep.Evidence)
	}
	if rep.Evidence[0].EvidenceID != "observation_gap" || rep.Evidence[0].Category != TaskAuditRuleObservationGap {
		t.Fatalf("observation_gap identity = %+v", rep.Evidence[0])
	}

	// 旧格式报告（event_id 数字、无 evidence_id）兼容读取，且原 JSONB 不被改写。
	owner, err := d.CreateUser(User{Username: "retro-legacy-" + uniqueSuffix(), DisplayName: "o", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })
	legacyTask, _ := seedRetroTask(t, d, &owner.ID, "paused", true)
	legacyJSON := `[{"event_id": 41, "category": "tool_failure", "count": 3}]`
	var legacyID int64
	if err := d.QueryRow(`
INSERT INTO task_runtime_retro_reports
    (task_id, owner_id, task_status, evidence_state, evidence_version, evidence_digest, coverage, evidence)
VALUES ($1,$2,'paused','available',$3,'legacy-digest','complete',$4::jsonb)
RETURNING id`, legacyTask, owner.ID, TaskAuditRuleVersion, legacyJSON).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	legacy, err := d.GetTaskRuntimeRetro(ctx, legacyID, owner.ID)
	if err != nil || legacy == nil {
		t.Fatal(err)
	}
	if len(legacy.Evidence) != 1 || legacy.Evidence[0].EventID == nil || *legacy.Evidence[0].EventID != 41 {
		t.Fatalf("legacy evidence = %+v", legacy.Evidence)
	}
	if legacy.Evidence[0].EvidenceID != "tool_failure" {
		t.Fatalf("legacy evidence_id fallback = %q", legacy.Evidence[0].EvidenceID)
	}
	var stored string
	if err := d.QueryRow(`SELECT evidence::text FROM task_runtime_retro_reports WHERE id=$1`, legacyID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "evidence_id") {
		t.Fatalf("legacy JSONB must not be rewritten: %s", stored)
	}
}

func TestRuntimeRetroOwnershipTransfer(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	a, err := d.CreateUser(User{Username: "retro-a-" + uniqueSuffix(), DisplayName: "A", PassHash: "x", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.CreateUser(User{Username: "retro-b-" + uniqueSuffix(), DisplayName: "B", PassHash: "x", Role: RoleTrainee})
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
	rA, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, a.ID)
	if err != nil || !created {
		t.Fatalf("A create err=%v created=%v", err, created)
	}

	// 换归属：旧报告不转给 B，A 也不再可读/写。
	if _, err := d.Exec(`UPDATE tasks SET owner_id=$2 WHERE id=$1`, taskID, b.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.GetTaskRuntimeRetro(ctx, rA, a.ID); got != nil {
		t.Fatal("A must lose read access after transfer")
	}
	if got, _ := d.GetTaskRuntimeRetro(ctx, rA, b.ID); got != nil {
		t.Fatal("B must not inherit A's report")
	}
	if list, _ := d.ListTaskRuntimeRetros(ctx, a.ID); len(list) != 0 {
		t.Fatalf("A list after transfer = %d, want 0", len(list))
	}
	if list, _ := d.ListTaskRuntimeRetros(ctx, b.ID); len(list) != 0 {
		t.Fatalf("B list must not include A's report, got %d", len(list))
	}
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, rA, a.ID, "tool_reliability", "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateNotFound {
		t.Fatalf("A patch after transfer outcome=%q err=%v", outcome, err)
	}

	// B 对同一快照生成自己的报告（唯一性按 owner 隔离），不是复用 A 的 ID。
	rB, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, b.ID)
	if err != nil || !created || rB == rA {
		t.Fatalf("B create id=%d created=%v err=%v, want new report", rB, created, err)
	}
	if got, err := d.GetTaskRuntimeRetro(ctx, rB, b.ID); err != nil || got == nil {
		t.Fatalf("B read own report err=%v", err)
	}
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, rB, b.ID, "tool_reliability", "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateUpdated {
		t.Fatalf("B patch own report outcome=%q err=%v", outcome, err)
	}
	// A 仍不能读/写 B 的报告。
	if got, _ := d.GetTaskRuntimeRetro(ctx, rB, a.ID); got != nil {
		t.Fatal("A must not read B's report")
	}
	if outcome, err := d.UpdateTaskRuntimeRetroRecommendation(ctx, rB, a.ID, "tool_reliability", "adoption", RuntimeRetroAdoptionAdopted); err != nil || outcome != RuntimeRetroUpdateNotFound {
		t.Fatalf("A patch B report outcome=%q err=%v", outcome, err)
	}
	// B 重复提交同一快照 → existing。
	if again, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, b.ID); err != nil || created || again != rB {
		t.Fatalf("B repeat id=%d created=%v err=%v", again, created, err)
	}
}
