package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// doAsRec 用指定 token 发一次请求，返回原始响应（含头）与解析后的 JSON。
func doAsRec(t *testing.T, s *Server, tok, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var req *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		req = httptest.NewRequest(method, path, bytes.NewReader(b))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// assignedCoachToken 建一个指派给 traineeID 的教练并返回其 token。
func assignedCoachToken(t *testing.T, s *Server, traineeID int64, prefix string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: prefix + "-" + serverUniqueSuffix(), DisplayName: prefix,
		PassHash: "x", Role: db.RoleCoach,
	})
	if err != nil {
		t.Fatalf("建教练失败: %v", err)
	}
	if err := s.m.pg.AssignCoach(u.ID, traineeID); err != nil {
		t.Fatalf("指派教练失败: %v", err)
	}
	t.Cleanup(func() {
		_ = s.m.pg.UnassignCoach(u.ID, traineeID)
		_, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID)
	})
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatalf("签 token 失败: %v", err)
	}
	return tok
}

// taskActivityText 把某探索的全部活动拼成文本，用于泄露断言。
func taskActivityText(t *testing.T, s *Server, expID int64) string {
	t.Helper()
	rows, err := s.m.pg.TaskActivity(expID, 1000)
	if err != nil {
		t.Fatalf("读活动失败: %v", err)
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row.Summary)
		b.WriteString("\n")
		b.WriteString(row.Detail)
		b.WriteString("\n")
	}
	return b.String()
}

func countTaskActivity(t *testing.T, s *Server, expID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1`, expID).Scan(&n); err != nil {
		t.Fatalf("统计活动失败: %v", err)
	}
	return n
}

// 候选必须在落库与广播之前被抹掉：活动返回值、DB 行与 SSE 事件都不含明文，
// 复核记录用真实活动 id 作锚点。
func TestFlagCaptureSanitizesBeforePersist(t *testing.T) {
	s, _ := newCTFTestServer(t)
	s.Handler()
	seedPlatformKey(t, s)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
	})
	task, _ := s.m.Task(taskID)
	flag := "flag{capture_" + serverUniqueSuffix() + "}"

	ch, unsub := s.engine.Broadcaster().Subscribe(taskID)
	defer unsub()

	act := s.engine.emitActivity(task, db.Activity{
		Worker: "work#1", Kind: "tool_result", Tool: "curl",
		Summary: "读取远程响应", Detail: "noise ... " + flag + " ... tail",
	})
	if act.ID == 0 {
		t.Fatal("活动未落库")
	}
	if strings.Contains(act.Summary+act.Detail, flag) {
		t.Fatalf("emitActivity 返回值泄漏候选: %+v", act)
	}
	if !strings.Contains(act.Detail, "[REDACTED_FLAG]") {
		t.Fatalf("detail 应留下脱敏占位: %q", act.Detail)
	}

	var stored db.TaskActivityRow
	found := false
	rows, err := s.m.pg.TaskActivity(task.ExpID, 1000)
	if err != nil {
		t.Fatalf("读活动失败: %v", err)
	}
	for _, row := range rows {
		if row.ID == act.ID {
			stored, found = row, true
		}
	}
	if !found {
		t.Fatalf("活动 %d 未落库", act.ID)
	}
	if strings.Contains(stored.Summary+stored.Detail, flag) || !strings.Contains(stored.Detail, "[REDACTED_FLAG]") {
		t.Fatalf("落库活动泄漏候选: %+v", stored)
	}

	select {
	case ev := <-ch:
		if ev.ID != act.ID {
			t.Fatalf("首个 SSE 事件应是本次活动: %+v", ev)
		}
		if strings.Contains(ev.Summary+ev.Detail, flag) {
			t.Fatalf("SSE 事件泄漏候选: %+v", ev)
		}
	default:
		t.Fatal("未广播本次活动")
	}

	review, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID))
	if err != nil || review == nil {
		t.Fatalf("工具输出应登记候选: row=%+v err=%v", review, err)
	}
	if review.Source != db.FlagReviewSourceActivityCapture || review.ActivityID == nil || *review.ActivityID != act.ID {
		t.Fatalf("候选来源/锚点错误: source=%q anchor=%v activity=%d", review.Source, review.ActivityID, act.ID)
	}

	// 候选也可能只出现在 summary 里（detail 为空），同样处理。
	taskID2 := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "misc"}})
	task2, _ := s.m.Task(taskID2)
	flag2 := "flag{summary_" + serverUniqueSuffix() + "}"
	act2 := s.engine.emitActivity(task2, db.Activity{Worker: "work#2", Kind: "result", Summary: "最终得到 " + flag2})
	if strings.Contains(act2.Summary, flag2) || !strings.Contains(act2.Summary, "[REDACTED_FLAG]") {
		t.Fatalf("summary 泄漏候选: %q", act2.Summary)
	}
	if txt := taskActivityText(t, s, task2.ExpID); strings.Contains(txt, flag2) {
		t.Fatalf("summary 候选落库泄漏: %s", txt)
	}
}

// 捕获登记产生的系统说明不得再触发捕获（无递归），说明本身不含候选，且暂停
// 发生在产出落库之后：活动行恰好新增两条（产出 + 说明）。
func TestFlagCaptureSystemNoteDoesNotRecurseOrLeak(t *testing.T) {
	s, _ := newCTFTestServer(t)
	s.Handler()
	seedPlatformKey(t, s)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	task, _ := s.m.Task(taskID)
	flag := "flag{recursion_" + serverUniqueSuffix() + "}"
	base := countTaskActivity(t, s, task.ExpID)

	act := s.engine.emitActivity(task, db.Activity{
		Worker: "work#1", Kind: "tool_result", Tool: "cat", Detail: "输出 " + flag,
	})
	if act.ID == 0 {
		t.Fatal("产出未落库")
	}
	if got, want := countTaskActivity(t, s, task.ExpID), base+2; got != want {
		t.Fatalf("活动条数 = %d, want %d（递归或漏写）", got, want)
	}
	if txt := taskActivityText(t, s, task.ExpID); strings.Contains(txt, flag) {
		t.Fatalf("活动泄漏候选: %s", txt)
	}
	if txt := taskActivityText(t, s, task.ExpID); !strings.Contains(txt, "已登记候选 flag") {
		t.Fatalf("缺少候选登记的系统说明: %s", txt)
	}
	var reviews int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM task_flag_reviews WHERE task_id=$1`, mustParseInt64(taskID)).Scan(&reviews); err != nil {
		t.Fatal(err)
	}
	if reviews != 1 {
		t.Fatalf("候选登记次数 = %d, want 1", reviews)
	}
	if !s.engine.IsPaused(taskID) {
		t.Fatal("登记候选后自动解题必须暂停")
	}
}

// writeup 的候选/Flag/反馈只对 owner 或任务归属人可见；指派给该学员的 coach
// 仍可拿到 writeup，但响应与 markdown 都不含候选、历史候选与反馈，且 no-store。
func TestWriteupFlagReviewVisibleToOwnerOnly(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag1 := "flag{hist_" + serverUniqueSuffix() + "}"
	flag2 := "flag{live_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: flagSHA256(flag1), VerifyMode: verifyModeManual},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1, Order: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": flagSHA256(flag1)}}),
		}},
	})
	task, _ := s.m.Task(taskID)

	if code, out := do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": flag1}); code != 200 || out["pass"] != true {
		t.Fatalf("人工探针应命中: %d %v", code, out)
	}
	firstID := pendingReviewID(t, s, mustParseInt64(taskID))
	if code, out := do("POST", "/api/tasks/"+taskID+"/flag-review/"+itoa64(firstID),
		map[string]any{"decision": "rejected", "feedback": "平台提示 " + flag1 + " 形状不对"}); code != 200 {
		t.Fatalf("rejected = %d %v", code, out)
	}
	// 第二个候选走同一条登记通路（探针 checkpoint 仍指向旧哈希，直接登记）。
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag2, nil); err != nil || !created {
		t.Fatalf("登记第二个候选失败: created=%v err=%v", created, err)
	}
	secondID := pendingReviewID(t, s, mustParseInt64(taskID))

	ownTok := mustTestToken(t, s)
	rec, out := doAsRec(t, s, ownTok, "GET", "/api/tasks/"+taskID+"/writeup", nil)
	if rec.Code != 200 {
		t.Fatalf("owner writeup = %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("writeup Cache-Control = %q, want no-store", got)
	}
	view := writeupFlagReview(t, out)
	if view == nil || view["candidate"] != flag2 {
		t.Fatalf("owner 应看到最新候选: %v", view)
	}
	hist, _ := out["flag_review_history"].([]any)
	if len(hist) != 1 {
		t.Fatalf("owner 应看到 1 条历史: %v", out["flag_review_history"])
	}
	if old, _ := hist[0].(map[string]any); old["candidate"] != flag1 || !strings.Contains(old["feedback"].(string), flag1) {
		t.Fatalf("owner 历史应含上一候选与反馈: %v", hist[0])
	}
	if md, _ := out["markdown"].(string); !strings.Contains(md, flag2) {
		t.Fatalf("owner 报告应含最新候选: %s", md)
	}

	coachTok := assignedCoachToken(t, s, 1, "assigned-coach")
	rec, out = doAsRec(t, s, coachTok, "GET", "/api/tasks/"+taskID+"/writeup", nil)
	if rec.Code != 200 {
		t.Fatalf("指派 coach writeup = %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("coach writeup Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	for _, secret := range []string{flag1, flag2, "形状不对"} {
		if strings.Contains(body, secret) {
			t.Fatalf("coach writeup 泄漏 %q: %s", secret, body)
		}
	}
	if view := writeupFlagReview(t, out); view != nil {
		t.Fatalf("coach 不应拿到 flag_review: %v", view)
	}
	if hist, ok := out["flag_review_history"].([]any); !ok || len(hist) != 0 {
		t.Fatalf("coach 历史必须为空数组: %v", out["flag_review_history"])
	}

	// 指派 coach 仍不能回填结论。
	r, _ := doAsRec(t, s, coachTok, "POST", "/api/tasks/"+taskID+"/flag-review/"+itoa64(secondID),
		map[string]any{"decision": "accepted"})
	if r.Code != 404 {
		t.Fatalf("指派 coach 回填应 404, got %d %s", r.Code, r.Body.String())
	}
	if row, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID)); err != nil || row == nil {
		t.Fatalf("coach 尝试后候选应保持 pending: row=%+v err=%v", row, err)
	}
}
