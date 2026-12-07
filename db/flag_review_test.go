package db

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// 候选 flag 人工复核账本：同候选去重、同题仅一个 pending、CAS 结论、
// accepted 原子落 done、rejected 清旧完成证据且旧候选不再复活。
func TestTaskFlagReviewLifecycle(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	suffix := time.Now().Format("150405.000000000")
	owner, err := d.CreateUser(User{
		Username: "flagreview-" + suffix, DisplayName: "flagreview", PassHash: "x", Role: RoleOwner,
	})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })

	task, err := d.CreateTask("flag review", "solve", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if err := d.SetTaskOwner(task.ID, owner.ID); err != nil {
		t.Fatalf("设归属失败: %v", err)
	}
	if err := d.SetStatus(task.ID, "running"); err != nil {
		t.Fatalf("设状态失败: %v", err)
	}

	hmacA := strings.Repeat("a", 64)
	first, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: hmacA, FlagEnc: "v1:aaa",
		Source: FlagReviewSourceSubmitFlag,
	})
	if err != nil || !created || first == nil {
		t.Fatalf("首次登记失败: created=%v err=%v", created, err)
	}
	if first.State != FlagReviewPending {
		t.Fatalf("state = %q, want pending", first.State)
	}

	// 同一候选重复登记幂等，不产生第二行。
	again, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: hmacA, FlagEnc: "v1:bbb",
		Source: FlagReviewSourceActivityCapture,
	})
	if err != nil || created || again == nil || again.ID != first.ID {
		t.Fatalf("重复候选应复用原记录: created=%v row=%+v err=%v", created, again, err)
	}

	// 同题第二个候选在 pending 期间必须拒绝。
	if _, _, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: strings.Repeat("b", 64), FlagEnc: "v1:ccc",
		Source: FlagReviewSourceSubmitFlag,
	}); !errors.Is(err, ErrFlagReviewPending) {
		t.Fatalf("第二个 pending 候选应返回 ErrFlagReviewPending, got %v", err)
	}

	pending, err := d.PendingTaskFlagReview(task.ID)
	if err != nil || pending == nil || pending.ID != first.ID {
		t.Fatalf("pending 查询失败: %v %+v", err, pending)
	}

	// accepted：原子落 done，审计留痕；重复提交另一结论返回未变更。
	res, err := d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: first.ID, ActorID: owner.ID,
		Decision: FlagReviewAccepted, Feedback: "平台通过",
	})
	if err != nil || !res.Changed || res.State != FlagReviewAccepted {
		t.Fatalf("accepted 落库失败: %+v err=%v", res, err)
	}
	got, err := d.GetTask(task.ID)
	if err != nil || got == nil || got.Status != "done" {
		t.Fatalf("accepted 后应落 done: %+v err=%v", got, err)
	}
	res, err = d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: first.ID, ActorID: owner.ID,
		Decision: FlagReviewRejected, Feedback: "改判",
	})
	if err != nil || res.Changed || res.State != FlagReviewAccepted {
		t.Fatalf("已结束的结论不得改写: %+v err=%v", res, err)
	}
	var events int
	if err := d.QueryRow(`SELECT count(*) FROM task_flag_review_events WHERE task_id=$1`, task.ID).Scan(&events); err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	if events != 2 {
		t.Fatalf("审计行数 = %d, want 2 (registered+accepted)", events)
	}

	// 未知 review id 与不存在的任务都要显式报错，不能静默成功。
	if _, err := d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: first.ID + 999, ActorID: owner.ID, Decision: FlagReviewAccepted,
	}); !errors.Is(err, ErrFlagReviewNotFound) {
		t.Fatalf("未知 review 应返回 ErrFlagReviewNotFound, got %v", err)
	}
}

// 新的非法结论只在真正迁移时拒绝：rejected 空白反馈与未定义 decision 都报
// ErrFlagReviewInvalid 且保持 pending；已结束记录上的重放不受影响。
func TestTaskFlagReviewRejectsInvalidNewDecision(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	suffix := time.Now().Format("150405.000000000")
	owner, err := d.CreateUser(User{
		Username: "flaginvalid-" + suffix, DisplayName: "flaginvalid", PassHash: "x", Role: RoleOwner,
	})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })

	task, err := d.CreateTask("flag invalid", "solve", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if err := d.SetTaskOwner(task.ID, owner.ID); err != nil {
		t.Fatalf("设归属失败: %v", err)
	}
	row, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: strings.Repeat("e", 64), FlagEnc: "v1:ggg",
		Source: FlagReviewSourceSubmitFlag,
	})
	if err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}

	for _, in := range []FlagReviewDecision{
		{TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID, Decision: FlagReviewRejected, Feedback: "   "},
		{TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID, Decision: "pending"},
		{TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID, Decision: "Accepted"},
	} {
		if _, err := d.DecideTaskFlagReview(in); !errors.Is(err, ErrFlagReviewInvalid) {
			t.Fatalf("非法新结论应返回 ErrFlagReviewInvalid: %+v err=%v", in, err)
		}
	}
	pending, err := d.PendingTaskFlagReview(task.ID)
	if err != nil || pending == nil || pending.ID != row.ID || pending.State != FlagReviewPending {
		t.Fatalf("非法结论不得改动记录: %+v err=%v", pending, err)
	}

	// accepted 不要求反馈说明；已结束记录上的空白 rejected 重放返回未变更，
	// 由调用方按 State 区分幂等与 409。
	res, err := d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID, Decision: FlagReviewAccepted,
	})
	if err != nil || !res.Changed || res.State != FlagReviewAccepted {
		t.Fatalf("accepted 落库失败: %+v err=%v", res, err)
	}
	res, err = d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID, Decision: FlagReviewRejected,
	})
	if err != nil || res.Changed || res.State != FlagReviewAccepted {
		t.Fatalf("已结束记录的重放不得报错: %+v err=%v", res, err)
	}
}

// rejected：清 verified flag 与 flag checkpoint 的完成事实，保留其他证据；
// 旧候选不会被历史日志重新登记，但允许登记新的候选。
func TestTaskFlagReviewRejectionClearsEvidence(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	suffix := time.Now().Format("150405.000000000")
	owner, err := d.CreateUser(User{
		Username: "flagreject-" + suffix, DisplayName: "flagreject", PassHash: "x", Role: RoleOwner,
	})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, owner.ID) })

	task, err := d.CreateTask("flag reject", "solve", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if err := d.SetTaskOwner(task.ID, owner.ID); err != nil {
		t.Fatalf("设归属失败: %v", err)
	}
	card := ChallengeCard{Category: "web", VerifiedFlag: "flag{old}"}
	mode := "solve"
	if err := d.SetTaskChallengeMeta(task.ID, &card, &mode, &owner.ID); err != nil {
		t.Fatalf("写题卡失败: %v", err)
	}
	if err := d.ReplaceCheckpoints(task.ID, []Checkpoint{
		{ID: "flag", Title: "提交 flag", Weight: 1, Order: 1, Probe: []byte(`{"type":"flag_match","spec":{"expected_sha256":"x"}}`)},
		{ID: "c1", Title: "回显", Weight: 1, Order: 2, Probe: []byte(`{"type":"file_exists","spec":{"path":"a"}}`)},
	}); err != nil {
		t.Fatalf("写 checkpoint 失败: %v", err)
	}
	exp := d.Exploration(task.ExplorationID)
	if exp == nil {
		t.Fatal("探索图缺失")
	}
	flagFact, err := exp.AddNode(KindFact, map[string]any{"text": "flag 通过", "checkpoint_id": "flag"}, 0, "confirmed", "probe", nil)
	if err != nil {
		t.Fatalf("写 flag fact 失败: %v", err)
	}
	otherFact, err := exp.AddNode(KindFact, map[string]any{"text": "回显通过", "checkpoint_id": "c1"}, 0, "confirmed", "probe", nil)
	if err != nil {
		t.Fatalf("写 fact 失败: %v", err)
	}

	hmac := strings.Repeat("c", 64)
	row, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: hmac, FlagEnc: "v1:ddd",
		Source: FlagReviewSourceManualProbe,
	})
	if err != nil || !created {
		t.Fatalf("登记候选失败: %v", err)
	}
	res, err := d.DecideTaskFlagReview(FlagReviewDecision{
		TaskID: task.ID, ReviewID: row.ID, ActorID: owner.ID,
		Decision: FlagReviewRejected, Feedback: "平台提示 flag 格式不对",
	})
	if err != nil || !res.Changed || res.State != FlagReviewRejected {
		t.Fatalf("rejected 落库失败: %+v err=%v", res, err)
	}

	card, _, _, err = d.TaskChallengeMeta(task.ID)
	if err != nil || card.VerifiedFlag != "" {
		t.Fatalf("rejected 后 verified flag 应清空: %q err=%v", card.VerifiedFlag, err)
	}
	var flagLeft, otherLeft int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE id=$1`, flagFact).Scan(&flagLeft); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE id=$1`, otherFact).Scan(&otherLeft); err != nil {
		t.Fatal(err)
	}
	if flagLeft != 0 || otherLeft != 1 {
		t.Fatalf("只应删除 flag checkpoint fact: flagLeft=%d otherLeft=%d", flagLeft, otherLeft)
	}

	// 旧候选（历史日志/重复上报）不得复活成新的 pending。
	old, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: hmac, FlagEnc: "v1:eee",
		Source: FlagReviewSourceActivityCapture,
	})
	if err != nil || created || old == nil || old.State != FlagReviewRejected {
		t.Fatalf("已拒绝的旧候选不得重新登记: created=%v row=%+v err=%v", created, old, err)
	}
	// 新候选可以登记。
	if _, created, err := d.CreateTaskFlagReview(FlagReviewCreate{
		TaskID: task.ID, OwnerID: owner.ID, FlagHMAC: strings.Repeat("d", 64), FlagEnc: "v1:fff",
		Source: FlagReviewSourceWorkerFinding,
	}); err != nil || !created {
		t.Fatalf("新候选应可登记: created=%v err=%v", created, err)
	}
	hist, err := d.ListTaskFlagReviews(task.ID)
	if err != nil || len(hist) != 2 {
		t.Fatalf("历史行数 = %d err=%v, want 2", len(hist), err)
	}
	if hist[0].State != FlagReviewPending || hist[1].State != FlagReviewRejected {
		t.Fatalf("历史应按新到旧排序: %+v", hist)
	}
}
