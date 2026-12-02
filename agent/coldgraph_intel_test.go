package agent

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestColdGraphKeepsPinnedHypothesisAndActiveGuidanceTargetsHot(t *testing.T) {
	nodes := []cgNode{
		{ID: 1, Kind: db.KindIntent, State: "done"},
		{ID: 2, Kind: db.KindFact, State: db.StateFactConfirmed, Pinned: true},
		{ID: 3, Kind: db.KindFact, State: db.StateFactHypothesis},
		{ID: 4, Kind: db.KindFact, State: db.StateFactConfirmed}, // targeted by active guidance
		{ID: 5, Kind: db.KindGuidance, State: db.StateGuidanceActive},
		{ID: 6, Kind: db.KindFact, State: db.StateFactConfirmed}, // targeted by archived guidance -> should be cold
		{ID: 7, Kind: db.KindGuidance, State: db.StateGuidanceArchived},
	}
	edges := []cgEdge{
		{From: 1, Rel: db.RelYields, To: 2},
		{From: 1, Rel: db.RelYields, To: 3},
		{From: 1, Rel: db.RelYields, To: 4},
		{From: 1, Rel: db.RelYields, To: 6},
		{From: 5, Rel: db.RelGuides, To: 4},
		{From: 7, Rel: db.RelGuides, To: 6},
	}
	g := newColdGraph(nodes, edges)
	hot := g.hotSet()

	for _, id := range []int64{2, 3, 4} {
		if !hot[id] {
			t.Fatalf("expected node #%d to remain hot, got cold", id)
		}
	}
	if hot[6] {
		t.Fatalf("expected node #6 (only archived guidance) to be cold, got hot")
	}
	if len(g.children[5]) != 0 || len(g.parents[4]) != 1 {
		t.Fatalf("guides edge must not pollute causal adjacency: children[5]=%v parents[4]=%v", g.children[5], g.parents[4])
	}
}
