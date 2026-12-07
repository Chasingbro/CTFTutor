package server

import (
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 协作意图/证据服务（计划 2026-11-23 U2 / MCP Contract）。
//
// CollabService 是 U3（MCP）、U4（中继鉴权）、U7（planner 远程控制）共同消费的
// 领取权威。worker 侧方法的身份（session/epoch/slot）从 WorkerCapability 推导，
// 不由 LLM 自报；planner 侧控制方法以规划租约权威调用。所有领取/写入/续租经
// db 层事务 fencing（task→session→意图行锁、代次、operation_id 幂等）。

// CollabService 封装 fencing DB 层。judgeFlag 为 flag 类 finding 的服务端裁决入口
// （由 Server 注入，见 worker_records.go）；未注入时 flag finding 一律拒绝。
type CollabService struct {
	pg         *db.DB
	judgeFlag  FlagJudge
	recordFlag FlagCandidateRecorder
}

// NewCollabService 构造协作服务。
func NewCollabService(pg *db.DB) *CollabService { return &CollabService{pg: pg} }

// ClaimWork 由 worker 能力领取本题一个 open 意图。slot 取自能力。
// 本题有待人工验证的候选 flag 时拒绝新领取：等待结论期间不派新活。
func (c *CollabService) ClaimWork(cap WorkerCapability, intentID int64, operationID string, ttl time.Duration) (*db.WorkerAssignment, error) {
	if c.flagReviewHolds(cap.SessionID) {
		return nil, db.ErrFlagReviewPending
	}
	return c.pg.ClaimWork(db.ClaimWorkRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch, IntentID: intentID,
		WorkerSlot: cap.Slot, OperationID: operationID, LeaseTTL: ttl,
	})
}

// ClaimAnyWork 领取本题任一 open 意图（intent_id=0）；队列暂空返回 db.ErrNoWork。
func (c *CollabService) ClaimAnyWork(cap WorkerCapability, operationID string, ttl time.Duration) (*db.WorkerAssignment, error) {
	if c.flagReviewHolds(cap.SessionID) {
		return nil, db.ErrFlagReviewPending
	}
	return c.pg.ClaimAnyWork(db.ClaimWorkRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch,
		WorkerSlot: cap.Slot, OperationID: operationID, LeaseTTL: ttl,
	})
}

// flagReviewHolds 把「本题有 pending 候选」翻译成领取闸门；查询失败按不阻塞处理，
// 由终态写入与完成判定的 SQL 兜底。
func (c *CollabService) flagReviewHolds(sessionID int64) bool {
	sess, err := c.pg.AgentSessionByID(sessionID)
	if err != nil || sess.TaskID == nil {
		return false
	}
	pending, err := c.pg.PendingTaskFlagReview(*sess.TaskID)
	if err != nil {
		return false
	}
	return pending != nil
}

// RenewWork 续领取租约并回报控制序列（supervisor 固定轮询）。
func (c *CollabService) RenewWork(cap WorkerCapability, intentID, generation, ackSeq int64, ttl time.Duration) (*db.WorkerAssignment, error) {
	return c.pg.RenewWork(cap.SessionID, cap.Epoch, intentID, cap.Slot, generation, ackSeq, ttl)
}

// ValidateWork 只读校验领取有效（U4 中继鉴权消费）。
func (c *CollabService) ValidateWork(cap WorkerCapability, intentID, generation int64) (*db.WorkerAssignment, error) {
	return c.pg.ValidateWork(cap.SessionID, cap.Epoch, intentID, cap.Slot, generation)
}

// CompleteIntent 完成意图（done/blocked/exhausted）；operation_id 幂等，summary 落库；
// 迟到完成不改终态。
func (c *CollabService) CompleteIntent(cap WorkerCapability, intentID, generation int64, finalState, operationID, summary string) (bool, error) {
	return c.pg.CompleteWork(cap.SessionID, cap.Epoch, intentID, cap.Slot, generation, finalState, operationID, summary)
}

// SetWorkControl 是 planner 远程 steer/kill（U7 消费），递增 control_seq；
// stop=true 把领取推进到 stopping。以规划租约权威调用，不走 worker 能力。
func (c *CollabService) SetWorkControl(sessionID, epoch, intentID int64, slot int, generation int64, stop bool) (int64, error) {
	return c.pg.SetWorkControl(sessionID, epoch, intentID, slot, generation, stop)
}

// ConfirmSlotStop 确认 slot 物理停止（stopping→stopped），之后 planner 才可换代重派。
func (c *CollabService) ConfirmSlotStop(sessionID, epoch, intentID int64, slot int, generation int64) (bool, error) {
	return c.pg.ConfirmSlotStop(sessionID, epoch, intentID, slot, generation)
}

// RecoverDeadEpoch 跨运行回收死代次遗留领取（admission 调用）。
func (c *CollabService) RecoverDeadEpoch(sessionID, epoch int64) (int64, error) {
	return c.pg.RecoverDeadEpoch(sessionID, epoch)
}

// RecordFact 幂等回写事实并挂到当前意图（worker 能力推导身份，向后兼容旧签名）。
func (c *CollabService) RecordFact(cap WorkerCapability, intentID, generation int64, operationID string, fact map[string]any) (int64, error) {
	return c.RecordFactWithOptions(cap, intentID, generation, operationID, fact, nil, "")
}

// RecordFactWithOptions 幂等回写事实并支持可选父节点血缘边与状态（confirmed/hypothesis）。
func (c *CollabService) RecordFactWithOptions(cap WorkerCapability, intentID, generation int64, operationID string, fact map[string]any, parentNodeIDs []int64, state string) (int64, error) {
	return c.pg.RecordFact(db.RecordFactRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch, IntentID: intentID,
		WorkerSlot: cap.Slot, Generation: generation, OperationID: operationID,
		Fact: fact, ParentNodeIDs: parentNodeIDs, State: state,
	})
}

// MarkIntelDeadEnd 幂等证伪一条非人工/非探针的 fact 或 finding。
func (c *CollabService) MarkIntelDeadEnd(cap WorkerCapability, intentID, generation int64, operationID string, nodeID int64, reason string) (bool, error) {
	return c.pg.MarkIntelDeadEnd(db.MarkDeadEndRequest{
		SessionID: cap.SessionID, Epoch: cap.Epoch, IntentID: intentID,
		WorkerSlot: cap.Slot, Generation: generation, OperationID: operationID,
		NodeID: nodeID, Reason: reason,
	})
}