package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type stubVerifier struct {
	want string
}

func (v stubVerifier) VerifyFlag(_ context.Context, _ int64, candidate string) (bool, string, error) {
	if candidate == v.want {
		return true, "flag_match ok", nil
	}
	return false, "mismatch", nil
}

type funcSolver struct {
	id       string
	kind     SolverKind
	strategy Strategy
	fn       func(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error)
}

func (s funcSolver) ID() string         { return s.id }
func (s funcSolver) Kind() SolverKind   { return s.kind }
func (s funcSolver) Strategy() Strategy { return s.strategy }
func (s funcSolver) Run(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error) {
	return s.fn(ctx, req, sink)
}

func TestOrchestratorRaceWinnerCancelsLosers(t *testing.T) {
	orch := NewOrchestrator()
	loserCancelled := make(chan struct{}, 2)

	fast := funcSolver{
		id: "fast-web", kind: SolverBuiltinSpecialist, strategy: StrategyWeb,
		fn: func(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error) {
			sink.Emit(Event{Type: EventTool, ToolName: "http_client", Tokens: 500})
			sink.Emit(Event{Type: EventFlagCandidate, Flag: "flag{wrong}"})
			sink.Emit(Event{Type: EventProgress, Summary: "leaked source"})
			sink.Emit(Event{Type: EventFlagCandidate, Flag: "flag{real_winner}"})
			return RunResult{Summary: "found flag"}, nil
		},
	}

	makeSlow := func(id string, kind SolverKind, strat Strategy) Solver {
		return funcSolver{
			id: id, kind: kind, strategy: strat,
			fn: func(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error) {
				<-ctx.Done()
				loserCancelled <- struct{}{}
				return RunResult{Summary: "cancelled"}, ctx.Err()
			},
		}
	}

	res, err := orch.Run(context.Background(), RaceSpec{
		RunID:   "run-race-1",
		TaskID:  42,
		Solvers: []Solver{fast, makeSlow("slow-cli", SolverExternalCLI, ""), makeSlow("slow-pwn", SolverBuiltinSpecialist, StrategyPwnRev)},
		Verifier: stubVerifier{want: "flag{real_winner}"},
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !res.Solved || res.Flag != "flag{real_winner}" || res.WinnerSolverID != "fast-web" {
		t.Fatalf("unexpected race winner: %+v", res)
	}
	if res.StopReason != StopSolved {
		t.Fatalf("StopReason = %s, want %s", res.StopReason, StopSolved)
	}
	if len(loserCancelled) != 2 {
		t.Fatalf("expected 2 losers cancelled, got %d", len(loserCancelled))
	}
	for _, b := range res.Branches {
		if b.SolverID == "fast-web" {
			if !b.Solved || b.StopReason != StopSolved {
				t.Fatalf("winner branch bad state: %+v", b)
			}
		} else if b.StopReason != StopRaceLost {
			t.Fatalf("loser branch %s stop_reason=%s, want race_lost", b.SolverID, b.StopReason)
		}
	}
}

func TestOrchestratorRejectsMoreThanMaxRaceBranches(t *testing.T) {
	orch := NewOrchestrator()
	dummy := funcSolver{id: "x", kind: SolverBuiltinSpecialist, strategy: StrategyWeb, fn: func(context.Context, RunRequest, EventSink) (RunResult, error) { return RunResult{}, nil }}
	_, err := orch.Run(context.Background(), RaceSpec{
		RunID:   "run-too-many",
		Solvers: []Solver{dummy, dummy, dummy, dummy},
	})
	if !errors.Is(err, ErrTooManyBranches) {
		t.Fatalf("err = %v, want ErrTooManyBranches", err)
	}
}

func TestBudgetGovernorHardStopsAndWarn(t *testing.T) {
	t.Run("tokens_warn_and_stop", func(t *testing.T) {
		var warned bool
		var stopped StopReason
		gov := NewBudgetGovernor(BudgetPolicy{
			MaxTokens:       1000,
			WarnRatio:       0.75,
			TokensAvailable: true,
		}, func(string, BudgetState) { warned = true }, func(r StopReason, _ BudgetState) { stopped = r })

		if r := gov.RecordTokens(800); r != "" {
			t.Fatalf("unexpected stop at 800: %s", r)
		}
		if !warned {
			t.Fatalf("expected soft warning at 80%%")
		}
		if r := gov.RecordTokens(250); r != StopBudgetTokens {
			t.Fatalf("got %s, want %s", r, StopBudgetTokens)
		}
		if stopped != StopBudgetTokens {
			t.Fatalf("onStop got %s", stopped)
		}
	})

	t.Run("stalls_reset_on_progress_and_stop", func(t *testing.T) {
		var warns int
		gov := NewBudgetGovernor(BudgetPolicy{
			MaxConsecutiveStalls: 4,
			SoftStallWarn:        2,
			TokensAvailable:      true,
		}, func(string, BudgetState) { warns++ }, nil)

		gov.RecordNoProgress()
		gov.RecordNoProgress()
		if warns != 1 {
			t.Fatalf("warns = %d, want 1", warns)
		}
		gov.RecordProgress()
		if st := gov.Snapshot(); st.ConsecutiveStalls != 0 || st.ProgressCount != 1 {
			t.Fatalf("progress did not reset stalls: %+v", st)
		}
		for i := 0; i < 3; i++ {
			if r := gov.RecordNoProgress(); r != "" {
				t.Fatalf("stopped too early at %d: %s", i+1, r)
			}
		}
		if r := gov.RecordNoProgress(); r != StopStalledEarlyStop {
			t.Fatalf("4th stall = %s, want %s", r, StopStalledEarlyStop)
		}
	})

	t.Run("external_cli_ignores_tokens_stops_on_tools_and_wall", func(t *testing.T) {
		orch := NewOrchestrator()
		var mu sync.Mutex
		var events []EventType
		cli := funcSolver{
			id: "cli-claude", kind: SolverExternalCLI,
			fn: func(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error) {
				// 即使上报 tokens，TokensAvailable=false 也不按 token 早停；但超 tool 上限立即早停
				sink.Emit(Event{Type: EventTool, ToolName: "mcp:brief", Tokens: 999_999})
				sink.Emit(Event{Type: EventTool, ToolName: "mcp:scope"})
				<-ctx.Done()
				return RunResult{}, ctx.Err()
			},
		}
		res, err := orch.Run(context.Background(), RaceSpec{
			RunID:        "run-cli-budget",
			Solvers:      []Solver{cli},
			BranchBudget: BudgetPolicy{MaxTokens: 100, MaxToolCalls: 2, MaxWallTime: 5 * time.Second, TokensAvailable: false},
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev.Type)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("Run err: %v", err)
		}
		if res.StopReason != StopBudgetTools {
			t.Fatalf("StopReason = %s, want %s", res.StopReason, StopBudgetTools)
		}
		if res.Branches[0].Budget.TokensAvailable {
			t.Fatalf("external CLI branch should keep TokensAvailable=false")
		}
	})
}

func TestRouteStrategies(t *testing.T) {
	got := RouteStrategies("pwn", 3)
	if len(got) != 3 || got[0] != StrategyPwnRev {
		t.Fatalf("RouteStrategies(pwn, 3) = %v", got)
	}
	if clamped := RouteStrategies("web", 99); len(clamped) != MaxRaceBranches {
		t.Fatalf("expected clamp to %d, got %d", MaxRaceBranches, len(clamped))
	}
}
