package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// P1-5：固定评测派发接 planner_worker。负向用例证明「不 spawn 宿主 CLI、不留活跃
// 会话」；正向真实派发需要执行器与真实后端，留给 P6 实机验收。

// plannerRoleSnapshot 是建批时冻结的角色快照（只含 profile 与配置摘要）。
func plannerRoleSnapshot(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]db.RoleProfileSnapshot{
		"planner": {ProfileID: 11, ConfigDigest: "sha256:" + strings.Repeat("1", 64), Format: "openai", Model: "planner-model"},
		"worker":  {ProfileID: 12, ConfigDigest: "sha256:" + strings.Repeat("2", 64), Format: "openai", Model: "worker-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// seedPlannerEvaluationBatch 直接落一个 planner_worker 批次（跳过建批接口的闸门，
// 以便单独验证派发侧的前置校验）。
func seedPlannerEvaluationBatch(t *testing.T, s *Server, templateID, connID int64, roles json.RawMessage) int64 {
	t.Helper()
	snap, err := s.buildEvaluationSnapshot(templateID)
	if err != nil {
		t.Fatalf("快照构建失败: %v", err)
	}
	id, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "eval-plan", ConnectionID: connID, RuntimeKind: executor.KindBuiltinWorker,
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Strategy: executor.StrategyPlannerWorker, WorkerLimit: 2,
		RoleSnapshot: roles, Budget: json.RawMessage(`{"max_requests":5}`),
		Items: []db.EvaluationItemSnapshot{snap},
	})
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return id
}

func countConnectionSessions(t *testing.T, s *Server, connID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE connection_id=$1`, connID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func countExecutorRunStarts(t *testing.T, s *Server, connID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM executor_run_starts WHERE connection_id=$1`, connID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func countConnectionEnvironments(t *testing.T, s *Server, connID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM execution_environments WHERE session_id IN
		(SELECT id FROM agent_sessions WHERE connection_id=$1)`, connID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 策略白名单是派发第一道闸：非白名单策略在 claim 前阻断，零尝试、零会话、零 spawn。
func TestEvaluationPlannerUnsupportedStrategyBlocks(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{strategy-unsupported}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	mustClaimBatch(t, s, batchID)

	// schema 的 strategy CHECK 挡住建批接口写入非法值；这里用内存批次模拟
	// 「策略在库内被改写」的旁路场景，验证派发闸门仍然失效安全。
	batch := mustReloadBatch(t, s, batchID)
	batch.Strategy = "auto_magic"

	started, err := s.startEvaluationAttempt(batch)
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("不支持的策略不得派发尝试")
	}
	blocked := mustReloadBatch(t, s, batchID)
	if blocked.Status != "blocked" || blocked.BlockReason != "strategy_unsupported" {
		t.Fatalf("批次应 blocked/strategy_unsupported，got %s/%s", blocked.Status, blocked.BlockReason)
	}
	if attempts, err := s.m.pg.ListBatchAttempts(batchID); err != nil || len(attempts) != 0 {
		t.Fatalf("claim 前拦截不应留下尝试: %v err=%v", attempts, err)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "pending" {
		t.Fatalf("题项不应被消耗，got %s", items[0].Status)
	}
	if n := countConnectionSessions(t, s, connID); n != 0 {
		t.Fatalf("不支持的策略不得建会话，got %d", n)
	}
	assertNoSpawns(t, marker, 2*time.Second)
}

// 角色快照缺失：解冻失败即结算 error/role_snapshot_missing，不建会话、不登记环境。
func TestEvaluationPlannerMissingSnapshot(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{snapshot-missing}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, json.RawMessage(`{}`))
	mustClaimBatch(t, s, batchID)

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("快照缺失不应派发尝试")
	}
	assertPlannerAttemptFailed(t, s, batchID, connID, "role_snapshot_missing")
}

// 隔离后端未登记：fail-closed 结算，绝不回退宿主执行。
func TestEvaluationPlannerBackendUnavailable(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{backend-unavailable}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	s.isolatedProfiles = nil
	mustClaimBatch(t, s, batchID)

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("后端未就绪不应派发尝试")
	}
	assertPlannerAttemptFailed(t, s, batchID, connID, "planner_backend_unavailable")
}

// 连接不再是隔离执行位置：planner 批次必须拒绝，而不是退回宿主 CLI。
func TestEvaluationPlannerConnectionInvalid(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{conn-invalid}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("非隔离连接不应派发尝试")
	}
	assertPlannerAttemptFailed(t, s, batchID, connID, "planner_connection_invalid")
	assertNoSpawns(t, marker, 2*time.Second)
}

// assertPlannerAttemptFailed 断言配置类失败：批次 blocked、尝试 error/<reason>、
// 零会话、零环境、零启动授权。
func assertPlannerAttemptFailed(t *testing.T, s *Server, batchID, connID int64, reason string) {
	t.Helper()
	batch := mustReloadBatch(t, s, batchID)
	if batch.Status != "blocked" || batch.BlockReason != reason {
		t.Fatalf("批次应 blocked/%s，got %s/%s", reason, batch.Status, batch.BlockReason)
	}
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("应有一条被结算的尝试: %v err=%v", attempts, err)
	}
	if attempts[0].Status != "error" || attempts[0].Reason != reason {
		t.Fatalf("尝试应 error/%s，got %s/%s", reason, attempts[0].Status, attempts[0].Reason)
	}
	if attempts[0].SessionID != nil {
		t.Fatalf("失败路径不得挂会话: %d", *attempts[0].SessionID)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "error" {
		t.Fatalf("题项终态应为 error，got %s", items[0].Status)
	}
	if n := countConnectionSessions(t, s, connID); n != 0 {
		t.Fatalf("失败路径不得建会话，got %d", n)
	}
	if n := countConnectionEnvironments(t, s, connID); n != 0 {
		t.Fatalf("失败路径不得预留环境，got %d", n)
	}
	if n := countExecutorRunStarts(t, s, connID); n != 0 {
		t.Fatalf("失败路径不得登记启动授权，got %d", n)
	}
}

// attachPlannerAttemptForTest 走真实协作派发的前半段（准入 → 公共启动段 → 挂接），
// 不激活 planner：只用于单独验证取消后的账本收敛（执行器停止分支）。生产派发尾部
// 由 TestEvaluationPlannerRealDispatchCancelUsesExecutorStop 直接驱动 startEvaluationAttempt 覆盖。
func attachPlannerAttemptForTest(t *testing.T, s *Server, batchID int64) (attemptID, taskID, sessID, envID int64) {
	t.Helper()
	batch := mustReloadBatch(t, s, batchID)
	attempt, item, err := s.m.pg.ClaimEvaluationAttempt(batchID)
	if err != nil {
		t.Fatalf("领取尝试失败: %v", err)
	}
	conn, err := s.m.pg.AgentConnectionByID(*batch.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	roles, dev, profile, reason := s.evaluationPlannerPrereqs(batch, conn)
	if reason != "" {
		t.Fatalf("前置校验应通过，got %s", reason)
	}
	var snap db.EvaluationItemSnapshot
	if err := json.Unmarshal(item.Snapshot, &snap); err != nil {
		t.Fatal(err)
	}
	taskID, err = s.createAttemptTask(snap, batch.OwnerID, conn.LLMProfileID)
	if err != nil {
		t.Fatal(err)
	}
	userID := int64(0)
	if batch.OwnerID != nil {
		userID = *batch.OwnerID
	}
	owner := db.ExecutorExecutionOwner(dev.ID)
	res, err := s.AdmitSolveRun(AdmitSolveRunRequest{
		ConnID: conn.ID, TaskID: taskID, Kind: "cli", RuntimeKind: executor.KindBuiltinWorker,
		Title: "eval-test", CreatedBy: userID, Owner: owner, RequestID: "eval-fixture-" + serverUniqueSuffix(),
		Strategy: executor.StrategyPlannerWorker, PlannerProfile: roles.Planner, WorkerProfile: roles.Worker,
		WorkerLimit: batch.WorkerLimit, Budget: json.RawMessage(batch.Budget),
	})
	if err != nil {
		t.Fatalf("协作准入失败: %v", err)
	}
	launched, err := s.launchCollaborativeExecution(collaborativeLaunchInput{
		SessionID: res.SessionID, TaskID: taskID, UserID: userID, Owner: owner,
		Backend: conn.ExecutionLocation, Strategy: res.Strategy,
		Conn: conn, Dev: *dev, Profile: profile, WorkerLimit: batch.WorkerLimit,
	})
	if err != nil {
		t.Fatalf("公共启动段失败: %v", err)
	}
	if err := s.m.pg.AttachAttemptTask(attempt.ID, taskID, res.SessionID); err != nil {
		t.Fatalf("挂接尝试失败: %v", err)
	}
	return attempt.ID, taskID, res.SessionID, launched.EnvID
}

// 取消在激活前生效：不激活 planner，尝试按取消结算，环境与启动授权都收敛到不可领取。
func TestEvaluationPlannerCancelBeforeActivation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{plan-cancel}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage == evalBarrierBeforeSpawn {
			_ = s.m.pg.SetEvaluationBatchStatus(bid, "canceled", "user_canceled")
		}
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil || !started {
		t.Fatalf("取消前应已派发: started=%v err=%v", started, err)
	}
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts=%v err=%v", attempts, err)
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "canceled" || final.Reason != "canceled_before_spawn" {
		t.Fatalf("尝试应 canceled/canceled_before_spawn，got %s/%s err=%v", final.Status, final.Reason, err)
	}
	if attempts[0].SessionID == nil {
		t.Fatal("取消前应已登记会话，否则运行不可追踪")
	}
	sess, err := s.m.pg.AgentSessionByID(*attempts[0].SessionID)
	if err != nil || sess.Status != "canceled" {
		t.Fatalf("会话应 canceled，got %+v err=%v", sess, err)
	}
	if !isExecutorRunSession(sess) {
		t.Fatal("planner 派发必须是执行器运行")
	}
	sessionID := *attempts[0].SessionID
	var envState string
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments WHERE session_id=$1 AND epoch=1`, sessionID).
		Scan(&envState); err != nil {
		t.Fatalf("环境行: %v", err)
	}
	if envState != "blocked" {
		t.Fatalf("取消后环境应收敛到 blocked，got %s", envState)
	}
	var startStatus string
	if err := s.m.pg.QueryRow(`SELECT status FROM executor_run_starts WHERE session_id=$1 AND epoch=1`, sessionID).
		Scan(&startStatus); err != nil {
		t.Fatalf("启动授权: %v", err)
	}
	if startStatus != "authorized" {
		t.Fatalf("会话已关闭时授权应保持未领取（永不开始），got %s", startStatus)
	}
}

// planner 批次的取消走执行器停止分支（requestExecutorRunStop），不是 CLI 停止分支。
func TestEvaluationPlannerCancelUsesExecutorStopBranch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{plan-cancel-branch}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)
	attemptID, _, sessID, _ := attachPlannerAttemptForTest(t, s, batchID)

	s.cancelRunningAttempts(batchID)

	final, err := s.m.pg.EvaluationAttemptByID(attemptID)
	if err != nil || final.Status != "canceled" || final.Reason != "batch_canceled" {
		t.Fatalf("尝试应 canceled/batch_canceled，got %s/%s err=%v", final.Status, final.Reason, err)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "canceled" {
		t.Fatalf("会话应 canceled，got %+v err=%v", sess, err)
	}
	var startStatus, stopReason string
	if err := s.m.pg.QueryRow(`SELECT status, COALESCE(stop_reason,'')
		FROM executor_run_starts WHERE session_id=$1 AND epoch=1`, sessID).Scan(&startStatus, &stopReason); err != nil {
		t.Fatalf("启动授权: %v", err)
	}
	if startStatus != "stopped" || stopReason != "batch_canceled" {
		t.Fatalf("取消必须登记执行器停止（stopped/batch_canceled），got %s/%q", startStatus, stopReason)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("执行器运行不应出现宿主 CLI 进程")
	}
}

// direct_cli 回归：仍走宿主 CLI，不预留环境、不登记执行器授权，取消走 CLI 分支。
func TestEvaluationDirectCLIPathUnchanged(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{direct-path}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))

	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 || attempts[0].SessionID == nil || attempts[0].TaskID == nil {
		t.Fatalf("direct_cli 应派发一条带任务/会话的尝试: %+v err=%v", attempts, err)
	}
	sessID := *attempts[0].SessionID
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && markerSpawns(t, marker) == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if n := markerSpawns(t, marker); n != 1 {
		t.Fatalf("direct_cli 应启动一次宿主 CLI，实际 %d", n)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if isExecutorRunSession(sess) {
		t.Fatal("direct_cli 不得变成执行器运行")
	}
	run, err := s.m.pg.CollaborativeRunBySession(sessID)
	if err != nil || run.Strategy != executor.StrategyDirectCLI {
		t.Fatalf("协作行策略应为 direct_cli，got %+v err=%v", run, err)
	}
	if n := countConnectionEnvironments(t, s, connID); n != 0 {
		t.Fatalf("direct_cli 不得预留隔离环境，got %d", n)
	}
	if n := countExecutorRunStarts(t, s, connID); n != 0 {
		t.Fatalf("direct_cli 不得登记执行器启动授权，got %d", n)
	}

	s.cancelRunningAttempts(batchID)
	stopDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(stopDeadline) && s.cliSup().Running(sessID) {
		time.Sleep(100 * time.Millisecond)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("取消后宿主 CLI 进程应停止")
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "canceled" {
		t.Fatalf("尝试应 canceled，got %s err=%v", final.Status, err)
	}
}

// 挂接失败（尝试仍 running，但关联任务行已不可用）必须完整回滚：环境 blocked、
// 会话 failed、尝试 error/attach_failed，且零行挂接（task_id/session_id 未写入）。
func TestEvaluationPlannerAttachFailureRollsBack(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{planner-attach}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)

	var deletedTask int64
	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage != evalBarrierBeforeAttach {
			return
		}
		_ = s.m.pg.SetEvaluationBatchStatus(bid, "canceled", "user_canceled")
		// 尝试此时尚未挂接，只能按「最新建出的任务」定位本尝试的任务行；删掉它
		// 让挂接 UPDATE 撞外键报错，而尝试仍是 running，等价于「挂接失败且尝试
		// 未被先行结算」。
		var taskID int64
		if err := s.m.pg.QueryRow(`SELECT id FROM tasks ORDER BY id DESC LIMIT 1`).Scan(&taskID); err != nil {
			t.Errorf("定位尝试任务失败: %v", err)
			return
		}
		if _, err := s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID); err != nil {
			t.Errorf("删除尝试任务失败: %v", err)
			return
		}
		deletedTask = taskID
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil || !started {
		t.Fatalf("挂接失败仍应走完派发结算: started=%v err=%v", started, err)
	}
	if deletedTask == 0 {
		t.Fatal("屏障未触发挂接失败夹具")
	}
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts=%v err=%v", attempts, err)
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "error" || final.Reason != "attach_failed" {
		t.Fatalf("尝试应 error/attach_failed，got %s/%s err=%v", final.Status, final.Reason, err)
	}
	if final.TaskID != nil || final.SessionID != nil {
		t.Fatalf("挂接零行不得写入任务/会话: task=%v session=%v", final.TaskID, final.SessionID)
	}
	var sessID int64
	if err := s.m.pg.QueryRow(`SELECT id FROM agent_sessions WHERE connection_id=$1
		ORDER BY id DESC LIMIT 1`, connID).Scan(&sessID); err != nil {
		t.Fatalf("会话行: %v", err)
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "failed" || sess.TerminalReason != "attach_failed" {
		t.Fatalf("会话应 failed/attach_failed，got %+v err=%v", sess, err)
	}
	if !isExecutorRunSession(sess) {
		t.Fatal("planner 派发必须是执行器运行")
	}
	var envState string
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments
		WHERE session_id=$1 AND epoch=1`, sessID).Scan(&envState); err != nil {
		t.Fatalf("环境行: %v", err)
	}
	if envState != "blocked" {
		t.Fatalf("挂接失败后环境应收敛到 blocked，got %s", envState)
	}
	var startStatus string
	if err := s.m.pg.QueryRow(`SELECT status FROM executor_run_starts
		WHERE session_id=$1 AND epoch=1`, sessID).Scan(&startStatus); err != nil {
		t.Fatalf("启动授权: %v", err)
	}
	if startStatus != "authorized" {
		t.Fatalf("会话已关闭时授权应保持未领取（永不开始），got %s", startStatus)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("协作派发不应出现宿主 CLI 进程")
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "error" {
		t.Fatalf("题项终态应为 error，got %s", items[0].Status)
	}
	if batch := mustReloadBatch(t, s, batchID); batch.Status != "canceled" {
		t.Fatalf("屏障取消的批次应保持 canceled，got %s", batch.Status)
	}
}

// 准入被拒（预算为空）在建题之后、环境预留之前收敛：批次 blocked、
// 尝试 error/admission_blocked，零会话、零环境、零启动授权。
func TestEvaluationPlannerAdmissionBlocked(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{admission-blocked}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)
	// 连接、隔离后端与角色快照都合法，只清空预算：前置校验放行，准入必须拦截。
	if _, err := s.m.pg.Exec(`UPDATE evaluation_batches SET budget='{}'::jsonb WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil || started {
		t.Fatalf("准入被拒不应派发: started=%v err=%v", started, err)
	}
	assertPlannerAttemptFailed(t, s, batchID, connID, "admission_blocked")
}

// 真实 startEvaluationAttempt 派发 planner 批次，在 spawn 边界取消：取消必须走
// 执行器停止分支（授权 stopped/batch_canceled），不是 CLI 停止分支。
func TestEvaluationPlannerRealDispatchCancelUsesExecutorStop(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{planner-real-cancel}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage != evalBarrierBeforeSpawn {
			return
		}
		_ = s.m.pg.SetEvaluationBatchStatus(bid, "canceled", "user_canceled")
		s.cancelRunningAttempts(bid)
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil || !started {
		t.Fatalf("取消前应已派发: started=%v err=%v", started, err)
	}
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 || attempts[0].SessionID == nil {
		t.Fatalf("attempts=%v err=%v", attempts, err)
	}
	sessID := *attempts[0].SessionID
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "canceled" {
		t.Fatalf("会话应 canceled，got %+v err=%v", sess, err)
	}
	if !isExecutorRunSession(sess) {
		t.Fatal("planner 派发必须是执行器运行，而不是 CLI 运行")
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "canceled" || final.Reason != "batch_canceled" {
		t.Fatalf("尝试应 canceled/batch_canceled（取消先行写入），got %s/%s err=%v", final.Status, final.Reason, err)
	}
	var startStatus, stopReason string
	if err := s.m.pg.QueryRow(`SELECT status, COALESCE(stop_reason,'') FROM executor_run_starts
		WHERE session_id=$1 AND epoch=1`, sessID).Scan(&startStatus, &stopReason); err != nil {
		t.Fatalf("启动授权: %v", err)
	}
	if startStatus != "stopped" || stopReason != "batch_canceled" {
		t.Fatalf("取消必须走执行器停止分支（stopped/batch_canceled），got %s/%q", startStatus, stopReason)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("执行器运行不应出现宿主 CLI 进程")
	}
	var envState string
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments
		WHERE session_id=$1 AND epoch=1`, sessID).Scan(&envState); err != nil {
		t.Fatalf("环境行: %v", err)
	}
	if envState != "blocked" {
		t.Fatalf("取消后环境应收敛到 blocked，got %s", envState)
	}
}

// 准入之后连接被停用：派发前的第三处复核必须拒绝，尝试 error/connection_changed，
// 环境收敛到 blocked，且不激活 planner。
func TestEvaluationPlannerConnectionChangedBeforeActivation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableContainerProfile(s)
	templateID := seedEvaluationTemplate(t, s, "flag{connection-changed}")
	connID := seedEvaluationIsolatedConn(t, s)
	batchID := seedPlannerEvaluationBatch(t, s, templateID, connID, plannerRoleSnapshot(t))
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage != evalBarrierBeforeSpawn {
			return
		}
		_, _ = s.m.pg.Exec(`UPDATE agent_connections SET status='disabled' WHERE id=$1`, connID)
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil || !started {
		t.Fatalf("派发应走到派发前复核: started=%v err=%v", started, err)
	}
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 || attempts[0].SessionID == nil {
		t.Fatalf("attempts=%v err=%v", attempts, err)
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "error" || final.Reason != "connection_changed" {
		t.Fatalf("尝试应 error/connection_changed，got %s/%s err=%v", final.Status, final.Reason, err)
	}
	sessID := *final.SessionID
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil || sess.Status != "failed" || sess.TerminalReason != "connection_changed" {
		t.Fatalf("会话应 failed/connection_changed，got %+v err=%v", sess, err)
	}
	var envState string
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments
		WHERE session_id=$1 AND epoch=1`, sessID).Scan(&envState); err != nil {
		t.Fatalf("环境行: %v", err)
	}
	if envState != "blocked" {
		t.Fatalf("拒绝派发后环境应收敛到 blocked，got %s", envState)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("拒绝的尝试不得留下宿主 CLI 进程")
	}
}
