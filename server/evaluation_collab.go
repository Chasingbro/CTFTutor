package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 固定评测的协作派发：批次建批时冻结的 strategy / role_snapshot / budget /
// worker_limit 在这里兑现。planner_worker 不再回落到宿主 CLI，而是复用派题面板的
// 公共启动段与 planner 激活；direct_cli 仍走原 startCLIProcess 路径。
//
// 派发前的配置问题（连接不再隔离、执行器撤销、后端未登记、快照缺失）一律把批次
// 置 blocked 并以 error/<reason> 结算尝试：这类条件不会因为重试同一批次而恢复。

// evaluationStrategySupported 是派发的第一道闸：只有 direct_cli 与 planner_worker
// 能进入 claim。schema 的列默认值保证已落库批次非空，空值不在放行之列。
func evaluationStrategySupported(strategy string) bool {
	return strategy == executor.StrategyDirectCLI || strategy == executor.StrategyPlannerWorker
}

// errEvaluationConnectionChanged 是 planner 派发前的第三处拒绝（与 direct 路径的
// Windows 拒绝同位置）：准入之后连接被停用、改成非隔离位置或 Windows 本机执行。
var errEvaluationConnectionChanged = errors.New("固定评测派发前连接已失效")

// evaluationRoleSnapshot 是批次冻结的 planner/worker 角色（只含配置摘要，无 key）。
type evaluationRoleSnapshot struct {
	Planner db.RoleProfileSnapshot `json:"planner"`
	Worker  db.RoleProfileSnapshot `json:"worker"`
}

// parseEvaluationRoleSnapshot 解冻角色快照：空/坏 JSON 与缺少 profile 或摘要都算缺失，
// 不让不可兑现的协作声明进入准入。
func parseEvaluationRoleSnapshot(raw []byte) (evaluationRoleSnapshot, error) {
	var roles evaluationRoleSnapshot
	if len(bytes.TrimSpace(raw)) == 0 {
		return roles, errors.New("role snapshot empty")
	}
	if err := json.Unmarshal(raw, &roles); err != nil {
		return evaluationRoleSnapshot{}, err
	}
	for _, role := range []db.RoleProfileSnapshot{roles.Planner, roles.Worker} {
		if role.ProfileID <= 0 || strings.TrimSpace(role.ConfigDigest) == "" {
			return evaluationRoleSnapshot{}, errors.New("role snapshot incomplete")
		}
	}
	return roles, nil
}

// evaluationPlannerPrereqs 在建题之后重新校验协作前置，与建批闸门同源：
// 隔离执行位置、执行器仍 active、派题闸门放行、隔离后端已登记、角色快照完整。
// 返回非空 reason 表示不可派发；调用方负责 blockBatch 与结算。
func (s *Server) evaluationPlannerPrereqs(batch db.EvaluationBatch, conn db.AgentConnection) (evaluationRoleSnapshot, *db.AgentConnector, isolatedBackendProfile, string) {
	if !db.IsIsolatedExecutionLocation(conn.ExecutionLocation) {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "planner_connection_invalid"
	}
	ownerID := int64(0)
	if batch.OwnerID != nil {
		ownerID = *batch.OwnerID
	}
	if status, _, _ := IsolatedDispatchGate(conn, ownerID); status != 0 {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "planner_connection_invalid"
	}
	if conn.ConnectorID == nil {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "planner_connection_invalid"
	}
	dev, err := s.m.pg.AgentConnectorByID(*conn.ConnectorID)
	if err != nil || dev == nil || dev.Status != "active" {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "planner_connection_invalid"
	}
	profile, ready := s.isolatedProfile(conn.ExecutionLocation)
	if !ready {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "planner_backend_unavailable"
	}
	roles, err := parseEvaluationRoleSnapshot(batch.RoleSnapshot)
	if err != nil {
		return evaluationRoleSnapshot{}, nil, isolatedBackendProfile{}, "role_snapshot_missing"
	}
	return roles, dev, profile, ""
}

// startEvaluationPlannerAttempt 按批次冻结的协作声明派发一次尝试。顺序与 direct
// 路径对齐：AdmitSolveRun → 公共启动段 → AttachAttemptTask → 取消二次检查 →
// activateCollaborativePlanner；任一步失败都完整结算尝试与资源，绝不 spawn 宿主 CLI。
func (s *Server) startEvaluationPlannerAttempt(batch db.EvaluationBatch, conn db.AgentConnection, attempt db.EvaluationAttempt, item db.EvaluationItem, snap db.EvaluationItemSnapshot, taskID int64) (bool, error) {
	roles, dev, profile, reason := s.evaluationPlannerPrereqs(batch, conn)
	if reason != "" {
		s.blockBatch(batch.ID, reason)
		s.settleEvaluationRun(taskID, 0, attempt.ID, item.ID, cliRun{}, "", "error", reason)
		return false, nil
	}
	userID := int64(0)
	if batch.OwnerID != nil {
		userID = *batch.OwnerID
	}
	owner := db.ExecutorExecutionOwner(dev.ID)
	res, err := s.AdmitSolveRun(AdmitSolveRunRequest{
		ConnID:         conn.ID,
		TaskID:         taskID,
		Kind:           "cli",
		RuntimeKind:    executor.KindBuiltinWorker,
		Title:          "eval-" + strconv.FormatInt(batch.ID, 10) + "-" + item.Name,
		CreatedBy:      userID,
		Owner:          owner,
		RequestID:      fmt.Sprintf("eval-%d", attempt.ID),
		Strategy:       executor.StrategyPlannerWorker,
		PlannerProfile: roles.Planner,
		WorkerProfile:  roles.Worker,
		WorkerLimit:    batch.WorkerLimit,
		Budget:         json.RawMessage(batch.Budget),
	})
	if err != nil {
		if errors.Is(err, ErrSolveAdmissionBlocked) {
			s.blockBatch(batch.ID, "admission_blocked")
			s.settleEvaluationRun(taskID, 0, attempt.ID, item.ID, cliRun{}, "", "error", "admission_blocked")
			return false, nil
		}
		log.Printf("[evaluation] 尝试 %d 协作准入失败: %v", attempt.ID, err)
		s.settleEvaluationRun(taskID, 0, attempt.ID, item.ID, cliRun{}, "", "error", "admission_failed")
		return true, nil
	}
	sessID := res.SessionID
	run := cliRun{SessionID: sessID, Owner: owner, Epoch: 1}
	if res.Existing {
		// request_id 按尝试唯一，命中既有运行说明账本异常：不动别人的会话，只结算尝试。
		log.Printf("[evaluation] 尝试 %d 协作准入命中既有运行 %d", attempt.ID, sessID)
		s.settleEvaluationRun(taskID, 0, attempt.ID, item.ID, cliRun{}, "", "error", "admission_existing")
		return true, nil
	}
	launched, err := s.launchCollaborativeExecution(collaborativeLaunchInput{
		SessionID: sessID, TaskID: taskID, UserID: userID, Owner: owner,
		Backend: conn.ExecutionLocation, Strategy: res.Strategy,
		Conn: conn, Dev: *dev, Profile: profile, WorkerLimit: batch.WorkerLimit,
	})
	if err != nil {
		reason := "environment_reserve_failed"
		var lerr *collaborativeLaunchError
		if errors.As(err, &lerr) {
			reason = lerr.Reason
		}
		log.Printf("[evaluation] 尝试 %d 协作启动失败(%s): %v", attempt.ID, reason, err)
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", reason)
		return true, nil
	}
	evalBarrierHook(evalBarrierBeforeAttach, batch.ID, attempt.ID)
	if err := s.m.pg.AttachAttemptTask(attempt.ID, taskID, sessID); err != nil {
		// 零行说明尝试已被结算（取消/超时）：会话关闭后授权不可领取，环境回 blocked。
		log.Printf("[evaluation] 尝试 %d 挂接协作任务/会话失败: %v", attempt.ID, err)
		s.blockExecutionEnvironment(launched.EnvID, userID, owner, 1)
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "attach_failed")
		return true, nil
	}
	evalBarrierHook(evalBarrierBeforeSpawn, batch.ID, attempt.ID)
	card := db.ChallengeCard{
		Category: snap.Category, Difficulty: snap.Difficulty,
		ConnectionInfo: snap.ConnectionInfo, VerifyMode: snap.VerifyMode,
	}

	// 二次检查与激活在同一把批次锁里（与 direct 路径同构）：取消提交在锁之前则这里
	// 看到终态、不再激活；取消提交在锁之后则它要等激活完成，再由执行器停止路径收敛。
	unlock := s.evalSpawnLocks.lock(batch.ID)
	checkErr := s.evaluationAttemptRunnable(batch.ID, attempt.ID)
	if checkErr == nil {
		// 第三处拒绝：准入之后连接若被停用、改成非隔离位置或 Windows 本机，也不得激活。
		if cur, cerr := s.m.pg.AgentConnectionByID(conn.ID); cerr != nil {
			checkErr = cerr
		} else if cur.Status == "disabled" || !db.IsIsolatedExecutionLocation(cur.ExecutionLocation) || windowsConnectorConn(cur) {
			checkErr = errEvaluationConnectionChanged
		}
	}
	var activateErr error
	if checkErr == nil {
		activateErr = s.activateCollaborativePlanner(taskID, card)
	}
	unlock()
	if checkErr != nil {
		s.blockExecutionEnvironment(launched.EnvID, userID, owner, 1)
		if errors.Is(checkErr, db.ErrBatchNotRunnable) || errors.Is(checkErr, db.ErrAttemptNotRunning) {
			s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "canceled", "canceled", "canceled_before_spawn")
			return true, nil
		}
		if errors.Is(checkErr, errEvaluationConnectionChanged) {
			log.Printf("[evaluation] 尝试 %d 派发前连接已失效", attempt.ID)
			s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "connection_changed")
			return true, nil
		}
		log.Printf("[evaluation] 尝试 %d 协作启动前检查失败: %v", attempt.ID, checkErr)
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "precheck_failed")
		return true, nil
	}
	if activateErr != nil {
		log.Printf("[evaluation] 尝试 %d planner 激活失败: %v", attempt.ID, activateErr)
		s.blockExecutionEnvironment(launched.EnvID, userID, owner, 1)
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "planner_activation_failed")
		return true, nil
	}
	return true, nil
}
