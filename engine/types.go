package engine

import (
	"context"
	"time"
)

// MaxRaceBranches 是单题允许并发赛马的 Solver 上限（经用户确认默认 3）。
const MaxRaceBranches = 3

// SolverKind 标识解题执行体类型。
type SolverKind string

const (
	SolverBuiltinSpecialist SolverKind = "builtin_specialist"
	SolverExternalCLI       SolverKind = "external_cli"
	SolverIsolatedSandbox   SolverKind = "isolated_sandbox"
)

// Strategy 标识内置异构子 Agent 的专精策略（D-CIPHER）。
type Strategy string

const (
	StrategyRecon         Strategy = "recon"
	StrategyWeb           Strategy = "web"
	StrategyPwnRev        Strategy = "pwn_rev"
	StrategyCrypto        Strategy = "crypto"
	StrategyMiscForensics Strategy = "misc_forensics"
)

// StopReason 标识分支或整次运行的终止原因。
type StopReason string

const (
	StopSolved               StopReason = "solved"
	StopRaceLost             StopReason = "race_lost"
	StopBudgetTokens         StopReason = "budget_tokens"
	StopBudgetTools          StopReason = "budget_tools"
	StopBudgetWallTime       StopReason = "budget_wall_time"
	StopStalledEarlyStop     StopReason = "stalled_early_stop"
	StopAwaitingVerification StopReason = "awaiting_verification"
	StopCancelled            StopReason = "cancelled"
	StopCompleted            StopReason = "completed"
	StopError                StopReason = "error"
)

// FlagMode 控制单 Flag（候选后缓冲窗口）与多 Flag（持续探索+验证后刷新窗口）策略。
type FlagMode string

const (
	FlagModeSingle FlagMode = "single"
	FlagModeMulti  FlagMode = "multi"
)

// FlagPolicy 定义任务的 Flag 发现与验证生命周期策略。
type FlagPolicy struct {
	Mode                   FlagMode `json:"flag_mode"`                 // single | multi
	ExpectedCount          int      `json:"expected_flag_count"`       // multi 模式目标数量，0=不限
	PostCandidateWindowSec int      `json:"post_candidate_window_sec"` // single 模式提出候选后继续探索窗口（秒），默认 60
}

// DefaultFlagPolicy 返回默认单 Flag 策略（提出候选后继续探索 60s，超时等待人工验证）。
func DefaultFlagPolicy() FlagPolicy {
	return FlagPolicy{
		Mode:                   FlagModeSingle,
		ExpectedCount:          0,
		PostCandidateWindowSec: 60,
	}
}

// EventType 标识统一事件流的类型。
type EventType string

const (
	EventStarted        EventType = "started"
	EventStep           EventType = "step"
	EventTool           EventType = "tool"
	EventProgress       EventType = "progress"
	EventBudgetWarn     EventType = "budget_warn"
	EventBudgetStop     EventType = "budget_stop"
	EventReflectionHint EventType = "reflection_hint"
	EventSnapshot       EventType = "snapshot"
	EventBacktrack      EventType = "backtrack"
	EventFlagCandidate  EventType = "flag_candidate"
	EventSolved         EventType = "solved"
	EventFinished       EventType = "finished"
)

// Event 是所有 Solver 向平台发出的统一结构化事件。
type Event struct {
	Type       EventType      `json:"type"`
	RunID      string         `json:"run_id"`
	BranchID   string         `json:"branch_id"`
	SolverID   string         `json:"solver_id"`
	SolverKind SolverKind     `json:"solver_kind"`
	Strategy   Strategy       `json:"strategy,omitempty"`
	Timestamp  time.Time      `json:"timestamp"`
	Summary    string         `json:"summary,omitempty"`
	Flag       string         `json:"flag,omitempty"`
	Tokens     int64          `json:"tokens,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	StopReason StopReason     `json:"stop_reason,omitempty"`
	Budget     *BudgetState   `json:"budget,omitempty"`
	Meta       map[string]any `json:"meta,omitempty"`
}

// EventSink 接收分支事件并驱动预算器与确定性裁决。
type EventSink interface {
	Emit(ev Event)
}

// FlagVerifier 是确定性 flag 裁决入口（生产环境绑定 probe.FlagMatch）。
// Solver 不得自证解出，只能提交候选由本接口裁决。
type FlagVerifier interface {
	VerifyFlag(ctx context.Context, taskID int64, candidate string) (matched bool, detail string, err error)
}

// HintProvider 是二期 CRAKEN 自反思检索与攻防提示注入的预留扩展点。
type HintProvider interface {
	SuggestHint(ctx context.Context, taskID int64, strategy Strategy, stallSummary string) (string, error)
}

// StateSnapshotter 是二期 Tree-Search / MCTS 快照回溯的预留扩展点。
type StateSnapshotter interface {
	Snapshot(ctx context.Context, branchID string) (snapshotID string, err error)
	Restore(ctx context.Context, snapshotID string) error
}

// RunRequest 是传给单个 Solver 分支的标准化运行上下文。
type RunRequest struct {
	RunID          string
	BranchID       string
	TaskID         int64
	Title          string
	Description    string
	Category       string
	ConnectionInfo string
	Strategy       Strategy
	AllowedTools   []string
	WorkDir        string
	Budget         BudgetPolicy
	Governor       *BudgetGovernor
	Hints          HintProvider
	Snapshotter    StateSnapshotter
}

// RunResult 是单个 Solver 分支结束时的结构化结算。
type RunResult struct {
	BranchID   string      `json:"branch_id"`
	SolverID   string      `json:"solver_id"`
	SolverKind SolverKind  `json:"solver_kind"`
	Strategy   Strategy    `json:"strategy,omitempty"`
	Solved     bool        `json:"solved"`
	Flag       string      `json:"flag,omitempty"`
	StopReason StopReason  `json:"stop_reason"`
	Summary    string      `json:"summary,omitempty"`
	Error      string      `json:"error,omitempty"`
	Budget     BudgetState `json:"budget"`
	DurationMs int64       `json:"duration_ms"`
}

// Solver 是内置策略 Agent、外接 CLI 与隔离沙箱的统一契约（CAI 范式）。
type Solver interface {
	Kind() SolverKind
	ID() string
	Strategy() Strategy
	Run(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error)
}
