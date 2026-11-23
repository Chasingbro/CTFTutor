package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Chasingbro/ctftutor/executor"
)

// 协作运行受限能力（计划 2026-11-23 U1 / MCP Contract 身份与事务规则）。
//
// 与旧会话 agent token 分开：旧 token 无 audience 概念，只绑 session；协作能力
// 显式携带用途（aud），MCP 与模型中继互调拒绝。令牌只存内存，不落库/日志，
// 设备长期 token 不入 guest。U3（MCP）与 U4（中继）只消费本服务，不自造 token。

const (
	AudMCPWorker   = "mcp_worker"
	AudWorkerModel = "worker_model"
)

// ErrCapabilityAud 表示令牌用途与请求端点不符（互调拒绝）。
var ErrCapabilityAud = errors.New("worker capability audience mismatch")

// WorkerCapability 绑定用户/任务/会话/代次/owner/槽位/期限/用途。
// slot=-1 表示 planner（非 worker slot）能力。
type WorkerCapability struct {
	Aud       string
	SessionID int64
	Epoch     int64
	Owner     string
	Slot      int
	Deadline  time.Time
}

// IssueWorkerCapability 生成 32B 随机令牌并登记能力。同一 (session,epoch,aud,slot)
// 只保留一条有效令牌；顺带清扫过期条目。deadline 必须在未来。
func (s *Server) IssueWorkerCapability(cap WorkerCapability) (string, error) {
	if cap.Aud != AudMCPWorker && cap.Aud != AudWorkerModel {
		return "", errors.New("未知能力用途")
	}
	if cap.SessionID <= 0 || cap.Epoch <= 0 || cap.Deadline.IsZero() {
		return "", errors.New("能力缺少 session/epoch/期限")
	}
	if !time.Now().Before(cap.Deadline) {
		return "", errors.New("能力期限已过期")
	}
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	now := time.Now()
	s.workerCapsMu.Lock()
	defer s.workerCapsMu.Unlock()
	if s.workerCaps == nil {
		s.workerCaps = map[string]WorkerCapability{}
	}
	for k, e := range s.workerCaps {
		if now.After(e.Deadline) {
			delete(s.workerCaps, k)
			continue
		}
		if e.SessionID == cap.SessionID && e.Epoch == cap.Epoch && e.Aud == cap.Aud && e.Slot == cap.Slot {
			delete(s.workerCaps, k)
		}
	}
	s.workerCaps[tok] = cap
	return tok, nil
}

// ConsumeWorkerCapability 校验令牌存在、未过期、用途匹配。返回能力副本。
// 会话活跃态/环境 active/未停止的校验由消费方（U3/U4）结合 CollabService 再做；
// 本服务只保证令牌本身的 audience 与期限边界。
func (s *Server) ConsumeWorkerCapability(tok, aud string) (WorkerCapability, error) {
	s.workerCapsMu.Lock()
	cap, ok := s.workerCaps[tok]
	if ok && time.Now().After(cap.Deadline) {
		delete(s.workerCaps, tok)
		ok = false
	}
	s.workerCapsMu.Unlock()
	if !ok {
		return WorkerCapability{}, errors.New("能力令牌无效或已过期")
	}
	if cap.Aud != aud {
		return WorkerCapability{}, ErrCapabilityAud
	}
	return cap, nil
}

// RevokeWorkerCapabilities 让某会话某代次的全部协作能力立即失效（取消/收尾/重启）。
func (s *Server) RevokeWorkerCapabilities(sessionID, epoch int64) {
	s.workerCapsMu.Lock()
	defer s.workerCapsMu.Unlock()
	for tok, cap := range s.workerCaps {
		if cap.SessionID == sessionID && (epoch == 0 || cap.Epoch == epoch) {
			delete(s.workerCaps, tok)
		}
	}
}

// 编译期断言：模型端点登记 ID 与协议一致。
var _ = executor.MCPEndpointWorkerModel