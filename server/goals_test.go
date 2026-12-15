package server

import (
	"context"
	"testing"
)

func TestCreateGoalsNilTask(t *testing.T) {
	if got := (&Server{}).createGoals(context.Background(), nil, nil); len(got) != 0 {
		t.Fatalf("nil task produced goals: %+v", got)
	}
}

func TestSeedBenchmarkGoalFast_NilSafeAndIdempotent(t *testing.T) {
	s := &Server{}
	if got := s.seedBenchmarkGoalFast(nil); len(got) != 0 {
		t.Fatalf("expected empty goals for nil task, got %+v", got)
	}
	if s.isBenchmarkTask(nil) {
		t.Fatalf("expected nil task not to be benchmark task")
	}
}
