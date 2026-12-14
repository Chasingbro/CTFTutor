package server

import (
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

func TestBenchmarkBudgetForChallenge(t *testing.T) {
	cfg := db.NormalizeStrategyConfig(nil, true)
	if cfg.MultiFlagTurnBudget != 70 {
		t.Fatalf("expected default MultiFlagTurnBudget=70, got %d", cfg.MultiFlagTurnBudget)
	}

	// Single-flag easy/medium preserve lightweight budgets (20 / 30).
	if b := benchmarkBudgetForChallenge("easy", 1, cfg); b.MaxTurns != 20 {
		t.Fatalf("expected easy single-flag MaxTurns=20, got %d", b.MaxTurns)
	}
	if b := benchmarkBudgetForChallenge("medium", 1, cfg); b.MaxTurns != 30 {
		t.Fatalf("expected medium single-flag MaxTurns=30, got %d", b.MaxTurns)
	}

	// Multi-flag medium scales up to MultiFlagTurnBudget and 25m duration.
	if b := benchmarkBudgetForChallenge("medium", 4, cfg); b.MaxTurns != 70 || b.MaxDuration != 25*time.Minute {
		t.Fatalf("expected multi-flag MaxTurns=70 dur=25m, got %+v", b)
	}

	// Hard single-flag scales up to MultiFlagTurnBudget and 22m duration.
	customCfg := db.NormalizeStrategyConfig(&db.TaskStrategyConfig{MultiFlagTurnBudget: 85}, true)
	if b := benchmarkBudgetForChallenge("hard", 1, customCfg); b.MaxTurns != 85 || b.MaxDuration != 22*time.Minute {
		t.Fatalf("expected hard custom MaxTurns=85 dur=22m, got %+v", b)
	}
}

func TestStripThinkingTags(t *testing.T) {
	raw := "<think>let me analyze this carefully...\n{\"bad\": 1}</think>\n```json\n{\"root_causes\":[]}\n```"
	got := stripJSONFence(stripThinkingTags(raw))
	if got != `{"root_causes":[]}` {
		t.Fatalf("unexpected stripped json: %q", got)
	}
}

func TestAggregateChallengeStates(t *testing.T) {
	states := []*db.TaskChallengeState{
		{
			ChallengeKey: "chal:b-01",
			Phase:        db.ChallengePhaseIntranetLateral,
			FlagsSolved:  2,
			FlagsTotal:   4,
			HotContainer: true,
			Metrics: db.ChallengeMetrics{
				HotReuses:         3,
				ContainerRestarts: 1,
				AutoContinuations: 4,
				MilestoneBonuses:  2,
				CircuitBreaks:     1,
			},
		},
		{
			ChallengeKey: "chal:b-02",
			Phase:        db.ChallengePhaseCompleted,
			FlagsSolved:  2,
			FlagsTotal:   2,
			HotContainer: false,
			Metrics: db.ChallengeMetrics{
				HotReuses:         1,
				ContainerRestarts: 1,
				AutoContinuations: 1,
			},
		},
	}
	sum := aggregateChallengeStates(states)
	if sum.TotalChallenges != 2 || sum.Phase2Count != 1 || sum.CompletedCount != 1 || sum.HotContainers != 1 {
		t.Fatalf("unexpected phase/hot counts: %+v", sum)
	}
	if sum.FlagsSolved != 4 || sum.FlagsTotal != 6 {
		t.Fatalf("unexpected flags totals: %+v", sum)
	}
	// 4 hot reuses / (4 + 2 restarts) = 0.6666...
	if sum.HotReuses != 4 || sum.ContainerRestarts != 2 || sum.HotReuseRate < 0.66 || sum.HotReuseRate > 0.67 {
		t.Fatalf("unexpected hot reuse rate: %+v", sum)
	}
	if sum.AutoContinuations != 5 || sum.MilestoneBonuses != 2 || sum.CircuitBreaks != 1 {
		t.Fatalf("unexpected continuation metrics: %+v", sum)
	}
}
