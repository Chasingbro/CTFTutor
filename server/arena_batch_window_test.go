package server

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 本文件覆盖 R1 的三条修复：运行期窗口复核（I1）、attempt 关闭后的在途收敛（I2）
// 与本地撤权失败的清理重试（I3）。假平台 + 独立测试库，仍不触真实 Arena。

// TestArenaBatchWindowRecheckBlocksStartAndDispatch 覆盖 I1：建批时的窗口校验只代表
// 当时，pending 期间或运行中窗口会变化——实际启动与每次派题前都按数据库时钟复核。
func TestArenaBatchWindowRecheckBlocksStartAndDispatch(t *testing.T) {
	t.Run("start_expired", func(t *testing.T) {
		s, do, fake, accountID := newArenaTestServer(t)
		taskID := seedEvaluationTemplate(t, s, "flag{arena-window-expired-start}")
		attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-window-expired", []int64{taskID})
		batchID, out := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
		if out["status"] != "pending" {
			t.Fatalf("建批状态 = %v, want pending (%v)", out["status"], out)
		}
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
			t.Fatalf("建 attempt 后范围行 = %d, want 1", rows)
		}
		// 建批之后 attempt 过期。
		if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=now()-interval '1 minute' WHERE id=$1`,
			attemptID); err != nil {
			t.Fatal(err)
		}
		if code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/start", nil); code != 409 {
			t.Fatalf("过期后启动 = %d, want 409 (%v)", code, body)
		}
		if _, _, _, _, env := fake.counts(); env != 0 {
			t.Fatalf("过期后启动打了 %d 次环境接口, want 0", env)
		}
		batch, err := s.m.pg.EvaluationBatchByID(batchID)
		if err != nil || batch.Status != "blocked" || !strings.Contains(batch.BlockReason, "arena_attempt_expired") {
			t.Fatalf("过期启动后批次 = %+v, %v", batch, err)
		}
		att, err := s.m.pg.GetAttempt(attemptID)
		if err != nil || att.Status != db.ArenaAttemptClosed {
			t.Fatalf("过期启动未收回 attempt: %+v, %v", att, err)
		}
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
			t.Fatalf("过期启动后仍残留 %d 行平台声明范围", rows)
		}
	})

	t.Run("tick_insufficient", func(t *testing.T) {
		s, do, fake, accountID := newArenaTestServer(t)
		taskID := seedEvaluationTemplate(t, s, "flag{arena-window-insufficient}")
		attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-window-short", []int64{taskID})
		batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
		// 剩余 5 秒，装不下一次 600 秒尝试。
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
		if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
			t.Fatalf("窗口不足时在途尝试 = %d, want 0", len(got))
		}
		batch, err := s.m.pg.EvaluationBatchByID(batchID)
		if err != nil || batch.Status != "blocked" ||
			!strings.Contains(batch.BlockReason, "arena_attempt_window_insufficient") {
			t.Fatalf("窗口不足时批次 = %+v, %v", batch, err)
		}
		items, err := s.m.pg.ListBatchItems(batchID)
		if err != nil || len(items) != 1 || items[0].Status != "pending" {
			t.Fatalf("窗口不足时题项 = %+v, %v（应保持 pending）", items, err)
		}
		// 窗口不足只意味着不再派发：attempt 仍 active，范围保留给仍有效的 attempt。
		att, err := s.m.pg.GetAttempt(attemptID)
		if err != nil || att.Status != db.ArenaAttemptActive {
			t.Fatalf("窗口不足时 attempt = %+v, %v（不应被收口）", att, err)
		}
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
			t.Fatalf("窗口不足时范围行 = %d, want 1", rows)
		}
	})

	t.Run("tick_expired_with_running_attempt", func(t *testing.T) {
		s, do, fake, accountID := newArenaTestServer(t)
		taskID := seedEvaluationTemplate(t, s, "flag{arena-window-expired-run}")
		attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-window-expired-run", []int64{taskID})
		batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
		if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
			t.Fatalf("claim batch: ok=%v err=%v", ok, err)
		}
		s.tickEvaluations()
		_, _, _, _, envBefore := fake.counts()
		if envBefore < 1 {
			t.Fatalf("正常窗口下环境启动 = %d, want >=1", envBefore)
		}
		if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
			t.Fatalf("在途尝试 = %d, want 1", len(got))
		}
		// 运行中窗口过期：下一次 tick 必须停在途 + 本地收回，而不是继续派题。
		if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=now()-interval '1 minute' WHERE id=$1`,
			attemptID); err != nil {
			t.Fatal(err)
		}
		s.tickEvaluations()
		if _, _, _, _, envAfter := fake.counts(); envAfter != envBefore {
			t.Fatalf("过期后仍派题：环境调用 %d -> %d", envBefore, envAfter)
		}
		if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
			t.Fatalf("过期后在途尝试 = %d, want 0", len(got))
		}
		items, err := s.m.pg.ListBatchItems(batchID)
		if err != nil || len(items) != 1 || items[0].Status != "canceled" {
			t.Fatalf("过期后题项 = %+v, %v（应结算为 canceled）", items, err)
		}
		batch, err := s.m.pg.EvaluationBatchByID(batchID)
		if err != nil || batch.Status != "blocked" ||
			!strings.Contains(batch.BlockReason, "arena_attempt_expired") {
			t.Fatalf("过期后批次 = %+v, %v", batch, err)
		}
		att, err := s.m.pg.GetAttempt(attemptID)
		if err != nil || att.Status != db.ArenaAttemptClosed {
			t.Fatalf("过期后 attempt 未收回: %+v, %v", att, err)
		}
		if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
			t.Fatalf("过期后仍残留 %d 行平台声明范围", rows)
		}
	})
}

// TestArenaBatchAttemptClosedSettlesRunningItems 覆盖 I2：attempt 被手动关闭后，
// 批次离开调度集合之前必须先结算在途尝试，不能留下永久 running 的题项。
func TestArenaBatchAttemptClosedSettlesRunningItems(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-attempt-closed-settle}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-attempt-closed", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	if _, _, _, _, env := fake.counts(); env < 1 {
		t.Fatalf("环境启动调用 = %d, want >=1", env)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
		t.Fatalf("在途尝试 = %d, want 1", len(got))
	}

	// 用户在 attempt 面板手动 close，再 tick 一次。
	if code, body := do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/close", nil); code != 200 {
		t.Fatalf("关闭 attempt: %d (%v)", code, body)
	}
	s.tickEvaluations()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "blocked" || !strings.Contains(batch.BlockReason, "arena_attempt_closed") {
		t.Fatalf("attempt 关闭后批次 = %+v, %v", batch, err)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
		t.Fatalf("attempt 关闭后在途尝试 = %d, want 0（不得永久 running）", len(got))
	}
	items, err := s.m.pg.ListBatchItems(batchID)
	if err != nil || len(items) != 1 || items[0].Status == "running" || items[0].Status == "pending" {
		t.Fatalf("attempt 关闭后题项 = %+v, %v（应已结算）", items, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.ClosedAt == nil {
		t.Fatalf("attempt 未关闭: %+v, %v", closed, err)
	}

	// 幂等：重复 tick / 重复 close 不改状态也不改 closed_at。
	closedAt := *closed.ClosedAt
	s.tickEvaluations()
	if code, _ := do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/close", nil); code != 200 {
		t.Fatalf("重复关闭 attempt = %d, want 200", code)
	}
	again, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || again.Status != "blocked" {
		t.Fatalf("重复 tick 后批次 = %+v, %v", again, err)
	}
	after, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || after.ClosedAt == nil || !after.ClosedAt.Equal(closedAt) {
		t.Fatalf("重复 tick 改动了 closed_at: %v -> %v (%v)", closedAt, after.ClosedAt, err)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
		t.Fatalf("重复 tick 后又出现 %d 个在途尝试", len(got))
	}
}

// TestArenaBatchCloseFailureRetriesCleanup 覆盖 I3：本地撤权失败不得宣布终态——
// 批次持久化待清理意图留在调度集合里，下一 tick 重试成功后才落终态。
func TestArenaBatchCloseFailureRetriesCleanup(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-cleanup-retry}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-cleanup-retry", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	if _, _, _, _, env := fake.counts(); env < 1 {
		t.Fatalf("环境启动调用 = %d, want >=1", env)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
		t.Fatalf("派题后范围行 = %d, want 1", rows)
	}

	// 故障注入：本地 CloseAttempt 失败。
	failLocalClose := true
	s.arenaCloseAttempt = func(id int64) (int64, error) {
		if failLocalClose {
			return 0, errors.New("injected local close failure")
		}
		return s.m.pg.CloseAttempt(id)
	}

	// 取消：接口如实报失败，批次不得落终态，授权仍在。
	if code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil); code != 500 {
		t.Fatalf("本地撤权失败时取消 = %d, want 500（不得宣告清理完成）(%v)", code, body)
	}
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "running" ||
		!strings.HasPrefix(batch.BlockReason, "cleanup_pending|canceled|user_canceled") {
		t.Fatalf("撤权失败后批次 = %+v, %v（应留在调度集合等待清理）", batch, err)
	}
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || att.Status != db.ArenaAttemptActive {
		t.Fatalf("撤权失败后 attempt = %+v, %v（应仍 active）", att, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 1 {
		t.Fatalf("撤权失败后范围行 = %d, want 1（授权不得被吞）", rows)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 0 {
		t.Fatalf("取消后在途尝试 = %d, want 0", len(got))
	}

	// 故障恢复：下一 tick 自动重试收回，成功后才落终态。
	failLocalClose = false
	s.tickEvaluations()
	batch, err = s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "canceled" {
		t.Fatalf("重试后批次 = %+v, %v, want canceled", batch, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("重试后 attempt 未收回: %+v, %v", closed, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
		t.Fatalf("重试后仍残留 %d 行平台声明范围", rows)
	}

	// 幂等：继续 tick 不改 closed_at。
	closedAt := *closed.ClosedAt
	s.tickEvaluations()
	after, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || after.ClosedAt == nil || !after.ClosedAt.Equal(closedAt) {
		t.Fatalf("重试后重复 tick 改动了 closed_at: %v -> %v (%v)", closedAt, after.ClosedAt, err)
	}
}
