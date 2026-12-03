package server

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 候选 flag 复核链路在派发/CLI/准入/超时四个接缝上的真实 DB 回归。
// 模型：产出候选就登记 pending，探针只作辅助信号；pending 期间新派发、CLI
// 结算与超时收尾都必须原地等待。

func pendingCandidatePlaintext(t *testing.T, s *Server, taskID int64) (string, *db.TaskFlagReview) {
	t.Helper()
	row, err := s.m.pg.PendingTaskFlagReview(taskID)
	if err != nil || row == nil {
		t.Fatalf("读取 pending 候选失败: row=%+v err=%v", row, err)
	}
	return s.decryptFlagReviewCandidate(row.FlagEnc), row
}

// 派题回复里写出的候选即使本地探针不命中也要登记；命中同样登记。
func TestDispatchValidateRegistersCandidateWithoutProbeMatch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{dispatch_known_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	connID := seedCLIConnection(t, s, "dispatch-review", "true")
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "dispatch", "dispatch review", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}

	// 未命中：回复里已写出具体候选，仍要交给人验证。
	const guess = "flag{guess_only}"
	res := s.ahDispatchValidate(sess, "推理过程。\nFLAG: "+guess)
	if res.Matched {
		t.Fatal("错候选不应命中探针")
	}
	cand, row := pendingCandidatePlaintext(t, s, taskID)
	if cand != guess || row.Source != db.FlagReviewSourceDispatch {
		t.Fatalf("未命中的派题候选未正确登记: cand=%q source=%q", cand, row.Source)
	}
	if !s.engine.IsPaused(itoa64(taskID)) {
		t.Fatal("登记候选后自动解题应暂停")
	}

	// 命中：同样登记，且不因探针命中而跳过人工结论。
	matchedFlag := "flag{dispatch_hit_" + serverUniqueSuffix() + "}"
	matchedTask := mustParseInt64(seedDispatchChallenge(t, s, matchedFlag))
	matchedSessID, err := s.m.pg.CreateAgentSession(connID, matchedTask, "dispatch", "dispatch hit", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	matchedSess, err := s.m.pg.AgentSessionByID(matchedSessID)
	if err != nil {
		t.Fatal(err)
	}
	hit := s.ahDispatchValidate(matchedSess, "分析完成。\nFLAG: "+matchedFlag)
	if !hit.Matched {
		t.Fatal("正候选应命中探针")
	}
	hitCand, hitRow := pendingCandidatePlaintext(t, s, matchedTask)
	if hitCand != matchedFlag || hitRow.Source != db.FlagReviewSourceDispatch {
		t.Fatalf("命中的派题候选未登记: cand=%q source=%q", hitCand, hitRow.Source)
	}
}

// MCP submit_flag 是 CLI 智能体唯一的候选入口：命中与否都登记；coach 模式
// 探针不判命中，登记仍按任务模式内部放行。
func TestMCPSubmitFlagRegistersEveryCandidate(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{mcp_review_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	connID := seedCLIConnection(t, s, "mcp-review", "true")
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "mcp review", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}

	verdict, isErr := s.agentSubmitFlag(sess, []byte(`{"flag":"flag{submit_miss}"}`))
	if isErr || !strings.Contains(verdict, "rejected") {
		t.Fatalf("错候选应 rejected: err=%v %s", isErr, verdict)
	}
	cand, row := pendingCandidatePlaintext(t, s, taskID)
	if cand != "flag{submit_miss}" || row.Source != db.FlagReviewSourceSubmitFlag {
		t.Fatalf("rejected 的 MCP 候选未登记: cand=%q source=%q", cand, row.Source)
	}

	// 命中路径：另一道题，命中后仍要登记人工 pending。
	hitFlag := "flag{mcp_hit_" + serverUniqueSuffix() + "}"
	hitTask := mustParseInt64(seedDispatchChallenge(t, s, hitFlag))
	hitSessID, err := s.m.pg.CreateAgentSession(connID, hitTask, "cli", "mcp hit", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	hitSess, err := s.m.pg.AgentSessionByID(hitSessID)
	if err != nil {
		t.Fatal(err)
	}
	verdict, isErr = s.agentSubmitFlag(hitSess, []byte(`{"flag":`+strconv.Quote(hitFlag)+`}`))
	if isErr || !strings.Contains(verdict, "matched") {
		t.Fatalf("正候选应 matched: err=%v %s", isErr, verdict)
	}
	hitCand, hitRow := pendingCandidatePlaintext(t, s, hitTask)
	if hitCand != hitFlag || hitRow.Source != db.FlagReviewSourceSubmitFlag {
		t.Fatalf("matched 的 MCP 候选未登记: cand=%q source=%q", hitCand, hitRow.Source)
	}

	// coach：探针不裁决，候选仍登记给人。
	coachTask := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "coach", Card: db.ChallengeCard{Category: "web"}}))
	coachSessID, err := s.m.pg.CreateAgentSession(connID, coachTask, "cli", "coach review", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	coachSess, err := s.m.pg.AgentSessionByID(coachSessID)
	if err != nil {
		t.Fatal(err)
	}
	if _, isErr := s.agentSubmitFlag(coachSess, []byte(`{"flag":"flag{coach_candidate}"}`)); isErr {
		t.Fatal("coach 提交不应报工具错误")
	}
	coachCand, _ := pendingCandidatePlaintext(t, s, coachTask)
	if coachCand != "flag{coach_candidate}" {
		t.Fatalf("coach 候选未登记: %q", coachCand)
	}
}

// 统一准入：pending 期间不得登记任何新运行；结论落定后恢复。
func TestAdmitSolveRunBlockedWhileFlagPending(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{admit_hold_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, ok := s.m.Task(itoa64(taskID))
	if !ok {
		t.Fatal("task handle missing")
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}
	connID := seedCLIConnection(t, s, "admit-hold", "true")
	req := AdmitSolveRunRequest{
		ConnID: connID, TaskID: taskID, Kind: "cli",
		Strategy: executor.StrategyDirectCLI, Owner: "inst-admit-" + serverUniqueSuffix(),
		RequestID: "admit-" + serverUniqueSuffix(),
	}
	if _, err := s.AdmitSolveRun(req); !errors.Is(err, db.ErrFlagReviewPending) {
		t.Fatalf("pending 期间准入必须返回 ErrFlagReviewPending, got %v", err)
	}
	var runs int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE task_id=$1`, taskID).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 0 {
		t.Fatalf("被拒绝的准入不得登记会话: %d", runs)
	}

	// 人工拒绝后解除等待：同一请求应能正常登记。
	reviewID := pendingReviewID(t, s, taskID)
	if _, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: 1, Decision: db.FlagReviewRejected, Feedback: "平台未通过",
	}); err != nil {
		t.Fatal(err)
	}
	req.RequestID = "admit-" + serverUniqueSuffix()
	res, err := s.AdmitSolveRun(req)
	if err != nil {
		t.Fatalf("结论落定后准入应恢复: %v", err)
	}
	if _, err := s.m.pg.CloseAgentRun(res.SessionID, req.Owner, 1, "canceled", "test_cleanup"); err != nil {
		t.Fatal(err)
	}
}

// 超时协调器不得在等待人工结论时进入收尾，也不得把 waiting 换成 done/timeout。
func TestTimeoutSettleWaitsForPendingReview(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{settle_hold_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, ok := s.m.Task(itoa64(taskID))
	if !ok {
		t.Fatal("task handle missing")
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}

	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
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
	if s.engine.isSettling(itoa64(taskID)) {
		t.Fatal("等待人工结论期间不得进入超时收尾")
	}
	row, err := s.m.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if isTerminalStatus(row.Status) {
		t.Fatalf("pending 不得被超时改写终态: %q", row.Status)
	}
	if row, err := s.m.pg.PendingTaskFlagReview(taskID); err != nil || row == nil {
		t.Fatalf("等待状态被破坏: row=%+v err=%v", row, err)
	}
}

// CLI 会话证据结算：pending 期间不得把任务落 done；人工 accepted 后才允许。
func TestCLICompletionBlockedWhileFlagPending(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedPlatformKey(t, s)
	flag := "flag{cli_done_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, _ := s.ahTaskForProbe(taskID)
	connID := seedCLIConnection(t, s, "cli-done-review", "true")
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "cli done", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !s.judgeFlagCandidate(sess, task, cps, flag).Matched {
		t.Fatal("fixture flag 未命中")
	}
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceSubmitFlag, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}
	if s.completeTaskIfEvidenceDone(taskID, sessID) {
		t.Fatal("pending 期间 CLI 证据不得结算任务")
	}
	row, err := s.m.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if isTerminalStatus(row.Status) {
		t.Fatalf("pending 期间任务不得终态: %q", row.Status)
	}

	reviewID := pendingReviewID(t, s, taskID)
	if _, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: 1, Decision: db.FlagReviewAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	row, err = s.m.pg.GetTask(taskID)
	if err != nil || row.Status != "done" {
		t.Fatalf("accepted 后任务应 done: %q err=%v", row.Status, err)
	}
}

// 新派发闸门：pending 期间 POST /api/agenthub/dispatch 直接 409，不建会话。
func TestDispatchRejectedWhileFlagPending(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	flag := "flag{dispatch_gate_" + serverUniqueSuffix() + "}"
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	task, _ := s.m.Task(itoa64(taskID))
	if _, created, err := s.registerFlagCandidate(task, db.FlagReviewSourceManualProbe, flag, nil); err != nil || !created {
		t.Fatalf("登记候选失败: created=%v err=%v", created, err)
	}
	// 只跑 `true` 的本机命令：闸门失效时也只会拉起一个立即退出的空进程。
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "dispatch-gate-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	code, out := do("POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": connID, "task_id": taskID,
	})
	if code != 409 {
		t.Fatalf("pending 期间派发应 409, got %d %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "待人工平台验证") {
		t.Fatalf("派发拒绝理由应指向人工验证: %v", out)
	}
	var sessions int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE task_id=$1`, taskID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("被拒绝的派发不得建会话: %d", sessions)
	}
}
