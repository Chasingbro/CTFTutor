package server

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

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
