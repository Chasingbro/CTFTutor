package server

import (
	"errors"
	"strconv"
	"strings"
	"testing"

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
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, "arena-intent-b",
		arenaCleanupPendingPrefix+"|canceled|user_canceled"); err != nil || !ok {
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
		arenaCleanupPendingPrefix+"|completed|"); err != nil || !ok {
		t.Fatalf("登记旧意图: ok=%v err=%v", ok, err)
	}
	stale, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, ok := parseArenaCleanupIntent(stale.BlockReason); !ok || status != "completed" {
		t.Fatalf("旧意图 = %q, want completed", stale.BlockReason)
	}

	// B：用户取消，登记更晚的 canceled 意图。
	if ok, err := s.m.pg.MarkEvaluationBatchCleanupPending(batchID, "arena-intent-b",
		arenaCleanupPendingPrefix+"|canceled|user_canceled"); err != nil || !ok {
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
