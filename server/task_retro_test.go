package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 任务复盘 T1 API：默认最新、显式历史、跨任务/跨用户 404、未结束 409、
// 生成后源证据被删除/改写不影响原报告 id、revision 与结论。
func TestTaskRetroAPISelectionAndFrozenReport(t *testing.T) {
	s, _ := newCTFTestServer(t)
	ownerA, tokA := spOwner(t, s, "retro-api-a")
	ownerB, tokB := spOwner(t, s, "retro-api-b")

	newTask := func(ownerID int64, name string) int64 {
		t.Helper()
		task, err := s.m.CreateTask(name+" "+serverUniqueSuffix(), "review the document", nil, 0, 0)
		if err != nil {
			t.Fatalf("建任务失败: %v", err)
		}
		id := mustParseInt64(task.ID)
		if err := s.m.pg.SetTaskOwner(id, ownerID); err != nil {
			t.Fatalf("设任务归属失败: %v", err)
		}
		return id
	}
	seed := func(taskID, ownerID int64, status string, start time.Time, end *time.Time, summary string) int64 {
		t.Helper()
		id, err := s.m.pg.SeedDocumentQAEvidenceRun(taskID, ownerID, status, start, end, json.RawMessage(summary))
		if err != nil {
			t.Fatalf("写证据运行失败: %v", err)
		}
		return id
	}
	ptrTime := func(v time.Time) *time.Time { return &v }

	base := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	taskA := newTask(ownerA.ID, "retro doc A")
	// X 是旧占位摘要；Y 是带嵌套未知字段的 docqa.v1，只有投影字段能出现在响应里。
	runX := seed(taskA, ownerA.ID, db.TaskRetroRunSucceeded, base, ptrTime(base.Add(10*time.Minute)),
		`{"checks_total":4,"checks_failed":1,"excerpt":"x-secret"}`)
	runYSummary := `{"schema_version":"docqa.v1","template_id":"tmpl-a","template_version":"2026-12-01.1",
		"family":"fam-a","sample_id":"sample-a","query_status":200,
		"acceptance":{"total":1,"passed":1,"failed":0},
		"checks":[{"id":"headings-present","kind":"structure","outcome":"pass","excerpt":"y-secret"}],
		"artifacts":[],"excerpt":"y-secret"}`
	runY := seed(taskA, ownerA.ID, db.TaskRetroRunFailed, base.Add(20*time.Minute), ptrTime(base.Add(30*time.Minute)),
		runYSummary)
	runningID := seed(taskA, ownerA.ID, db.TaskRetroRunRunning, base.Add(40*time.Minute), nil, `{"checks_total":0}`)

	// 默认取最新已结束运行；运行中不入列表。
	code, out := spCall(t, s, tokA, "GET", "/api/tasks/"+itoa64(taskA)+"/retro-runs", nil)
	if code != 200 {
		t.Fatalf("retro-runs = %d %v", code, out)
	}
	if got, _ := out["default_run_id"].(float64); int64(got) != runY {
		t.Fatalf("default_run_id = %v, want %d", out["default_run_id"], runY)
	}
	rawRuns, _ := out["runs"].([]any)
	if len(rawRuns) != 2 {
		t.Fatalf("runs = %v, want 2 条已结束运行", out["runs"])
	}
	first, _ := rawRuns[0].(map[string]any)
	if got, _ := first["id"].(float64); int64(got) != runY {
		t.Fatalf("最新运行 = %v, want %d", first["id"], runY)
	}
	for _, r := range rawRuns {
		if m, _ := r.(map[string]any); m != nil {
			if got, _ := m["id"].(float64); int64(got) == runningID {
				t.Fatalf("运行中的证据混入列表: %v", m)
			}
		}
	}
	// 列表只回投影后的类型化摘要：旧占位摘要整条省略，未知字段不出现。
	listRaw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("序列化运行列表失败: %v", err)
	}
	for _, forbidden := range []string{"checks_total", "checks_failed", "excerpt", "x-secret", "y-secret"} {
		if strings.Contains(string(listRaw), forbidden) {
			t.Fatalf("运行列表回显了原始摘要内容 %q: %s", forbidden, listRaw)
		}
	}
	firstSummary, _ := first["summary"].(map[string]any)
	if firstSummary == nil || firstSummary["schema_version"] != db.TaskRetroEvidenceSchemaV1 ||
		firstSummary["template_version"] != "2026-12-01.1" {
		t.Fatalf("运行列表摘要不是安全投影: %v", first["summary"])
	}
	if second, _ := rawRuns[1].(map[string]any); second != nil {
		if _, ok := second["summary"]; ok {
			t.Fatalf("旧占位摘要不应被投影成 summary: %v", second)
		}
	}

	// 显式 X 冻结 X；不指定则拒绝（存在可选运行时不能自报缺证据）。
	code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": runX}},
	})
	if code != 201 {
		t.Fatalf("生成报告 = %d %v", code, out)
	}
	reportX, _ := out["id"].(float64)
	if got, _ := out["revision"].(float64); got != 1 {
		t.Fatalf("首份 revision = %v, want 1", out["revision"])
	}
	sel := reportSelection(t, out)
	if got, _ := sel["run_id"].(float64); int64(got) != runX {
		t.Fatalf("冻结运行 = %v, want %d", sel["run_id"], runX)
	}
	if sel["source_state"] != db.TaskRetroSourceOK {
		t.Fatalf("source_state = %v, want ok", sel["source_state"])
	}
	// 旧占位摘要不能当证据，但每条选择仍必须得到一条「先补证据」决策。
	decisions := retroList(t, out, "decisions")
	if len(decisions) != 1 {
		t.Fatalf("decisions = %d, want 1（每条选择都要有决策）", len(decisions))
	}
	assertRetroKeys(t, decisions[0], "task_id", "run_id", "state", "basis", "missing", "next_step")
	if decisions[0]["state"] != taskRetroDecisionNeedEvidence {
		t.Fatalf("旧占位摘要决策 = %v, want need_evidence", decisions[0]["state"])
	}
	if got, _ := decisions[0]["run_id"].(float64); int64(got) != runX {
		t.Fatalf("决策运行引用 = %v, want %d", decisions[0]["run_id"], runX)
	}
	if missing := retroStrings(t, decisions[0]["missing"]); !retroHasString(missing, "summary_unsupported") {
		t.Fatalf("缺项 = %v, want summary_unsupported", missing)
	}
	assertEmptyArray(t, out, "patterns")
	assertEmptyArray(t, out, "candidates")
	// 生成报告同时冻结技能调用统计：runX 没有覆盖记录也没有调用事件，
	// 只能是「未观测」，不能写成 0 次调用。
	frozenUsage, ok := out["skill_usage"].(map[string]any)
	if !ok {
		t.Fatalf("skill_usage = %v, want 冻结对象", out["skill_usage"])
	}
	if frozenUsage["state"] != db.TaskRetroObservationUnobserved ||
		frozenUsage["selected_runs"] != float64(1) || frozenUsage["unobserved_runs"] != float64(1) {
		t.Fatalf("skill_usage = %v, want 未观测且选中 1 个运行", frozenUsage)
	}
	if _, has := frozenUsage["effectiveness"]; has {
		t.Fatalf("未观测不应给出效果结论: %v", frozenUsage)
	}

	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": nil}},
	}); code != 409 {
		t.Fatalf("存在已结束运行时 run_id:null = %d %v, want 409", code, out)
	}
	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": runningID}},
	}); code != 409 {
		t.Fatalf("未结束运行 = %d %v, want 409", code, out)
	}

	// 另一任务的运行、另一用户的运行都按 404 处理，不泄漏存在性。
	taskB := newTask(ownerA.ID, "retro doc B")
	runTaskB := seed(taskB, ownerA.ID, db.TaskRetroRunSucceeded, base, ptrTime(base.Add(5*time.Minute)), `{}`)
	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": runTaskB}},
	}); code != 404 {
		t.Fatalf("跨任务运行 = %d %v, want 404", code, out)
	}
	taskC := newTask(ownerB.ID, "retro doc C")
	runTaskC := seed(taskC, ownerB.ID, db.TaskRetroRunSucceeded, base, ptrTime(base.Add(5*time.Minute)), `{}`)
	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskC, "run_id": runTaskC}},
	}); code != 404 {
		t.Fatalf("跨用户任务 = %d %v, want 404", code, out)
	}
	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": nil}, {"task_id": taskA, "run_id": runX}},
	}); code != 400 {
		t.Fatalf("重复 task_id = %d %v, want 400", code, out)
	}
	if code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{},
	}); code != 400 {
		t.Fatalf("空选择 = %d %v, want 400", code, out)
	}

	// 没有任何已结束运行时允许 run_id:null，并标为缺证据。
	taskD := newTask(ownerA.ID, "retro doc D")
	code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskD, "run_id": nil}},
	})
	if code != 201 {
		t.Fatalf("缺证据生成 = %d %v", code, out)
	}
	sel = reportSelection(t, out)
	if sel["run_id"] != nil || sel["source_state"] != db.TaskRetroSourceMissing {
		t.Fatalf("缺证据选择 = %v, want run_id:null source_state:missing", sel)
	}

	// 回读授权快照：跨 owner 与不存在都是 404。
	code, out = spCall(t, s, tokA, "GET", "/api/task-retros/"+itoa64(int64(reportX)), nil)
	if code != 200 {
		t.Fatalf("回读报告 = %d %v", code, out)
	}
	if got, _ := out["revision"].(float64); got != 1 {
		t.Fatalf("回读 revision = %v, want 1", out["revision"])
	}
	if code, out = spCall(t, s, tokB, "GET", "/api/task-retros/"+itoa64(int64(reportX)), nil); code != 404 {
		t.Fatalf("跨 owner 回读 = %d %v, want 404", code, out)
	}
	if code, out = spCall(t, s, tokA, "GET", "/api/task-retros/"+itoa64(int64(reportX)+1_000_000), nil); code != 404 {
		t.Fatalf("不存在报告 = %d %v, want 404", code, out)
	}

	// 删除源证据：原 id/revision/结论不变，来源标为不可用。
	if _, err := s.m.pg.Exec(`DELETE FROM task_retro_evidence_runs WHERE id=$1`, runX); err != nil {
		t.Fatalf("删除源证据失败: %v", err)
	}
	code, out = spCall(t, s, tokA, "GET", "/api/task-retros/"+itoa64(int64(reportX)), nil)
	if code != 200 {
		t.Fatalf("删除源证据后回读 = %d %v", code, out)
	}
	if got, _ := out["id"].(float64); int64(got) != int64(reportX) {
		t.Fatalf("报告 id 变化: %v", out["id"])
	}
	if got, _ := out["revision"].(float64); got != 1 {
		t.Fatalf("报告 revision 变化: %v", out["revision"])
	}
	sel = reportSelection(t, out)
	if sel["source_state"] != db.TaskRetroSourceUnavailable {
		t.Fatalf("删除后 source_state = %v, want unavailable", sel["source_state"])
	}
	ev, _ := sel["evidence"].(map[string]any)
	if ev == nil || ev["status"] != db.TaskRetroRunSucceeded {
		t.Fatalf("冻结证据被删除影响: %v", sel["evidence"])
	}

	// 改写源证据摘要：报告内容仍是冻结值，来源标为已变更。
	code, out = spCall(t, s, tokA, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": runY}},
	})
	if code != 201 {
		t.Fatalf("生成 Y 报告 = %d %v", code, out)
	}
	reportY := out["id"].(float64)
	if d := retroList(t, out, "decisions"); len(d) != 1 || d[0]["state"] != taskRetroDecisionNoRerun {
		t.Fatalf("docqa.v1 全通过决策 = %v, want no_rerun", out["decisions"])
	}
	// 改写只发生在被投影丢弃的字段上：来源标为已变更，冻结快照与结论不变。
	if _, err := s.m.pg.Exec(`UPDATE task_retro_evidence_runs SET summary=$2 WHERE id=$1`,
		runY, json.RawMessage(`{"schema_version":"docqa.v1","template_id":"tmpl-a",
			"template_version":"2026-12-01.1","family":"fam-a","sample_id":"sample-a","query_status":200,
			"acceptance":{"total":1,"passed":1,"failed":0},
			"checks":[{"id":"headings-present","kind":"structure","outcome":"pass","excerpt":"rewritten-secret"}],
			"artifacts":[],"excerpt":"rewritten-secret"}`)); err != nil {
		t.Fatalf("改写源证据失败: %v", err)
	}
	code, out = spCall(t, s, tokA, "GET", "/api/task-retros/"+itoa64(int64(reportY)), nil)
	if code != 200 {
		t.Fatalf("改写源证据后回读 = %d %v", code, out)
	}
	sel = reportSelection(t, out)
	if sel["source_state"] != db.TaskRetroSourceChanged {
		t.Fatalf("改写后 source_state = %v, want changed", sel["source_state"])
	}
	if d := retroList(t, out, "decisions"); len(d) != 1 || d[0]["state"] != taskRetroDecisionNoRerun {
		t.Fatalf("来源变更改写了冻结结论: %v", out["decisions"])
	}
	ev, _ = sel["evidence"].(map[string]any)
	summary, _ := ev["summary"].(map[string]any)
	if summary == nil || summary["template_version"] != "2026-12-01.1" {
		t.Fatalf("冻结摘要被改写: %v", ev["summary"])
	}
	readRaw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("序列化回读报告失败: %v", err)
	}
	for _, forbidden := range []string{"rewritten-secret", "y-secret", "excerpt"} {
		if strings.Contains(string(readRaw), forbidden) {
			t.Fatalf("回读报告回显了原始摘要内容 %q: %s", forbidden, readRaw)
		}
	}
}

func reportSelection(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	raw, ok := out["selections"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("响应缺少 selections: %v", out)
	}
	sel, ok := raw[0].(map[string]any)
	if !ok {
		t.Fatalf("selections[0] 不是对象: %v", raw[0])
	}
	return sel
}

func assertEmptyArray(t *testing.T, out map[string]any, key string) {
	t.Helper()
	arr, ok := out[key].([]any)
	if !ok || len(arr) != 0 {
		t.Fatalf("%s = %v, want 空数组", key, out[key])
	}
}
