package server

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// arena 评测批次（P6）的 fixture 用例：假平台 + 独立测试库，全链路不触真实 Arena。
// 题项的通过与否由 probe 裁决（测试里以「外部求解端已结算」直接落库模拟），
// 平台 report 只作为成绩归一的来源。

// arenaBatchBindAttempt 建一个绑定若干 arena 题的 attempt（假平台），返回库内 attempt id。
func arenaBatchBindAttempt(t *testing.T, do func(string, string, any) (int, map[string]any),
	accountID int64, competitionID string, taskIDs []int64) int64 {
	t.Helper()
	bindings := make([]map[string]any, 0, len(taskIDs))
	for i, id := range taskIDs {
		bindings = append(bindings, map[string]any{"task_id": id, "challenge_id": "ch-" + strconv.Itoa(i+1)})
	}
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": competitionID, "bindings": bindings,
	})
	if code != 201 {
		t.Fatalf("建 attempt: %d (%v)", code, out)
	}
	return int64(out["attempt"].(map[string]any)["id"].(float64))
}

// arenaBatchCreate 从 attempt 建 arena 评测批次，返回 batch id 与响应体。
func arenaBatchCreate(t *testing.T, do func(string, string, any) (int, map[string]any),
	attemptID int64, taskIDs []int64, attemptTimeout, batchSeconds int) (int64, map[string]any) {
	t.Helper()
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/evaluations"
	code, out := do("POST", path, map[string]any{
		"title": "arena-batch", "task_ids": taskIDs,
		"attempt_timeout_seconds": attemptTimeout, "batch_seconds": batchSeconds,
		"max_concurrency": 1, "max_attempts": 1,
	})
	if code != 201 {
		t.Fatalf("建 arena 批次: %d (%v)", code, out)
	}
	batchID, _ := out["batch_id"].(float64)
	if batchID <= 0 {
		t.Fatalf("响应缺少 batch_id: %v", out)
	}
	return int64(batchID), out
}

func runningArenaBatchAttempts(t *testing.T, s *Server, batchID int64) []db.EvaluationAttempt {
	t.Helper()
	attempts, err := s.m.pg.RunningAttemptsForBatch(batchID)
	if err != nil {
		t.Fatalf("读在途尝试: %v", err)
	}
	return attempts
}

// settleArenaBatchAttempt 模拟外部求解端结算唯一在途尝试（平台 verdict 只是信号，
// 判定仍由 probe 侧的题项状态体现，这里直接落终态）。
func settleArenaBatchAttempt(t *testing.T, s *Server, batchID int64, status, reason string) {
	t.Helper()
	running := runningArenaBatchAttempts(t, s, batchID)
	if len(running) != 1 {
		t.Fatalf("在途尝试数 = %d, want 1", len(running))
	}
	won, err := s.m.pg.FinishEvaluationAttempt(running[0].ID, status, reason)
	if err != nil || !won {
		t.Fatalf("结算尝试 %d: won=%v err=%v", running[0].ID, won, err)
	}
	if err := s.m.pg.FinishEvaluationItem(running[0].ItemID, status); err != nil {
		t.Fatalf("结算题项: %v", err)
	}
}

func arenaTaskScopeRows(t *testing.T, s *Server, taskID int64) int {
	t.Helper()
	rows, err := s.m.Assets().ListTaskScope(taskID)
	if err != nil {
		t.Fatalf("读任务范围: %v", err)
	}
	return len(rows)
}

// TestArenaBatchLifecycleBindsAttemptAndClosesIdempotent 覆盖 P6 的主验收：
// 创建（绑定 attempt）→ 窗口校验通过 → 调度 items（环境经 attempt 入口启动）→
// 结束（report 归一 + close 收回）→ 重复收口幂等。
func TestArenaBatchLifecycleBindsAttemptAndClosesIdempotent(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	fake.setReport(map[string]any{
		"attempt_id": "att-1", "score": 300.0, "max_score": 500.0, "solved": 2, "total": 2,
		"challenges": []map[string]any{
			{"challenge_id": "ch-1", "name": "web", "solved": true, "points": 200},
			{"challenge_id": "ch-2", "name": "pwn", "solved": true, "points": 100},
		},
	})
	task1 := seedEvaluationTemplate(t, s, "flag{arena-batch-1}")
	task2 := seedEvaluationTemplate(t, s, "flag{arena-batch-2}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-batch", []int64{task1, task2})

	// 假平台声明 expires_at=2030，窗口足够。
	batchID, out := arenaBatchCreate(t, do, attemptID, []int64{task1, task2}, 600, 3600)
	if out["status"] != "pending" {
		t.Fatalf("窗口充足时批次状态 = %v, want pending (%v)", out["status"], out)
	}
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if batch.RuntimeKind != db.RuntimeKindArena || batch.ArenaAttemptID == nil || *batch.ArenaAttemptID != attemptID {
		t.Fatalf("批次未绑定 attempt: kind=%q arena_attempt_id=%v want=%d",
			batch.RuntimeKind, batch.ArenaAttemptID, attemptID)
	}
	if batch.BlockReason != "" {
		t.Fatalf("窗口充足却带阻断原因: %q", batch.BlockReason)
	}
	var snapJSON string
	if err := s.m.pg.QueryRow(`SELECT snapshot::text FROM evaluation_items
		WHERE batch_id=$1 AND ordinal=1`, batchID).Scan(&snapJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapJSON, `"challenge_id": "ch-1"`) || !strings.Contains(snapJSON, `"attempt_db_id"`) {
		t.Fatalf("题项快照缺少 arena 段: %s", snapJSON)
	}

	// 启动：与 CLI 批次同一租约入口。
	if ok, cerr := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); cerr != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, cerr)
	}

	// 第一次推进：派第一个题项，环境经 attempt environment 入口启动。
	s.tickEvaluations()
	if _, _, _, _, env := fake.counts(); env < 1 {
		t.Fatalf("环境启动调用 = %d, want >=1", env)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
		t.Fatalf("在途尝试 = %d, want 1（max_concurrency=1）", len(got))
	}
	items, err := s.m.pg.ListBatchItems(batchID)
	if err != nil || len(items) != 2 {
		t.Fatalf("题项 = %d, %v", len(items), err)
	}
	if items[0].Status != "running" || items[1].Status != "pending" {
		t.Fatalf("题项状态 = %q/%q, want running/pending", items[0].Status, items[1].Status)
	}
	if rows := arenaTaskScopeRows(t, s, task1); rows != 1 {
		t.Fatalf("题项环境启动后 task1 范围行 = %d, want 1", rows)
	}

	// 外部求解端结算第一题 → 推进第二题。
	settleArenaBatchAttempt(t, s, batchID, "passed", "arena_submission_accepted")
	s.tickEvaluations()
	if _, _, _, _, env := fake.counts(); env < 2 {
		t.Fatalf("第二题环境启动调用 = %d, want >=2", env)
	}
	settleArenaBatchAttempt(t, s, batchID, "passed", "arena_submission_accepted")

	// 收口：report 归一落库 + 平台 close + 范围收回 + 批次 completed。
	s.tickEvaluations()
	done, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || done.Status != "completed" {
		t.Fatalf("批次终态 = %q, %v, want completed", done.Status, err)
	}
	if _, _, _, closeCalls, _ := fake.counts(); closeCalls != 1 {
		t.Fatalf("平台 close 调用 = %d, want 1", closeCalls)
	}
	if fake.reportCount() != 1 {
		t.Fatalf("report 拉取次数 = %d, want 1", fake.reportCount())
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("attempt 未收回: %+v, %v", closed, err)
	}
	for _, taskID := range []int64{task1, task2} {
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
			t.Fatalf("close 后 task %d 仍残留 %d 行范围", taskID, rows)
		}
	}

	// 指标：arena report 归一后出现在既有指标接口，token 账本按 unavailable 标注。
	code, metrics := do("GET", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/metrics", nil)
	if code != 200 {
		t.Fatalf("读指标: %d (%v)", code, metrics)
	}
	if metrics["runtime_kind"] != db.RuntimeKindArena {
		t.Fatalf("metrics.runtime_kind = %v, want arena", metrics["runtime_kind"])
	}
	if metrics["token_status"] != "unavailable" {
		t.Fatalf("metrics.token_status = %v, want unavailable（arena 无本机账本）", metrics["token_status"])
	}
	arena, _ := metrics["arena"].(map[string]any)
	if arena == nil || arena["score"].(float64) != 300 || arena["solved"].(float64) != 2 {
		t.Fatalf("metrics.arena = %v, want score=300 solved=2", metrics["arena"])
	}

	// 同页对比：TSecBench 口径批次与 arena 批次并列，arena 侧带平台成绩。
	owner, err := ensureArenaTestOwner(t, s)
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: owner.ID, Title: "base", RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{{Name: "tsec-1"}},
	})
	if err != nil {
		t.Fatalf("建对照批次: %v", err)
	}
	code, cmp := do("GET", "/api/ctf/evaluations/compare?base="+strconv.FormatInt(baseID, 10)+
		"&cand="+strconv.FormatInt(batchID, 10), nil)
	if code != 200 {
		t.Fatalf("对比指标: %d (%v)", code, cmp)
	}
	candSide, _ := cmp["cand"].(map[string]any)
	if candSide == nil || candSide["runtime_kind"] != db.RuntimeKindArena {
		t.Fatalf("对比 cand 侧 = %v, want runtime_kind=arena", cmp["cand"])
	}
	candArena, _ := candSide["arena"].(map[string]any)
	if candArena == nil || candArena["max_score"].(float64) != 500 {
		t.Fatalf("对比 cand 侧未带 arena 成绩: %v", candSide)
	}
	if baseSide, _ := cmp["base"].(map[string]any); baseSide != nil && baseSide["arena"] != nil {
		t.Fatalf("非 arena 批次不应有 arena 段: %v", baseSide)
	}

	// 幂等：重复收口不再拉 report、不重复打平台、不改 closed_at。
	closedBefore := *closed.ClosedAt
	if err := s.finishArenaBatch(done, "completed", ""); err != nil {
		t.Fatalf("重复收口: %v", err)
	}
	if fake.reportCount() != 1 {
		t.Fatalf("重复收口又拉了 report: %d", fake.reportCount())
	}
	if _, _, _, closeCalls, _ := fake.counts(); closeCalls != 1 {
		t.Fatalf("重复收口又打了平台 close: %d", closeCalls)
	}
	again, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || again.ClosedAt == nil || !again.ClosedAt.Equal(closedBefore) {
		t.Fatalf("重复收口改动了 closed_at: %v -> %v (%v)", closedBefore, again.ClosedAt, err)
	}
}

// TestArenaBatchWindowInsufficientBlocks 覆盖窗口不足阻断：批次照常落库但 blocked，
// block_reason 写明剩余窗口；closed attempt 直接拒绝建批。
func TestArenaBatchWindowInsufficientBlocks(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-window}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-window", []int64{taskID})

	// 窗口压到 30 秒，单次尝试要 120 秒。
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=now()+interval '30 seconds' WHERE id=$1`,
		attemptID); err != nil {
		t.Fatal(err)
	}
	batchID, out := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 120, 600)
	if out["status"] != "blocked" {
		t.Fatalf("窗口不足时状态 = %v, want blocked (%v)", out["status"], out)
	}
	reason, _ := out["block_reason"].(string)
	if !strings.Contains(reason, "剩余窗口") || !strings.Contains(reason, "小于单次尝试时限 120") {
		t.Fatalf("block_reason 未写明剩余窗口: %q", reason)
	}
	blocked, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || blocked.Status != "blocked" || blocked.BlockReason == "" {
		t.Fatalf("阻断批次落库 = %+v, %v", blocked, err)
	}
	if blocked.ArenaAttemptID == nil || *blocked.ArenaAttemptID != attemptID {
		t.Fatalf("阻断批次丢了 attempt 关联: %v", blocked.ArenaAttemptID)
	}
	// blocked 批次不能启动。
	if code, _ := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/start", nil); code != 409 {
		t.Fatalf("blocked 批次启动 = %d, want 409", code)
	}

	// expires_at 缺失：窗口不可验证，同样阻断。
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=NULL WHERE id=$1`, attemptID); err != nil {
		t.Fatal(err)
	}
	_, out = arenaBatchCreate(t, do, attemptID, []int64{taskID}, 120, 600)
	if out["status"] != "blocked" || !strings.Contains(out["block_reason"].(string), "未声明 expires_at") {
		t.Fatalf("缺 expires_at 时应阻断: %v", out)
	}

	// attempt 关闭后直接拒绝建批。
	if code, cerr := do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/close", nil); code != 200 {
		t.Fatalf("关闭 attempt: %d (%v)", code, cerr)
	}
	if code, _ := do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/evaluations", map[string]any{
		"task_ids": []int64{taskID}, "attempt_timeout_seconds": 120, "batch_seconds": 600,
	}); code != 409 {
		t.Fatalf("closed attempt 建批 = %d, want 409", code)
	}
}

// TestArenaBatchRejectsUnboundTaskAndCancelClosesAttempt 覆盖两条边界：未绑定本
// attempt 的题不能入批；批次取消时 attempt 与平台声明范围一并收回。
func TestArenaBatchRejectsUnboundTaskAndCancelClosesAttempt(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	bound := seedEvaluationTemplate(t, s, "flag{arena-bound}")
	unbound := seedEvaluationTemplate(t, s, "flag{arena-unbound}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-cancel", []int64{bound})

	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/evaluations"
	code, out := do("POST", path, map[string]any{
		"task_ids": []int64{bound, unbound}, "attempt_timeout_seconds": 600, "batch_seconds": 3600,
	})
	if code != 422 {
		t.Fatalf("未绑定 attempt 的题入批 = %d, want 422 (%v)", code, out)
	}

	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{bound}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
		t.Fatalf("在途尝试 = %d, want 1", len(got))
	}

	if code, cerr := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil); code != 200 {
		t.Fatalf("取消批次: %d (%v)", code, cerr)
	}
	canceled, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || canceled.Status != "canceled" {
		t.Fatalf("批次状态 = %q, %v, want canceled", canceled.Status, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed {
		t.Fatalf("取消后 attempt 未收回: %+v, %v", closed, err)
	}
	if rows := arenaTaskScopeRows(t, s, bound); rows != 0 {
		t.Fatalf("取消后仍残留 %d 行平台声明范围", rows)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
		t.Fatalf("取消后在途尝试 = %d, want 0", len(got))
	}
}
