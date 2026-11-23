package server

import (
	"testing"
	"time"
)

// U1 合同测试：协作能力 audience 隔离、过期与撤销（MCP Contract 身份与事务规则）。
func TestWorkerCapabilityAudienceAndExpiry(t *testing.T) {
	s := &Server{}
	future := time.Now().Add(time.Hour)

	mcpTok, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudMCPWorker, SessionID: 1, Epoch: 1, Owner: "o", Slot: 0, Deadline: future,
	})
	if err != nil {
		t.Fatalf("issue mcp: %v", err)
	}
	got, err := s.ConsumeWorkerCapability(mcpTok, AudMCPWorker)
	if err != nil || got.SessionID != 1 || got.Slot != 0 {
		t.Fatalf("consume mcp: %+v %v", got, err)
	}
	// MCP 令牌调模型端点必须拒绝。
	if _, err := s.ConsumeWorkerCapability(mcpTok, AudWorkerModel); err == nil {
		t.Fatal("mcp token must not be accepted on model audience")
	}

	modelTok, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudWorkerModel, SessionID: 1, Epoch: 1, Owner: "o", Slot: -1, Deadline: future,
	})
	if err != nil {
		t.Fatalf("issue model: %v", err)
	}
	if _, err := s.ConsumeWorkerCapability(modelTok, AudMCPWorker); err == nil {
		t.Fatal("model token must not be accepted on mcp audience")
	}
	if _, err := s.ConsumeWorkerCapability(modelTok, AudWorkerModel); err != nil {
		t.Fatalf("consume model: %v", err)
	}

	// 过期令牌拒绝。
	expTok, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudMCPWorker, SessionID: 2, Epoch: 1, Deadline: time.Now().Add(time.Millisecond),
	})
	if err != nil {
		t.Fatalf("issue expiring: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := s.ConsumeWorkerCapability(expTok, AudMCPWorker); err == nil {
		t.Fatal("expired token must be rejected")
	}

	// 撤销会话/代次后立即失效。
	s.RevokeWorkerCapabilities(1, 1)
	if _, err := s.ConsumeWorkerCapability(mcpTok, AudMCPWorker); err == nil {
		t.Fatal("revoked token must be rejected")
	}

	// 过去期限不允许签发；未知用途拒绝。
	if _, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: AudMCPWorker, SessionID: 3, Epoch: 1, Deadline: time.Now().Add(-time.Hour),
	}); err == nil {
		t.Fatal("past-deadline issue must be rejected")
	}
	if _, err := s.IssueWorkerCapability(WorkerCapability{
		Aud: "bogus", SessionID: 3, Epoch: 1, Deadline: future,
	}); err == nil {
		t.Fatal("unknown audience must be rejected")
	}
}