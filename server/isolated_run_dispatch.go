package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub/cli"
	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 隔离执行位置（container / linux_vm）的派题登记（计划 2026-11-20 U6a）。
//
// 平台只做三件事：过闸门、建会话与环境预留、登记一次性启动授权。进程永远由
// 受信执行器在隔离环境内创建，平台侧不 spawn、不解析命令、也没有 Docker/Hyper-V
// 权限。未登记或未就绪的后端一律拒绝，绝不回退到 server_local / windows_connector。

// isolatedProfileDigestPattern 与 executor 策略摘要同形，避免把可变标签写进账本。
var isolatedProfileDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// isolatedBackendProfile 是本部署对某个隔离后端的登记：镜像/磁盘/网络都是策略里的
// 登记 ID，策略摘要与资源预算来自同一份版本化策略文件。平台不接受网页下发的值。
type isolatedBackendProfile struct {
	Image        string
	Disk         string
	Network      string
	PolicyDigest string
	Resources    db.ExecutionResources
}

func (p isolatedBackendProfile) validate(backend string) error {
	if !executor.ValidBackend(backend) {
		return fmt.Errorf("未登记的隔离后端 %q", backend)
	}
	if strings.TrimSpace(p.Image) == "" || strings.TrimSpace(p.Network) == "" {
		return errors.New("隔离后端登记缺少镜像或网络")
	}
	if backend == executor.BackendLinuxVM && strings.TrimSpace(p.Disk) == "" {
		return errors.New("linux_vm 登记缺少基础磁盘")
	}
	if backend == executor.BackendContainer && strings.TrimSpace(p.Disk) != "" {
		return errors.New("container 登记不能挂载磁盘")
	}
	if !isolatedProfileDigestPattern.MatchString(strings.TrimSpace(p.PolicyDigest)) {
		return errors.New("隔离后端登记缺少形如 sha256: 的策略摘要")
	}
	r := p.Resources
	if r.VCPUs <= 0 || r.MemoryBytes <= 0 || r.DiskBytes <= 0 || r.ArtifactBytes <= 0 {
		return errors.New("隔离后端登记缺少正的资源预算")
	}
	return nil
}

// isolatedProfileSource 是部署级登记位。nil 或查不到时视作未就绪：派题被拒，
// 不创建环境行，也不产生任何进程。
type isolatedProfileSource func(backend string) (isolatedBackendProfile, bool)

func (s *Server) isolatedProfile(backend string) (isolatedBackendProfile, bool) {
	if s.isolatedProfiles == nil {
		return isolatedBackendProfile{}, false
	}
	p, ok := s.isolatedProfiles(backend)
	if !ok {
		return isolatedBackendProfile{}, false
	}
	if err := p.validate(backend); err != nil {
		log.Printf("[agenthub] 隔离后端 %s 登记无效: %v", backend, err)
		return isolatedBackendProfile{}, false
	}
	return p, true
}

// isExecutorRunSession 识别受信执行器运行；与 isConnectorRunSession 的名字空间分开。
func isExecutorRunSession(sess db.AgentSession) bool {
	_, ok := db.ParseExecutorExecutionOwner(sess.ExecutionOwner)
	return ok
}

// IsolatedDispatchGate 是隔离连接的派题闸门：归属可见、绑定执行器、已确认授权。
// 返回 status==0 表示放行。
func IsolatedDispatchGate(conn db.AgentConnection, viewerID int64) (status int, code, message string) {
	if !db.IsIsolatedExecutionLocation(conn.ExecutionLocation) {
		return 0, "", ""
	}
	if !db.AgentConnectionVisibleTo(conn, viewerID) {
		return http.StatusNotFound, "connection_not_found", "连接不存在"
	}
	if conn.ConnectorID == nil {
		return http.StatusConflict, "connector_unbound", "隔离执行连接未绑定执行器，请重新添加"
	}
	if conn.AuthorizationStatus != db.ConnectionAuthAuthorized {
		return http.StatusConflict, "authorization_required", "该隔离执行连接尚未确认授权，不能派发"
	}
	return 0, "", ""
}

func isolatedRunID(sessionID, epoch int64) string {
	return strconv.FormatInt(sessionID, 10) + "-" + strconv.FormatInt(epoch, 10)
}

// ahDispatchIsolatedRun 登记隔离运行：会话（owner=executor:<connector>，epoch=1）→
// 环境预留 → 一次性启动授权。任一步失败都不留活跃会话，也不留可被领取的授权。
func (s *Server) ahDispatchIsolatedRun(w http.ResponseWriter, r *http.Request, conn db.AgentConnection, taskID int64, dbTask *db.Task, requestID string) {
	v, _ := viewerFrom(r)
	backend := conn.ExecutionLocation
	if !executor.ValidBackend(backend) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "未知隔离后端: " + backend, "code": "isolated_backend_unknown"})
		return
	}
	if conn.ConnectorID == nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "隔离执行连接未绑定执行器", "code": "connector_unbound"})
		return
	}
	dev, err := s.m.pg.AgentConnectorByID(*conn.ConnectorID)
	if err != nil || dev == nil || dev.Status != "active" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "执行器已撤销或不存在，请重新配对", "code": "connector_revoked"})
		return
	}
	runtimeKind := cli.RuntimeKindFor(conn.AdapterKind)
	if runtimeKind != "claude" && runtimeKind != "pi" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "隔离执行只支持 claude/pi 运行协议", "code": "runtime_unsupported"})
		return
	}
	profile, ready := s.isolatedProfile(backend)
	if !ready {
		// 未登记/未就绪：不建 session、不建环境行、零 spawn（R1/R11）。
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "该隔离后端未登记或未就绪，不能派发", "code": "isolated_backend_unavailable",
			"execution_location": backend,
		})
		return
	}
	title := dbTask.Name
	if title == "" {
		title = "task-" + strconv.FormatInt(taskID, 10)
	}
	owner := db.ExecutorExecutionOwner(dev.ID)
	res, err := s.AdmitSolveRun(AdmitSolveRunRequest{
		ConnID:      conn.ID,
		TaskID:      taskID,
		Kind:        "cli",
		RuntimeKind: runtimeKind,
		Title:       title,
		CreatedBy:   v.ID,
		Owner:       owner,
		RequestID:   strings.TrimSpace(requestID),
		Strategy:    executor.StrategyDirectCLI,
	})
	if err != nil {
		if errors.Is(err, db.ErrTaskBusy) {
			writeErr(w, http.StatusConflict, "任务已有进行中的执行，请等待结束或取消后再派发")
			return
		}
		writeErr(w, 500, "创建会话失败: "+err.Error())
		return
	}
	sessID := res.SessionID
	env, err := s.m.pg.CreateExecutionEnvironment(db.ExecutionEnvironmentRequest{
		SessionID:    sessID,
		Epoch:        1,
		UserID:       v.ID,
		ManagerOwner: owner,
		Backend:      backend,
		Resources:    profile.Resources,
		PolicyDigest: profile.PolicyDigest,
	})
	if err != nil {
		reason, status, code := isolatedEnvironmentFailure(err)
		_, _ = s.m.pg.CloseAgentRun(sessID, owner, 1, "failed", reason)
		writeJSON(w, status, map[string]any{"error": "环境预留失败: " + err.Error(), "code": code})
		return
	}
	if _, err := s.m.pg.CreateExecutorRunStart(db.ExecutorRunStartReq{
		ConnectorID: dev.ID, ConnectionID: conn.ID, SessionID: sessID, TaskID: taskID, OwnerID: v.ID, Epoch: 1,
	}); err != nil {
		// 环境已预留但授权没登记：环境回 blocked（无实例），会话落 failed。
		_ = s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
			ID: env.ID, UserID: v.ID, Epoch: 1, ManagerOwner: owner, State: "blocked",
		})
		_, _ = s.m.pg.CloseAgentRun(sessID, owner, 1, "failed", "start_record_failed")
		writeErr(w, 500, "登记启动授权失败: "+err.Error())
		return
	}
	run := cliRun{SessionID: sessID, Owner: owner, Epoch: 1, Remote: true, Deadline: time.Now().Add(connectorRunTimeout(conn))}
	go s.watchAgentLease(run)
	go s.watchExecutorRunDeadline(run)
	detail, _ := json.Marshal(map[string]any{
		"task_id": taskID, "connection_id": conn.ID, "connector_id": dev.ID,
		"kind": "cli", "execution_location": backend, "environment_id": env.ID,
	})
	_ = s.m.pg.InsertPlatformAudit("agenthub_dispatch_created", v.ID, "agent_session", sessID, string(detail))
	writeJSON(w, 200, map[string]any{
		"session_id": sessID, "session_status": "running",
		"execution_location": backend, "connector_id": dev.ID,
		"environment_id": env.ID, "environment_state": env.State,
		"connector_online": s.connectorDeviceOnline(dev),
	})
}

// isolatedEnvironmentFailure 把账本错误映射成可定位的失败码：不泄漏资源存在性，
// 也不把「后端被清理失败熔断」说成派题人的输入错误。
func isolatedEnvironmentFailure(err error) (reason string, status int, code string) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "environment_owner_mismatch", http.StatusConflict, "environment_owner_mismatch"
	case errors.Is(err, db.ErrExecutionBackendBlocked):
		return "environment_backend_blocked", http.StatusServiceUnavailable, "environment_backend_blocked"
	case errors.Is(err, db.ErrExecutionFenced):
		return "environment_fenced", http.StatusConflict, "environment_fenced"
	case errors.Is(err, db.ErrExecutionConflict):
		return "environment_conflict", http.StatusConflict, "environment_conflict"
	case errors.Is(err, db.ErrExecutionInvalid):
		return "environment_invalid", http.StatusBadRequest, "environment_invalid"
	default:
		return "environment_reserve_failed", http.StatusInternalServerError, "environment_reserve_failed"
	}
}

// watchExecutorRunDeadline 到墙钟截止就登记停止意图；真正的停止与清理由执行器执行。
func (s *Server) watchExecutorRunDeadline(run cliRun) {
	if run.Deadline.IsZero() {
		return
	}
	timer := time.NewTimer(time.Until(run.Deadline))
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return
	case <-timer.C:
	}
	sess, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil || !isExecutorRunSession(sess) {
		return
	}
	if sess.Status != "open" && sess.Status != "awaiting_reply" {
		return
	}
	if _, _, err := s.requestExecutorRunStop(sess, connector.RunFinalStatusFailed, "timeout"); err != nil {
		log.Printf("[agenthub] 隔离运行 %d 超时停止登记失败: %v", run.SessionID, err)
	}
}

// requestExecutorRunStop 登记停止意图并把环境推进到 stopping。授权尚未被领取时
// 直接收敛（settled=true）：没有进程，也没有清理要等。
func (s *Server) requestExecutorRunStop(sess db.AgentSession, finalStatus, reason string) (db.ExecutorRunStop, bool, error) {
	connectorID, ok := db.ParseExecutorExecutionOwner(sess.ExecutionOwner)
	if !ok {
		return db.ExecutorRunStop{}, false, errors.New("会话不属于隔离执行器运行")
	}
	dev, err := s.m.pg.AgentConnectorByID(connectorID)
	if err != nil {
		return db.ExecutorRunStop{}, false, err
	}
	if dev == nil {
		return db.ExecutorRunStop{}, false, db.ErrConnectorNotFound
	}
	stop, err := s.m.pg.RequestExecutorRunStop(connectorID, sess.ID, sess.LeaseEpoch, finalStatus, reason)
	if err != nil {
		return db.ExecutorRunStop{}, false, err
	}
	// 协作运行（按被取消 session 持久化 strategy 判定）：停止请求持久化即停 planner +
	// 收敛 assignment/intent 终态，不等 settled。身份 fencing 防迟到旧 session 停新 session。
	if run, rerr := s.m.pg.CollaborativeRunBySession(sess.ID); rerr == nil && run.Strategy == db.StrategyPlannerWorker {
		if sess.TaskID != nil {
			s.engine.StopCollaborativePlanner(strconv.FormatInt(*sess.TaskID, 10), sess.ID, sess.LeaseEpoch)
		}
		if _, cerr := s.m.pg.StopCollaborativeRun(sess.ID, sess.LeaseEpoch); cerr != nil {
			log.Printf("[collab] 运行 %d 取消收敛失败: %v", sess.ID, cerr)
		}
	} else if rerr != nil {
		log.Printf("[agenthub] 运行 %d 协作判定查询失败: %v", sess.ID, rerr)
	}
	s.revokeAgentToken(sess.ID)
	owner := db.ExecutorExecutionOwner(connectorID)
	state := "stopping"
	if stop.Settled {
		state = "blocked"
	}
	env, envErr := s.m.pg.ExecutionEnvironmentForSession(sess.ID, sess.LeaseEpoch, dev.OwnerID)
	switch {
	case envErr == nil:
		if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
			ID: env.ID, UserID: dev.OwnerID, Epoch: sess.LeaseEpoch, ManagerOwner: owner,
			State: state, InstanceID: env.InstanceID,
		}); err != nil && !errors.Is(err, db.ErrExecutionTransition) &&
			!errors.Is(err, db.ErrExecutionConflict) && !errors.Is(err, db.ErrExecutionFenced) {
			log.Printf("[agenthub] 隔离运行 %d 环境状态推进失败: %v", sess.ID, err)
		}
	case errors.Is(envErr, sql.ErrNoRows):
	default:
		log.Printf("[agenthub] 隔离运行 %d 环境读取失败: %v", sess.ID, envErr)
	}
	if stop.Settled {
		_, _ = s.m.pg.CloseAgentRun(sess.ID, sess.ExecutionOwner, sess.LeaseEpoch, stop.FinalStatus, stop.Reason)
		releaseConnectorRunStream(sess.ID, sess.LeaseEpoch)
	}
	return stop, stop.Settled, nil
}
