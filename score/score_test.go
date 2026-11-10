package score

import (
	"math"
	"testing"
)

func threeCheckpoints(hits ...bool) []Checkpoint {
	all := []bool{false, false, false}
	copy(all, hits)
	return []Checkpoint{
		{ID: "c1", Weight: 1, Hit: all[0]},
		{ID: "c2", Weight: 1, Hit: all[1]},
		{ID: "c3", Weight: 1, Hit: all[2]},
	}
}

func baseInput(cps []Checkpoint, steps, hints int) Input {
	return Input{
		Checkpoints: cps, Steps: steps, ShortestPath: steps,
		HintsUsed: hints, HintBudget: 5, Weights: WeightsDefault,
	}
}

// 同一轨迹跑两次，分数差 = 0（验收判据 G3）。
func TestComputeDeterministic(t *testing.T) {
	in := baseInput(threeCheckpoints(true, true, false), 12, 2)
	a, err := Compute(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Compute(in)
	if a.CCI != b.CCI {
		t.Fatalf("non-deterministic: %v vs %v", a.CCI, b.CCI)
	}
}

func TestComputeCoverageAndEfficiency(t *testing.T) {
	in := baseInput(threeCheckpoints(true, true, false), 10, 0)
	b, err := Compute(in)
	if err != nil {
		t.Fatal(err)
	}
	// C = 2/3, E = 1, H = 0 → 100*(0.6*2/3 + 0.2*1 + 0.2*1) = 80
	if math.Abs(b.C-2.0/3) > 1e-9 {
		t.Fatalf("C = %v", b.C)
	}
	if math.Abs(b.CCI-80) > 0.01 {
		t.Fatalf("CCI = %v, want 80", b.CCI)
	}
}

// 人为把 steps 翻倍，E 项下降、总分下降（验收项）。
func TestMoreStepsLowersScore(t *testing.T) {
	few := baseInput(threeCheckpoints(true, true, false), 10, 0)
	few.ShortestPath = 5
	many := few
	many.Steps = 20
	bf, _ := Compute(few)
	bm, _ := Compute(many)
	if bm.E >= bf.E {
		t.Fatalf("E should drop: %v -> %v", bf.E, bm.E)
	}
	if bm.CCI >= bf.CCI {
		t.Fatalf("CCI should drop: %v -> %v", bf.CCI, bm.CCI)
	}
}

// hint 用满 vs 零提示，同 C 同 E 时分数差 = 20 分（验收项）。
func TestHintPenaltyIsTwentyPoints(t *testing.T) {
	none := baseInput(threeCheckpoints(true, false, false), 10, 0)
	none.HintBudget = 5
	full := none
	full.HintsUsed = 5
	bn, _ := Compute(none)
	bf, _ := Compute(full)
	if diff := bn.CCI - bf.CCI; math.Abs(diff-20) > 0.01 {
		t.Fatalf("hint penalty = %v, want 20", diff)
	}
}

// 权重和为 1 的归一化，以及非法权重回落默认档。
func TestWeightsNormalize(t *testing.T) {
	if w := (Weights{C: 2, E: 2, H: 1}).Normalize(); math.Abs((w.C+w.E+w.H)-1) > 1e-9 {
		t.Fatalf("not normalized: %+v", w)
	}
	if w := (Weights{}).Normalize(); w != WeightsDefault {
		t.Fatalf("zero weights should fall back to default: %+v", w)
	}
}

// 预算耗尽封顶 40。
func TestHintCap(t *testing.T) {
	in := baseInput(threeCheckpoints(true, true, true), 5, 5)
	in.HintCapped = true
	b, _ := Compute(in)
	if b.CCI != 40 || !b.Capped {
		t.Fatalf("capped CCI = %v capped=%v", b.CCI, b.Capped)
	}
	if HintCapFor(5, 5, false) != 40 || HintCapFor(1, 5, true) != 40 || HintCapFor(0, 5, false) != 100 {
		t.Fatal("HintCapFor mismatch")
	}
}

func TestNoCheckpoints(t *testing.T) {
	if _, err := Compute(Input{}); err == nil {
		t.Fatal("expected error for empty checkpoints")
	}
}

// 三锚点单调性（验收项 CCI(新手) < CCI(中等) < CCI(高手)）。
func TestCalibrateMonotonic(t *testing.T) {
	novice := Input{Checkpoints: threeCheckpoints(true), Steps: 30, ShortestPath: 5,
		HintsUsed: 5, HintBudget: 5, Weights: WeightsBeginner, HintCapped: true}
	mid := Input{Checkpoints: threeCheckpoints(true, true), Steps: 15, ShortestPath: 8,
		HintsUsed: 2, HintBudget: 5, Weights: WeightsDefault}
	expert := Input{Checkpoints: threeCheckpoints(true, true, true), Steps: 8, ShortestPath: 8,
		HintsUsed: 0, HintBudget: 5, Weights: WeightsCompetition}
	anchors, ok, reason := Calibrate([]Input{novice, mid, expert})
	if !ok {
		t.Fatalf("calibration failed: %s (%+v)", reason, anchors)
	}
	if !(anchors[0].CCI < anchors[1].CCI && anchors[1].CCI < anchors[2].CCI) {
		t.Fatalf("not monotonic: %+v", anchors)
	}
}

// 没有最短路径时不惩罚（E 取中性值 1），而不是当成 0 步全部扣分。
func TestUnannotatedShortestPathIsNeutral(t *testing.T) {
	in := baseInput(threeCheckpoints(true, false, false), 10, 0)
	in.ShortestPath = 0
	b, _ := Compute(in)
	if b.E != 1 {
		t.Fatalf("E = %v, want 1", b.E)
	}
}
