package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// CollabTransport 是协作 MCP 客户端抽象：HTTP（直连/测试）与 stdio（隔离模式）两实现。
// 隔离模式 guest 经 stdio 帧管道调平台，不持 HTTP 出站能力（KTD6/C1）。
type CollabTransport interface {
	ClaimIntent(ctx context.Context, operationID string, intentID int64) (*Assignment, error)
	RenewWork(ctx context.Context, intentID, generation, ackSeq int64) (*Assignment, error)
	RecordFact(ctx context.Context, operationID string, intentID, generation int64, fact map[string]any) (int64, error)
	CompleteIntent(ctx context.Context, operationID string, intentID, generation int64, finalState, summary string) (bool, error)
	GetWorkContext(ctx context.Context, intentID, generation int64, cursor string, limit int) (json.RawMessage, error)
}

// Supervisor 运行时（计划 2026-11-23 U5 / Guest Worker Runtime）。supervisor 仅做
// 握手、固定 slots、claim/续租、调用 SDK 循环、回写与清理——不是另一个 planner。
// 每个 slot 独立意图与 RelayProvider；slot 完成继续 claim，队列空闲等待 planner，
// 不提前退出。只有运行终结/取消/截止才停止。模型/MCP 经受信中继，guest 不持 DB/key。

// SupervisorConfig 来自 supervisor 握手（executor 固定配置，guest 不可改写）。
// 隔离模式设 Transport（stdio）与 ProviderFor（stdio 模型）；二者均 nil 时回退 HTTP
// 直连（仅测试/非隔离用途）。生产隔离路径必须用 stdio，guest 不持 URL/token。
type SupervisorConfig struct {
	BaseURL       string // 平台中继基址（HTTP 回退用）
	MCPToken      string // aud=mcp_worker（HTTP 回退用）
	ModelToken    string // aud=worker_model（HTTP 回退用）
	SessionID     int64
	Epoch         int64
	Slots         int
	SystemPrompt  []string
	ContextWindow int
	IdleWait      time.Duration // 队列空时的等待间隔

	// TransportFor 按 slot 构造协作传输（stdio 每 slot 独立帧 slot 号）；nil 回退 HTTP。
	TransportFor func(slot int) CollabTransport
	// ProviderFor 按 slot/意图构造模型 provider（stdio）；nil 回退 HTTP RelayProvider。
	ProviderFor func(slot int, intentID, generation int64) llm.Provider
}

// Supervisor 管理固定数量的 worker slot。
type Supervisor struct {
	cfg SupervisorConfig
}

// NewSupervisor 构造 supervisor。TransportFor 非 nil 用之（隔离 stdio）；否则建 HTTP 客户端。
func NewSupervisor(cfg SupervisorConfig) (*Supervisor, error) {
	if cfg.Slots <= 0 {
		cfg.Slots = 1
	}
	if cfg.IdleWait <= 0 {
		cfg.IdleWait = 2 * time.Second
	}
	if cfg.TransportFor == nil {
		c, err := NewCollabClient(cfg.BaseURL, cfg.MCPToken, cfg.SessionID, cfg.Epoch)
		if err != nil {
			return nil, err
		}
		cfg.TransportFor = func(int) CollabTransport { return c }
	}
	return &Supervisor{cfg: cfg}, nil
}

// Run 启动全部 slot，阻塞直到 ctx 取消或全部 slot 退出。
func (s *Supervisor) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	errCh := make(chan error, s.cfg.Slots)
	for slot := 0; slot < s.cfg.Slots; slot++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			if err := s.RunSlot(ctx, slot); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- err
			}
		}(slot)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// RunSlot 跑一个 slot 的 claim→循环→complete→再 claim。意图专属 RelayProvider；
// complete 后该意图进程组随 RunIntent 返回回收（agentcore 工具子进程随 ctx 结束）。
func (s *Supervisor) RunSlot(ctx context.Context, slot int) error {
	collab := s.cfg.TransportFor(slot)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		claimOp := fmt.Sprintf("s%d-claim-%d", slot, time.Now().UnixNano())
		a, err := collab.ClaimIntent(ctx, claimOp, 0)
		if err != nil {
			return err // 停止/拒绝：交 supervisor 退出
		}
		if a.IntentID == 0 {
			// 队列暂空：等待 planner，不提前退出。
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.cfg.IdleWait):
			}
			continue
		}
		s.runOneIntent(ctx, slot, a, collab)
	}
}

// runOneIntent 跑一个意图的 LLM 循环并回写完成态。解题终态由平台探针裁决，
// worker 只报意图完成（done）或受阻（blocked），不伪报 task done。
func (s *Supervisor) runOneIntent(ctx context.Context, slot int, a *Assignment, collab CollabTransport) {
	var prov llm.Provider
	if s.cfg.ProviderFor != nil {
		prov = s.cfg.ProviderFor(slot, a.IntentID, a.Generation)
	} else {
		prov = NewRelayProvider(s.cfg.BaseURL, s.cfg.ModelToken, a.IntentID, a.Generation)
	}
	mandate := fmt.Sprintf("Work on CTF intent %d. Investigate with local tools, record facts and findings via the platform, and submit flag candidates for probe adjudication.", a.IntentID)
	res, runErr := RunIntent(ctx, CoreConfig{
		Provider: prov, SystemPrompt: s.cfg.SystemPrompt, ContextWindow: s.cfg.ContextWindow,
	}, mandate)
	finalState := "done"
	if runErr != nil || (res.Reason != "completed" && res.Reason != "") {
		finalState = "blocked"
	}
	completeOp := fmt.Sprintf("s%d-complete-%d", slot, time.Now().UnixNano())
	_, _ = collab.CompleteIntent(ctx, completeOp, a.IntentID, a.Generation, finalState, res.Summary)
}