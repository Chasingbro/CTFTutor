package server

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// 协作证据回写与查询（计划 2026-11-23 U2 / record_finding、record_assets、
// get_work_context、list_assets、get_finding）。
//
// 写路径的身份（session/epoch/slot/generation）一律从 WorkerCapability 推导；
// 事务 fencing 与 operation_id 幂等由 db 层保证。flag 类 finding 必须在本层
// 同步跑本题 flag_match 探针并通过才接受——不让 LLM 自证，也不把 expected
// flag/探针定义回给 worker。

// ErrFlagNotVerified 表示 flag 类 finding 未通过服务端探针裁决（含本题未定义
// flag_match checkpoint 的情况）。
var ErrFlagNotVerified = errors.New("flag finding rejected: 未通过服务端探针裁决")

// FlagJudge 裁决候选 flag 是否命中本题 flag_match checkpoint，返回命中结论与
// 探针结果 id。实现由 Server 注入（复用 runCheckpoint 路径）。
type FlagJudge func(ctx context.Context, sessionID int64, candidate string) (matched bool, probeResultID int64, err error)

// WithFlagJudge 注入 flag 裁决入口；未注入时 flag 类 finding 一律拒绝。
func (c *CollabService) WithFlagJudge(j FlagJudge) *CollabService {
	c.judgeFlag = j
	return c
}

// FlagCandidateRecorder 在 flag finding 落库后把候选交给人工验证链路。
type FlagCandidateRecorder func(sessionID int64, candidate string)

// WithFlagCandidateRecorder 注入候选登记入口；未注入时只落库不登记。
func (c *CollabService) WithFlagCandidateRecorder(fn FlagCandidateRecorder) *CollabService {
	c.recordFlag = fn
	return c
}

// CollabService 构造接入本题 flag 裁决的协作服务（U3 MCP handler 与 U7 控制流消费）。
func (s *Server) CollabService() *CollabService {
	return NewCollabService(s.m.pg).
		WithFlagJudge(s.judgeWorkerFlagCandidate).
		WithFlagCandidateRecorder(s.recordWorkerFlagCandidate)
}

// recordWorkerFlagCandidate 把已落库的 flag finding 登记为待人工平台验证的候选。
// 只在 finding 持久化之后调用，不在裁决前登记：幻觉候选不进入人的验证队列。
func (s *Server) recordWorkerFlagCandidate(sessionID int64, candidate string) {
	sess, err := s.m.pg.AgentSessionByID(sessionID)
	if err != nil || sess.TaskID == nil {
		return
	}
	task, err := s.ahTaskForProbe(*sess.TaskID)
	if err != nil || task == nil {
		return
	}
	if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceWorkerFinding, candidate, nil); regErr != nil &&
		!errors.Is(regErr, db.ErrFlagReviewPending) {
		log.Printf("[flag-review] task %d 登记协作 finding 候选失败: %v", *sess.TaskID, regErr)
	}
}

// judgeWorkerFlagCandidate 用本题全部 flag_match checkpoint 同步裁决 worker 提交的
// 候选 flag。命中即写探针历史与 verified flag；不回显 expected_sha256、探针定义或
// 候选明文。本题不是 solve 模式或没有 flag_match checkpoint 时一律不命中。
func (s *Server) judgeWorkerFlagCandidate(ctx context.Context, sessionID int64, candidate string) (bool, int64, error) {
	cand := strings.TrimSpace(candidate)
	if cand == "" {
		return false, 0, nil
	}
	sess, err := s.m.pg.AgentSessionByID(sessionID)
	if err != nil {
		return false, 0, err
	}
	if sess.TaskID == nil {
		return false, 0, nil
	}
	taskID := *sess.TaskID
	if _, mode, _, err := s.m.pg.TaskChallengeMeta(taskID); err != nil {
		return false, 0, err
	} else if mode != challengeModeSolve {
		return false, 0, nil
	}
	task, err := s.ahTaskForProbe(taskID)
	if err != nil || task == nil {
		return false, 0, err
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return false, 0, err
	}
	for i := range cps {
		if checkpointProbeType(cps[i]) != probe.TypeFlagMatch {
			continue
		}
		run, runErr := s.runCheckpoint(ctx, task, &cps[i], cand)
		if runErr == nil && run.Pass {
			return true, run.ResultID, nil
		}
	}
	return false, 0, nil
}

// RecordFindingInput 是 worker 提交的 finding。Flag 非空表示这是 flag 类 finding，
// 只有服务端探针通过才会落库。
type RecordFindingInput struct {
	VulnClass string
	Name      string
	Severity  string
	Summary   string
	Evidence  string
	AssetIDs  []int64
	Flag      string
}

// RecordFinding 回写本题 finding；flag 类先在服务端裁决，未通过直接拒绝。
func (c *CollabService) RecordFinding(ctx context.Context, cap WorkerCapability, intentID, generation int64, operationID string, in RecordFindingInput) (*db.WorkerFindingResult, error) {
	flagMatched := false
	if strings.TrimSpace(in.Flag) != "" {
		if c.judgeFlag == nil {
			return nil, ErrFlagNotVerified
		}
		// 先确认领取有效再触发探针，避免失效 worker 消费探针与写入历史。
		if _, err := c.pg.WorkerFence(ctx, cap.SessionID, cap.Epoch, intentID, cap.Slot, generation); err != nil {
			return nil, err
		}
		matched, _, err := c.judgeFlag(ctx, cap.SessionID, in.Flag)
		if err != nil {
			return nil, err
		}
		if !matched {
			return nil, ErrFlagNotVerified
		}
		flagMatched = true
	}
	res, err := c.pg.RecordWorkerFinding(ctx, db.WorkerFindingRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch, IntentID: intentID,
		WorkerSlot: cap.Slot, Generation: generation, OperationID: operationID,
		VulnClass: in.VulnClass, Name: in.Name, Severity: in.Severity,
		Summary: in.Summary, Evidence: in.Evidence, AssetIDs: in.AssetIDs,
		FlagMatched: flagMatched,
	})
	// finding 已落库：把它的 flag 作为候选登记给人验证（不在裁决前登记）。
	if err == nil && c.recordFlag != nil && strings.TrimSpace(in.Flag) != "" {
		c.recordFlag(cap.SessionID, strings.TrimSpace(in.Flag))
	}
	return res, err
}

// RecordAssets 回写本题观测资产（不写 task_scope，不构成出站授权）。
func (c *CollabService) RecordAssets(ctx context.Context, cap WorkerCapability, intentID, generation int64, operationID string, assets []db.WorkerAssetInput) ([]db.WorkerAssetResult, error) {
	return c.pg.RecordWorkerAssets(ctx, db.WorkerAssetsRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch, IntentID: intentID,
		WorkerSlot: cap.Slot, Generation: generation, OperationID: operationID, Assets: assets,
	})
}

// GetWorkContext 返回意图锚定资产、本题 fact/finding 与约束的分页投影。
func (c *CollabService) GetWorkContext(ctx context.Context, cap WorkerCapability, intentID, generation int64, cursor string, limit int) (*db.WorkerContextPage, error) {
	return c.pg.WorkContextPage(ctx, cap.SessionID, cap.Epoch, intentID, cap.Slot, generation, cursor, limit)
}

// ListAssets 分页列出本题授权范围内的资产。
func (c *CollabService) ListAssets(ctx context.Context, cap WorkerCapability, cursor int64, limit int) (*db.WorkerAssetPage, error) {
	return c.pg.ListWorkerAssets(ctx, cap.SessionID, cap.Epoch, cursor, limit)
}

// GetFinding 返回本题一条 finding 的摘要与证据引用。
func (c *CollabService) GetFinding(ctx context.Context, cap WorkerCapability, findingID int64) (*db.WorkerFindingDetail, error) {
	return c.pg.WorkerFinding(ctx, cap.SessionID, cap.Epoch, findingID)
}
