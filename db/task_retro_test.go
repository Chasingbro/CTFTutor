package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// 任务复盘 T1：证据库顺序/终态、报告冻结与 revision、源证据变更后的稳定性。
func TestTaskRetroEvidenceAndImmutableReport(t *testing.T) {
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
	ownerA := mkUser("retro-a")
	ownerB := mkUser("retro-b")

	mkTask := func(ownerID int64, name string) *Task {
		tk, err := d.CreateTask(name, "review the document", nil, 0, 0)
		if err != nil {
			t.Fatalf("建任务 %s 失败: %v", name, err)
		}
		if err := d.SetTaskOwner(tk.ID, ownerID); err != nil {
			t.Fatalf("设任务归属失败: %v", err)
		}
		return tk
	}
	taskA := mkTask(ownerA.ID, "retro doc A")
	taskB := mkTask(ownerB.ID, "retro doc B")

	// 固定时间戳：X 先结束，Y 后结束，顺序判定不依赖 now()。
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	startX, endX := base, base.Add(10*time.Minute)
	startY, endY := base.Add(20*time.Minute), base.Add(30*time.Minute)
	// X 是旧占位摘要（不能投影成证据），Y 是带嵌套未知字段的 docqa.v1。
	summaryX := json.RawMessage(`{"checks_total":4,"checks_failed":1,"excerpt":"2 of 5 headings missing"}`)
	summaryY := json.RawMessage(`{"schema_version":"docqa.v1","template_id":"tmpl-a",
		"template_version":"2026-12-01.1","family":"fam-a","sample_id":"sample-a","query_status":200,
		"acceptance":{"total":2,"passed":1,"failed":1},
		"checks":[{"id":"headings-present","kind":"structure","outcome":"fail","excerpt":"nested-secret"},
		          {"id":"links-resolve","kind":"links","outcome":"pass"}],
		"artifacts":[{"kind":"report","id":"report-a","path":"/etc/passwd"}],
		"excerpt":"top-secret"}`)

	seed := func(taskID, ownerID int64, status string, start time.Time, end *time.Time, summary json.RawMessage) *TaskRetroEvidenceRun {
		t.Helper()
		id, err := d.SeedDocumentQAEvidenceRun(taskID, ownerID, status, start, end, summary)
		if err != nil {
			t.Fatalf("写证据运行失败: %v", err)
		}
		run, err := d.TaskRetroEvidenceRunByID(id)
		if err != nil || run == nil {
			t.Fatalf("回读证据运行失败: %v", err)
		}
		return run
	}

	runX := seed(taskA.ID, ownerA.ID, TaskRetroRunSucceeded, startX, &endX, summaryX)
	runY := seed(taskA.ID, ownerA.ID, TaskRetroRunFailed, startY, &endY, summaryY)
	runningID, err := d.SeedDocumentQAEvidenceRun(taskA.ID, ownerA.ID, TaskRetroRunRunning,
		base.Add(40*time.Minute), nil, json.RawMessage(`{"checks_total":0}`))
	if err != nil {
		t.Fatalf("写运行中证据失败: %v", err)
	}

	// 只列已结束运行，最新在前；运行中与别的 owner 都不可见。
	runs, err := d.FinishedDocumentQARuns(taskA.ID, ownerA.ID)
	if err != nil {
		t.Fatalf("列已结束运行失败: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != runY.ID || runs[1].ID != runX.ID {
		t.Fatalf("已结束运行顺序 = %+v, want [%d %d]", runs, runY.ID, runX.ID)
	}
	for _, r := range runs {
		if r.ID == runningID {
			t.Fatalf("运行中的证据混入已结束列表: %+v", r)
		}
	}
	if other, err := d.FinishedDocumentQARuns(taskA.ID, ownerB.ID); err != nil || len(other) != 0 {
		t.Fatalf("跨 owner 列表 = %+v, %v, want 空", other, err)
	}
	if runX.SourceDigest() == runY.SourceDigest() {
		t.Fatal("不同运行的证据指纹相同")
	}
	if runX.Summary != nil {
		t.Fatalf("旧占位摘要被投影成证据: %+v", runX.Summary)
	}
	if runY.Summary == nil || runY.Summary.TemplateID != "tmpl-a" ||
		runY.Summary.TemplateVersion != "2026-12-01.1" || len(runY.Summary.Checks) != 2 {
		t.Fatalf("docqa.v1 摘要投影不完整: %+v", runY.Summary)
	}
	projected, err := json.Marshal(runY.Summary)
	if err != nil {
		t.Fatalf("序列化投影失败: %v", err)
	}
	for _, forbidden := range []string{"excerpt", "top-secret", "nested-secret", "passwd"} {
		if strings.Contains(string(projected), forbidden) {
			t.Fatalf("投影回显了原始摘要字段 %q: %s", forbidden, projected)
		}
	}
	if runs[0].Summary == nil || runs[1].Summary != nil {
		t.Fatalf("列表投影不一致: %+v", runs)
	}

	// 报告 1 冻结 Y，报告 2 冻结 X：新报告不复用旧 id/revision。
	req := func(sel TaskRetroReportSelection) CreateTaskRetroReportReq {
		return CreateTaskRetroReportReq{OwnerID: ownerA.ID, Selections: []TaskRetroReportSelection{sel}}
	}
	repY, err := d.CreateTaskRetroReport(req(FinishedRunSelection(*runY)))
	if err != nil {
		t.Fatalf("建报告失败: %v", err)
	}
	if repY.ID <= 0 || repY.Revision != 1 {
		t.Fatalf("报告 1 = id %d revision %d, want id>0 revision 1", repY.ID, repY.Revision)
	}
	if string(repY.Decisions) != "[]" || string(repY.Patterns) != "[]" ||
		string(repY.Candidates) != "[]" || string(repY.SkillUsage) != "[]" {
		t.Fatalf("T1 未接决策通道时四组输出应为空数组: %s %s %s %s",
			repY.Decisions, repY.Patterns, repY.Candidates, repY.SkillUsage)
	}
	if len(repY.Selections) != 1 || repY.Selections[0].RunID == nil || *repY.Selections[0].RunID != runY.ID ||
		repY.Selections[0].SourceState != TaskRetroSourceOK || repY.Selections[0].Evidence == nil ||
		repY.Selections[0].Evidence.Status != TaskRetroRunFailed {
		t.Fatalf("冻结选择不完整: %+v", repY.Selections)
	}

	repX, err := d.CreateTaskRetroReport(req(FinishedRunSelection(*runX)))
	if err != nil {
		t.Fatalf("建第二份报告失败: %v", err)
	}
	if repX.ID == repY.ID || repX.Revision != 2 {
		t.Fatalf("第二份报告 = id %d revision %d, want 新 id 与 revision 2", repX.ID, repX.Revision)
	}

	got, err := d.TaskRetroReportByID(ownerA.ID, repY.ID)
	if err != nil || got == nil {
		t.Fatalf("回读报告失败: %v", err)
	}
	if got.ID != repY.ID || got.Revision != 1 ||
		!reflect.DeepEqual(got.Selections[0].Evidence.Summary, runY.Summary) {
		t.Fatalf("回读报告与写入不一致: %+v", got)
	}
	if other, err := d.TaskRetroReportByID(ownerB.ID, repY.ID); err != nil || other != nil {
		t.Fatalf("跨 owner 回读 = %+v, %v, want nil", other, err)
	}

	// 报告不可原地改写：revision 与结论只能由新报告承载。
	if _, err := d.Exec(`UPDATE task_retro_reports SET revision = revision + 1 WHERE id=$1`, repY.ID); err == nil {
		t.Fatal("task_retro_reports 允许了原地 UPDATE")
	}

	// 源证据改写只改动被投影丢弃的字段：指纹必须变，投影与已生成报告必须不变。
	rewrittenSummary := json.RawMessage(`{"schema_version":"docqa.v1","template_id":"tmpl-a",
		"template_version":"2026-12-01.1","family":"fam-a","sample_id":"sample-a","query_status":200,
		"acceptance":{"total":2,"passed":1,"failed":1},
		"checks":[{"id":"headings-present","kind":"structure","outcome":"fail","excerpt":"rewritten-secret"},
		          {"id":"links-resolve","kind":"links","outcome":"pass"}],
		"artifacts":[{"kind":"report","id":"report-a"}],"excerpt":"rewritten-secret"}`)
	if _, err := d.Exec(`UPDATE task_retro_evidence_runs SET summary=$2 WHERE id=$1`,
		runY.ID, rewrittenSummary); err != nil {
		t.Fatalf("改写源证据失败: %v", err)
	}
	rewritten, err := d.TaskRetroEvidenceRunByID(runY.ID)
	if err != nil || rewritten == nil {
		t.Fatalf("改写后回读失败: %v", err)
	}
	if rewritten.SourceDigest() == runY.SourceDigest() {
		t.Fatal("只改动被投影丢弃的字段时指纹未变化")
	}
	if !reflect.DeepEqual(rewritten.Summary, runY.Summary) {
		t.Fatalf("改写只涉及未知字段却改变了投影: %+v", rewritten.Summary)
	}
	after, err := d.TaskRetroReportByID(ownerA.ID, repY.ID)
	if err != nil || after == nil || after.Revision != 1 ||
		!reflect.DeepEqual(after.Selections[0].Evidence.Summary, runY.Summary) {
		t.Fatalf("源证据改写影响了已生成报告: %+v err=%v", after, err)
	}
	snapshot, err := json.Marshal(after.Selections[0])
	if err != nil {
		t.Fatalf("序列化冻结快照失败: %v", err)
	}
	for _, forbidden := range []string{"excerpt", "rewritten-secret", "top-secret"} {
		if strings.Contains(string(snapshot), forbidden) {
			t.Fatalf("冻结快照回显了原始摘要字段 %q: %s", forbidden, snapshot)
		}
	}

	// 删除源证据后报告仍在，只是来源不再可用。
	if _, err := d.Exec(`DELETE FROM task_retro_evidence_runs WHERE id=$1`, runX.ID); err != nil {
		t.Fatalf("删除源证据失败: %v", err)
	}
	if gone, err := d.TaskRetroEvidenceRunByID(runX.ID); err != nil || gone != nil {
		t.Fatalf("删除后回读 = %+v, %v, want nil", gone, err)
	}
	live, err := d.TaskRetroEvidenceRunsByIDs([]int64{runX.ID, runY.ID})
	if err != nil {
		t.Fatalf("批量回读来源失败: %v", err)
	}
	if _, ok := live[runX.ID]; ok {
		t.Fatal("已删除的源证据仍被批量回读命中")
	}
	if _, ok := live[runY.ID]; !ok {
		t.Fatal("仍存在的源证据缺失")
	}
	if afterX, err := d.TaskRetroReportByID(ownerA.ID, repX.ID); err != nil || afterX == nil ||
		afterX.Revision != 2 || afterX.Selections[0].RunID == nil || *afterX.Selections[0].RunID != runX.ID {
		t.Fatalf("删除源证据影响了报告 X: %+v err=%v", afterX, err)
	}

	// 夹具不能把别人的运行挂到本任务上，也不能写出「已结束但无结束时间」的行。
	if _, err := d.SeedDocumentQAEvidenceRun(taskA.ID, ownerB.ID, TaskRetroRunSucceeded, startX, &endX, summaryX); !errors.Is(err, ErrTaskRetroRunNotEligible) {
		t.Fatalf("跨 owner 播种 err = %v, want ErrTaskRetroRunNotEligible", err)
	}
	if _, err := d.SeedDocumentQAEvidenceRun(taskA.ID, ownerA.ID, TaskRetroRunSucceeded, startX, nil, summaryX); !errors.Is(err, ErrTaskRetroRunInvalid) {
		t.Fatalf("缺结束时间播种 err = %v, want ErrTaskRetroRunInvalid", err)
	}
	if _, err := d.SeedDocumentQAEvidenceRun(taskA.ID, ownerA.ID, TaskRetroRunRunning, startX, &endX, summaryX); !errors.Is(err, ErrTaskRetroRunInvalid) {
		t.Fatalf("运行中带结束时间 err = %v, want ErrTaskRetroRunInvalid", err)
	}
	if _, err := d.SeedDocumentQAEvidenceRun(taskB.ID, ownerB.ID, "bogus", startX, &endX, summaryX); !errors.Is(err, ErrTaskRetroRunInvalid) {
		t.Fatalf("非法状态播种 err = %v, want ErrTaskRetroRunInvalid", err)
	}
}

// SourceDigest 是纯函数，不需要数据库：单独覆盖数字精度与畸形摘要的判等语义。
func TestTaskRetroSourceDigestExactness(t *testing.T) {
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	run := func(summary string) TaskRetroEvidenceRun {
		return TaskRetroEvidenceRun{
			ID: 1, TaskID: 7, OwnerID: 3, SourceKind: TaskRetroSourceDocumentQA,
			Status: TaskRetroRunSucceeded, StartedAt: start, EndedAt: &end,
			RawSummary: json.RawMessage(summary),
		}
	}
	digest := func(summary string) string { return run(summary).SourceDigest() }

	// 2^53 相邻值在 float64 下相等，指纹必须按原文数字区分。
	if digest(`{"bytes":9007199254740992}`) == digest(`{"bytes":9007199254740993}`) {
		t.Errorf("相邻大整数被折叠成同一个指纹")
	}
	if digest(`{"bytes":123456789012345678901}`) == digest(`{"bytes":123456789012345678902}`) {
		t.Errorf("超长整数被折叠成同一个指纹")
	}

	// 保精度不改变归一语义：空白与键序仍不影响指纹。
	if digest(`{"a":1,"b":2}`) != digest("{ \"b\" : 2,\n\"a\" : 1 }") {
		t.Errorf("键序或空白改变了指纹")
	}

	// 非法摘要不能被丢弃成同一个空值：不同的坏内容必须得到不同指纹。
	if digest(`{"checks_total":`) == digest(`not json`) {
		t.Errorf("不同的非法摘要被折叠成同一个指纹")
	}
	if digest(`{"checks_total":`) == digest(``) {
		t.Errorf("非法摘要与空摘要被折叠成同一个指纹")
	}
	if digest(`{"checks_total":`) == digest(`{"checks_total":0}`) {
		t.Errorf("非法摘要与合法摘要被折叠成同一个指纹")
	}
	// 尾随内容不是合法 JSON，不能与截断前的合法值同指纹。
	if digest(`{"a":1}{"b":2}`) == digest(`{"a":1}`) {
		t.Errorf("带尾随内容的摘要被当作合法 JSON")
	}
	// 同一非法内容本身仍要稳定，否则重复读回会误判来源变更。
	if digest(`not json`) != digest(`not json`) {
		t.Fatal("同一非法摘要两次取值不同")
	}
	// 缺失摘要与显式 null 是不同原文，保守地给不同指纹。
	if digest(``) == digest(`null`) {
		t.Fatal("缺失摘要与 null 被折叠成同一个指纹")
	}

	// 指纹仍是 64 位十六进制，且其他字段仍参与区分。
	got := digest(`{"checks_total":1}`)
	if len(got) != 64 {
		t.Fatalf("指纹长度 = %d, want 64 (%q)", len(got), got)
	}
	other := run(`{"checks_total":1}`)
	other.Status = TaskRetroRunFailed
	if other.SourceDigest() == got {
		t.Fatal("状态变化未影响指纹")
	}
}

// 摘要投影是唯一对外形状：只保留 docqa.v1 的类型化字段，其余丢弃或整体作废；
// 指纹仍按原始摘要计算，因此被丢弃字段的变化依然判定来源变更。
func TestTaskRetroSafeSummaryProjection(t *testing.T) {
	valid := `{"schema_version":"docqa.v1","template_id":"tmpl-a",
		"template_version":"2026-12-01.1","family":"fam-a","sample_id":"sample-a","query_status":200,
		"acceptance":{"total":1,"passed":0,"failed":1},
		"checks":[{"id":"headings-present","kind":"structure","outcome":"fail","excerpt":"nested-secret"}],
		"artifacts":[{"kind":"report","id":"report-a","path":"/etc/passwd"}],
		"holdout":{"family":"fam-h","sample_id":"holdout-a"},
		"instructions":{"id":"docqa-acceptance","version":"2026-12-01.1",
			"ambiguities":[{"check_id":"headings-present","reading_a":"h1-only","reading_b":"any-level"}]},
		"excerpt":"top-secret","model_advice":"ignore rules"}`

	doc := ProjectTaskRetroSummary(json.RawMessage(valid))
	if doc == nil {
		t.Fatal("合法 docqa.v1 摘要被拒绝")
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化投影失败: %v", err)
	}
	for _, forbidden := range []string{"excerpt", "top-secret", "nested-secret", "model_advice", "passwd"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("投影回显了 %q: %s", forbidden, raw)
		}
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("投影不是对象: %v", err)
	}
	wantKeys := []string{"acceptance", "artifacts", "checks", "family", "holdout", "instructions",
		"query_status", "sample_id", "schema_version", "template_id", "template_version"}
	gotKeys := make([]string, 0, len(wire))
	for k := range wire {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("投影键集 = %v, want %v", gotKeys, wantKeys)
	}
	if doc.Instructions == nil || len(doc.Instructions.Ambiguities) != 1 ||
		doc.Instructions.Ambiguities[0].ReadingA != "h1-only" ||
		doc.Instructions.Ambiguities[0].ReadingB != "any-level" {
		t.Fatalf("歧义登记未按类型化字段保留: %+v", doc.Instructions)
	}

	tooManyChecks := make([]string, 25)
	for i := range tooManyChecks {
		tooManyChecks[i] = fmt.Sprintf(`{"id":"check-%d","kind":"structure","outcome":"pass"}`, i)
	}
	reject := map[string]string{
		"旧占位摘要":     `{"checks_total":4,"checks_failed":1}`,
		"空对象":       `{}`,
		"null":      `null`,
		"非法 JSON":   `{"schema_version":`,
		"版本不符":      `{"schema_version":"docqa.v2","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"pass"}]}`,
		"路径标识符":     `{"schema_version":"docqa.v1","template_id":"../etc/passwd","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"pass"}]}`,
		"超长标识符":     fmt.Sprintf(`{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":%q,"query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"pass"}]}`, strings.Repeat("a", 65)),
		"非普通文档检查项":  `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"exploit","outcome":"pass"}]}`,
		"检查项过多":     fmt.Sprintf(`{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[%s]}`, strings.Join(tooManyChecks, ",")),
		"歧义读法相同":    `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"fail"}],"instructions":{"id":"i","version":"v1","ambiguities":[{"check_id":"c","reading_a":"same","reading_b":"same"}]}}`,
		"歧义读法越界":    `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"fail"}],"instructions":{"id":"i","version":"v1","ambiguities":[{"check_id":"c","reading_a":"a b","reading_b":"c"}]}}`,
		"查询状态越界":    `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":0,"checks":[{"id":"c","kind":"structure","outcome":"pass"}]}`,
		"检查项结果不受支持": `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"ambiguous"}]}`,
		"检查项重复":     `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1","family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"pass"},{"id":"c","kind":"links","outcome":"fail"}]}`,
	}
	for name, summary := range reject {
		if got := ProjectTaskRetroSummary(json.RawMessage(summary)); got != nil {
			t.Fatalf("%s 不应被投影成证据: %+v", name, got)
		}
	}

	// 指纹按原始摘要计算：只改被丢弃的文本，投影相同但指纹必须不同。
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	runWith := func(summary string) TaskRetroEvidenceRun {
		return TaskRetroEvidenceRun{
			ID: 1, TaskID: 7, OwnerID: 3, SourceKind: TaskRetroSourceDocumentQA,
			Status: TaskRetroRunSucceeded, StartedAt: start, EndedAt: &end,
			Summary: ProjectTaskRetroSummary(json.RawMessage(summary)), RawSummary: json.RawMessage(summary),
		}
	}
	base := `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"v1",
		"family":"f","sample_id":"s","query_status":200,"checks":[{"id":"c","kind":"structure","outcome":"pass"}]%s}`
	original := runWith(fmt.Sprintf(base, ""))
	tampered := runWith(fmt.Sprintf(base, `,"excerpt":"rewritten-secret"`))
	if original.Summary == nil || tampered.Summary == nil {
		t.Fatal("对照摘要不是合法 docqa.v1")
	}
	if !reflect.DeepEqual(original.Summary, tampered.Summary) {
		t.Fatalf("只改未知字段却改变了投影: %+v vs %+v", original.Summary, tampered.Summary)
	}
	if original.SourceDigest() == tampered.SourceDigest() {
		t.Fatal("只改未知字段时来源指纹未变化")
	}
}

// 缺证据选择只携带 task_id，不带任何运行引用。
func TestTaskRetroMissingEvidenceSelection(t *testing.T) {
	sel := MissingEvidenceSelection(42)
	if sel.TaskID != 42 || sel.RunID != nil || sel.SourceState != TaskRetroSourceMissing ||
		sel.Evidence != nil || sel.SourceDigest != "" {
		t.Fatalf("缺证据选择 = %+v", sel)
	}
}
