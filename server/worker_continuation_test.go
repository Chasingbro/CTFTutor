package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

func TestStripContinuationPrefix(t *testing.T) {
	orig := "原始目标 chal:b-01 提取 flag 并提交"
	round1 := "[接力 #100 · 第2轮] 【收敛优先：已有确认发现，首步直接取证并 submit_flag 收口，禁止从零重做】承接前序进展（已写回 事实×2）继续推进：" + orig
	round2 := "[接力 #101 · 第3轮 · 里程碑重置] 【收敛优先：已有确认发现】承接前序进展（已写回 事实×3）继续推进：" + round1
	round3 := "[接力 #102 · 第4轮] 承接前序进展（已写回 事实×4）继续推进：" + round2

	got := stripContinuationPrefix(round3)
	if got != orig {
		t.Fatalf("expected nested prefixes stripped to %q, got %q", orig, got)
	}
	if !strings.Contains(got, "chal:b-01") {
		t.Fatalf("expected original challenge key preserved, got %q", got)
	}
	if plain := stripContinuationPrefix("  chal:b-01 原始目标 "); plain != "chal:b-01 原始目标" {
		t.Fatalf("expected plain summary trimmed, got %q", plain)
	}
}

func TestEffectiveBenchmarkWorkers(t *testing.T) {
	normal := db.ChallengeCard{}
	if got := effectiveBenchmarkWorkers(normal, 3); got != 3 {
		t.Fatalf("normal task should keep configured workers, got %d", got)
	}

	bench := db.ChallengeCard{
		Benchmark: &db.BenchmarkEvalConfig{Enabled: true, MaxActiveChallenges: 3},
		Strategy:  &db.TaskStrategyConfig{HardConcurrency: 2, ScoutSlots: 1},
	}
	if got := effectiveBenchmarkWorkers(bench, 3); got < 5 || got > 6 {
		t.Fatalf("benchmark 3 active + hard2 + scout1 should need 5-6 workers, got %d", got)
	}

	huge := db.ChallengeCard{
		Benchmark: &db.BenchmarkEvalConfig{Enabled: true, MaxActiveChallenges: 20},
		Strategy:  &db.TaskStrategyConfig{HardConcurrency: 3, ScoutSlots: 2},
	}
	if got := effectiveBenchmarkWorkers(huge, 1); got != maxBenchmarkEffectiveWorkers {
		t.Fatalf("effective workers should be capped at %d, got %d", maxBenchmarkEffectiveWorkers, got)
	}
}

func TestBuildPlannerLiveBoard_NilSafe(t *testing.T) {
	if got := buildPlannerLiveBoard(nil, 1, 3); got != "" {
		t.Fatalf("nil store should return empty board, got %q", got)
	}
	if got := buildPlannerLiveBoard(&db.ExplorationStore{}, 1, 3); got != "" {
		t.Fatalf("store without db should return empty board, got %q", got)
	}
}

// 验证 Worker exhausted 自动续命的双重熔断（零进展熔断 + 最大接力深度上限）。
func TestMaybeSpawnContinuationCircuitBreakers(t *testing.T) {
	// 1) 零进展熔断（Facts=0 && Findings=0）→ 必须拦截并返回 "no_progress"，不访问 DB。
	p0, _ := json.Marshal(map[string]any{"summary": "recon", "challenge_key": "chal:b-01", "continuation_depth": 0})
	id, reason := maybeSpawnContinuationIntent(&Task{ID: "1", Store: &db.ExplorationStore{}}, &db.Node{ID: 10, Kind: db.KindIntent, Payload: p0}, agent.WriteCounts{})
	if id != 0 || reason != "no_progress" {
		t.Fatalf("expected no_progress circuit-breaker, got id=%d reason=%q", id, reason)
	}

	// 2) 最大接力深度上限（depth >= maxWorkerContinuationDepth）→ 必须拦截并返回 "max_depth"。
	pMax, _ := json.Marshal(map[string]any{"summary": "recon", "challenge_key": "chal:b-01", "continuation_depth": maxWorkerContinuationDepth})
	id2, reason2 := maybeSpawnContinuationIntent(&Task{ID: "1", Store: &db.ExplorationStore{}}, &db.Node{ID: 11, Kind: db.KindIntent, Payload: pMax}, agent.WriteCounts{Facts: 2})
	if id2 != 0 || reason2 != "max_depth" {
		t.Fatalf("expected max_depth circuit-breaker, got id=%d reason=%q", id2, reason2)
	}
}

func TestIsContextLengthError(t *testing.T) {
	if !isContextLengthError(errors.New("API error: context_length_exceeded (131072 > 128000)")) {
		t.Fatalf("expected context_length_exceeded to match")
	}
	if !isContextLengthError(errors.New("This model's maximum context length is 65536 tokens")) {
		t.Fatalf("expected maximum context length to match")
	}
	if isContextLengthError(errors.New("connection refused")) {
		t.Fatalf("unexpected match on network error")
	}
}
