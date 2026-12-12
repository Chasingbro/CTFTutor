package server

import (
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 本文件覆盖 R3 的四条复审意见：展示层不得擦除非 marker 原因（G1）、取消意图落库后
// 旧调度者不得再领题（G2）、清理认领与终态写入必须校验意图版本（G3）、建批幂等重放
// 走展示映射（G4）。交错点全部用「先取快照、再提交意图、最后用快照继续」的直接调用
// 复现，不依赖 sleep 或并发调度。

// ownerUserID 返回 API 视角的 owner（与 newArenaTestServer 选中同一行）。
func ownerUserID(t *testing.T, s *Server) int64 {
	t.Helper()
	var id int64
	if err := s.m.pg.QueryRow(`SELECT id FROM users WHERE role='owner' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("读 owner: %v", err)
	}
	return id
}

// TestEvaluationBatchViewPreservesBlockReason 覆盖 G1：非空原因在列表与详情都必须原样
// 透出，只有 cleanup 意图才换成可读文案。
func TestEvaluationBatchViewPreservesBlockReason(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)

	// arena 原因：窗口不足阻断。
	taskID := seedEvaluationTemplate(t, s, "flag{arena-intent-g1}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-g1", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET expires_at=now()+interval '5 seconds' WHERE id=$1`,
		attemptID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	blocked, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || blocked.Status != "blocked" {
		t.Fatalf("窗口不足批次 = %+v, %v, want blocked", blocked, err)
	}

	// 普通批次原因：调度租约丢失（非 arena、非 marker）。
	plainID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: ownerUserID(t, s), Title: "plain-block", RuntimeKind: "direct_cli",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 60, BatchSeconds: 600,
	})
	if err != nil {
		t.Fatalf("建普通批次: %v", err)
	}
	if err := s.m.pg.SetEvaluationBatchStatus(plainID, "blocked", "scheduler_lost"); err != nil {
		t.Fatalf("阻断普通批次: %v", err)
	}

	want := map[int64]string{
		batchID: "arena_attempt_window_insufficient",
		plainID: "scheduler_lost",
	}
	for id, fragment := range want {
		code, detail := do("GET", "/api/ctf/evaluations/"+strconv.FormatInt(id, 10), nil)
		if code != 200 {
			t.Fatalf("读批次 %d 详情: %d (%v)", id, code, detail)
		}
		view, _ := detail["batch"].(map[string]any)
		if view == nil {
			t.Fatalf("批次 %d 详情缺少 batch: %v", id, detail)
		}
		reason, _ := view["block_reason"].(string)
		if !strings.Contains(reason, fragment) {
			t.Fatalf("批次 %d 详情 block_reason = %q, want 含 %q", id, reason, fragment)
		}
		if pending, _ := view["cleanup_pending"].(bool); pending {
			t.Fatalf("批次 %d 无 cleanup 意图却标 cleanup_pending", id)
		}
	}

	code, list := do("GET", "/api/ctf/evaluations", nil)
	if code != 200 {
		t.Fatalf("读批次列表: %d (%v)", code, list)
	}
	items, _ := list["items"].([]any)
	seen := map[int64]string{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		id := int64(item["id"].(float64))
		if _, tracked := want[id]; !tracked {
			continue
		}
		reason, _ := item["block_reason"].(string)
		seen[id] = reason
		if pending, _ := item["cleanup_pending"].(bool); pending {
			t.Fatalf("列表里批次 %d 无 cleanup 意图却标 cleanup_pending", id)
		}
	}
	for id, fragment := range want {
		if !strings.Contains(seen[id], fragment) {
			t.Fatalf("列表里批次 %d block_reason = %q, want 含 %q", id, seen[id], fragment)
		}
	}
}

// TestArenaStaleSchedulerCannotClaimItemAfterCleanupIntent 覆盖 G2：A 已拿到无意图快照，
// B 取消失败并登记意图后，A 用旧快照继续领下一题必须被拒绝——不新增题项、不起环境。
func TestArenaStaleSchedulerCannotClaimItemAfterCleanupIntent(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	task1 := seedEvaluationTemplate(t, s, "flag{arena-intent-g2-1}")
	task2 := seedEvaluationTemplate(t, s, "flag{arena-intent-g2-2}")
	task3 := seedEvaluationTemplate(t, s, "flag{arena-intent-g2-3}")
	tasks := []int64{task1, task2, task3}
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-g2", tasks)
	// 并发 2：首轮派两题，留一题 pending，陈旧调度者才有可抢的槽位。
	code, out := do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/evaluations", map[string]any{
		"title": "arena-intent-g2", "task_ids": tasks,
		"attempt_timeout_seconds": 600, "batch_seconds": 3600,
		"max_concurrency": 2, "max_attempts": 1,
	})
	if code != 201 {
		t.Fatalf("建 arena 批次: %d (%v)", code, out)
	}
	batchID := int64(out["batch_id"].(float64))
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()
	_, _, _, _, envBefore := fake.counts()
	if envBefore != 2 {
		t.Fatalf("首轮派发后环境启动调用 = %d, want 2", envBefore)
	}
	running := runningArenaBatchAttempts(t, s, batchID)
	if len(running) != 2 {
		t.Fatalf("在途尝试 = %d, want 2", len(running))
	}
	// 外部求解端结算一题，腾出一个并发槽位。
	if won, err := s.m.pg.FinishEvaluationAttempt(running[0].ID, "passed", ""); err != nil || !won {
		t.Fatalf("结算尝试: won=%v err=%v", won, err)
	}
	if err := s.m.pg.FinishEvaluationItem(running[0].ItemID, "passed"); err != nil {
		t.Fatalf("结算题项: %v", err)
	}

	// A 的陈旧快照：此时还没有任何 cleanup 意图。
	stale, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, marker := parseArenaCleanupIntent(stale.BlockReason); marker {
		t.Fatalf("前置快照不应带意图: %q", stale.BlockReason)
	}
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		t.Fatalf("读 attempt: %v", err)
	}

	// B：取消在途、本地撤权失败，意图落库（此时 A 的快照已经过期）。
	// 登记时观察到的版本是「没有意图」。
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, "arena-intent-b",
		arenaCleanupPendingPrefix+"|canceled|user_canceled", "", arenaCleanupPendingPrefix); err != nil || !ok {
		t.Fatalf("登记待清理意图: ok=%v err=%v", ok, err)
	}

	started, serr := s.startArenaItemAttempt(stale, att)
	if serr != nil {
		t.Fatalf("旧快照派题返回错误: %v", serr)
	}
	if started {
		t.Fatal("意图已落库，旧快照仍领到了新题项")
	}
	if _, _, _, _, envAfter := fake.counts(); envAfter != envBefore {
		t.Fatalf("意图落库后仍起了环境：%d -> %d", envBefore, envAfter)
	}
	items, err := s.m.pg.ListBatchItems(batchID)
	if err != nil || len(items) != 3 || items[2].Status != "pending" {
		t.Fatalf("题项 = %+v, %v（第三题应保持 pending）", items, err)
	}
	if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
		t.Fatalf("在途尝试 = %d, want 1", len(got))
	}
	assertCleanupMarker(t, s, batchID)

	// 陈旧调度者的阻断写入同样不得覆盖意图。
	s.blockArenaBatch(batchID, "arena_attempt_window_insufficient")
	blocked, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Status != "running" {
		t.Fatalf("陈旧阻断改了批次状态: %q, want running", blocked.Status)
	}
	if status, _, ok := parseArenaCleanupIntent(blocked.BlockReason); !ok || status != "canceled" {
		t.Fatalf("陈旧阻断清掉了意图: %q", blocked.BlockReason)
	}

	// 陈旧调度者落终态也不得覆盖意图。
	if err := s.sealArenaBatch(stale, "completed", ""); err == nil {
		t.Fatal("旧快照落 completed 未被拒绝")
	}
	final, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, ok := parseArenaCleanupIntent(final.BlockReason); !ok || status != "canceled" {
		t.Fatalf("陈旧调度者清掉了意图: status=%q block_reason=%q", final.Status, final.BlockReason)
	}
	if final.Status != "running" {
		t.Fatalf("陈旧调度者改了批次状态: %q, want running", final.Status)
	}
}

// TestArenaCleanupClaimUsesLatestIntent 覆盖 G3：发现旧 completed 意图后用户提交了
// canceled 意图，旧认领与旧落终态都不得覆盖后登记的意图（后登记优先）。
func TestArenaCleanupClaimUsesLatestIntent(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-intent-g3}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-g3", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()

	// A 登记的旧意图：completed。
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, s.instanceID,
		arenaCleanupPendingPrefix+"|completed|", "", arenaCleanupPendingPrefix); err != nil || !ok {
		t.Fatalf("登记旧意图: ok=%v err=%v", ok, err)
	}
	stale, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, ok := parseArenaCleanupIntent(stale.BlockReason); !ok || status != "completed" {
		t.Fatalf("旧意图 = %q, want completed", stale.BlockReason)
	}

	// B：用户取消，登记更晚的 canceled 意图（观察到的版本是 A 的 completed 意图）。
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, "arena-intent-b",
		arenaCleanupPendingPrefix+"|canceled|user_canceled", stale.BlockReason, arenaCleanupPendingPrefix); err != nil || !ok {
		t.Fatalf("登记新意图: ok=%v err=%v", ok, err)
	}

	// A 用旧意图认领：按 marker 精确匹配的意图 CAS 必须拒绝；认领当前意图则成功，
	// 并把认领时的最新 marker 交回调用方。
	if claimed, ok, err := s.m.pg.ClaimEvaluationBatchCleanup(batchID, s.instanceID, stale.BlockReason); err != nil || ok {
		t.Fatalf("旧意图认领未被拒绝: claimed=%q ok=%v err=%v", claimed, ok, err)
	}
	newMarker := arenaCleanupPendingPrefix + "|canceled|user_canceled"
	if claimed, ok, err := s.m.pg.ClaimEvaluationBatchCleanup(batchID, s.instanceID, newMarker); err != nil || !ok || claimed != newMarker {
		t.Fatalf("当前意图认领 = %q ok=%v err=%v, want %q", claimed, ok, err, newMarker)
	}

	// A 用旧意图收口：不得覆盖新意图。
	s.retryArenaCleanup(stale)
	pending, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, ok := parseArenaCleanupIntent(pending.BlockReason); !ok || status != "canceled" {
		t.Fatalf("旧意图覆盖了新意图: status=%q block_reason=%q", pending.Status, pending.BlockReason)
	}
	if pending.Status == "completed" {
		t.Fatalf("旧意图把批次落成了 completed，用户取消目标丢失")
	}

	// 下一次 tick 按最新意图收口为 canceled。
	s.tickEvaluations()
	done, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || done.Status != "canceled" {
		t.Fatalf("按最新意图收口 = %+v, %v, want canceled", done, err)
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("attempt 未收回: %+v, %v", closed, err)
	}
	if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
		t.Fatalf("收回后仍残留 %d 行平台声明范围", rows)
	}
}

// TestArenaBatchCreateReplayUsesDisplayReason 覆盖 G4：建批幂等重放与创建响应同样走
// 展示映射，不把内部 marker 裸串返回给调用方。
func TestArenaBatchCreateReplayUsesDisplayReason(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-intent-g4}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-g4", []int64{taskID})
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/evaluations"
	body := map[string]any{
		"title": "arena-replay", "task_ids": []int64{taskID},
		"attempt_timeout_seconds": 600, "batch_seconds": 3600,
		"max_concurrency": 1, "max_attempts": 1,
		"request_id": "arena-replay-req-" + serverUniqueSuffix(),
	}
	code, out := do("POST", path, body)
	if code != 201 {
		t.Fatalf("建批次: %d (%v)", code, out)
	}
	batchID := int64(out["batch_id"].(float64))
	if reason, _ := out["block_reason"].(string); reason != "" {
		t.Fatalf("首次建批 block_reason = %q, want 空", reason)
	}

	// 取消时本地撤权失败：意图落库，attempt 仍 active。
	failLocalClose := true
	s.arenaCloseAttempt = func(id int64) (int64, error) {
		if failLocalClose {
			return 0, errors.New("injected local close failure")
		}
		return s.m.pg.CloseAttempt(id)
	}
	if code, cerr := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil); code != 500 {
		t.Fatalf("撤权失败时取消 = %d, want 500 (%v)", code, cerr)
	}
	assertCleanupMarker(t, s, batchID)

	// 同 request_id 重放：展示映射必须生效，不出现裸 marker。
	code, replay := do("POST", path, body)
	if code != 201 {
		t.Fatalf("重放建批: %d (%v)", code, replay)
	}
	if got := int64(replay["batch_id"].(float64)); got != batchID {
		t.Fatalf("重放返回了另一个批次: %d, want %d", got, batchID)
	}
	reason, _ := replay["block_reason"].(string)
	if strings.Contains(reason, arenaCleanupPendingPrefix) {
		t.Fatalf("重放响应暴露内部 cleanup 编码: %q", reason)
	}
	if !strings.Contains(reason, "撤权待重试") {
		t.Fatalf("重放 block_reason = %q, want 可读的撤权待重试文案", reason)
	}
	if pending, _ := replay["cleanup_pending"].(bool); !pending {
		t.Fatalf("重放 cleanup_pending = %v, want true", replay["cleanup_pending"])
	}
}

// TestArenaCleanupRetryCannotResurrectSupersededIntent 覆盖 H1：旧意图的重试在本地撤权
// 再次失败时，不得把旧 marker 重新写回、覆盖期间后登记的意图。交错顺序按复审反例固定：
//
//	A 认领 completed 意图 → A 的 close 阻塞 → B 取消、close 失败并登记 canceled →
//	A 的 close 也失败 → A 放弃，下一 tick 按 canceled 收口。
//
// 交错用注入 close 的屏障（channel）固定，不依赖 sleep。主 UPDATE（同 owner / 无租约）
// 与他实例有效租约下的 fallback 两条登记路径都要受版本保护。
func TestArenaCleanupRetryCannotResurrectSupersededIntent(t *testing.T) {
	cases := []struct {
		name         string
		foreignLease bool
	}{
		{"main_update", false},
		{"fallback_foreign_lease", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, do, _, accountID := newArenaTestServer(t)
			taskID := seedEvaluationTemplate(t, s, "flag{arena-intent-h1-"+tc.name+"}")
			attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-h1-"+tc.name, []int64{taskID})
			batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
			if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
				t.Fatalf("claim batch: ok=%v err=%v", ok, err)
			}
			s.tickEvaluations()
			if got := runningArenaBatchAttempts(t, s, batchID); len(got) != 1 {
				t.Fatalf("在途尝试 = %d, want 1", len(got))
			}

			// 注入撤权失败：第 1 次是 A 的首次收口，第 2 次是 A 的重试（阻塞到 B 的
			// 意图落库），第 3 次是 B 的取消；其后恢复真实 close。
			var closeCalls atomic.Int32
			entered := make(chan struct{})
			release := make(chan struct{})
			s.arenaCloseAttempt = func(id int64) (int64, error) {
				switch closeCalls.Add(1) {
				case 1:
					return 0, errors.New("injected local close failure (A 首次收口)")
				case 2:
					close(entered)
					<-release
					return 0, errors.New("injected local close failure (A 重试)")
				case 3:
					return 0, errors.New("injected local close failure (B 取消)")
				}
				return s.m.pg.CloseAttempt(id)
			}

			// A 的首次收口失败：completed 意图落库。
			snap, err := s.m.pg.EvaluationBatchByID(batchID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.sealArenaBatch(snap, "completed", ""); err == nil {
				t.Fatal("撤权失败时收口应报错")
			}
			completedMarker := arenaCleanupPendingPrefix + "|completed|"
			if status, _, ok := parseArenaCleanupIntent(mustBatch(t, s, batchID).BlockReason); !ok || status != "completed" {
				t.Fatalf("首次收口未登记 completed 意图: %q", mustBatch(t, s, batchID).BlockReason)
			}

			// A 认领该 completed 意图：重试路径持有的意图版本就是它。
			if claimed, ok, cerr := s.m.pg.ClaimEvaluationBatchCleanup(batchID, s.instanceID, completedMarker); cerr != nil || !ok || claimed != completedMarker {
				t.Fatalf("认领 completed 意图 = %q ok=%v err=%v", claimed, ok, cerr)
			}
			aSnap := mustBatch(t, s, batchID)
			if aSnap.BlockReason != completedMarker {
				t.Fatalf("认领后 A 的意图版本 = %q, want %q", aSnap.BlockReason, completedMarker)
			}
			if tc.foreignLease {
				// 有效租约在别的实例手里：B 的登记只能走 fallback 分支。
				if _, err := s.m.pg.Exec(`UPDATE evaluation_batches
					SET scheduler_owner='arena-h1-foreign', lease_expires_at=now()+interval '5 minutes'
					WHERE id=$1`, batchID); err != nil {
					t.Fatalf("造他实例有效租约: %v", err)
				}
			}

			// A 的重试收口：close 阻塞在屏障上。
			aErr := make(chan error, 1)
			go func() { aErr <- s.sealArenaBatch(aSnap, "completed", "") }()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("A 的重试收口没有进入 close")
			}

			// B：用户取消，本地撤权失败，canceled 意图落库。
			if code, body := do("POST", "/api/ctf/evaluations/"+strconv.FormatInt(batchID, 10)+"/cancel", nil); code != 500 {
				t.Fatalf("撤权失败时取消 = %d, want 500 (%v)", code, body)
			}
			if _, terminal := assertCleanupMarker(t, s, batchID); terminal != "canceled" {
				t.Fatalf("B 的意图 = %q, want canceled", terminal)
			}

			// 放行 A：旧意图的重试必须放弃，不能把 completed 写回。
			close(release)
			select {
			case err := <-aErr:
				if !errors.Is(err, errArenaIntentSuperseded) {
					t.Fatalf("旧意图重试 = %v, want errArenaIntentSuperseded", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("A 的重试收口没有返回")
			}
			after, err := s.m.pg.EvaluationBatchByID(batchID)
			if err != nil {
				t.Fatal(err)
			}
			if status, _, ok := parseArenaCleanupIntent(after.BlockReason); !ok || status != "canceled" {
				t.Fatalf("旧意图重试覆盖了新意图: status=%q block_reason=%q", after.Status, after.BlockReason)
			}

			// 下一 tick 按 canceled 收口：attempt 收回、平台声明范围清零。
			s.tickEvaluations()
			done, err := s.m.pg.EvaluationBatchByID(batchID)
			if err != nil || done.Status != "canceled" {
				t.Fatalf("按最新意图收口 = %+v, %v, want canceled", done, err)
			}
			closed, err := s.m.pg.GetAttempt(attemptID)
			if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
				t.Fatalf("attempt 未收回: %+v, %v", closed, err)
			}
			if rows := arenaTaskScopeRows(t, s, taskID); rows != 0 {
				t.Fatalf("收回后仍残留 %d 行平台声明范围", rows)
			}
		})
	}
}

// TestArenaStaleSnapshotCannotOverwriteSettledCancel 覆盖 H2：意图被消费、marker 被清掉
// 之后，「没有待清理意图」不等于「没有更新的意图」。旧的无 marker 快照不得把已落定的
// canceled 改成 completed/blocked。
func TestArenaStaleSnapshotCannotOverwriteSettledCancel(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := seedEvaluationTemplate(t, s, "flag{arena-intent-h2}")
	attemptID := arenaBatchBindAttempt(t, do, accountID, "comp-intent-h2", []int64{taskID})
	batchID, _ := arenaBatchCreate(t, do, attemptID, []int64{taskID}, 600, 3600)
	if ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, 0); err != nil || !ok {
		t.Fatalf("claim batch: ok=%v err=%v", ok, err)
	}
	s.tickEvaluations()

	// A 持无 marker 的运行快照（此时还没有任何意图）。
	stale := mustBatch(t, s, batchID)
	if stale.Status != "running" {
		t.Fatalf("前置批次状态 = %q, want running", stale.Status)
	}
	if _, _, marker := parseArenaCleanupIntent(stale.BlockReason); marker {
		t.Fatalf("前置快照不应带意图: %q", stale.BlockReason)
	}

	// B：取消成功，本地撤权也成功，直接落 canceled——marker 从未留下。
	path := "/api/ctf/evaluations/" + strconv.FormatInt(batchID, 10)
	if code, body := do("POST", path+"/cancel", nil); code != 200 {
		t.Fatalf("取消批次 = %d, want 200 (%v)", code, body)
	}
	settled, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || settled.Status != "canceled" || settled.BlockReason != "user_canceled" {
		t.Fatalf("取消后批次 = %+v, %v, want canceled/user_canceled", settled, err)
	}

	// A 的旧快照收口：不得把 canceled 改成 completed。
	if err := s.sealArenaBatch(stale, "completed", ""); !errors.Is(err, errArenaIntentSuperseded) {
		t.Fatalf("旧快照收口 = %v, want errArenaIntentSuperseded", err)
	}
	// A 的旧快照阻断：不得把 canceled 改成 blocked。
	s.blockArenaBatch(batchID, "arena_attempt_expired")
	after, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "canceled" || after.BlockReason != "user_canceled" {
		t.Fatalf("旧快照改了已落定终态: status=%q block_reason=%q", after.Status, after.BlockReason)
	}

	// 同状态重写保持幂等：重复取消不报冲突，也不改终态。
	if code, body := do("POST", path+"/cancel", nil); code != 200 {
		t.Fatalf("重复取消 = %d, want 200 (%v)", code, body)
	}
	final, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || final.Status != "canceled" || final.BlockReason != "user_canceled" {
		t.Fatalf("重复取消后批次 = %+v, %v, want canceled/user_canceled", final, err)
	}
}

// mustBatch 读批次行，失败即终止用例。
func mustBatch(t *testing.T, s *Server, batchID int64) db.EvaluationBatch {
	t.Helper()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatalf("读批次 %d: %v", batchID, err)
	}
	return batch
}
