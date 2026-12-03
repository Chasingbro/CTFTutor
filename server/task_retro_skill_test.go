package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// retroSkillCall 在独立 mux 上验证 T3 路由的 handler 语义：
// owner 鉴权、任务/运行归属校验、只读。是否挂在生产 mux 上由
// TestTaskRetroSkillRoutesOnHandler 单独证明。
func retroSkillCall(t *testing.T, s *Server, tok, method, path string) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	s.registerTaskRetroSkillRoutes(mux)
	h := s.requireAuth(mux)
	r := httptest.NewRequest(method, path, nil)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// 任务复盘 T3 API：只读统计与目录，未授权 401、非 owner 403、越权 404、
// 无 mutation 端点；生产采集未接线时显式标 fixture_only / unobserved。
func TestTaskRetroSkillAPIReadOnly(t *testing.T) {
	s, _ := newCTFTestServer(t)
	ownerA, tokA := spOwner(t, s, "retro-skill-a")
	_, tokB := spOwner(t, s, "retro-skill-b")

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
	taskA := newTask(ownerA.ID, "retro skill A")
	taskB := newTask(ownerA.ID, "retro skill B")

	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seedRun := func(taskID, ownerID int64, status string, start time.Time, end *time.Time) int64 {
		t.Helper()
		id, err := s.m.pg.SeedDocumentQAEvidenceRun(taskID, ownerID, status, start, end,
			json.RawMessage(`{"checks_total":3}`))
		if err != nil {
			t.Fatalf("写证据运行失败: %v", err)
		}
		return id
	}
	endA := base.Add(5 * time.Minute)
	runA := seedRun(taskA, ownerA.ID, db.TaskRetroRunSucceeded, base, &endA)
	endB := base.Add(15 * time.Minute)
	runB := seedRun(taskB, ownerA.ID, db.TaskRetroRunSucceeded, base.Add(10*time.Minute), &endB)
	runRunning := seedRun(taskA, ownerA.ID, db.TaskRetroRunRunning, base.Add(30*time.Minute), nil)

	rev := db.TaskRetroSkillRevision([]byte("# doc-qa-lint v1\n"))
	if err := s.m.pg.RecordDocumentQASkillCoverage(runA, taskA, ownerA.ID, db.TaskRetroSkillCoverageComplete); err != nil {
		t.Fatalf("记录完整观测失败: %v", err)
	}
	for _, ev := range []struct {
		invID  string
		status string
	}{
		{"inv-1", db.TaskRetroSkillStatusSucceeded},
		{"inv-2", db.TaskRetroSkillStatusSucceeded},
		{"inv-3", db.TaskRetroSkillStatusFailed},
	} {
		if _, _, err := s.m.pg.RecordDocumentQASkillInvocation(db.TaskRetroSkillInvocation{
			RunID: runA, TaskID: taskA, OwnerID: ownerA.ID, InvocationID: ev.invID,
			SkillID: "doc-qa-lint", SkillRevision: rev, Status: ev.status,
		}); err != nil {
			t.Fatalf("写调用事件 %s 失败: %v", ev.invID, err)
		}
	}

	num := func(m map[string]any, key string) int {
		v, _ := m[key].(float64)
		return int(v)
	}
	usagePath := "/api/tasks/" + itoa64(taskA) + "/retro-skill-usage?run_id=" + itoa64(runA)

	code, out := retroSkillCall(t, s, tokA, "GET", usagePath)
	if code != 200 {
		t.Fatalf("读调用统计 = %d %v", code, out)
	}
	if out["observation_mode"] != db.TaskRetroSkillObservationModeFixture || out["production_observed"] != false {
		t.Fatalf("观测来源标记 = %v/%v, want fixture_only 且生产未观测",
			out["observation_mode"], out["production_observed"])
	}
	stats, _ := out["usage"].(map[string]any)
	if stats == nil {
		t.Fatalf("响应缺少 usage: %v", out)
	}
	if num(stats, "selected_runs") != 1 || num(stats, "complete_runs") != 1 ||
		num(stats, "partial_runs") != 0 || num(stats, "unobserved_runs") != 0 ||
		stats["state"] != db.TaskRetroObservationComplete {
		t.Fatalf("观测覆盖 = %v, want 1/1 完整", stats)
	}
	if num(stats, "successes") != 2 || num(stats, "failures") != 1 || num(stats, "hit_tasks") != 1 {
		t.Fatalf("调用计数 = %v, want 2 成功 1 失败 1 命中任务", stats)
	}
	if stats["effectiveness"] != db.TaskRetroSkillEffectUnverified {
		t.Fatalf("效果标记 = %v, want %q", stats["effectiveness"], db.TaskRetroSkillEffectUnverified)
	}

	// 未指定运行、跨任务运行、未结束运行都不出具统计。
	if code, out = retroSkillCall(t, s, tokA, "GET", "/api/tasks/"+itoa64(taskA)+"/retro-skill-usage"); code != 400 {
		t.Fatalf("缺 run_id = %d %v, want 400", code, out)
	}
	if code, out = retroSkillCall(t, s, tokA, "GET",
		"/api/tasks/"+itoa64(taskA)+"/retro-skill-usage?run_id="+itoa64(runB)); code != 404 {
		t.Fatalf("跨任务运行 = %d %v, want 404", code, out)
	}
	if code, out = retroSkillCall(t, s, tokA, "GET",
		"/api/tasks/"+itoa64(taskA)+"/retro-skill-usage?run_id="+itoa64(runRunning)); code != 404 {
		t.Fatalf("未结束运行 = %d %v, want 404", code, out)
	}
	if code, out = retroSkillCall(t, s, tokA, "GET",
		"/api/tasks/"+itoa64(taskA)+"/retro-skill-usage?run_id=not-a-number"); code != 400 {
		t.Fatalf("非法 run_id = %d %v, want 400", code, out)
	}

	// 鉴权与只读：无 token 401、非 owner 403、越权任务 404、无 mutation 端点。
	if code, _ = retroSkillCall(t, s, "", "GET", usagePath); code != 401 {
		t.Fatalf("无 token = %d, want 401", code)
	}
	trainee, err := s.m.pg.CreateUser(db.User{
		Username: "retro-skill-trainee-" + serverUniqueSuffix(), DisplayName: "trainee",
		PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatalf("建 trainee 失败: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, trainee.ID) })
	tokT, err := signJWTFor(s.jwtKey, trainee)
	if err != nil {
		t.Fatalf("签 trainee token 失败: %v", err)
	}
	if code, _ = retroSkillCall(t, s, tokT, "GET", usagePath); code != 403 {
		t.Fatalf("非 owner = %d, want 403", code)
	}
	if code, _ = retroSkillCall(t, s, tokB, "GET", usagePath); code != 404 {
		t.Fatalf("跨 owner 读任务 = %d, want 404", code)
	}
	if code, _ = retroSkillCall(t, s, tokA, "POST", usagePath); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 调用统计 = %d, want 405（无 mutation 端点）", code)
	}

	// 技能目录：只读显式范围目录；未接线时空态且不创建路径。
	scope := t.TempDir()
	body := "---\nname: doc-qa-lint\ndescription: 惰性文档质检\n---\n\n# doc-qa-lint\n"
	if err := os.MkdirAll(filepath.Join(scope, "doc-qa-lint"), 0o755); err != nil {
		t.Fatalf("建技能目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(scope, "doc-qa-lint", "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("写 SKILL.md 失败: %v", err)
	}
	SetTaskRetroSkillCatalogRoot(scope)
	t.Cleanup(func() { SetTaskRetroSkillCatalogRoot("") })

	code, out = retroSkillCall(t, s, tokA, "GET", "/api/task-retro-skill-catalog")
	if code != 200 {
		t.Fatalf("读技能目录 = %d %v", code, out)
	}
	if out["available"] != true || out["production_observed"] != false {
		t.Fatalf("目录可用性 = %v/%v", out["available"], out["production_observed"])
	}
	skills, _ := out["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("目录条目 = %v, want 1 条", out["skills"])
	}
	entry, _ := skills[0].(map[string]any)
	if entry["skill_id"] != "doc-qa-lint" || entry["revision"] != db.TaskRetroSkillRevision([]byte(body)) {
		t.Fatalf("目录条目 = %v, want 范围技能与内容指纹", entry)
	}

	absent := filepath.Join(t.TempDir(), "not-wired")
	SetTaskRetroSkillCatalogRoot(absent)
	code, out = retroSkillCall(t, s, tokA, "GET", "/api/task-retro-skill-catalog")
	if code != 200 || out["available"] != false {
		t.Fatalf("未接线目录 = %d %v, want 200 空态", code, out)
	}
	if entries, _ := out["skills"].([]any); len(entries) != 0 {
		t.Fatalf("未接线目录条目 = %v, want 空", out["skills"])
	}
	if _, statErr := os.Stat(absent); !os.IsNotExist(statErr) {
		t.Fatalf("目录读取创建了路径: %v", statErr)
	}
	if code, _ = retroSkillCall(t, s, tokA, "POST", "/api/task-retro-skill-catalog"); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 技能目录 = %d, want 405", code)
	}
}

// 任务复盘 T3 接线：两个 GET 必须挂在 s.Handler() 的生产 mux 上。
// 只在测试自建 mux 上注册，前端按 /api 调用时会落到前端兜底 handler，
// 表现为 404 而不是 handler 的 400/200。
func TestTaskRetroSkillRoutesOnHandler(t *testing.T) {
	s, _ := newCTFTestServer(t)
	// 复用库里的 uid=1 未必是 owner，newCTFTestServer 的 do 闭包固定用该 UID，
	// 拿不到生产 mux 的 owner 鉴权。这里新建 owner 走 spCall，鉴权与归属检查不变。
	_, tok := spOwner(t, s, "retro-skill-routes")
	// 目录范围是包级变量，显式置空以免依赖同包其它用例的清理顺序。
	SetTaskRetroSkillCatalogRoot("")
	t.Cleanup(func() { SetTaskRetroSkillCatalogRoot("") })

	// 目录：owner 可达且返回未接线的空态。
	code, out := spCall(t, s, tok, "GET", "/api/task-retro-skill-catalog", nil)
	if code != http.StatusOK || out["available"] != false || out["production_observed"] != false {
		t.Fatalf("生产 mux 读技能目录 = %d %v, want 200 且未接线空态", code, out)
	}

	// 调用统计：路径已匹配则缺 run_id 由 handler 判 400；未注册会是 404。
	task, err := s.m.CreateTask("retro-skill-routes-"+serverUniqueSuffix(), "review the document", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	usagePath := "/api/tasks/" + task.ID + "/retro-skill-usage"
	code, out = spCall(t, s, tok, "GET", usagePath, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("生产 mux 读调用统计 = %d %v, want 400（缺 run_id）", code, out)
	}

	// 注册在生产 mux 不等于绕开鉴权：无 token 仍须 401。
	r := httptest.NewRequest("GET", "/api/task-retro-skill-catalog", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 读技能目录 = %d, want 401", rec.Code)
	}
}

// 任务复盘 T3→T1 接线：生成报告时按选中的运行冻结技能调用统计。
// 观测未覆盖的运行只能是「未观测」；一条运行都没选中的新报告记「无运行」，
// 不用零调用冒充结论；读回报告不重算、不写任何观测行。
func TestTaskRetroReportFreezesSkillUsage(t *testing.T) {
	s, _ := newCTFTestServer(t)
	owner, tok := spOwner(t, s, "retro-freeze")

	newTask := func(name string) int64 {
		t.Helper()
		task, err := s.m.CreateTask(name+" "+serverUniqueSuffix(), "review the document", nil, 0, 0)
		if err != nil {
			t.Fatalf("建任务失败: %v", err)
		}
		id := mustParseInt64(task.ID)
		if err := s.m.pg.SetTaskOwner(id, owner.ID); err != nil {
			t.Fatalf("设任务归属失败: %v", err)
		}
		return id
	}
	taskA := newTask("retro freeze A")
	taskB := newTask("retro freeze B")
	taskC := newTask("retro freeze C")

	base := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	seed := func(taskID int64, start time.Time) int64 {
		t.Helper()
		end := start.Add(5 * time.Minute)
		id, err := s.m.pg.SeedDocumentQAEvidenceRun(taskID, owner.ID, db.TaskRetroRunSucceeded,
			start, &end, json.RawMessage(`{"checks_total":3}`))
		if err != nil {
			t.Fatalf("写证据运行失败: %v", err)
		}
		return id
	}
	runA := seed(taskA, base)
	runB := seed(taskB, base.Add(time.Hour))

	if err := s.m.pg.RecordDocumentQASkillCoverage(runA, taskA, owner.ID,
		db.TaskRetroSkillCoverageComplete); err != nil {
		t.Fatalf("记录完整观测失败: %v", err)
	}
	// 同一技能两个装载版本：汇总必须按 SkillID + 版本分开，不能并成一行。
	for _, ev := range []struct{ invID, rev, status string }{
		{"freeze-1", "rev-1", db.TaskRetroSkillStatusSucceeded},
		{"freeze-2", "rev-2", db.TaskRetroSkillStatusSucceeded},
		{"freeze-3", "rev-2", db.TaskRetroSkillStatusFailed},
	} {
		if _, _, err := s.m.pg.RecordDocumentQASkillInvocation(db.TaskRetroSkillInvocation{
			RunID: runA, TaskID: taskA, OwnerID: owner.ID, InvocationID: ev.invID,
			SkillID: "doc-qa-lint", SkillRevision: ev.rev, Status: ev.status,
		}); err != nil {
			t.Fatalf("写调用事件 %s 失败: %v", ev.invID, err)
		}
	}

	ledgerCounts := func() (invocations, coverage int) {
		t.Helper()
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM task_retro_skill_invocations WHERE owner_id=$1`,
			owner.ID).Scan(&invocations); err != nil {
			t.Fatalf("统计调用行失败: %v", err)
		}
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM task_retro_skill_coverage WHERE owner_id=$1`,
			owner.ID).Scan(&coverage); err != nil {
			t.Fatalf("统计覆盖行失败: %v", err)
		}
		return invocations, coverage
	}
	num := func(m map[string]any, key string) int {
		v, _ := m[key].(float64)
		return int(v)
	}
	frozenJSON := func(t *testing.T, out map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(out["skill_usage"])
		if err != nil {
			t.Fatalf("序列化 skill_usage 失败: %v", err)
		}
		return string(raw)
	}

	invBefore, covBefore := ledgerCounts()

	code, out := spCall(t, s, tok, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{
			{"task_id": taskA, "run_id": runA},
			{"task_id": taskB, "run_id": runB},
			{"task_id": taskC, "run_id": nil},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("生成批量报告 = %d %v", code, out)
	}
	reportID := int64(out["id"].(float64))
	frozen, ok := out["skill_usage"].(map[string]any)
	if !ok {
		t.Fatalf("skill_usage 不是冻结对象: %v", out["skill_usage"])
	}
	if num(frozen, "selected_runs") != 2 || num(frozen, "complete_runs") != 1 ||
		num(frozen, "partial_runs") != 0 || num(frozen, "unobserved_runs") != 1 ||
		frozen["state"] != db.TaskRetroObservationPartial {
		t.Fatalf("冻结观测覆盖 = %v, want 2 选中 / 1 完整 / 1 未观测", frozen)
	}
	if num(frozen, "successes") != 2 || num(frozen, "failures") != 1 || num(frozen, "hit_tasks") != 1 {
		t.Fatalf("冻结调用计数 = %v, want 2 成功 1 失败 1 命中任务", frozen)
	}
	if frozen["effectiveness"] != db.TaskRetroSkillEffectUnverified {
		t.Fatalf("冻结效果标记 = %v, want %q", frozen["effectiveness"], db.TaskRetroSkillEffectUnverified)
	}
	skills, _ := frozen["skills"].([]any)
	if len(skills) != 2 {
		t.Fatalf("按版本汇总 = %v, want 2 个版本", frozen["skills"])
	}
	for i, want := range []struct {
		rev        string
		succ, fail int
		hit        int
	}{
		{"rev-1", 1, 0, 1},
		{"rev-2", 1, 1, 1},
	} {
		row, _ := skills[i].(map[string]any)
		if row["skill_id"] != "doc-qa-lint" || row["skill_revision"] != want.rev ||
			num(row, "successes") != want.succ || num(row, "failures") != want.fail ||
			num(row, "hit_tasks") != want.hit {
			t.Fatalf("skills[%d] = %v, want %+v", i, skills[i], want)
		}
	}
	if invAfter, covAfter := ledgerCounts(); invAfter != invBefore || covAfter != covBefore {
		t.Fatalf("生成报告写了观测行：调用 %d→%d，覆盖 %d→%d", invBefore, invAfter, covBefore, covAfter)
	}
	frozenAtCreate := frozenJSON(t, out)

	// 读回按同一个 id 拿到同一份冻结统计：不重算、不写回。
	code, out = spCall(t, s, tok, "GET", "/api/task-retros/"+itoa64(reportID), nil)
	if code != http.StatusOK {
		t.Fatalf("回读报告 = %d %v", code, out)
	}
	if got := frozenJSON(t, out); got != frozenAtCreate {
		t.Fatalf("回读 skill_usage = %s, want %s", got, frozenAtCreate)
	}

	// 清空观测账本：已冻结报告不变；新报告回落「未观测」，而不是 0 次调用。
	if _, err := s.m.pg.Exec(`DELETE FROM task_retro_skill_invocations WHERE owner_id=$1`, owner.ID); err != nil {
		t.Fatalf("删除调用事件失败: %v", err)
	}
	if _, err := s.m.pg.Exec(`DELETE FROM task_retro_skill_coverage WHERE owner_id=$1`, owner.ID); err != nil {
		t.Fatalf("删除覆盖记录失败: %v", err)
	}
	code, out = spCall(t, s, tok, "GET", "/api/task-retros/"+itoa64(reportID), nil)
	if code != http.StatusOK {
		t.Fatalf("清空观测后回读 = %d %v", code, out)
	}
	if got := frozenJSON(t, out); got != frozenAtCreate {
		t.Fatalf("观测变化改写了冻结统计: %s", got)
	}

	code, out = spCall(t, s, tok, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskA, "run_id": runA}},
	})
	if code != http.StatusCreated {
		t.Fatalf("清空观测后重新生成 = %d %v", code, out)
	}
	unobserved, ok := out["skill_usage"].(map[string]any)
	if !ok {
		t.Fatalf("重新生成的 skill_usage 不是对象: %v", out["skill_usage"])
	}
	if unobserved["state"] != db.TaskRetroObservationUnobserved ||
		num(unobserved, "selected_runs") != 1 || num(unobserved, "unobserved_runs") != 1 ||
		num(unobserved, "complete_runs") != 0 {
		t.Fatalf("无观测覆盖 = %v, want 未观测", unobserved)
	}
	if _, has := unobserved["effectiveness"]; has {
		t.Fatalf("未观测不应给出效果结论: %v", unobserved)
	}

	// 一条运行都没选中的新报告：明确的「无运行」状态，不带调用计数。
	code, out = spCall(t, s, tok, "POST", "/api/task-retros", map[string]any{
		"selections": []map[string]any{{"task_id": taskC, "run_id": nil}},
	})
	if code != http.StatusCreated {
		t.Fatalf("缺证据报告 = %d %v", code, out)
	}
	noRun, ok := out["skill_usage"].(map[string]any)
	if !ok {
		t.Fatalf("缺证据报告的 skill_usage 不是对象: %v", out["skill_usage"])
	}
	if noRun["state"] != "no_runs" || num(noRun, "selected_runs") != 0 {
		t.Fatalf("无运行状态 = %v, want state:no_runs 且 selected_runs:0", noRun)
	}
	if rows, _ := noRun["skills"].([]any); len(rows) != 0 {
		t.Fatalf("无运行状态的技能行 = %v, want 空", noRun["skills"])
	}
	if _, has := noRun["successes"]; has {
		t.Fatalf("无运行状态不该给出调用计数: %v", noRun)
	}
	if note, _ := noRun["note"].(string); !strings.Contains(note, "没有选中") {
		t.Fatalf("无运行状态说明 = %q", note)
	}
}
