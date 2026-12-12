package db

import (
	"context"
	"testing"
)

// TestRuntimeRetroStaleStateDowngradesCoverage 覆盖联动缺口：任务状态变化而审计
// 活动/state 未刷新时，覆盖降级 unknown（证据仅作历史），审计刷新后生成一致的新
// 快照；已冻结旧报告不写回。
func TestRuntimeRetroStaleStateDowngradesCoverage(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 2, TaskAuditCoverageComplete, 41, 100, 105, 6, "w-link")
	r1, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("create r1 err=%v created=%v", err, created)
	}
	first, err := d.GetTaskRuntimeRetro(ctx, r1, 1)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	if first.Coverage != TaskAuditCoverageComplete || first.TaskStatus != "paused" {
		t.Fatalf("r1 = %+v, want complete/paused", first)
	}
	for _, rec := range first.Recommendations {
		if rec.Key == "evidence_coverage" {
			t.Fatal("consistent complete snapshot must not carry a gap recommendation")
		}
	}

	// 任务转入终态，但审计 ledger/state 尚未刷新：状态不一致 → 降级。
	if _, err := d.Exec(`UPDATE tasks SET status='done', paused=false WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	r2, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created || r2 == r1 {
		t.Fatalf("stale create r2 id=%d created=%v err=%v", r2, created, err)
	}
	stale, err := d.GetTaskRuntimeRetro(ctx, r2, 1)
	if err != nil || stale == nil {
		t.Fatal(err)
	}
	if stale.TaskStatus != "done" || stale.Coverage != TaskAuditCoverageUnknown {
		t.Fatalf("stale snapshot = %+v, want done/unknown", stale)
	}
	if len(stale.Evidence) != 1 || stale.Evidence[0].Count != 2 {
		t.Fatalf("stale snapshot must retain bounded historical evidence, got %+v", stale.Evidence)
	}
	foundGap := false
	for _, rec := range stale.Recommendations {
		if rec.Key == "evidence_coverage" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("downgraded snapshot must carry existing gap semantics, got %+v", stale.Recommendations)
	}
	// 已冻结的旧报告不被改写。
	againFirst, err := d.GetTaskRuntimeRetro(ctx, r1, 1)
	if err != nil || againFirst == nil {
		t.Fatal(err)
	}
	if againFirst.Coverage != TaskAuditCoverageComplete || againFirst.TaskStatus != "paused" {
		t.Fatalf("frozen r1 was rewritten: %+v", againFirst)
	}

	// 审计刷新（state 更新为 done/false/当前版本）：生成完整一致的新快照。
	if _, err := d.Exec(`
UPDATE task_runtime_audit_state
SET task_status='done', task_paused=false, rule_version=$2, coverage='complete'
WHERE task_id=$1`, taskID, TaskAuditRuleVersion); err != nil {
		t.Fatal(err)
	}
	r3, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created || r3 == r2 {
		t.Fatalf("refreshed create r3 id=%d created=%v err=%v", r3, created, err)
	}
	fresh, err := d.GetTaskRuntimeRetro(ctx, r3, 1)
	if err != nil || fresh == nil {
		t.Fatal(err)
	}
	if fresh.Coverage != TaskAuditCoverageComplete || fresh.TaskStatus != "done" {
		t.Fatalf("refreshed snapshot = %+v, want complete/done", fresh)
	}
	for _, rec := range fresh.Recommendations {
		if rec.Key == "evidence_coverage" {
			t.Fatal("refreshed consistent snapshot must not carry a gap recommendation")
		}
	}
	// 降级报告仍未写回。
	stillStale, err := d.GetTaskRuntimeRetro(ctx, r2, 1)
	if err != nil || stillStale == nil {
		t.Fatal(err)
	}
	if stillStale.Coverage != TaskAuditCoverageUnknown {
		t.Fatalf("stale r2 rewritten to %q", stillStale.Coverage)
	}
	// 同一刷新快照重复提交 → existing。
	if again, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1); err != nil || created || again != r3 {
		t.Fatalf("repeat refreshed id=%d created=%v err=%v", again, created, err)
	}
}

// TestRuntimeRetroMissingOrMismatchedMetadataDowngrades 覆盖旧行/缺失元数据与
// 规则版本不一致：都降级 unknown，不冒充当前观测。
func TestRuntimeRetroMissingOrMismatchedMetadataDowngrades(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	// 规则版本不一致（state 落后于 ledger 与当前版本）。
	mismatchTask, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, mismatchTask, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 1, TaskAuditCoverageComplete, 41, 1, 2, 2, "w-mm")
	if _, err := d.Exec(`UPDATE task_runtime_audit_state SET rule_version='runtime-audit-v0' WHERE task_id=$1`, mismatchTask); err != nil {
		t.Fatal(err)
	}
	r, created, err := d.CreateTaskRuntimeRetro(ctx, mismatchTask, 1)
	if err != nil || !created {
		t.Fatalf("mismatch create err=%v created=%v", err, created)
	}
	rep, err := d.GetTaskRuntimeRetro(ctx, r, 1)
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	if rep.Coverage != TaskAuditCoverageUnknown {
		t.Fatalf("version mismatch coverage=%q, want unknown", rep.Coverage)
	}
	if rep.EvidenceVersion != "runtime-audit-v0" {
		t.Fatalf("version mismatch froze %q, want observed stale version", rep.EvidenceVersion)
	}

	// 缺失元数据（旧行默认空值）。
	missingTask, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, missingTask, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 1, TaskAuditCoverageComplete, 41, 3, 4, 2, "w-missing")
	if _, err := d.Exec(`
UPDATE task_runtime_audit_state SET task_status='', task_paused=false, rule_version=''
WHERE task_id=$1`, missingTask); err != nil {
		t.Fatal(err)
	}
	mr, created, err := d.CreateTaskRuntimeRetro(ctx, missingTask, 1)
	if err != nil || !created {
		t.Fatalf("missing create err=%v created=%v", err, created)
	}
	mrep, err := d.GetTaskRuntimeRetro(ctx, mr, 1)
	if err != nil || mrep == nil {
		t.Fatal(err)
	}
	if mrep.Coverage != TaskAuditCoverageUnknown || mrep.EvidenceVersion != "" {
		t.Fatalf("missing metadata snapshot = coverage %q version %q, want unknown/empty", mrep.Coverage, mrep.EvidenceVersion)
	}
	if len(mrep.Evidence) != 1 {
		t.Fatalf("missing metadata must retain bounded evidence, got %+v", mrep.Evidence)
	}
}

// TestRuntimeRetroDowngradeDigestDistinct 验证幂等摘要反映降级：同样证据、窗口、
// 版本与覆盖（unknown），仅一致性标记不同也必须生成不同报告。
func TestRuntimeRetroDowngradeDigestDistinct(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ctx := context.Background()

	taskID, _ := seedRetroTask(t, d, nil, "paused", true)
	seedRetroWindow(t, d, taskID, "tool_failure", TaskAuditRuleToolFailure,
		TaskAuditRuleVersion, 1, TaskAuditCoverageUnknown, 41, 5, 6, 2, "w-digest")
	// 先制造不一致：state 元数据缺失，coverage 仍是 unknown。
	if _, err := d.Exec(`UPDATE task_runtime_audit_state SET task_status='', task_paused=false, rule_version='' WHERE task_id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	stale, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created {
		t.Fatalf("stale create err=%v created=%v", err, created)
	}
	// 恢复一致元数据，但覆盖仍为 unknown（合法的「一致 unknown」）。
	if _, err := d.Exec(`
UPDATE task_runtime_audit_state SET task_status='paused', task_paused=true, rule_version=$2
WHERE task_id=$1`, taskID, TaskAuditRuleVersion); err != nil {
		t.Fatal(err)
	}
	current, created, err := d.CreateTaskRuntimeRetro(ctx, taskID, 1)
	if err != nil || !created || current == stale {
		t.Fatalf("current create id=%d created=%v err=%v, want distinct report", current, created, err)
	}
	for _, id := range []int64{stale, current} {
		rep, err := d.GetTaskRuntimeRetro(ctx, id, 1)
		if err != nil || rep == nil {
			t.Fatal(err)
		}
		if rep.Coverage != TaskAuditCoverageUnknown {
			t.Fatalf("report %d coverage=%q, want unknown", id, rep.Coverage)
		}
	}
}
