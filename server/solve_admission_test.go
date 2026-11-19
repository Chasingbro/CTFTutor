package server

import (
	"errors"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// 同一任务的 CLI 启动必须互斥：跨实例串行化靠任务行锁 + 活跃租约检查。
func TestAdmitCLIRunExclusiveAndIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "admit", "echo hi")

	base := db.AdmitCLIRunReq{ConnID: connID, TaskID: taskID, Kind: "cli", Title: "admit", CreatedBy: 1, Owner: s.instanceID}
	first, err := s.m.pg.AdmitCLIRun(base)
	if err != nil {
		t.Fatalf("首次占用失败: %v", err)
	}
	if _, err := s.m.pg.AdmitCLIRun(base); !errors.Is(err, db.ErrTaskBusy) {
		t.Fatalf("并发启动应返回 ErrTaskBusy，got %v", err)
	}
	if active, err := s.m.pg.HasActiveCLIRun(taskID); err != nil || !active {
		t.Fatalf("HasActiveCLIRun = %v/%v，应为 true", active, err)
	}

	// 释放后可以再次启动；epoch 由新行从 1 重新开始（一次执行一行）。
	if won, err := s.m.pg.CloseAgentRun(first, s.instanceID, 1, "failed", "test_close"); err != nil || !won {
		t.Fatalf("关闭会话失败: won=%v err=%v", won, err)
	}
	if active, _ := s.m.pg.HasActiveCLIRun(taskID); active {
		t.Fatal("关闭后不应再有活跃运行")
	}
	if _, err := s.m.pg.AdmitCLIRun(base); err != nil {
		t.Fatalf("关闭后应可再次启动: %v", err)
	}
}

// 幂等键：同一任务同一 request_id 重放返回原会话，不创建第二个运行。
func TestAdmitCLIRunIdempotentRequest(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "admit-idem", "echo hi")
	req := db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", Title: "idem", CreatedBy: 1,
		Owner: s.instanceID, RequestID: "req-1",
	}
	a, err := s.m.pg.AdmitCLIRun(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.m.pg.AdmitCLIRun(req)
	if err != nil {
		t.Fatalf("重放不应失败: %v", err)
	}
	if a != b {
		t.Fatalf("重放返回不同会话: %d vs %d", a, b)
	}
}

// 租约过期的活跃行不阻挡新运行：崩溃实例遗留的会话按过期清扫处理。
func TestAdmitCLIRunIgnoresExpiredLease(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "admit-expired", "echo hi")
	old, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", Title: "old", CreatedBy: 1, Owner: "inst-old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET lease_expires_at = now() - interval '1 minute' WHERE id=$1`, old); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", Title: "fresh", CreatedBy: 1, Owner: s.instanceID,
	})
	if err != nil || fresh == old {
		t.Fatalf("过期租约应让位新运行: id=%d err=%v", fresh, err)
	}

	// 过期清理把旧行置 interrupted，且不碰新的活跃行。
	ids, err := s.m.pg.InterruptExpiredCLIRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != old {
		t.Fatalf("清理结果 = %v，期望仅旧会话 %d", ids, old)
	}
	oldSess, err := s.m.pg.AgentSessionByID(old)
	if err != nil || oldSess.Status != "interrupted" || oldSess.TerminalReason != "lease_expired" {
		t.Fatalf("旧会话 = %+v (err=%v)", oldSess, err)
	}
	freshSess, err := s.m.pg.AgentSessionByID(fresh)
	if err != nil || freshSess.Status != "open" {
		t.Fatalf("新会话被误改: %+v (err=%v)", freshSess, err)
	}
}

// 旧 epoch 的退出回调不能覆盖新运行或取消后的终态。
func TestCloseAgentRunFencesStaleEpoch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "admit-fence", "echo hi")
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", Title: "fence", CreatedBy: 1, Owner: "inst-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := s.m.pg.CloseAgentRun(sessID, "inst-b", 1, "failed", "stale_owner"); err != nil || won {
		t.Fatalf("其它实例不应写入终态: won=%v err=%v", won, err)
	}
	if won, err := s.m.pg.CloseAgentRun(sessID, "inst-a", 2, "failed", "stale_epoch"); err != nil || won {
		t.Fatalf("旧 epoch 不应写入终态: won=%v err=%v", won, err)
	}
	if won, err := s.m.pg.CloseAgentRun(sessID, "inst-a", 1, "canceled", "user_canceled"); err != nil || !won {
		t.Fatalf("当前租约应可取消: won=%v err=%v", won, err)
	}
	// 取消后迟到的退出回调不能再改状态。
	if won, _ := s.m.pg.CloseAgentRun(sessID, "inst-a", 1, "failed", "late_exit"); won {
		t.Fatal("终态后不应再改写")
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "canceled" || sess.TerminalReason != "user_canceled" {
		t.Fatalf("会话 = %+v (err=%v)", sess, err)
	}
	var ended *time.Time
	if err := s.m.pg.QueryRow(`SELECT ended_at FROM agent_sessions WHERE id=$1`, sessID).Scan(&ended); err != nil || ended == nil {
		t.Fatalf("终态必须记录 ended_at: %v (err=%v)", ended, err)
	}
}

// 续租只在 owner+epoch 匹配且会话活跃时成功。
func TestRenewAgentLeaseGuards(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "admit-renew", "echo hi")
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", Title: "renew", CreatedBy: 1, Owner: "inst-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.m.pg.RenewAgentLease(sessID, "inst-a", 1, time.Minute); err != nil || !ok {
		t.Fatalf("正常续租应成功: %v %v", ok, err)
	}
	if ok, err := s.m.pg.RenewAgentLease(sessID, "inst-b", 1, time.Minute); err != nil || ok {
		t.Fatal("其它实例不应续租成功")
	}
	if _, err := s.m.pg.CloseAgentRun(sessID, "inst-a", 1, "canceled", "user_canceled"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.m.pg.RenewAgentLease(sessID, "inst-a", 1, time.Minute); ok {
		t.Fatal("终态会话不应续租")
	}
}

// 直接复现 verified_flag 的结算路径（不经进程），用于定位任务未落 done 的环节。
func TestReconcileVerifiedFlagLegacySession(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{recon-verified}"
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	connID := seedCLIConnection(t, s, "recon-flag", "echo hi")
	sessID, err := s.m.pg.CreateAgentSession(connID, taskID, "cli", "recon", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	cps := []db.Checkpoint{{ID: "flag", Title: "flag", Probe: probeJSON(map[string]any{
		"id": "flag", "type": probe.TypeFlagMatch, "spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)},
	})}}
	if err := s.m.pg.ReplaceCheckpoints(taskID, cps); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.m.pg.AgentSessionByID(sessID)
	task, _ := s.ahTaskForProbe(taskID)
	if !s.judgeFlagCandidate(sess, task, cps, flag).Matched {
		t.Fatal("fixture flag 未匹配")
	}
	sess, _ = s.m.pg.AgentSessionByID(sessID)
	if !s.verifyCLICompletionEvidence(sess) {
		t.Fatalf("证据校验未通过: sess=%+v", sess)
	}
	// submit_flag 命中时 SetAgentSessionFlagMatch 已把会话置 done；结算仍须
	// 绕过守卫二次写入并让任务落 done，这条用例锁定该回归。
	if !reconcileSession(t, s, sessID) {
		t.Fatal("reconcile 返回 false")
	}
	taskRow, err := s.m.pg.GetTask(taskID)
	if err != nil || taskRow.Status != "done" {
		t.Fatalf("task=%v err=%v", taskRow.Status, err)
	}
}
