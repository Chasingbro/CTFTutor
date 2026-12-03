package db

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 任务复盘 T3：调用观测的幂等、版本冻结、失败单列与三态观测。
// 事件与覆盖记录都只由夹具写入；生产采集未接线，因此这里验证的是合同本身。
func TestTaskRetroSkillObservationContracts(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	suffix := time.Now().Format("150405.000000000")
	mkUser := func(prefix string) *User {
		u, err := d.CreateUser(User{
			Username: prefix + "-" + suffix, DisplayName: prefix, PassHash: "x", Role: RoleOwner,
		})
		if err != nil {
			t.Fatalf("建用户 %s 失败: %v", prefix, err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
		return u
	}
	owner := mkUser("skill-owner")
	other := mkUser("skill-other")

	mkTask := func(name string) *Task {
		tk, err := d.CreateTask(name+" "+suffix, "review the document", nil, 0, 0)
		if err != nil {
			t.Fatalf("建任务 %s 失败: %v", name, err)
		}
		if err := d.SetTaskOwner(tk.ID, owner.ID); err != nil {
			t.Fatalf("设任务归属失败: %v", err)
		}
		return tk
	}
	taskA := mkTask("retro skill A")
	taskB := mkTask("retro skill B")

	base := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	mkRun := func(taskID int64, start, end time.Time) int64 {
		t.Helper()
		id, err := d.SeedDocumentQAEvidenceRun(taskID, owner.ID, TaskRetroRunSucceeded, start, &end,
			json.RawMessage(`{"checks_total":3}`))
		if err != nil {
			t.Fatalf("写证据运行失败: %v", err)
		}
		return id
	}
	runA := mkRun(taskA.ID, base, base.Add(5*time.Minute))
	runB := mkRun(taskB.ID, base.Add(10*time.Minute), base.Add(15*time.Minute))

	usage := func(refs ...TaskRetroSkillRunRef) *TaskRetroSkillUsage {
		t.Helper()
		got, err := d.DocumentQASkillUsage(owner.ID, refs)
		if err != nil {
			t.Fatalf("读技能调用统计失败: %v", err)
		}
		return got
	}
	inv := func(runID, taskID int64, invID, skillID, rev, status string) TaskRetroSkillInvocation {
		return TaskRetroSkillInvocation{RunID: runID, TaskID: taskID, OwnerID: owner.ID,
			InvocationID: invID, SkillID: skillID, SkillRevision: rev, Status: status}
	}
	record := func(rec TaskRetroSkillInvocation) (int64, bool) {
		t.Helper()
		id, created, err := d.RecordDocumentQASkillInvocation(rec)
		if err != nil {
			t.Fatalf("写调用事件失败: %v", err)
		}
		return id, created
	}
	refA := TaskRetroSkillRunRef{RunID: runA, TaskID: taskA.ID}
	refB := TaskRetroSkillRunRef{RunID: runB, TaskID: taskB.ID}

	// 没有任何覆盖记录与事件：未观测；此时零调用不代表「确认零调用」。
	got := usage(refA)
	if got.State != TaskRetroObservationUnobserved || got.SelectedRuns != 1 ||
		got.UnobservedRuns != 1 || got.CompleteRuns != 0 || got.PartialRuns != 0 {
		t.Fatalf("无采集记录 = %+v, want 未观测", got)
	}
	if got.Successes != 0 || got.Failures != 0 || got.HitTasks != 0 || got.Effectiveness != "" {
		t.Fatalf("未观测时不应给出调用结论: %+v", got)
	}

	// 完整观测且没有任何调用：零调用才可确认。
	if err := d.RecordDocumentQASkillCoverage(runA, taskA.ID, owner.ID, TaskRetroSkillCoverageComplete); err != nil {
		t.Fatalf("记录完整观测失败: %v", err)
	}
	got = usage(refA)
	if got.State != TaskRetroObservationComplete || got.CompleteRuns != 1 || got.UnobservedRuns != 0 ||
		got.Successes != 0 || got.Failures != 0 || got.Effectiveness != "" {
		t.Fatalf("完整观测零调用 = %+v, want complete 且 0 次", got)
	}

	rev1 := TaskRetroSkillRevision([]byte("# doc-qa-lint v1\n"))
	if len(rev1) != 64 {
		t.Fatalf("版本指纹长度 = %d, want 64", len(rev1))
	}
	if TaskRetroSkillRevision([]byte("# doc-qa-lint v2\n")) == rev1 {
		t.Fatal("不同装载内容的版本指纹相同")
	}

	id1, created := record(inv(runA, taskA.ID, "inv-1", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded))
	if !created || id1 <= 0 {
		t.Fatalf("首次记录 = id %d created %v, want 新行", id1, created)
	}
	got = usage(refA)
	if got.Successes != 1 || got.Failures != 0 || got.HitTasks != 1 ||
		got.Effectiveness != TaskRetroSkillEffectUnverified {
		t.Fatalf("单次成功调用 = %+v", got)
	}
	if len(got.Skills) != 1 || got.Skills[0].SkillID != "doc-qa-lint" ||
		got.Skills[0].SkillRevision != rev1 || got.Skills[0].Successes != 1 || got.Skills[0].HitTasks != 1 {
		t.Fatalf("技能分组 = %+v", got.Skills)
	}

	// 同一 run + 同一调用 ID 重复上报只计一次。
	againID, againCreated := record(inv(runA, taskA.ID, "inv-1", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded))
	if againCreated || againID != id1 {
		t.Fatalf("重复上报 = id %d created %v, want 复用 %d", againID, againCreated, id1)
	}
	if got = usage(refA); got.Successes != 1 {
		t.Fatalf("重复上报被计两次: %+v", got)
	}

	// 同一技能在同一任务成功调用两次：两次成功、一个命中任务。
	record(inv(runA, taskA.ID, "inv-2", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded))
	got = usage(refA)
	if got.Successes != 2 || got.HitTasks != 1 || got.Skills[0].HitTasks != 1 {
		t.Fatalf("同技能两次成功 = %+v, want 2 次 1 个命中任务", got)
	}

	// 版本冻结后分组：同一技能不同版本各自成组，不合并计数。
	rev2 := TaskRetroSkillRevision([]byte("# doc-qa-lint v2\n"))
	record(inv(runA, taskA.ID, "inv-3", "doc-qa-lint", rev2, TaskRetroSkillStatusSucceeded))
	got = usage(refA)
	if got.Successes != 3 || len(got.Skills) != 2 {
		t.Fatalf("跨版本分组 = %+v, want 3 次 2 组", got)
	}
	if got.Skills[0].SkillRevision == got.Skills[1].SkillRevision {
		t.Fatalf("版本未分组: %+v", got.Skills)
	}

	// 失败单列，且不计入命中任务。
	record(inv(runA, taskA.ID, "inv-4", "doc-qa-lint", rev1, TaskRetroSkillStatusFailed))
	got = usage(refA)
	if got.Successes != 3 || got.Failures != 1 || got.HitTasks != 1 {
		t.Fatalf("失败单列 = %+v, want 3 成功 1 失败 1 命中任务", got)
	}
	for _, sk := range got.Skills {
		if sk.SkillRevision == rev1 && (sk.Successes != 2 || sk.Failures != 1 || sk.HitTasks != 1) {
			t.Fatalf("rev1 分组 = %+v, want 2 成功 1 失败 1 命中", sk)
		}
	}

	// 重复上报同一调用 ID 但载荷不同：拒绝，不能改写已冻结的结果。
	if _, _, err := d.RecordDocumentQASkillInvocation(
		inv(runA, taskA.ID, "inv-1", "doc-qa-lint", rev1, TaskRetroSkillStatusFailed)); !errors.Is(err, ErrTaskRetroSkillInvocationConflict) {
		t.Fatalf("同 ID 改载荷 err = %v, want ErrTaskRetroSkillInvocationConflict", err)
	}

	// 已知采集缺口：覆盖记录为 partial 的运行只算部分观测。
	if err := d.RecordDocumentQASkillCoverage(runB, taskB.ID, owner.ID, TaskRetroSkillCoveragePartial); err != nil {
		t.Fatalf("记录部分观测失败: %v", err)
	}
	got = usage(refA, refB)
	if got.SelectedRuns != 2 || got.CompleteRuns != 1 || got.PartialRuns != 1 ||
		got.State != TaskRetroObservationPartial || got.Successes != 3 {
		t.Fatalf("完整+部分 = %+v, want partial 且保留完整运行的计数", got)
	}

	// 有事件但没有覆盖记录：不能默认完整，只能算部分观测。
	runC := mkRun(taskA.ID, base.Add(20*time.Minute), base.Add(25*time.Minute))
	record(inv(runC, taskA.ID, "inv-5", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded))
	got = usage(TaskRetroSkillRunRef{RunID: runC, TaskID: taskA.ID})
	if got.State != TaskRetroObservationPartial || got.CompleteRuns != 0 || got.PartialRuns != 1 || got.Successes != 1 {
		t.Fatalf("无覆盖记录但有事件 = %+v, want partial", got)
	}

	// 旧调用账本（skill_usage 记的是调用前 found）不混入新统计。
	if _, err := d.Exec(`INSERT INTO skill_usage(skill,agent_key,task_id,args_len,found)
		VALUES ('doc-qa-lint','worker',$1,12,true)`, taskA.ID); err != nil {
		t.Fatalf("写旧账本行失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM skill_usage WHERE task_id=$1 AND skill='doc-qa-lint'`, taskA.ID) })
	if got = usage(refA); got.Successes != 3 || got.Failures != 1 || len(got.Skills) != 2 {
		t.Fatalf("旧账本行混入新统计: %+v", got)
	}

	// 归属与终态校验：跨任务、跨 owner、未结束的运行都不能出具统计。
	if _, err := d.DocumentQASkillUsage(owner.ID, []TaskRetroSkillRunRef{{RunID: runB, TaskID: taskA.ID}}); !errors.Is(err, ErrTaskRetroSkillRunNotEligible) {
		t.Fatalf("跨任务统计 err = %v, want ErrTaskRetroSkillRunNotEligible", err)
	}
	if _, err := d.DocumentQASkillUsage(other.ID, []TaskRetroSkillRunRef{refA}); !errors.Is(err, ErrTaskRetroSkillRunNotEligible) {
		t.Fatalf("跨 owner 统计 err = %v, want ErrTaskRetroSkillRunNotEligible", err)
	}
	if _, err := d.DocumentQASkillUsage(owner.ID, nil); !errors.Is(err, ErrTaskRetroSkillNoRuns) {
		t.Fatalf("空运行列表 err = %v, want ErrTaskRetroSkillNoRuns", err)
	}
	runningID, err := d.SeedDocumentQAEvidenceRun(taskA.ID, owner.ID, TaskRetroRunRunning,
		base.Add(30*time.Minute), nil, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("写运行中证据失败: %v", err)
	}
	if _, err := d.DocumentQASkillUsage(owner.ID, []TaskRetroSkillRunRef{{RunID: runningID, TaskID: taskA.ID}}); !errors.Is(err, ErrTaskRetroSkillRunNotEligible) {
		t.Fatalf("未结束运行统计 err = %v, want ErrTaskRetroSkillRunNotEligible", err)
	}

	// 写入时任务/归属必须与运行记录一致。
	if _, _, err := d.RecordDocumentQASkillInvocation(
		inv(runA, taskB.ID, "inv-x", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded)); !errors.Is(err, ErrTaskRetroSkillRunNotEligible) {
		t.Fatalf("跨任务写事件 err = %v, want ErrTaskRetroSkillRunNotEligible", err)
	}
	if err := d.RecordDocumentQASkillCoverage(runA, taskB.ID, owner.ID, TaskRetroSkillCoverageComplete); !errors.Is(err, ErrTaskRetroSkillRunNotEligible) {
		t.Fatalf("跨任务写覆盖 err = %v, want ErrTaskRetroSkillRunNotEligible", err)
	}

	// 字段不合法的事件直接拒绝，不落行。
	for _, bad := range []TaskRetroSkillInvocation{
		inv(runA, taskA.ID, "", "doc-qa-lint", rev1, TaskRetroSkillStatusSucceeded),
		inv(runA, taskA.ID, "inv-bad", "", rev1, TaskRetroSkillStatusSucceeded),
		inv(runA, taskA.ID, "inv-bad", "doc-qa-lint", "", TaskRetroSkillStatusSucceeded),
		inv(runA, taskA.ID, "inv-bad", "doc-qa-lint", rev1, "unknown"),
	} {
		if _, _, err := d.RecordDocumentQASkillInvocation(bad); !errors.Is(err, ErrTaskRetroSkillInvocationInvalid) {
			t.Fatalf("非法事件 %+v err = %v, want ErrTaskRetroSkillInvocationInvalid", bad, err)
		}
	}

	// 已记录的事件与覆盖不可原地改写（版本与结果冻结）。
	if _, err := d.Exec(`UPDATE task_retro_skill_invocations SET skill_revision='rewritten' WHERE id=$1`, id1); err == nil {
		t.Fatal("task_retro_skill_invocations 允许了原地改写")
	}
	if _, err := d.Exec(`UPDATE task_retro_skill_coverage SET coverage='partial' WHERE run_id=$1`, runA); err == nil {
		t.Fatal("task_retro_skill_coverage 允许了原地改写")
	}
	if got = usage(refA); got.Successes != 3 || got.Skills[0].SkillRevision == "rewritten" {
		t.Fatalf("改写尝试影响统计: %+v", got)
	}

	// 新表只存维度，不存参数、提示词或轨迹正文。
	for _, table := range []string{"task_retro_skill_invocations", "task_retro_skill_coverage"} {
		rows, err := d.Query(`SELECT column_name FROM information_schema.columns WHERE table_schema='public' AND table_name=$1`, table)
		if err != nil {
			t.Fatalf("读列名失败: %v", err)
		}
		forbidden := map[string]bool{"args": true, "args_len": true, "params": true, "parameters": true,
			"prompt": true, "transcript": true, "content": true, "request": true, "body": true}
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				t.Fatalf("扫描列名失败: %v", err)
			}
			if forbidden[col] {
				t.Fatalf("%s 收集了参数/轨迹列 %q", table, col)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("遍历列名失败: %v", err)
		}
		_ = rows.Close()
	}
}

// 任务复盘 T3：技能目录只读范围目录，缺目录时为空态且不创建任何文件。
func TestTaskRetroSkillCatalogScope(t *testing.T) {
	// 生产未接线：没有范围目录时目录为空，且读取不创建目录。
	absent := filepath.Join(t.TempDir(), "not-wired")
	entries, available, err := TaskRetroSkillCatalog(absent)
	if err != nil || len(entries) != 0 || available {
		t.Fatalf("缺目录 = %+v available=%v err=%v, want 空态", entries, available, err)
	}
	if _, statErr := os.Stat(absent); !os.IsNotExist(statErr) {
		t.Fatalf("目录读取创建了路径: %v", statErr)
	}

	writeSkill := func(root, name, description string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("建技能目录失败: %v", err)
		}
		body := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatalf("写 SKILL.md 失败: %v", err)
		}
		return body
	}

	scope := t.TempDir()
	bodyLint := writeSkill(scope, "doc-qa-lint", "惰性文档质检")
	writeSkill(scope, "defense-review", "防御质检")
	// 没有 SKILL.md 的目录与散装 .md 都没有独立身份，不进入目录。
	if err := os.MkdirAll(filepath.Join(scope, "empty-dir"), 0o755); err != nil {
		t.Fatalf("建空目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scope, "loose.md"), []byte("# loose"), 0o644); err != nil {
		t.Fatalf("写散装技能失败: %v", err)
	}

	entries, available, err = TaskRetroSkillCatalog(scope)
	if err != nil || !available {
		t.Fatalf("范围目录 = available=%v err=%v, want 可读", available, err)
	}
	if len(entries) != 2 {
		t.Fatalf("范围目录条目 = %+v, want 2 条", entries)
	}
	if entries[0].SkillID != "defense-review" || entries[1].SkillID != "doc-qa-lint" {
		t.Fatalf("条目顺序 = %+v, want 按 skill_id 排序", entries)
	}
	if entries[1].Revision != TaskRetroSkillRevision([]byte(bodyLint)) {
		t.Fatalf("目录版本 = %s, want 装载内容指纹 %s",
			entries[1].Revision, TaskRetroSkillRevision([]byte(bodyLint)))
	}
	if entries[1].Description != "惰性文档质检" {
		t.Fatalf("目录描述 = %q", entries[1].Description)
	}

	// 共享技能根（含候选）不参与：只读显式范围目录，不做候选实时查找。
	shared := t.TempDir()
	writeSkill(shared, "candidate-fix", "候选改动")
	entries, _, err = TaskRetroSkillCatalog(scope)
	if err != nil {
		t.Fatalf("重读范围目录失败: %v", err)
	}
	for _, e := range entries {
		if e.SkillID == "candidate-fix" {
			t.Fatalf("候选进入正式目录: %+v", entries)
		}
	}
	sharedEntries, _, err := TaskRetroSkillCatalog(shared)
	if err != nil || len(sharedEntries) != 1 || sharedEntries[0].SkillID != "candidate-fix" {
		t.Fatalf("共享根目录 = %+v err=%v, want 只含自身技能", sharedEntries, err)
	}
}
