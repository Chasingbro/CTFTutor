package engine

import (
	"fmt"
	"sync"
	"time"
)

// BudgetPolicy 定义显式成本与进展预算（MAPTA 范式）。
// 字段 <= 0 表示该维度不设硬上限。
type BudgetPolicy struct {
	MaxTokens            int64         `json:"max_tokens"`
	MaxToolCalls         int           `json:"max_tool_calls"`
	MaxWallTime          time.Duration `json:"max_wall_time"`
	MaxConsecutiveStalls int           `json:"max_consecutive_stalls"`
	SoftStallWarn        int           `json:"soft_stall_warn"`
	WarnRatio            float64       `json:"warn_ratio"`
	// TokensAvailable 为 false 时（如外接 CLI 无法截获内部 token），
	// 不以 MaxTokens 触发早停，前端显示 token 为 n/a，改由墙钟/工具数/无进展裁决。
	TokensAvailable bool `json:"tokens_available"`
}

// DefaultBudgetPolicy 返回面向单分支 CTF 解题的默认显式预算。
func DefaultBudgetPolicy() BudgetPolicy {
	return BudgetPolicy{
		MaxTokens:            1_000_000,
		MaxToolCalls:         60,
		MaxWallTime:          15 * time.Minute,
		MaxConsecutiveStalls: 8,
		SoftStallWarn:        4,
		WarnRatio:            0.75,
		TokensAvailable:      true,
	}
}

// DefaultExternalCLIBudgetPolicy 返回外接 CLI 的默认预算口径：
// 不拦截内部 token，由墙钟时长 + MCP 工具调用数 + 连续无进展轮数执行硬早停。
func DefaultExternalCLIBudgetPolicy() BudgetPolicy {
	p := DefaultBudgetPolicy()
	p.MaxTokens = 0
	p.TokensAvailable = false
	return p
}

// BudgetState 是某个时刻的预算消耗快照（用于前端实时进度条与结算日志）。
type BudgetState struct {
	TokensAvailable      bool          `json:"tokens_available"`
	TokensUsed           int64         `json:"tokens_used"`
	MaxTokens            int64         `json:"max_tokens"`
	ToolCalls            int           `json:"tool_calls"`
	MaxToolCalls         int           `json:"max_tool_calls"`
	ElapsedMs            int64         `json:"elapsed_ms"`
	MaxWallTimeMs        int64         `json:"max_wall_time_ms"`
	ConsecutiveStalls    int           `json:"consecutive_stalls"`
	MaxConsecutiveStalls int           `json:"max_consecutive_stalls"`
	ProgressCount        int           `json:"progress_count"`
	Warned               bool          `json:"warned"`
	Stopped              bool          `json:"stopped"`
	StopReason           StopReason    `json:"stop_reason,omitempty"`
	StartedAt            time.Time     `json:"started_at"`
	WindowRefreshCount   int           `json:"window_refresh_count"`
}

// BudgetGovernor 线程安全地跟踪单分支或整组赛马的成本与进展，并在越界时触发硬早停。
type BudgetGovernor struct {
	mu                 sync.Mutex
	policy             BudgetPolicy
	started            time.Time
	nowFn              func() time.Time
	tokens             int64
	tools              int
	stalls             int
	progress           int
	windowRefreshCount int

	warned  bool
	stopped bool
	reason  StopReason

	onWarn func(msg string, st BudgetState)
	onStop func(reason StopReason, st BudgetState)
}

// NewBudgetGovernor 创建一个新的预算治理器。
func NewBudgetGovernor(policy BudgetPolicy, onWarn func(string, BudgetState), onStop func(StopReason, BudgetState)) *BudgetGovernor {
	if policy.WarnRatio <= 0 || policy.WarnRatio >= 1 {
		policy.WarnRatio = 0.75
	}
	if policy.SoftStallWarn <= 0 && policy.MaxConsecutiveStalls > 1 {
		policy.SoftStallWarn = max(1, policy.MaxConsecutiveStalls-2)
	}
	nowFn := time.Now
	return &BudgetGovernor{
		policy:  policy,
		started: nowFn(),
		nowFn:   nowFn,
		onWarn:  onWarn,
		onStop:  onStop,
	}
}

// Snapshot 返回当前预算消耗快照。
func (g *BudgetGovernor) Snapshot() BudgetState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.snapshotLocked()
}

func (g *BudgetGovernor) snapshotLocked() BudgetState {
	elapsed := g.nowFn().Sub(g.started)
	if elapsed < 0 {
		elapsed = 0
	}
	return BudgetState{
		TokensAvailable:      g.policy.TokensAvailable,
		TokensUsed:           g.tokens,
		MaxTokens:            g.policy.MaxTokens,
		ToolCalls:            g.tools,
		MaxToolCalls:         g.policy.MaxToolCalls,
		ElapsedMs:            elapsed.Milliseconds(),
		MaxWallTimeMs:        g.policy.MaxWallTime.Milliseconds(),
		ConsecutiveStalls:    g.stalls,
		MaxConsecutiveStalls: g.policy.MaxConsecutiveStalls,
		ProgressCount:        g.progress,
		Warned:               g.warned,
		Stopped:              g.stopped,
		StopReason:           g.reason,
		StartedAt:            g.started,
		WindowRefreshCount:   g.windowRefreshCount,
	}
}

// RefreshWindow 刷新当前分支的运行时间窗口与尝试/工具次数预算（保留累计 token 账本），
// 用于多 Flag 验证后继续探索或单 Flag 打回后重新寻找下一个候选。
func (g *BudgetGovernor) RefreshWindow() BudgetState {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.started = g.nowFn()
	g.tools = 0
	g.stalls = 0
	g.warned = false
	g.windowRefreshCount++
	return g.snapshotLocked()
}

// RecordTokens 记入本次模型调用消耗的 token 数；若超限则触发早停。
func (g *BudgetGovernor) RecordTokens(n int64) StopReason {
	if n <= 0 {
		return g.StopReason()
	}
	g.mu.Lock()
	if g.stopped {
		r := g.reason
		g.mu.Unlock()
		return r
	}
	g.tokens += n
	warnMsg, stopReason, st := g.evaluateLocked()
	g.mu.Unlock()
	g.fireCallbacks(warnMsg, stopReason, st)
	return stopReason
}

// RecordToolCall 记入一次工具调用；若超限则触发早停。
func (g *BudgetGovernor) RecordToolCall() StopReason {
	g.mu.Lock()
	if g.stopped {
		r := g.reason
		g.mu.Unlock()
		return r
	}
	g.tools++
	warnMsg, stopReason, st := g.evaluateLocked()
	g.mu.Unlock()
	g.fireCallbacks(warnMsg, stopReason, st)
	return stopReason
}

// RecordProgress 记入一次确定性有效进展（重置连续无进展计数）。
func (g *BudgetGovernor) RecordProgress() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	g.progress++
	g.stalls = 0
}

// RecordNoProgress 记入一轮无新进展；达到软阈值发警告，达到硬上限触发早停。
func (g *BudgetGovernor) RecordNoProgress() StopReason {
	g.mu.Lock()
	if g.stopped {
		r := g.reason
		g.mu.Unlock()
		return r
	}
	g.stalls++
	warnMsg, stopReason, st := g.evaluateLocked()
	g.mu.Unlock()
	g.fireCallbacks(warnMsg, stopReason, st)
	return stopReason
}

// CheckWallTime 主动检查墙钟超时与软提醒（可由 ticker 周期调用）。
func (g *BudgetGovernor) CheckWallTime() StopReason {
	g.mu.Lock()
	if g.stopped {
		r := g.reason
		g.mu.Unlock()
		return r
	}
	warnMsg, stopReason, st := g.evaluateLocked()
	g.mu.Unlock()
	g.fireCallbacks(warnMsg, stopReason, st)
	return stopReason
}

// StopReason 返回已触发的早停原因（未触发则为空）。
func (g *BudgetGovernor) StopReason() StopReason {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reason
}

func (g *BudgetGovernor) evaluateLocked() (warnMsg string, stopReason StopReason, st BudgetState) {
	// 1. 硬上限检查（优先级：Token -> ToolCalls -> WallTime -> Stalls）
	if g.policy.TokensAvailable && g.policy.MaxTokens > 0 && g.tokens >= g.policy.MaxTokens {
		g.stopped = true
		g.reason = StopBudgetTokens
		return "", g.reason, g.snapshotLocked()
	}
	if g.policy.MaxToolCalls > 0 && g.tools >= g.policy.MaxToolCalls {
		g.stopped = true
		g.reason = StopBudgetTools
		return "", g.reason, g.snapshotLocked()
	}
	elapsed := g.nowFn().Sub(g.started)
	if g.policy.MaxWallTime > 0 && elapsed >= g.policy.MaxWallTime {
		g.stopped = true
		g.reason = StopBudgetWallTime
		return "", g.reason, g.snapshotLocked()
	}
	if g.policy.MaxConsecutiveStalls > 0 && g.stalls >= g.policy.MaxConsecutiveStalls {
		g.stopped = true
		g.reason = StopStalledEarlyStop
		return "", g.reason, g.snapshotLocked()
	}

	// 2. 软警告（最多发一次，提醒 Solver 收敛或换路）
	if !g.warned {
		if g.policy.TokensAvailable && g.policy.MaxTokens > 0 && float64(g.tokens) >= float64(g.policy.MaxTokens)*g.policy.WarnRatio {
			g.warned = true
			return fmt.Sprintf("token 消耗已达 %d/%d，请收敛路径", g.tokens, g.policy.MaxTokens), "", g.snapshotLocked()
		}
		if g.policy.MaxToolCalls > 0 && float64(g.tools) >= float64(g.policy.MaxToolCalls)*g.policy.WarnRatio {
			g.warned = true
			return fmt.Sprintf("工具调用已达 %d/%d，请尽快验证核心假设", g.tools, g.policy.MaxToolCalls), "", g.snapshotLocked()
		}
		if g.policy.MaxWallTime > 0 && float64(elapsed) >= float64(g.policy.MaxWallTime)*g.policy.WarnRatio {
			g.warned = true
			return "剩余墙钟时间不足 25%，请收敛当前攻击链", "", g.snapshotLocked()
		}
		if g.policy.SoftStallWarn > 0 && g.stalls >= g.policy.SoftStallWarn {
			g.warned = true
			return fmt.Sprintf("已连续 %d 轮无有效进展，请立刻反思并切换攻击思路", g.stalls), "", g.snapshotLocked()
		}
	}
	return "", "", g.snapshotLocked()
}

func (g *BudgetGovernor) fireCallbacks(warnMsg string, stopReason StopReason, st BudgetState) {
	if warnMsg != "" && g.onWarn != nil {
		g.onWarn(warnMsg, st)
	}
	if stopReason != "" && g.onStop != nil {
		g.onStop(stopReason, st)
	}
}
