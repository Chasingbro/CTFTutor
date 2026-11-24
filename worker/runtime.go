package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Supervisor 运行时（计划 2026-11-23 U5 / Guest Worker Runtime）。supervisor 仅做
// 握手、固定 slots、claim/续租、调用 SDK 循环、回写与清理——不是另一个 planner。
// 每个 slot 独立意图与 RelayProvider；slot 完成继续 claim，队列空闲等待 planner，
// 不提前退出。只有运行终结/取消/截止才停止。模型/MCP 经受信中继，guest 不持 DB/key。

// SupervisorConfig 来自 supervisor 握手（executor 固定配置，guest 不可改写）。
type SupervisorConfig struct {
	BaseURL       string // 平台中继基址
	MCPToken      string // aud=mcp_worker
	ModelToken    string // aud=worker_model
	SessionID     int64
	Epoch         int64
	Slots         int
	SystemPrompt  []string
	ContextWindow int
	IdleWait      time.Duration // 队列空时的等待间隔
}

// Supervisor 管理固定数量的 worker slot。
type Supervisor struct {
	cfg    SupervisorConfig
	collab *CollabClient
}

// NewSupervisor 构造 supervisor 并建立协作 MCP 客户端。
func NewSupervisor(cfg SupervisorConfig) (*Supervisor, error) {
	if cfg.Slots <= 0 {
		cfg.Slots = 1
	}
	if cfg.IdleWait <= 0 {
		cfg.IdleWait = 2 * time.Second
	}
	collab, err := NewCollabClient(cfg.BaseURL, cfg.MCPToken, cfg.SessionID, cfg.Epoch)
	if err != nil {
		return nil, err
	}
	return &Supervisor{cfg: cfg, collab: collab}, nil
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
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		claimOp := fmt.Sprintf("s%d-claim-%d", slot, time.Now().UnixNano())
		a, err := s.collab.ClaimIntent(ctx, claimOp, 0)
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
		s.runOneIntent(ctx, slot, a)
	}
}

// runOneIntent 跑一个意图的 LLM 循环并回写完成态。解题终态由平台探针裁决，
// worker 只报意图完成（done）或受阻（blocked），不伪报 task done。
func (s *Supervisor) runOneIntent(ctx context.Context, slot int, a *Assignment) {
	prov := NewRelayProvider(s.cfg.BaseURL, s.cfg.ModelToken, a.IntentID, a.Generation)
	mandate := fmt.Sprintf("Work on CTF intent %d. Investigate with local tools, record facts and findings via the platform, and submit flag candidates for probe adjudication.", a.IntentID)
	res, runErr := RunIntent(ctx, CoreConfig{
		Provider: prov, SystemPrompt: s.cfg.SystemPrompt, ContextWindow: s.cfg.ContextWindow,
	}, mandate)
	finalState := "done"
	if runErr != nil || (res.Reason != "completed" && res.Reason != "") {
		finalState = "blocked"
	}
	completeOp := fmt.Sprintf("s%d-complete-%d", slot, time.Now().UnixNano())
	_, _ = s.collab.CompleteIntent(ctx, completeOp, a.IntentID, a.Generation, finalState, res.Summary)
}