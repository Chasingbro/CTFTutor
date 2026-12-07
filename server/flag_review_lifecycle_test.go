package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 候选 flag 人工验证的最后两条边界：
//  1. 旧派题会话（chat 通路）在 pending 期间续发消息必须 409，且真的不触碰外部模型。
//  2. pending 期间任何终态写入都不得只改内存；等待结束后超时必须恢复计时。

// TestFlagReviewPendingBlocksSessionMessages 验证旧会话续发在外部调用之前被拦下。
func TestFlagReviewPendingBlocksSessionMessages(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	flag := "flag{sess_gate_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, ok := s.m.Task(itoa64(taskID))
	if !ok {
		t.Fatal("任务句柄缺失")
	}

	var hits int
	baseURL := newAgentHubFakeOpenAI(t, "暂时没有新的候选。", &hits)
	connID := seedAgentHubConnection(t, s, do, baseURL)
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "dispatch", "旧会话", "", 1)
	if err != nil {
		t.Fatal(err)
	}

	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}
	path := fmt.Sprintf("/api/agenthub/sessions/%d/messages", sessID)
	code, out := do("POST", path, map[string]any{"text": "继续找 flag"})
	if code != 409 {
		t.Fatalf("pending 期间旧会话续发应 409, got %d %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "待人工平台验证") {
		t.Fatalf("拒绝理由应指向人工验证: %v", out)
	}
	if hits != 0 {
		t.Fatalf("被拒绝的续发不得调用外部模型, hits=%d", hits)
	}
	var turns int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_session_turns WHERE session_id=$1`, sessID).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if turns != 0 {
		t.Fatalf("被拒绝的续发不得落回合: %d", turns)
	}

	reviewID := pendingReviewID(t, s, taskID)
	if _, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: 1, Decision: db.FlagReviewRejected, Feedback: "平台未通过",
	}); err != nil {
		t.Fatal(err)
	}
	code, out = do("POST", path, map[string]any{"text": "按反馈继续"})
	if code != 200 {
		t.Fatalf("结论落定后旧会话应可继续, got %d %v", code, out)
	}
	if hits == 0 {
		t.Fatal("结论落定后应真实调用外部模型")
	}
}

// TestFlagReviewPendingTerminalWriteKeepsMemory 验证 DB 闸门拒绝终态时内存不被改写，
// 且 failed 同样被 pending 挡下（人工等待不得被任何终态覆盖）。
func TestFlagReviewPendingTerminalWriteKeepsMemory(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{term_gate_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, ok := s.m.Task(itoa64(taskID))
	if !ok {
		t.Fatal("任务句柄缺失")
	}
	before, err := s.m.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if isTerminalStatus(before.Status) {
		t.Fatalf("fixture 不应是终态: %q", before.Status)
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}

	for _, status := range []string{"done", "timeout", "failed"} {
		err := s.m.SetTaskStatus(task.ID, status)
		if err == nil {
			t.Fatalf("pending 期间写 %s 应被拒绝", status)
		}
		if !errors.Is(err, db.ErrTaskStatusGated) {
			t.Fatalf("拒绝理由应是闸门: %v", err)
		}
		if got := s.m.TaskStatus(task.ID); got != before.Status {
			t.Fatalf("写 %s 被拒后内存状态被改写: %q -> %q", status, before.Status, got)
		}
		row, gerr := s.m.pg.GetTask(taskID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if row.Status != before.Status {
			t.Fatalf("写 %s 被拒后 DB 状态被改写: %q -> %q", status, before.Status, row.Status)
		}
	}

	// 结论落定后同一路径恢复正常：这是「别覆盖人工等待」的反面证据。
	reviewID := pendingReviewID(t, s, taskID)
	if _, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: 1, Decision: db.FlagReviewRejected, Feedback: "平台未通过",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.m.SetTaskStatus(task.ID, "failed"); err != nil {
		t.Fatalf("结论落定后应允许终态: %v", err)
	}
	if got := s.m.TaskStatus(task.ID); got != "failed" {
		t.Fatalf("允许的终态应同步内存: %q", got)
	}
}

// TestFlagReviewHoldRearmsDeadlineCoordinator 验证等待期间不消耗超时预算，且结论
// （rejected）落定后协调器能重新起、并重新盖上完整预算。
func TestFlagReviewHoldRearmsDeadlineCoordinator(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{deadline_gate_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, ok := s.m.Task(itoa64(taskID))
	if !ok {
		t.Fatal("任务句柄缺失")
	}
	task.TimeoutSeconds = 600
	// 模拟「已经跑到截止点」：DB 与 Engine 都记着过去的时间，协调器标记已存在。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET first_run_at=now()-interval '2 hours',
		deadline_at=now()-interval '1 hour' WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	s.engine.deadline.Store(task.ID, time.Now().Add(-time.Hour).Unix())
	s.engine.coordStarted.Store(task.ID, true)
	if err := s.m.RefreshTaskLifecycle(task.ID); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		s.engine.settleTask(ctx, task, nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("settleTask 在等待人工结论时未返回")
	}

	if s.engine.isSettling(task.ID) {
		t.Fatal("等待人工结论期间不得进入收尾")
	}
	var deadlineAt *time.Time
	if err := s.m.pg.QueryRow(`SELECT deadline_at FROM tasks WHERE id=$1`, taskID).Scan(&deadlineAt); err != nil {
		t.Fatal(err)
	}
	if deadlineAt != nil {
		t.Fatalf("等待期间应冻结超时预算, deadline_at=%v", deadlineAt)
	}
	if _, held := s.engine.coordStarted.Load(task.ID); held {
		t.Fatal("等待期间必须释放协调器标记，否则结论后无法重新起定时器")
	}
	if dl := task.lifecycleSnapshot().DeadlineAt; dl != 0 {
		t.Fatalf("等待期间内存截止时间应清零: %d", dl)
	}
	row, err := s.m.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if isTerminalStatus(row.Status) {
		t.Fatalf("pending 不得被超时改写成终态: %q", row.Status)
	}

	// 人工结论 rejected：恢复准入会重新起定时器（与 startAdmittedTask 的调用点一致）。
	reviewID := pendingReviewID(t, s, taskID)
	if _, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: 1, Decision: db.FlagReviewRejected, Feedback: "平台未通过",
	}); err != nil {
		t.Fatal(err)
	}
	if s.engine.flagReviewHeld(task.ID) {
		t.Fatal("结论落定后不应仍在等待")
	}
	s.engine.startDeadlineCoordinator(ctx, task)
	if _, armed := s.engine.coordStarted.Load(task.ID); !armed {
		t.Fatal("结论落定后超时协调器必须能重新启动")
	}
	s.engine.stampFirstRun(task)
	dl := s.engine.taskDeadline(task)
	if dl <= time.Now().Unix()+500 {
		t.Fatalf("结论落定后应重新得到完整超时预算, deadline=%d", dl)
	}
	if s.engine.isSettling(task.ID) {
		t.Fatal("重新计时后不得残留收尾标记")
	}
}
