package server

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 本文件覆盖 R2 的三条 Important 修复（cleanup 意图的生命周期完整性）与 F4 的 API
// 展示层映射：重启恢复、跨实例取消遗留意图、blocked 批次取消，以及 marker 解析白名单。
// 与既有 fixture 一样只用假平台 + 独立测试库，不触真实 Arena。

// TestParseArenaCleanupIntent 覆盖 marker 解析：终态白名单之外的 status 不算待清理意图。
func TestParseArenaCleanupIntent(t *testing.T) {
	cases := []struct {
		name       string
		marker     string
		wantStatus string
		wantReason string
		wantOK     bool
	}{
		{"canceled", "cleanup_pending|canceled|user_canceled", "canceled", "user_canceled", true},
		{"completed_empty_reason", "cleanup_pending|completed|", "completed", "", true},
		{"blocked", "cleanup_pending|blocked|arena_attempt_expired", "blocked", "arena_attempt_expired", true},
		{"reason_keeps_pipes", "cleanup_pending|canceled|a|b", "canceled", "a|b", true},
		{"unknown_status", "cleanup_pending|running|x", "", "", false},
		{"empty_status", "cleanup_pending||x", "", "", false},
		{"not_marker", "arena_attempt_window_insufficient", "", "", false},
		{"empty", "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, reason, ok := parseArenaCleanupIntent(tc.marker)
			if ok != tc.wantOK || status != tc.wantStatus || reason != tc.wantReason {
				t.Fatalf("parse(%q) = (%q,%q,%v), want (%q,%q,%v)",
					tc.marker, status, reason, ok, tc.wantStatus, tc.wantReason, tc.wantOK)
			}
		})
	}
}

// pendingArenaBatch 建一个已派发一题的 arena 批次并返回其 id、attempt id 与已用实例 id。
func pendingArenaBatch(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any),
	accountID int64, competitionID, flag string) (batchID, attemptID, taskID int64) {
	t.Helper()
	taskID = seedEvaluationTemplate(t, s, flag)
	attemptID = arenaBatchBindAttempt(t, do, accountID, competitionID, []int64{taskID})
	batchID, _ = arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	return batchID, attemptID, taskID
}

// testArenaCleanupMarker 断言批次仍带待清理意图，并返回其原定终态。
func assertCleanupMarker(t *testing.T, s *Server, batchID int64) (db.EvaluationBatch, string) {
	t.Helper()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatalf("读批次 %d: %v", batchID, err)
	}
	status, _, ok := parseArenaCleanupIntent(batch.BlockReason)
	if !ok {
		t.Fatalf("批次 %d 丢了待清理意图: status=%q block_reason=%q", batchID, batch.Status, batch.BlockReason)
	}
	return batch, status
}

// TestArenaCleanupRetriesAfterRestart 覆盖 F1：cleanup 意图必须熬过实例更替——新实例
// 启动清扫把批次置为 interrupted 后，无需用户「继续」也自动只重试撤权，落原定终态，
// 且清理过程中不再派题。
func TestArenaCleanupRetriesAfterRestart(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	batchID, attemptID, taskID := pendingArenaBatch(t, s, do, accountID, "comp-cleanup-restart", "flag{arena-cleanup-restart}")
	_, _, _, _, envBefore := fake.counts()
	if envBefore < 1 {
		t.Fatalf("派题后环境启动调用 = %d, want >=1", envBefore)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
		t.Fatalf("派题后范围行 = %d, want 1", rows)
	}

	failLocalClose := true
	s.arenaCloseAttempt = func(id int64) (int64, error) {
		if failLocalClose {
			return 0, errors.New("injected local close failure")
		}
		return s.m.pg.CloseAttempt(id)
	}
	if code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil); code != 500 {
		t.Fatalf("撤权失败时取消 = %d, want 500 (%v)", code, body)
	}
	assertCleanupMarker(t, s, batchID)

	// 换实例：旧进程已死，新实例启动时按常规语义把不再由自己调度的批次置为 interrupted。
	oldInstance := s.instanceID
	s.instanceID = oldInstance + "-restarted"
	if ids, err := s.m.pg.InterruptForeignEvaluationBatches(s.instanceID); err != nil {
		t.Fatalf("启动清扫: %v", err)
	} else if len(ids) == 0 {
		t.Fatalf("启动清扫未处置任何批次，期望包含 %d", batchID)
	}
	if _, err := s.m.pg.InterruptExpiredEvaluationBatches(); err != nil {
		t.Fatalf("过期清扫: %v", err)
	}
	interrupted, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || interrupted.Status != "interrupted" {
		t.Fatalf("重启清扫后批次 = %+v, %v, want interrupted", interrupted, err)
	}
	assertCleanupMarker(t, s, batchID)

	// 「继续」不得擦掉收口意图，也不得让批次回到可派题状态。
	if code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/continue", nil); code != 409 {
		t.Fatalf("待清理批次继续 = %d, want 409 (%v)", code, body)
	}
	assertCleanupMarker(t, s, batchID)

	// 故障恢复后：无用户继续，自动重试撤权并落原定终态。
	failLocalClose = false
	s.tickEvaluations()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "canceled" {
		t.Fatalf("重启后自动清理 = %+v, %v, want canceled", batch, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("重启后 attempt 未收回: %+v, %v", closed, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
		t.Fatalf("重启后仍残留 %d 行平台声明范围", rows)
	}
	if _, _, _, _, envAfter := fake.counts(); envAfter != envBefore {
		t.Fatalf("清理过程中新增派题：环境调用 %d -> %d", envBefore, envAfter)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
		t.Fatalf("清理后仍在途尝试 = %d, want 0", len(got))
	}
}

// TestArenaCleanupIntentPersistsAcrossInstances 覆盖 F2：取消请求由没有租约的实例
// 收到时，意图仍要落库（不抢有效 owner），当前 owner 的后续 tick 只清理不派题，
// 撤权恢复后最终收回。
func TestArenaCleanupIntentPersistsAcrossInstances(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	const instA, instB = "arena-t6-inst-a", "arena-t6-inst-b"
	s.instanceID = instA

	task1 := seedEvaluationTemplate(t, s, "flag{arena-cleanup-cross-1}")
	task2 := seedEvaluationTemplate(t, s, "flag{arena-cleanup-cross-2}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-cleanup-cross", []int64{task1, task2})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{task1, task2}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, instA, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	_, _, _, _, envBefore := fake.counts()
	if envBefore < 1 {
		t.Fatalf("派题后环境启动调用 = %d, want >=1", envBefore)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
		t.Fatalf("在途尝试 = %d, want 1", len(got))
	}

	// B 实例收到取消：本地撤权失败，但意图必须落库。
	failLocalClose := true
	s.arenaCloseAttempt = func(id int64) (int64, error) {
		if failLocalClose {
			return 0, errors.New("injected local close failure")
		}
		return s.m.pg.CloseAttempt(id)
	}
	s.instanceID = instB
	code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil)
	if code != 500 {
		t.Fatalf("跨实例取消失败 = %d, want 500 (%v)", code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "已登记") {
		t.Fatalf("意图已落库时响应应说明将自动重试: %q", msg)
	}
	batch, terminal := assertCleanupMarker(t, s, batchID)
	if terminal != "canceled" {
		t.Fatalf("待清理意图终态 = %q, want canceled", terminal)
	}
	if batch.SchedulerOwner != instA {
		t.Fatalf("有效 owner 被抢占: %q, want %q", batch.SchedulerOwner, instA)
	}
	if batch.LeaseExpiresAt == nil {
		t.Fatalf("有效租约被清除：跨实例取消不得改租约")
	}

	// A 的后续 tick：撤权仍失败，但绝不能新增派题（第二题保持 pending）。
	s.instanceID = instA
	s.tickEvaluations()
	if _, _, _, _, envMid := fake.counts(); envMid != envBefore {
		t.Fatalf("持有者 tick 新增派题：环境调用 %d -> %d", envBefore, envMid)
	}
	items, err := s.m.pg.ListBatchItems(batchID)
	if err != nil || len(items) != 2 || items[1].Status != "pending" {
		t.Fatalf("题项 = %+v, %v（第二题应保持 pending）", items, err)
	}
	assertCleanupMarker(t, s, batchID)

	// 撤权恢复后最终收回。
	failLocalClose = false
	s.tickEvaluations()
	done, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || done.Status != "canceled" {
		t.Fatalf("恢复后批次 = %+v, %v, want canceled", done, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("恢复后 attempt 未收回: %+v, %v", closed, err)
	}
	for _, taskID := range []int64{task1, task2} {
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
			t.Fatalf("恢复后 task %d 仍残留 %d 行范围", taskID, rows)
		}
	}
	if _, _, _, _, envAfter := fake.counts(); envAfter != envBefore {
		t.Fatalf("清理过程中新增派题：环境调用 %d -> %d", envBefore, envAfter)
	}
}

// TestArenaCleanupRetriesBlockedBatchCancel 覆盖 F3：窗口不足产生的 blocked 批次被
// 取消时，撤权失败的意图同样要落库，并进入只清理重试路径。
func TestArenaCleanupRetriesBlockedBatchCancel(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-cleanup-blocked}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-cleanup-blocked", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)

	// 窗口缩到装不下一次尝试：下一次 tick 把批次阻断，题项与 attempt 保持原状。
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=now()+interval '5 seconds' WHERE id=$1`,
		attemptID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	if _, _, _, _, env := fake.counts(); env != 0 {
		t.Fatalf("窗口不足仍派题：环境启动 = %d, want 0", env)
	}
	blocked, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || blocked.Status != "blocked" ||
		!strings.Contains(blocked.BlockReason, "arena_attempt_window_insufficient") {
		t.Fatalf("窗口不足时批次 = %+v, %v", blocked, err)
	}

	// 用户取消，本地撤权失败：blocked 批次也要能登记意图。
	failLocalClose := true
	s.arenaCloseAttempt = func(id int64) (int64, error) {
		if failLocalClose {
			return 0, errors.New("injected local close failure")
		}
		return s.m.pg.CloseAttempt(id)
	}
	code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil)
	if code != 500 {
		t.Fatalf("blocked 批次取消失败 = %d, want 500 (%v)", code, body)
	}
	batch, terminal := assertCleanupMarker(t, s, batchID)
	if terminal != "canceled" {
		t.Fatalf("blocked 批次待清理意图终态 = %q, want canceled", terminal)
	}
	if batch.Status != "running" {
		t.Fatalf("blocked 批次未被接管进清理集合: status=%q", batch.Status)
	}
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || att.Status != db.ArenaAttemptActive {
		t.Fatalf("撤权失败后 attempt = %+v, %v（应仍 active）", att, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
		t.Fatalf("撤权失败后范围行 = %d, want 1", rows)
	}

	// 故障恢复：tick 只做清理，落 canceled 并收回 scope。
	failLocalClose = false
	s.tickEvaluations()
	done, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || done.Status != "canceled" {
		t.Fatalf("恢复后批次 = %+v, %v, want canceled", done, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("恢复后 attempt 未收回: %+v, %v", closed, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
		t.Fatalf("恢复后仍残留 %d 行平台声明范围", rows)
	}
	if _, _, _, _, env := fake.counts(); env != 0 {
		t.Fatalf("blocked 清理过程中派了题：环境启动 = %d", env)
	}
}

// TestArenaCleanupIntentAPIShowsRetryText 覆盖 F4：内部编码不进入 API，展示层给出
// 可读的「撤权待重试」；无意图的批次 block_reason 原样透出。
func TestArenaCleanupIntentAPIShowsRetryText(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-cleanup-api}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-cleanup-api", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, s.instanceID,
		arenaCleanupPendingPrefix+"|canceled|user_canceled", "", arenaCleanupPendingPrefix); err != nil || !ok {
		t.Fatalf("登记待清理意图: ok=%v err=%v", ok, err)
	}

	code, detail := do("GET", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10), nil)
	if code != 200 {
		t.Fatalf("读批次详情: %d (%v)", code, detail)
	}
	view, _ := detail["batch"].(map[string]any)
	if view == nil {
		t.Fatalf("详情缺少 batch: %v", detail)
	}
	reason, _ := view["block_reason"].(string)
	if strings.Contains(reason, arenaCleanupPendingPrefix) {
		t.Fatalf("API 暴露了内部 cleanup 编码: %q", reason)
	}
	if !strings.Contains(reason, "撤权待重试") {
		t.Fatalf("block_reason = %q, want 可读的撤权待重试文案", reason)
	}
	if pending, _ := view["cleanup_pending"].(bool); !pending {
		t.Fatalf("cleanup_pending = %v, want true", view["cleanup_pending"])
	}

	code, list := do("GET", "/api/ctf/evaluations", nil)
	if code != 200 {
		t.Fatalf("读批次列表: %d (%v)", code, list)
	}
	items, _ := list["items"].([]any)
	found := false
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil || int64(item["id"].(float64)) != batchID {
			continue
		}
		found = true
		reason, _ := item["block_reason"].(string)
		if strings.Contains(reason, arenaCleanupPendingPrefix) || !strings.Contains(reason, "撤权待重试") {
			t.Fatalf("列表 block_reason = %q, want 可读的撤权待重试文案", reason)
		}
		if pending, _ := item["cleanup_pending"].(bool); !pending {
			t.Fatalf("列表 cleanup_pending = %v, want true", item["cleanup_pending"])
		}
	}
	if !found {
		t.Fatalf("列表里没有批次 %d", batchID)
	}

	// 无意图的批次：block_reason 原样透出，cleanup_pending 为 false。
	plainID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	code, plainDetail := do("GET", "/api/ctf/evaluations/"+strconv.FormatInt(plainID, 10), nil)
	if code != 200 {
		t.Fatalf("读普通批次: %d (%v)", code, plainDetail)
	}
	plainView, _ := plainDetail["batch"].(map[string]any)
	if pending, _ := plainView["cleanup_pending"].(bool); pending {
		t.Fatalf("无意图批次 cleanup_pending 应为 false: %v", plainView)
	}
	if reason, _ := plainView["block_reason"].(string); reason != "" {
		t.Fatalf("无意图批次 block_reason = %q, want 空", reason)
	}
}
