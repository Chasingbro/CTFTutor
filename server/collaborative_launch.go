package server

import (
	"encoding/json"
	"log"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 协作运行公共启动段：派题面板（solveRunDispatch）与固定评测（planner_worker 批次）
// 共用同一条「环境预留 → 启动授权 → 租约/截止 watcher → 平台审计」链路。
// 抽出来是为了让两处失败回滚顺序完全一致。
//
// 仍然存在的第三份拷贝是 isolated_run_dispatch.go 的 ahDispatchIsolatedRun（隔离
// 派题的内联实现，另有 API 差异）。改动这里的顺序/回滚时必须同步核对那一份；
// 合并它为调用方留作后续收敛，本文件不擅自重构该路径。
//
// 平台侧不创建进程：这里只登记账本，进程由受信执行器 claim 后在隔离环境内创建。

// 启动段的两个失败阶段；调用方按阶段决定 HTTP 响应或尝试失败码。
const (
	collabLaunchStageEnvironment = "environment"
	collabLaunchStageStartRecord = "start_record"
)

// collaborativeLaunchInput 是启动段输入。Conn/Dev/Profile 由调用方先过闸门后给出，
// 启动段不重复做准入判断（闸门在调用方，语义各自不同）。
type collaborativeLaunchInput struct {
	SessionID   int64
	TaskID      int64
	UserID      int64
	Owner       string
	Backend     string
	Strategy    string
	Conn        db.AgentConnection
	Dev         db.AgentConnector
	Profile     isolatedBackendProfile
	WorkerLimit int
}

// collaborativeLaunchError 携带失败阶段与回滚原因。回滚（环境 blocked、会话 failed）
// 已在启动段完成，调用方只需要把原因映射成响应/尝试终态。
type collaborativeLaunchError struct {
	Stage  string
	Reason string
	Err    error
}

func (e *collaborativeLaunchError) Error() string {
	return e.Stage + ": " + e.Err.Error()
}

func (e *collaborativeLaunchError) Unwrap() error { return e.Err }

// collaborativeLaunch 是启动成功后的账本句柄；后续步骤（planner 激活）失败时
// 调用方需要 EnvID 把环境收敛到 blocked。
type collaborativeLaunch struct {
	EnvID    int64
	EnvState string
}

// launchCollaborativeExecution 预留环境、登记一次性启动授权、挂上租约与截止 watcher，
// 并写派发审计。任一步失败都按同一顺序回滚：环境 blocked（若已建）、会话落 failed。
func (s *Server) launchCollaborativeExecution(in collaborativeLaunchInput) (collaborativeLaunch, error) {
	env, err := s.m.pg.CreateExecutionEnvironment(db.ExecutionEnvironmentRequest{
		SessionID:    in.SessionID,
		Epoch:        1,
		UserID:       in.UserID,
		ManagerOwner: in.Owner,
		Backend:      in.Backend,
		Resources:    in.Profile.Resources,
		PolicyDigest: in.Profile.PolicyDigest,
	})
	if err != nil {
		reason, _, _ := isolatedEnvironmentFailure(err)
		_, _ = s.m.pg.CloseAgentRun(in.SessionID, in.Owner, 1, "failed", reason)
		return collaborativeLaunch{}, &collaborativeLaunchError{
			Stage: collabLaunchStageEnvironment, Reason: reason, Err: err,
		}
	}
	if _, err := s.m.pg.CreateExecutorRunStart(db.ExecutorRunStartReq{
		ConnectorID: in.Dev.ID, ConnectionID: in.Conn.ID, SessionID: in.SessionID,
		TaskID: in.TaskID, OwnerID: in.UserID, Epoch: 1,
	}); err != nil {
		// 环境已预留但授权没登记：环境回 blocked（无实例），会话落 failed。
		s.blockExecutionEnvironment(env.ID, in.UserID, in.Owner, 1)
		_, _ = s.m.pg.CloseAgentRun(in.SessionID, in.Owner, 1, "failed", "start_record_failed")
		return collaborativeLaunch{}, &collaborativeLaunchError{
			Stage: collabLaunchStageStartRecord, Reason: "start_record_failed", Err: err,
		}
	}
	run := cliRun{
		SessionID: in.SessionID, Owner: in.Owner, Epoch: 1,
		Remote: true, Deadline: time.Now().Add(connectorRunTimeout(in.Conn)),
	}
	go s.watchAgentLease(run)
	go s.watchExecutorRunDeadline(run)
	detail, _ := json.Marshal(map[string]any{
		"task_id": in.TaskID, "connection_id": in.Conn.ID, "connector_id": in.Dev.ID,
		"kind": "cli", "strategy": in.Strategy, "execution_location": in.Backend,
		"environment_id": env.ID, "worker_limit": in.WorkerLimit,
	})
	_ = s.m.pg.InsertPlatformAudit("solve_run_dispatched", in.UserID, "agent_session", in.SessionID, string(detail))
	return collaborativeLaunch{EnvID: env.ID, EnvState: env.State}, nil
}

// blockExecutionEnvironment 把已预留的环境推进到 blocked（无实例）。这是启动段后续
// 步骤（planner 激活、尝试挂接）失败时的唯一收敛动作：环境停在 preparing 会让
// 执行器误以为仍有可领取的运行。
func (s *Server) blockExecutionEnvironment(envID, userID int64, owner string, epoch int64) {
	if envID <= 0 {
		return
	}
	if err := s.m.pg.UpdateExecutionEnvironment(db.ExecutionEnvironmentUpdate{
		ID: envID, UserID: userID, Epoch: epoch, ManagerOwner: owner, State: "blocked",
	}); err != nil {
		log.Printf("[collab] 环境 %d 收敛到 blocked 失败: %v", envID, err)
	}
}
