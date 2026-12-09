package agent

import (
	"context"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// TaskClock carries a task's absolute deadline into a worker/planner run so the run
// can clamp its own wall-clock budget to the task's remaining time and pick the
// right wrap-up words (per-run vs task-timeout). Attached to the run ctx by the
// engine. Zero value = no task-level timeout (behaves exactly as before).
type TaskClock struct {
	DeadlineUnix int64 // absolute deadline (unix seconds); 0 = no task timeout
	Final        bool  // coordinator-driven FINAL planner round (task ending now)
}

// RunBudgetOverride 允许调度器对单次 Worker 意图施加更严格的单题熔断上限（轮数与墙钟时长），
// 防止无人评测中单道 Easy/Medium 题无限滚雪球烧掉数千万 Token。
type RunBudgetOverride struct {
	MaxTurns    int
	MaxDuration time.Duration
}

// ProviderOverride allows a fused race branch to use a dedicated LLM Profile
// without mutating the shared task Worker.
type ProviderOverride struct {
	Provider llm.Provider
	Model    string
}

type taskClockKey struct{}
type runBudgetKey struct{}
type providerOverrideKey struct{}

// WithProviderOverride attaches a branch-specific LLM provider override to ctx.
func WithProviderOverride(ctx context.Context, p ProviderOverride) context.Context {
	return context.WithValue(ctx, providerOverrideKey{}, p)
}

func providerOverrideFrom(ctx context.Context) ProviderOverride {
	if v, ok := ctx.Value(providerOverrideKey{}).(ProviderOverride); ok {
		return v
	}
	return ProviderOverride{}
}

// WithRunBudget attaches a per-intent hard budget override to ctx.
func WithRunBudget(ctx context.Context, b RunBudgetOverride) context.Context {
	return context.WithValue(ctx, runBudgetKey{}, b)
}

func runBudgetFrom(ctx context.Context) RunBudgetOverride {
	if v, ok := ctx.Value(runBudgetKey{}).(RunBudgetOverride); ok {
		return v
	}
	return RunBudgetOverride{}
}

// WithTaskClock attaches a TaskClock to ctx for the run.
func WithTaskClock(ctx context.Context, tc TaskClock) context.Context {
	return context.WithValue(ctx, taskClockKey{}, tc)
}

// taskClockFrom reads the TaskClock (zero value if none attached).
func taskClockFrom(ctx context.Context) TaskClock {
	if v, ok := ctx.Value(taskClockKey{}).(TaskClock); ok {
		return v
	}
	return TaskClock{}
}

// clampMaxDuration folds a task deadline into a run's own wall-clock budget.
//   - ownBudget = the agent's own run_seconds (0 = unlimited).
//   - Returns eff = the MaxDuration to use (floored at 1s so we never pass ≤0, which
//     harness reads as "unlimited"), and clamped = whether the TASK deadline is the
//     binding constraint (remaining ≤ ownBudget, or ownBudget unlimited). When there
//     is no deadline, returns (ownBudget, false) unchanged.
func clampMaxDuration(deadlineUnix int64, ownBudget time.Duration) (eff time.Duration, clamped bool) {
	if deadlineUnix <= 0 {
		return ownBudget, false
	}
	remaining := time.Until(time.Unix(deadlineUnix, 0))
	if remaining < time.Second {
		remaining = time.Second // max(1, …): never pass ≤0 (harness treats 0 as unlimited)
	}
	// clamped when the task deadline binds this run's time: remaining ≤ own budget,
	// or the agent has no own time budget (then remaining always binds).
	clamped = ownBudget <= 0 || remaining <= ownBudget
	eff = remaining
	if ownBudget > 0 && ownBudget < remaining {
		eff = ownBudget
	}
	return eff, clamped
}
