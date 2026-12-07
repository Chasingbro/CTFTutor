package server

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 统一解题准入（计划 2026-11-23 U1 / KTD1/KTD2/KTD7）。
//
// solve 两按钮与固定评测共用本服务：任务锁内原子登记 task/session/协作运行行，
// request_id 幂等。协作模式（planner_worker）只登记平台 planner 所需的角色快照与
// 预算，不启动宿主 worker 池（U7 接 planner-only 引擎）。显式坏 profile/缺预算/
// 越权/后端未登记在创建任何会话前拒绝，零 spawn 零 LLM。

// AdmitSolveRunRequest 是统一准入输入。角色快照只携带配置摘要（剔除 key），
// 结构上不含原始 provider key。
type AdmitSolveRunRequest struct {
	ConnID          int64
	TaskID          int64
	Kind            string
	RuntimeKind     string
	Title           string
	CreatedBy       int64
	Owner           string
	RequestID       string
	LeaseTTL        time.Duration
	Strategy        string
	PlannerProfile  db.RoleProfileSnapshot
	WorkerProfile   db.RoleProfileSnapshot
	WorkerLimit     int
	Budget          json.RawMessage
}

// AdmitSolveRunResult 是准入结果。Existing 表示 request_id 命中已有运行。
type AdmitSolveRunResult struct {
	SessionID int64
	Strategy  string
	Existing  bool
}

// ErrSolveAdmissionBlocked 表示显式配置不可用（坏 profile/缺预算/未知策略），
// 准入被拒，不创建会话、不 spawn。
var ErrSolveAdmissionBlocked = errors.New("solve admission blocked")

// AdmitSolveRun 在任务锁内原子登记一次解题运行。先校验策略与角色快照，再经
// AdmitCLIRun 占用会话（request_id 幂等），最后写协作运行扩展行。
func (s *Server) AdmitSolveRun(req AdmitSolveRunRequest) (AdmitSolveRunResult, error) {
	strategy := req.Strategy
	if strategy == "" {
		strategy = executor.StrategyDirectCLI
	}
	if !executor.ValidStrategy(strategy) {
		return AdmitSolveRunResult{}, ErrSolveAdmissionBlocked
	}
	if req.Kind == "" {
		req.Kind = "cli"
	}
	// planner_worker 必须显式给出 worker 快照与预算；缺省即 blocked，不隐式回退。
	if strategy == executor.StrategyPlannerWorker {
		if req.WorkerProfile.ProfileID <= 0 || req.WorkerProfile.ConfigDigest == "" {
			return AdmitSolveRunResult{}, ErrSolveAdmissionBlocked
		}
		if req.WorkerLimit <= 0 {
			return AdmitSolveRunResult{}, ErrSolveAdmissionBlocked
		}
		if len(req.Budget) == 0 || string(req.Budget) == "{}" {
			return AdmitSolveRunResult{}, ErrSolveAdmissionBlocked
		}
		if req.RuntimeKind != executor.KindBuiltinWorker {
			return AdmitSolveRunResult{}, ErrSolveAdmissionBlocked
		}
	}
	// 配置校验之后、创建任何会话之前：候选 flag 待人工平台验证时不登记新运行
	// （两个 solve 按钮、批量评测、协作/隔离派发都走这里），结论落定后再恢复。
	// 纯校验路径（无 Manager）不触库，保持「坏配置零 IO 拒绝」的合同。
	if s.m != nil && s.m.pg != nil {
		pending, err := s.m.pg.PendingTaskFlagReview(req.TaskID)
		if err != nil {
			return AdmitSolveRunResult{}, err
		}
		if pending != nil {
			return AdmitSolveRunResult{}, db.ErrFlagReviewPending
		}
	}

	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID:      req.ConnID,
		TaskID:      req.TaskID,
		Kind:        req.Kind,
		RuntimeKind: req.RuntimeKind,
		Title:       req.Title,
		CreatedBy:   req.CreatedBy,
		Owner:       req.Owner,
		RequestID:   strings.TrimSpace(req.RequestID),
		LeaseTTL:    req.LeaseTTL,
	})
	if err != nil {
		return AdmitSolveRunResult{}, err
	}

	// 协作运行扩展行：session_id 主键。request_id 命中已有会话时读取既有行返回。
	existing, err := s.m.pg.CollaborativeRunBySession(sessID)
	if err == nil && existing != nil {
		return AdmitSolveRunResult{SessionID: sessID, Strategy: existing.Strategy, Existing: true}, nil
	}
	cr := db.CollaborativeRun{
		SessionID:        sessID,
		Strategy:         strategy,
		PlannerProfileID: req.PlannerProfile.ProfileID,
		PlannerSnapshot:  req.PlannerProfile,
		WorkerProfileID:  req.WorkerProfile.ProfileID,
		WorkerSnapshot:   req.WorkerProfile,
		WorkerLimit:      req.WorkerLimit,
		Budget:           req.Budget,
	}
	if err := s.m.pg.CreateCollaborativeRun(cr); err != nil {
		// 并发同 request_id：另一路径已建扩展行，读回保持一致。
		if existing, gerr := s.m.pg.CollaborativeRunBySession(sessID); gerr == nil && existing != nil {
			return AdmitSolveRunResult{SessionID: sessID, Strategy: existing.Strategy, Existing: true}, nil
		}
		_, _ = s.m.pg.CloseAgentRun(sessID, req.Owner, 1, "failed", "collaborative_run_record_failed")
		return AdmitSolveRunResult{}, err
	}
	return AdmitSolveRunResult{SessionID: sessID, Strategy: strategy}, nil
}