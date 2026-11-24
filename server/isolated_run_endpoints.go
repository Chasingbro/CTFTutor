package server

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 隔离执行器设备端接口（计划 2026-11-20 U6a）：claim / events / lease / stop / cleanup。
//
// 鉴权与 Windows 运行相同（agent_connectors 的设备令牌摘要 + 撤销语义），但路径与
// 数据结构是独立命名空间 /api/agenthub/executor/runs/*：现有
// /api/agenthub/connector/runs/* 的行为与 Windows 语义不受影响。
//
// 三条不可放宽的边界：
//   - 任何写入都按 session + epoch + executor:<id> 归属校验；他人运行返回 404；
//   - 环境只有收到执行器的 cleanup 证据才能进入 closed；会话终态不等于环境清理；
//   - 平台仍签发会话 MCP 令牌并按 probe 裁决 flag；执行器拿不到设备令牌与裁决数据。

const isolatedRunBodyLimit = 8 << 20

// ExecutorRunDevicePaths 是本单元的设备端路径清单。requireAuth 的精确豁免表由
// server.go 主控接线（与 ConnectorRunDevicePaths 同法），否则设备请求会被 JWT 拦下。
func ExecutorRunDevicePaths() []string {
	return []string{
		"/api/agenthub/executor/runs/claim",
		"/api/agenthub/executor/runs/events",
		"/api/agenthub/executor/runs/lease",
		"/api/agenthub/executor/runs/stop",
		"/api/agenthub/executor/runs/cleanup",
	}
}

// registerExecutorRunRoutes 挂在 /api 鉴权 mux 上（主控在 Handler 里调用）。
func (s *Server) registerExecutorRunRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/agenthub/executor/runs/claim", s.ahExecutorRunClaim)
	mux.HandleFunc("POST /api/agenthub/executor/runs/events", s.ahExecutorRunEvents)
	mux.HandleFunc("POST /api/agenthub/executor/runs/lease", s.ahExecutorRunLease)
	mux.HandleFunc("POST /api/agenthub/executor/runs/stop", s.ahExecutorRunStop)
	mux.HandleFunc("POST /api/agenthub/executor/runs/cleanup", s.ahExecutorRunCleanup)
}

func (s *Server) requireExecutorProtocol(w http.ResponseWriter, version int) bool {
	if version == executor.RunProtocolVersion {
		return true
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":            "隔离运行协议版本不支持",
		"code":             "protocol_version_unsupported",
		"protocol_version": executor.RunProtocolVersion,
	})
	return false
}

// executorRunForDevice 校验设备归属与 epoch；返回 nil 表示已写出错误响应。
func (s *Server) executorRunForDevice(w http.ResponseWriter, dev *db.AgentConnector, sessionID, epoch int64) *db.ExecutorRunSession {
	run, err := s.m.pg.ExecutorRunSession(dev.ID, sessionID)
	if err != nil {
		writeErr(w, 500, "读取运行失败")
		return nil
	}
	if run == nil {
		writeErr(w, 404, "运行不存在")
		return nil
	}
	if run.Epoch != epoch {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "运行 epoch 已过期", "code": "epoch_mismatch"})
		return nil
	}
	return run
}

func executorRunActive(run *db.ExecutorRunSession) bool {
	return run != nil && (run.Status == "open" || run.Status == "awaiting_reply")
}

func executorRunFinalStatus(sessionStatus string) string {
	switch sessionStatus {
	case "done":
		return connector.RunFinalStatusDone
	case "failed":
		return connector.RunFinalStatusFailed
	default:
		return connector.RunFinalStatusCanceled
	}
}

// isolatedRunEnvironment 取本次运行的环境记录；不存在或不属于该 owner 一律 404。
func (s *Server) isolatedRunEnvironment(w http.ResponseWriter, dev *db.AgentConnector, sessionID, epoch int64) *db.ExecutionEnvironment {
	env, err := s.m.pg.ExecutionEnvironmentForSession(sessionID, epoch, dev.OwnerID)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "运行环境不存在")
		return nil
	}
	if err != nil {
		writeErr(w, 500, "读取运行环境失败")
		return nil
	}
	return env
}

// ---------- 领取启动授权 ----------

func (s *Server) ahExecutorRunClaim(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req executor.RunClaimRequest
	if err := executor.DecodeRunRequest(r.Body, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireExecutorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	start, err := s.m.pg.ClaimExecutorRunStart(dev.ID)
	if err != nil {
		writeErr(w, 500, "领取启动授权失败")
		return
	}
	resp := executor.RunClaimResponse{ProtocolVersion: executor.RunProtocolVersion, ServerTime: time.Now().UTC()}
	if start == nil {
		writeJSON(w, 200, resp)
		return
	}
	run := s.executorRunForClaim(w, dev, start)
	if run == nil {
		return
	}
	payload, err := s.buildExecutorRunStart(dev, run, start)
	if err != nil {
		// 授权与当前会话/策略不一致：记录失败并拒绝本次启动，绝不半途执行。
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "failed", "claim_rejected")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "启动授权不可用: " + err.Error(), "code": "run_claim_rejected",
		})
		return
	}
	resp.Run = payload
	writeJSON(w, 200, resp)
}

// executorRunForClaim 领取后立刻校验会话与环境；已取消/已终态或后端已停止的授权
// 收敛为 failed/stopped 并返回空运行——执行器不启动任何东西。
func (s *Server) executorRunForClaim(w http.ResponseWriter, dev *db.AgentConnector, start *db.ExecutorRunStart) *db.ExecutorRunSession {
	sess, err := s.m.pg.AgentSessionByID(start.SessionID)
	if err != nil {
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "failed", "session_missing")
		writeErr(w, 404, "运行不存在")
		return nil
	}
	if !isExecutorRunSession(sess) || sess.LeaseEpoch != start.Epoch || sess.ExecutionOwner != db.ExecutorExecutionOwner(dev.ID) {
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "failed", "owner_mismatch")
		writeErr(w, 404, "运行不存在")
		return nil
	}
	if sess.Status != "open" && sess.Status != "awaiting_reply" {
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "stopped", "session_closed")
		writeJSON(w, 200, executor.RunClaimResponse{ProtocolVersion: executor.RunProtocolVersion, ServerTime: time.Now().UTC()})
		return nil
	}
	env, err := s.m.pg.ExecutionEnvironmentForSession(start.SessionID, start.Epoch, dev.OwnerID)
	if err != nil || env == nil {
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "failed", "environment_missing")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "运行环境预留不存在", "code": "run_claim_rejected",
		})
		return nil
	}
	if env.State != "preparing" {
		// 预留已被取消（stopping/blocked）或后端熔断：没有要运行的实例。
		_, _ = s.m.pg.MarkExecutorRunStart(start.SessionID, start.Epoch, "stopped", "environment_"+env.State)
		writeJSON(w, 200, executor.RunClaimResponse{ProtocolVersion: executor.RunProtocolVersion, ServerTime: time.Now().UTC()})
		return nil
	}
	return &db.ExecutorRunSession{
		SessionID: sess.ID, Epoch: sess.LeaseEpoch, ConnectionID: sess.ConnectionID, TaskID: sess.TaskID,
		Title: sess.Title, Status: sess.Status, RuntimeKind: sess.RuntimeKind,
		ExecutionOwner: sess.ExecutionOwner, LeaseExpiresAt: sess.LeaseExpiresAt,
	}
}

// buildExecutorRunStart 组装一次性启动授权：登记标识 + 资源预算 + 题面文字。
// 绑定派题时预留的策略摘要；策略在派题后变化则拒绝，避免两套版本混跑。
func (s *Server) buildExecutorRunStart(dev *db.AgentConnector, run *db.ExecutorRunSession, start *db.ExecutorRunStart) (*executor.RunStartPayload, error) {
	conn, err := s.m.pg.AgentConnectionByID(run.ConnectionID)
	if err != nil {
		return nil, errors.New("连接不存在")
	}
	if !db.IsIsolatedExecutionLocation(conn.ExecutionLocation) || conn.ConnectorID == nil || *conn.ConnectorID != dev.ID {
		return nil, errors.New("连接未绑定该执行器")
	}
	if run.TaskID == nil || *run.TaskID <= 0 {
		return nil, errors.New("会话未绑定题目")
	}
	task, err := s.m.pg.GetTask(*run.TaskID)
	if err != nil || task == nil {
		return nil, errors.New("任务不存在")
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(*run.TaskID)
	if err != nil {
		return nil, err
	}
	cps, err := s.m.pg.ListCheckpoints(*run.TaskID)
	if err != nil {
		return nil, err
	}
	env, err := s.m.pg.ExecutionEnvironmentForSession(run.SessionID, run.Epoch, dev.OwnerID)
	if err != nil || env == nil {
		return nil, errors.New("环境预留不存在")
	}
	profile, ok := s.isolatedProfile(conn.ExecutionLocation)
	if !ok {
		return nil, errors.New("隔离后端未登记")
	}
	if profile.PolicyDigest != env.PolicyDigest {
		return nil, errors.New("隔离后端策略摘要与预留不一致")
	}
	timeout := connectorRunTimeout(conn)
	sess, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil {
		return nil, errors.New("会话不存在")
	}
	deadline := sess.CreatedAt.Add(timeout).UTC()
	// 协作运行（planner_worker）的 guest 只拿 aud 分离的 MCP/模型能力：旧会话 agent
	// token 不自动获得协作工具，设备长期 token 也不进 guest（KTD6）。
	var (
		mcp         *executor.RunMCPCapability
		model       *executor.RunModelCapability
		prompt      = buildCLIDispatchPrompt(task, card, cps)
		workerLimit int
	)
	cr, cerr := s.m.pg.CollaborativeRunBySession(run.SessionID)
	if cerr != nil && !errors.Is(cerr, sql.ErrNoRows) {
		// DB 错误不当普通运行（fail-closed），避免协作运行静默退回宿主 token 分支。
		return nil, cerr
	}
	if cerr == nil && cr != nil && cr.Strategy == db.StrategyPlannerWorker {
		mcp, err = s.issueCollabMCPCapability(run, deadline, 0)
		if err != nil {
			return nil, err
		}
		model, err = s.issueCollabModelCapability(run, deadline, 0)
		if err != nil {
			return nil, err
		}
		prompt = buildCollaborativeDispatchPrompt(task, card)
		// guest 槽位受运行声明的 worker_limit 约束（从持久化运行读，非重试请求值）；
		// 缺失/非法 fail-closed，不退 manifest 全槽。
		workerLimit = cr.WorkerLimit
		if workerLimit <= 0 {
			return nil, errors.New("协作运行 worker_limit 缺失或非法")
		}
	} else {
		token, terr := s.issueIsolatedAgentToken(run, deadline)
		if terr != nil {
			return nil, terr
		}
		mcp = &executor.RunMCPCapability{EndpointID: executor.MCPEndpointSession, Token: token}
	}
	return &executor.RunStartPayload{
		ProtocolVersion: executor.RunProtocolVersion,
		RunID:           isolatedRunID(run.SessionID, run.Epoch),
		SessionID:       run.SessionID,
		Epoch:           run.Epoch,
		ConnectionID:    run.ConnectionID,
		TaskID:          *run.TaskID,
		ConnectorID:     dev.ID,
		Backend:         conn.ExecutionLocation,
		RuntimeKind:     run.RuntimeKind,
		Image:           profile.Image,
		Disk:            profile.Disk,
		Network:         profile.Network,
		Workspace:       "run-" + isolatedRunID(run.SessionID, run.Epoch),
		Resources: executor.RunResources{
			VCPUs: env.Resources.VCPUs, MemoryBytes: env.Resources.MemoryBytes,
			DiskBytes: env.Resources.DiskBytes, ArtifactBytes: env.Resources.ArtifactBytes,
		},
		PolicyDigest: env.PolicyDigest,
		Prompt:       prompt,
		TimeoutMS:    int(timeout / time.Millisecond),
		Deadline:     deadline,
		MCP:          mcp,
		Model:        model,
		WorkerLimit:  workerLimit,
	}, nil
}

// issueCollabModelCapability 为 planner_worker 运行签发 aud=worker_model 中继能力
//（U4 端点消费）。slot 与 MCP 能力一致，模型调用因此按同一 slot 记账与校验。
func (s *Server) issueCollabModelCapability(run *db.ExecutorRunSession, deadline time.Time, slot int) (*executor.RunModelCapability, error) {
	if run.LeaseExpiresAt == nil || run.Epoch <= 0 || deadline.IsZero() {
		return nil, errors.New("隔离运行缺少有效租约或截止时间")
	}
	now := time.Now()
	if !now.Before(*run.LeaseExpiresAt) || !now.Before(deadline) {
		return nil, errors.New("隔离运行授权已过期")
	}
	tok, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudWorkerModel, SessionID: run.SessionID, Epoch: run.Epoch,
		Owner: run.ExecutionOwner, Slot: slot, Deadline: deadline,
	})
	if err != nil {
		return nil, err
	}
	return &executor.RunModelCapability{EndpointID: executor.MCPEndpointWorkerModel, Token: tok}, nil
}

// issueCollabMCPCapability 为 planner_worker 运行签发 aud=mcp_worker 协作能力
//（计划 2026-11-23 U3/KTD6）：与旧会话 agent token 分开，guest 经 /mcp/worker
// 消费九工具。slot 由 supervisor 启动时固定，不由 LLM 自报。U6 builtin_worker
// 装配 RunStartPayload 时调用本助手替代 issueIsolatedAgentToken。
func (s *Server) issueCollabMCPCapability(run *db.ExecutorRunSession, deadline time.Time, slot int) (*executor.RunMCPCapability, error) {
	if run.LeaseExpiresAt == nil || run.Epoch <= 0 || deadline.IsZero() {
		return nil, errors.New("隔离运行缺少有效租约或截止时间")
	}
	now := time.Now()
	if !now.Before(*run.LeaseExpiresAt) || !now.Before(deadline) {
		return nil, errors.New("隔离运行授权已过期")
	}
	tok, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudMCPWorker, SessionID: run.SessionID, Epoch: run.Epoch,
		Owner: run.ExecutionOwner, Slot: slot, Deadline: deadline,
	})
	if err != nil {
		return nil, err
	}
	return &executor.RunMCPCapability{EndpointID: executor.MCPEndpointSession, Token: tok}, nil
}

// ---------- 输出事件 ----------

func (s *Server) ahExecutorRunEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, isolatedRunBodyLimit)
	var req executor.RunEventsRequest
	if err := executor.DecodeRunRequest(r.Body, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireExecutorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	run := s.executorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	if !executorRunActive(run) {
		// 终态之后到达的输出一律拒绝：迟到事件不能改写终态。
		writeJSON(w, http.StatusConflict, map[string]any{"error": "运行已结束，拒绝写入输出", "code": "run_closed"})
		return
	}
	accepted, last := s.acceptExecutorRunEvents(run, req.Events)
	if accepted > 0 {
		_, _ = s.m.pg.MarkExecutorRunStart(run.SessionID, run.Epoch, "started", "")
		_ = s.m.pg.TouchAgentOutput(run.SessionID, run.ExecutionOwner, run.Epoch)
	}
	writeJSON(w, 200, executor.RunEventsResponse{
		ProtocolVersion: executor.RunProtocolVersion,
		Accepted:        accepted,
		LastSeq:         last,
		ServerTime:      time.Now().UTC(),
	})
}

// acceptExecutorRunEvents 复用与 Windows 运行相同的 seq 去重/回合解析：两边的
// 事件流名同为 stdout/stderr，第二套解析只会带来分叉风险（见协议常量一致性测试）。
func (s *Server) acceptExecutorRunEvents(run *db.ExecutorRunSession, events []executor.RunEvent) (int, int64) {
	connEvents := make([]connector.RunEvent, 0, len(events))
	for _, ev := range events {
		connEvents = append(connEvents, connector.RunEvent{Seq: ev.Seq, Stream: ev.Stream, Text: ev.Text})
	}
	sess := &db.ConnectorRunSession{
		SessionID: run.SessionID, Epoch: run.Epoch, ConnectionID: run.ConnectionID, TaskID: run.TaskID,
		Title: run.Title, Status: run.Status, RuntimeKind: run.RuntimeKind,
		ExecutionOwner: run.ExecutionOwner, LeaseExpiresAt: run.LeaseExpiresAt,
	}
	return s.acceptConnectorRunEvents(sess, connEvents)
}

// ---------- 租约 ----------

func (s *Server) ahExecutorRunLease(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req executor.RunLeaseRequest
	if err := executor.DecodeRunRequest(r.Body, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireExecutorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	run := s.executorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	stopped := func(final, reason, state string) {
		writeJSON(w, 200, executor.RunLeaseResponse{
			ProtocolVersion: executor.RunProtocolVersion, Valid: false, Stop: true,
			FinalStatus: final, Reason: reason, EnvironmentState: state, ServerTime: time.Now().UTC(),
		})
	}
	if !executorRunActive(run) {
		stopped(executorRunFinalStatus(run.Status), "run_closed", "")
		return
	}
	pending, err := s.m.pg.PendingExecutorRunStop(dev.ID, run.SessionID, run.Epoch)
	if err != nil {
		writeErr(w, 500, "读取停止意图失败")
		return
	}
	if pending != nil {
		stopped(pending.FinalStatus, pending.Reason, "stopping")
		return
	}
	leaseMS := req.LeaseMS
	if leaseMS < connectorRunLeaseMinMS {
		leaseMS = connectorRunLeaseMinMS
	}
	if leaseMS > connectorRunLeaseMaxMS {
		leaseMS = connectorRunLeaseMaxMS
	}
	ttl := time.Duration(leaseMS) * time.Millisecond
	ok, err := s.m.pg.RenewAgentLease(run.SessionID, run.ExecutionOwner, run.Epoch, ttl)
	if err != nil {
		writeErr(w, 500, "续租失败")
		return
	}
	if !ok {
		stopped(executor.RunFinalStatusCanceled, "lease_lost", "")
		return
	}
	env, state := s.advanceExecutorEnvironment(dev, run, req.InstanceRef)
	if env == nil && state != "" {
		// 环境已停止/已关闭或账本不可用：执行器必须停止，不能继续跑无账本的实例。
		stopped(executor.RunFinalStatusFailed, "environment_"+state, state)
		return
	}
	_ = s.m.pg.TouchAgentConnector(dev.ID)
	expires := time.Now().Add(db.DefaultAgentLeaseTTL).UTC()
	writeJSON(w, 200, executor.RunLeaseResponse{
		ProtocolVersion: executor.RunProtocolVersion, Valid: true,
		EnvironmentState: state, LeaseExpiresAt: &expires, ServerTime: time.Now().UTC(),
	})
}

// advanceExecutorEnvironment 用执行器自报的实例引用把环境账本从 preparing 推进到
// starting → running。返回值 env==nil 且 state!="" 表示该实例不该继续运行。
func (s *Server) advanceExecutorEnvironment(dev *db.AgentConnector, run *db.ExecutorRunSession, instanceRef string) (*db.ExecutionEnvironment, string) {
	env, err := s.m.pg.ExecutionEnvironmentForSession(run.SessionID, run.Epoch, dev.OwnerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "missing"
	}
	if err != nil {
		return nil, "unreadable"
	}
	switch env.State {
	case "stopping", "closed", "blocked", "cleanup_failed":
		return nil, env.State
	}
	if instanceRef == "" {
		return env, env.State
	}
	target := ""
	switch env.State {
	case "preparing":
		target = "starting"
	case "starting":
		target = "running"
	}
	if target == "" || (env.State == "starting" && env.InstanceID == instanceRef && target == "starting") {
		return env, env.State
	}
	if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
		ID: env.ID, UserID: dev.OwnerID, Epoch: run.Epoch, ManagerOwner: run.ExecutionOwner,
		State: target, InstanceID: instanceRef,
	}); err != nil {
		log.Printf("[agenthub] 隔离运行 %d 环境推进 %s 失败: %v", run.SessionID, target, err)
		if errors.Is(err, db.ErrExecutionFenced) || errors.Is(err, db.ErrExecutionTransition) {
			return nil, "fenced"
		}
		return env, env.State
	}
	return env, target
}

// ---------- 停止确认 ----------

func (s *Server) ahExecutorRunStop(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req executor.RunStopRequest
	if err := executor.DecodeRunRequest(r.Body, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireExecutorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error(), "code": "final_status_rejected"})
		return
	}
	run := s.executorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	pending, err := s.m.pg.PendingExecutorRunStop(dev.ID, run.SessionID, run.Epoch)
	if err != nil {
		writeErr(w, 500, "读取停止意图失败")
		return
	}
	var finalStatus, reason string
	switch {
	case pending != nil:
		finalStatus, reason = pending.FinalStatus, pending.Reason
	case strings.TrimSpace(req.FinalStatus) == executor.RunFinalStatusDone:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "运行完成必须由平台裁决，执行器不能自报 done", "code": "final_status_rejected",
		})
		return
	case strings.TrimSpace(req.FinalStatus) == executor.RunFinalStatusCanceled:
		finalStatus, reason = executor.RunFinalStatusCanceled, firstNonEmpty(req.Reason, "executor_stopped")
	default:
		finalStatus, reason = executor.RunFinalStatusFailed, firstNonEmpty(req.Reason, "run_exited")
	}
	// 会话可以落终态，但环境必须等到 cleanup 证据才 closed（R8/R9）。
	s.markExecutorEnvironmentStopping(dev, run)
	_, _ = s.m.pg.AckExecutorRunStop(dev.ID, run.SessionID, run.Epoch, "stopped", reason)
	_, _ = s.m.pg.MarkExecutorRunStart(run.SessionID, run.Epoch, "stopped", reason)
	// 协作运行 executor 自发退出/失败：同样停 planner + 收敛 assignment/intent 终态。
	if cr, cerr := s.m.pg.CollaborativeRunBySession(run.SessionID); cerr == nil && cr.Strategy == db.StrategyPlannerWorker {
		if run.TaskID != nil {
			s.engine.StopCollaborativePlanner(strconv.FormatInt(*run.TaskID, 10), run.SessionID, run.Epoch)
		}
		if _, serr := s.m.pg.StopCollaborativeRun(run.SessionID, run.Epoch); serr != nil {
			log.Printf("[collab] 运行 %d executor 退出收敛失败: %v", run.SessionID, serr)
		}
	} else if cerr != nil {
		log.Printf("[collab] 运行 %d 协作判定查询失败: %v", run.SessionID, cerr)
	}
	s.revokeAgentToken(run.SessionID)
	releaseConnectorRunStream(run.SessionID, run.Epoch)
	status := finalStatus
	won, err := s.m.pg.CloseAgentRun(run.SessionID, run.ExecutionOwner, run.Epoch, finalStatus, reason)
	if err != nil {
		writeErr(w, 500, "落终态失败")
		return
	}
	if !won {
		if cur, e := s.m.pg.AgentSessionByID(run.SessionID); e == nil {
			status = cur.Status
		}
	}
	// submit_flag 已先将会话落为 done；停止确认输掉 CloseAgentRun 也必须结算。
	// 先重验本次会话证据，不能借任务上旧运行的通过记录完成错误/取消运行。
	if status == connector.RunFinalStatusDone && run.TaskID != nil {
		if sess, e := s.m.pg.AgentSessionByID(run.SessionID); e == nil &&
			sess.TaskID != nil && *sess.TaskID == *run.TaskID && s.verifyCLICompletionEvidence(sess) {
			s.completeTaskIfEvidenceDone(*run.TaskID, run.SessionID)
		}
	}
	writeJSON(w, 200, executor.RunStopResponse{
		ProtocolVersion: executor.RunProtocolVersion, OK: true,
		SessionStatus: status, ServerTime: time.Now().UTC(),
	})
}

// markExecutorEnvironmentStopping 把环境推进到 stopping，为 cleanup 报告做准备。
func (s *Server) markExecutorEnvironmentStopping(dev *db.AgentConnector, run *db.ExecutorRunSession) {
	env, err := s.m.pg.ExecutionEnvironmentForSession(run.SessionID, run.Epoch, dev.OwnerID)
	if err != nil || env == nil {
		return
	}
	if env.State != "preparing" && env.State != "starting" && env.State != "running" {
		return
	}
	if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
		ID: env.ID, UserID: dev.OwnerID, Epoch: run.Epoch, ManagerOwner: run.ExecutionOwner,
		State: "stopping", InstanceID: env.InstanceID,
	}); err != nil {
		log.Printf("[agenthub] 隔离运行 %d 环境停止推进失败: %v", run.SessionID, err)
	}
}

// ---------- 清理报告 ----------

func (s *Server) ahExecutorRunCleanup(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	dev := s.authenticateConnector(w, r)
	if dev == nil {
		return
	}
	var req executor.RunCleanupRequest
	if err := executor.DecodeRunRequest(r.Body, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if !s.requireExecutorProtocol(w, req.ProtocolVersion) {
		return
	}
	if err := req.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	run := s.executorRunForDevice(w, dev, req.SessionID, req.Epoch)
	if run == nil {
		return
	}
	if executorRunActive(run) {
		// 还在跑就报告清理：拒绝，避免平台把仍在运行的实例记为 closed。
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "运行尚未停止，不能确认清理", "code": "cleanup_before_stop",
		})
		return
	}
	env := s.isolatedRunEnvironment(w, dev, run.SessionID, run.Epoch)
	if env == nil {
		return
	}
	if env.State != req.Report.Outcome {
		if env.State == "preparing" || env.State == "starting" || env.State == "running" {
			// 先推进到 stopping：状态机不允许跳过停止直接 close，证据只在 closed 步写入。
			if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
				ID: env.ID, UserID: dev.OwnerID, Epoch: run.Epoch, ManagerOwner: run.ExecutionOwner,
				State: "stopping", InstanceID: env.InstanceID,
			}); err != nil && !errors.Is(err, db.ErrExecutionTransition) {
				writeJSON(w, executionEnvironmentHTTPStatus(err), map[string]any{
					"error": "环境停止推进失败", "code": "cleanup_rejected",
				})
				return
			}
		}
		if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
			ID: env.ID, UserID: dev.OwnerID, Epoch: run.Epoch, ManagerOwner: run.ExecutionOwner,
			State: req.Report.Outcome, InstanceID: req.Report.InstanceRef,
			CleanupEvidenceRef: req.Report.EvidenceRef,
		}); err != nil {
			code := "cleanup_rejected"
			if errors.Is(err, db.ErrExecutionConflict) {
				code = "cleanup_conflict"
			}
			writeJSON(w, executionEnvironmentHTTPStatus(err), map[string]any{
				"error": "清理证据未被接受: " + err.Error(), "code": code,
			})
			return
		}
	}
	status := run.Status
	if cur, err := s.m.pg.AgentSessionByID(run.SessionID); err == nil {
		status = cur.Status
	}
	writeJSON(w, 200, executor.RunCleanupResponse{
		ProtocolVersion: executor.RunProtocolVersion, OK: true,
		EnvironmentState: req.Report.Outcome, SessionStatus: status, ServerTime: time.Now().UTC(),
	})
}
