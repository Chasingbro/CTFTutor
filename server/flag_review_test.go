package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// writeupFlagReview 从 writeup 响应里取复核视图；没有记录返回 nil。
func writeupFlagReview(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	raw, present := out["flag_review"]
	if !present {
		t.Fatalf("writeup 响应缺少 flag_review 字段: %v", out)
	}
	if raw == nil {
		return nil
	}
	view, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("flag_review 不是对象: %T", raw)
	}
	return view
}

func pendingReviewID(t *testing.T, s *Server, taskID int64) int64 {
	t.Helper()
	row, err := s.m.pg.PendingTaskFlagReview(taskID)
	if err != nil || row == nil {
		t.Fatalf("读取 pending 候选失败: row=%+v err=%v", row, err)
	}
	return row.ID
}

func mustTestToken(t *testing.T, s *Server) string {
	t.Helper()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatalf("签 token 失败: %v", err)
	}
	return tok
}

func coachToken(t *testing.T, s *Server, prefix string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: prefix + "-" + serverUniqueSuffix(), DisplayName: prefix,
		PassHash: "x", Role: db.RoleCoach,
	})
	if err != nil {
		t.Fatalf("建教练失败: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatalf("签 token 失败: %v", err)
	}
	return tok
}

// submit_flag 工具产出的候选必须登记为 pending，writeup 按冻结契约返回
// flag_review / flag_review_history，且候选不进入任务 DTO。
func TestFlagReviewWriteupContract(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{cand_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: flagSHA256(flag), VerifyMode: verifyModeAuto},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1, Order: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": flagSHA256(flag)}}),
		}},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	raw, _ := json.Marshal(map[string]string{"value": flag})
	res, err := s.submitFlagTool(task).Call(context.Background(), raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("submit_flag 失败: %v %s", err, res.Flatten())
	}

	code, out := do("GET", "/api/tasks/"+taskID+"/writeup", nil)
	if code != 200 {
		t.Fatalf("writeup = %d %v", code, out)
	}
	view := writeupFlagReview(t, out)
	if view == nil {
		t.Fatal("登记候选后 writeup 必须带 flag_review")
	}
	if view["state"] != db.FlagReviewPending || view["candidate"] != flag || view["source"] != db.FlagReviewSourceSubmitFlag {
		t.Fatalf("flag_review = %v", view)
	}
	if got, _ := view["feedback"].(string); got != "" {
		t.Fatalf("pending 的 feedback 应为空: %v", view["feedback"])
	}
	if _, present := view["reviewed_at"]; present {
		t.Fatalf("pending 不应带 reviewed_at: %v", view)
	}
	if _, present := view["created_at"]; !present {
		t.Fatalf("flag_review 缺少 created_at: %v", view)
	}
	if hist, ok := out["flag_review_history"].([]any); !ok || len(hist) != 0 {
		t.Fatalf("flag_review_history 必须是空数组: %v", out["flag_review_history"])
	}
	md, _ := out["markdown"].(string)
	for _, want := range []string{flag, "pending"} {
		if !strings.Contains(md, want) {
			t.Fatalf("报告缺少 %q: %s", want, md)
		}
	}

	// 普通任务 DTO 不得带候选明文。
	code, taskOut := do("GET", "/api/tasks/"+taskID, nil)
	if code != 200 {
		t.Fatalf("task = %d %v", code, taskOut)
	}
	if body, _ := json.Marshal(taskOut); strings.Contains(string(body), flag) {
		t.Fatalf("任务 DTO 泄露候选: %s", body)
	}

	// 复核链路响应 no-store。
	req := httptest.NewRequest("GET", "/api/tasks/"+taskID+"/writeup", nil)
	req.Header.Set("Authorization", "Bearer "+mustTestToken(t, s))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("writeup Cache-Control = %q, want no-store", got)
	}
}

// 人工探针命中后登记候选；owner accepted 原子落 done，重复/旧结论按幂等与 409
// 处理，非 owner 与错误 id 按 404/400 拒绝。
func TestFlagReviewDecisionContract(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{manual_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: flagSHA256(flag), VerifyMode: verifyModeManual},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1, Order: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": flagSHA256(flag)}}),
		}},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": flag})
	if code != 200 || out["pass"] != true {
		t.Fatalf("人工探针应命中: %d %v", code, out)
	}
	reviewID := pendingReviewID(t, s, mustParseInt64(taskID))
	path := "/api/tasks/" + taskID + "/flag-review/" + itoa64(reviewID)

	var results int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1`, mustParseInt64(taskID)).Scan(&results); err != nil {
		t.Fatal(err)
	}

	code, out = do("POST", path, map[string]any{"decision": "accepted", "feedback": "平台通过"})
	if code != 200 || out["state"] != db.FlagReviewAccepted {
		t.Fatalf("accepted = %d %v", code, out)
	}
	task, _ := s.m.Task(taskID)
	if lifecycle := task.lifecycleSnapshot(); lifecycle.Status != "done" {
		t.Fatalf("accepted 后内存状态应同步 done: %+v", lifecycle)
	}
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM tasks WHERE id=$1`, mustParseInt64(taskID)).Scan(&status); err != nil || status != "done" {
		t.Fatalf("accepted 后库状态 = %q err=%v", status, err)
	}
	// 人工结论不得伪造探针结果，也不得改写探针历史。
	var after int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1`, mustParseInt64(taskID)).Scan(&after); err != nil || after != results {
		t.Fatalf("accepted 不应写探针结果: before=%d after=%d err=%v", results, after, err)
	}

	// 同一结论重复提交幂等；相反结论 409 并返回当前状态。
	code, out = do("POST", path, map[string]any{"decision": "accepted", "feedback": "重复"})
	if code != 200 || out["state"] != db.FlagReviewAccepted {
		t.Fatalf("重复 accepted 应幂等: %d %v", code, out)
	}
	code, out = do("POST", path, map[string]any{"decision": "rejected", "feedback": "改判"})
	if code != 409 || out["state"] != db.FlagReviewAccepted {
		t.Fatalf("旧结论应 409 + state: %d %v", code, out)
	}

	code, out = do("GET", "/api/tasks/"+taskID+"/writeup", nil)
	if code != 200 {
		t.Fatalf("writeup = %d %v", code, out)
	}
	view := writeupFlagReview(t, out)
	if view == nil || view["state"] != db.FlagReviewAccepted || view["feedback"] != "平台通过" {
		t.Fatalf("accepted 的 flag_review = %v", view)
	}
	if _, present := view["reviewed_at"]; !present {
		t.Fatalf("accepted 应带 reviewed_at: %v", view)
	}
	hist, ok := out["flag_review_history"].([]any)
	if !ok || len(hist) != 0 {
		t.Fatalf("单条记录时 history 为空: %v", out["flag_review_history"])
	}

	// 非 owner 与错误 id。
	coach := coachToken(t, s, "flag-coach")
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"decision":"rejected"}`))
	req.Header.Set("Authorization", "Bearer "+coach)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("非 owner 回填应 404, got %d %s", rec.Code, rec.Body.String())
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/flag-review/"+itoa64(reviewID+9999), map[string]any{"decision": "accepted"})
	if code != 404 {
		t.Fatalf("未知 review 应 404: %d %v", code, out)
	}
	code, _ = do("POST", path, map[string]any{"decision": "maybe"})
	if code != 400 {
		t.Fatalf("非法 decision 应 400: %d", code)
	}
}

// rejected：清 verified flag 与 flag checkpoint 完成事实，把反馈变成 planner
// 可见事实，并按既有准入恢复；用户此前暂停的任务保持暂停。
func TestFlagReviewRejectedResumesAndClearsEvidence(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{reject_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: flagSHA256(flag), VerifyMode: verifyModeManual},
		Checkpoints: []db.Checkpoint{
			{ID: "flag", Title: "提交 flag", Weight: 1, Order: 1,
				Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
					"spec": map[string]any{"expected_sha256": flagSHA256(flag)}})},
			{ID: "c1", Title: "回显", Weight: 1, Order: 2,
				Probe: probeJSON(map[string]any{"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "missing"}})},
		},
	})
	if err := writeTestFile(t, s, taskID, "answer.txt", "ok"); err != nil {
		t.Fatal(err)
	}
	if code, out := do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": flag}); code != 200 || out["pass"] != true {
		t.Fatalf("探针应命中: %d %v", code, out)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != flag {
		t.Fatalf("探针通过应记 verified flag: %+v err=%v", card, err)
	}
	if !s.engine.IsPaused(taskID) {
		t.Fatal("登记候选后自动解题应暂停")
	}
	reviewID := pendingReviewID(t, s, mustParseInt64(taskID))
	// 模拟另一条 checkpoint 已完成：拒绝只能清 flag 那条，其他证据保留。
	dbTask, _ := s.m.pg.GetTask(mustParseInt64(taskID))
	if _, err := s.m.pg.Exploration(dbTask.ExplorationID).AddNode(db.KindFact,
		map[string]any{"text": "回显通过", "checkpoint_id": "c1"}, 0, "confirmed", "probe", nil); err != nil {
		t.Fatal(err)
	}

	code, out := do("POST", "/api/tasks/"+taskID+"/flag-review/"+itoa64(reviewID),
		map[string]any{"decision": "rejected", "feedback": "平台提示格式不对"})
	if code != 200 || out["state"] != db.FlagReviewRejected {
		t.Fatalf("rejected = %d %v", code, out)
	}
	card, _, _, err = s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != "" {
		t.Fatalf("rejected 后 verified flag 应清空: %+v err=%v", card, err)
	}
	var flagFacts, c1Facts, feedbackFacts int
	if err := s.m.pg.QueryRow(`
SELECT count(*) FILTER (WHERE payload->>'checkpoint_id'='flag'),
       count(*) FILTER (WHERE payload->>'checkpoint_id'='c1'),
       count(*) FILTER (WHERE payload->>'flag_review'='rejected')
  FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact'`, dbTask.ExplorationID).
		Scan(&flagFacts, &c1Facts, &feedbackFacts); err != nil {
		t.Fatal(err)
	}
	if flagFacts != 0 || c1Facts != 1 || feedbackFacts != 1 {
		t.Fatalf("flagFacts=%d c1Facts=%d feedbackFacts=%d", flagFacts, c1Facts, feedbackFacts)
	}
	var feedbackText string
	if err := s.m.pg.QueryRow(`SELECT payload->>'text' FROM exploration_nodes
 WHERE exploration_id=$1 AND payload->>'flag_review'='rejected' LIMIT 1`, dbTask.ExplorationID).Scan(&feedbackText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(feedbackText, "平台提示格式不对") || strings.Contains(feedbackText, flag) {
		t.Fatalf("反馈事实应含反馈且不含 flag: %q", feedbackText)
	}
	task, _ := s.m.Task(taskID)
	if s.engine.IsPaused(taskID) {
		// 允许因并发排队而暂停，但不能再被「等待人工验证」挡着。
		if !task.lifecycleSnapshot().Queued {
			t.Fatal("rejected 后应解除等待（非排队原因暂停）")
		}
	}
	if lifecycle := task.lifecycleSnapshot(); lifecycle.Paused || isTerminalStatus(lifecycle.Status) {
		t.Fatalf("rejected 恢复后不应暂停/终态: %+v", lifecycle)
	}
	// rejected 阻断 done，但仍允许按原预算超时（不是 waiting）。
	if ok, why := s.engine.ctfCompletionAllowed(taskID); ok || !strings.Contains(why, "未通过") {
		t.Fatalf("rejected 后不得判完成: ok=%v why=%q", ok, why)
	}
	if won, err := s.m.SetTaskStatusGuarded(taskID, "done"); err != nil || won {
		t.Fatalf("rejected 后 done 必须被 SQL 闸门拒绝: won=%v err=%v", won, err)
	}
	if won, err := s.m.SetTaskStatusGuarded(taskID, "timeout"); err != nil || !won {
		t.Fatalf("rejected 后应允许原预算超时: won=%v err=%v", won, err)
	}
}

// rejected 必须带反馈说明：空白反馈在服务端 400 且不改动复核状态；带反馈的
// rejected 之后，同结论重复仍幂等 200、相反结论仍 409 + 当前状态。
func TestFlagReviewRejectedRequiresFeedback(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{blank_feedback_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: flagSHA256(flag), VerifyMode: verifyModeManual},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1, Order: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": flagSHA256(flag)}}),
		}},
	})
	if code, out := do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": flag}); code != 200 || out["pass"] != true {
		t.Fatalf("探针应命中: %d %v", code, out)
	}
	reviewID := pendingReviewID(t, s, mustParseInt64(taskID))
	path := "/api/tasks/" + taskID + "/flag-review/" + itoa64(reviewID)
	for _, body := range []map[string]any{
		{"decision": "rejected"},
		{"decision": "rejected", "feedback": ""},
		{"decision": "rejected", "feedback": "   \n\t"},
	} {
		code, out := do("POST", path, body)
		if code != 400 {
			t.Fatalf("空白反馈应 400: body=%v got %d %v", body, code, out)
		}
	}
	row, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID))
	if err != nil || row == nil || row.ID != reviewID {
		t.Fatalf("400 不得改动复核记录: row=%+v err=%v", row, err)
	}

	code, out := do("POST", path, map[string]any{"decision": "rejected", "feedback": "平台提示长度不对"})
	if code != 200 || out["state"] != db.FlagReviewRejected {
		t.Fatalf("带反馈的 rejected = %d %v", code, out)
	}
	code, out = do("POST", path, map[string]any{"decision": "rejected", "feedback": "重复"})
	if code != 200 || out["state"] != db.FlagReviewRejected {
		t.Fatalf("重复 rejected 应幂等: %d %v", code, out)
	}
	code, out = do("POST", path, map[string]any{"decision": "accepted", "feedback": "改判"})
	if code != 409 || out["state"] != db.FlagReviewRejected {
		t.Fatalf("相反结论应 409 + 当前状态: %d %v", code, out)
	}
}

// rejected 的反馈在进入 planner 事实与通用活动（等同 SSE 广播内容）前必须脱敏：
// 本题全部已知候选（含历史、含非 flag{} 形态）、通用 flag 形态与常见凭据都不
// 能出现；复核账本与 writeup 报告视图保留人工原文。
func TestFlagReviewRejectedFeedbackRedacted(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", VerifyMode: verifyModeManual},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	suffix := serverUniqueSuffix()
	historyFlag := "flag{history_" + suffix + "}"
	historyHex := "c0ffee" + suffix
	currentFlag := "flag{current_" + suffix + "}"
	// 两条历史候选：一条 flag 形态、一条十六进制口令形态，都已被拒绝。
	for _, cand := range []string{historyFlag, historyHex} {
		if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, cand, nil); err != nil || !created {
			t.Fatalf("登记历史候选失败: created=%v err=%v", created, err)
		}
		row, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID))
		if err != nil || row == nil {
			t.Fatalf("读取历史 pending 失败: row=%+v err=%v", row, err)
		}
		if res, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
			TaskID: mustParseInt64(taskID), ReviewID: row.ID, ActorID: 1,
			Decision: db.FlagReviewRejected, Feedback: "历史未通过",
		}); err != nil || !res.Changed {
			t.Fatalf("历史候选拒绝失败: %+v err=%v", res, err)
		}
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, currentFlag, nil); err != nil || !created {
		t.Fatalf("登记当前候选失败: created=%v err=%v", created, err)
	}
	reviewID := pendingReviewID(t, s, mustParseInt64(taskID))
	ch, cancelSub := s.engine.Broadcaster().Subscribe(taskID)
	defer cancelSub()

	raw := "平台提示格式不对：旧值 " + historyFlag + " 与新值 " + currentFlag + " 都被拒；" +
		"token " + historyHex + "；Authorization: Bearer sk_liveAAAABBBBCCCC；" +
		"password=Hunter2Pass；参考 flag{leak_generic}"
	code, out := do("POST", "/api/tasks/"+taskID+"/flag-review/"+itoa64(reviewID),
		map[string]any{"decision": "rejected", "feedback": raw})
	if code != 200 || out["state"] != db.FlagReviewRejected {
		t.Fatalf("rejected = %d %v", code, out)
	}

	leaks := []string{historyFlag, historyHex, currentFlag, "flag{leak_generic}", "sk_liveAAAABBBBCCCC", "Hunter2Pass"}
	assertNoLeak := func(where, text string) {
		t.Helper()
		for _, secret := range leaks {
			if strings.Contains(text, secret) {
				t.Fatalf("%s 泄露了 %q: %s", where, secret, text)
			}
		}
	}

	dbTask, err := s.m.pg.GetTask(mustParseInt64(taskID))
	if err != nil || dbTask == nil {
		t.Fatalf("读任务失败: %+v err=%v", dbTask, err)
	}
	var factText string
	if err := s.m.pg.QueryRow(`SELECT payload->>'text' FROM exploration_nodes
 WHERE exploration_id=$1 AND payload->>'flag_review'='rejected' ORDER BY id DESC LIMIT 1`,
		dbTask.ExplorationID).Scan(&factText); err != nil {
		t.Fatalf("读反馈事实失败: %v", err)
	}
	if !strings.Contains(factText, "平台提示格式不对") {
		t.Fatalf("反馈事实应保留人工结论要点: %q", factText)
	}
	assertNoLeak("planner 反馈事实", factText)

	acts, err := s.m.pg.TaskActivity(dbTask.ExplorationID, 500)
	if err != nil {
		t.Fatalf("读活动失败: %v", err)
	}
	var general strings.Builder
	for _, a := range acts {
		general.WriteString(a.Summary)
		general.WriteString("\n")
		general.WriteString(a.Detail)
		general.WriteString("\n")
	}
	if !strings.Contains(general.String(), "人工平台验证未通过") {
		t.Fatalf("通用活动应记录复核结果: %s", general.String())
	}
	assertNoLeak("通用活动", general.String())

	var streamed strings.Builder
drain:
	for {
		select {
		case a := <-ch:
			streamed.WriteString(a.Summary)
			streamed.WriteString("\n")
			streamed.WriteString(a.Detail)
			streamed.WriteString("\n")
		default:
			break drain
		}
	}
	if streamed.Len() == 0 {
		t.Fatal("rejected 应广播一条活动")
	}
	assertNoLeak("SSE 广播", streamed.String())

	// 报告视图保留人工原文（受控保留，不是泄漏到通用通道）。
	code, out = do("GET", "/api/tasks/"+taskID+"/writeup", nil)
	if code != 200 {
		t.Fatalf("writeup = %d %v", code, out)
	}
	view := writeupFlagReview(t, out)
	if view == nil || view["feedback"] != raw {
		t.Fatalf("writeup 应保留人工原文: %v", view)
	}

	// 密文解不开时不能退化为通用脱敏：无格式候选会被整段漏进事实与活动，
	// 必须整体 fail closed 返回安全占位。
	var enc string
	if err := s.m.pg.QueryRow(`SELECT flag_enc FROM task_flag_reviews WHERE id=$1`, reviewID).Scan(&enc); err != nil {
		t.Fatalf("读候选密文失败: %v", err)
	}
	if _, err := s.m.pg.Exec(`UPDATE task_flag_reviews SET flag_enc=$2 WHERE id=$1`, reviewID, "not-a-ciphertext"); err != nil {
		t.Fatalf("改写候选密文失败: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`UPDATE task_flag_reviews SET flag_enc=$2 WHERE id=$1`, reviewID, enc)
	})
	got := s.redactFlagReviewFeedback(task, "平台提示 "+historyHex+" 与 "+currentFlag+" 都不对")
	if got != flagReviewFeedbackPlaceholder {
		t.Fatalf("解密失败应返回安全占位: %q", got)
	}
}

// 用户题目不约束 flag 长度，短口令式候选同样可能是真实答案：已知候选不论
// 长短（含非 flag{} 形态）都必须精确隐藏，去重与首尾空白不影响结果。
func TestFlagReviewRedactorHidesEveryKnownCandidate(t *testing.T) {
	red := flagReviewRedactor(db.ChallengeCard{Category: "misc"},
		[]string{"x7", " a1b ", "deadbeef", "x7", "", "   "})
	got := red.Redact("x7 和 a1b 与 deadbeef 都未通过；连写 x7x7")
	for _, cand := range []string{"x7", "a1b", "deadbeef"} {
		if strings.Contains(got, cand) {
			t.Fatalf("已知候选 %q 未被隐藏: %s", cand, got)
		}
	}
	if !strings.Contains(got, "[REDACTED_FLAG]") {
		t.Fatalf("未产生脱敏占位: %s", got)
	}
}

// pending 期间：完成判定、終态写入、引擎启动/领取与派题都必须挡住。
func TestPendingFlagReviewBlocksAutomation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{hold_" + serverUniqueSuffix() + "}"
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: flagSHA256(flag), VerifiedFlag: flag},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": flagSHA256(flag)}}),
		}},
	})
	task, _ := s.m.Task(taskID)
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}
	if ok, why := s.engine.ctfCompletionAllowed(taskID); ok || !strings.Contains(why, "待人工") {
		t.Fatalf("pending 不得判完成: ok=%v why=%q", ok, why)
	}
	if won, err := s.m.SetTaskStatusGuarded(taskID, "timeout"); err != nil || won {
		t.Fatalf("pending 不得超时收尾: won=%v err=%v", won, err)
	}
	if won, err := s.m.SetTaskStatusGuarded(taskID, "done"); err != nil || won {
		t.Fatalf("pending 不得落 done: won=%v err=%v", won, err)
	}
	// 重启/恢复路径：Run 直接返回且保持暂停，不留下引擎循环。
	s.engine.Run(s.ctx, task)
	if s.engine.Started(taskID) {
		t.Fatal("pending 期间 Run 不得启动引擎")
	}
	if !s.engine.IsPaused(taskID) {
		t.Fatal("pending 期间引擎必须保持暂停")
	}
	// 新的意图不得被领取。
	intentID, err := s.m.pg.Exploration(task.ExpID).AddIntent(map[string]any{"summary": "探测"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	_ = intentID
	if got := s.engine.claimNext(task, "work#1"); got != nil {
		t.Fatalf("pending 期间不得领取新意图: %+v", got)
	}
	// 准入（继续）也必须拒绝。
	if _, err := s.admitTask(task, "resume"); err == nil {
		t.Fatal("pending 期间准入必须拒绝")
	}
}

// 产出捕获只认工具输出与最终结论；thinking/用户输入/意图/失败输出都不登记。
func TestFlagCaptureOnlyFromProducedOutput(t *testing.T) {
	s, _ := newCTFTestServer(t)
	s.Handler() // 接线产出捕获（registerFlagReviewRoutes 与 Handler 同点）
	seedPlatformKey(t, s)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
	})
	task, _ := s.m.Task(taskID)
	for _, kind := range []string{"text", "user", "intent", "thinking", "tool_use"} {
		if _, cand := s.scanActivityFlagCandidate(task, db.Activity{Kind: kind, Summary: "示例 flag{not_a_product}"}); cand != "" {
			t.Fatalf("%s 活动不得登记候选", kind)
		}
	}
	if _, cand := s.scanActivityFlagCandidate(task, db.Activity{Kind: "tool_result", IsError: true, Detail: "flag{error_out}"}); cand != "" {
		t.Fatal("失败输出不得登记候选")
	}
	if row, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID)); err != nil || row != nil {
		t.Fatalf("非产出活动不得登记: row=%+v err=%v", row, err)
	}

	// 工具输出落库后由引擎捕获点登记，并带上活动锚点。
	activity := s.engine.emitActivity(task, db.Activity{
		Worker: "work#1", Kind: "tool_result", Tool: "cat",
		Detail: "noise ... flag{captured_ok} ... tail",
	})
	if activity.ID == 0 {
		t.Fatal("活动未落库")
	}
	row, err := s.m.pg.PendingTaskFlagReview(mustParseInt64(taskID))
	if err != nil || row == nil {
		t.Fatalf("工具输出应登记候选: row=%+v err=%v", row, err)
	}
	if row.Source != db.FlagReviewSourceActivityCapture || row.ActivityID == nil || *row.ActivityID != activity.ID {
		t.Fatalf("候选来源/锚点错误: source=%q anchor=%v activity=%d", row.Source, row.ActivityID, activity.ID)
	}
}

// 协作 finding 的 flag 在落库后登记为候选（走真实 CollabService 通路）。
func TestWorkerFindingFlagRegistersCandidate(t *testing.T) {
	s, svc, cap, intentID, task := setupWorkerCollab(t, "flag{collab_review}")
	seedPlatformKey(t, s)
	if _, err := svc.RecordFinding(context.Background(), cap, intentID, 1, "op-flag-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "flag", Summary: "拿到 flag", Flag: "flag{collab_review}",
	}); err != nil {
		t.Fatalf("finding 落库失败: %v", err)
	}
	row, err := s.m.pg.PendingTaskFlagReview(task.ID)
	if err != nil || row == nil {
		t.Fatalf("finding 的 flag 应登记候选: row=%+v err=%v", row, err)
	}
	if row.Source != db.FlagReviewSourceWorkerFinding {
		t.Fatalf("source = %q, want worker_finding", row.Source)
	}
	// pending 期间不得再领取新意图。
	if _, err := svc.ClaimAnyWork(cap, "claim-hold-"+serverUniqueSuffix(), 0); err == nil {
		t.Fatal("pending 期间 ClaimAnyWork 必须拒绝")
	}
}
