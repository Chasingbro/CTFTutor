package agent

import (
	"encoding/json"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func makeScopedFact(id int64, state, chalKey, branchID string) *db.Node {
	p := map[string]any{"summary": "fact"}
	if chalKey != "" {
		p["challenge_key"] = chalKey
	}
	if branchID != "" {
		p["branch_id"] = branchID
	}
	raw, _ := json.Marshal(p)
	return &db.Node{ID: id, Kind: db.KindFact, State: state, Payload: raw}
}

func TestFactVisibleInScope_ChallengeSharedAndBranchIsolated(t *testing.T) {
	ts := &ToolSet{}
	ts.SetRaceScope("chal:c-06", "rg-1", "branch-a")

	// 1. Origin fact is always visible.
	if !ts.factVisibleInScope(makeScopedFact(1, "origin", "", "")) {
		t.Fatal("origin fact must be visible")
	}
	// 2. Confirmed fact in same challenge from sibling branch B is visible.
	if !ts.factVisibleInScope(makeScopedFact(2, db.StateFactConfirmed, "chal:c-06", "branch-b")) {
		t.Fatal("same-challenge confirmed fact from sibling branch must be shared")
	}
	// 3. Dismissed (dead-end) fact in same challenge from sibling branch B is visible.
	if !ts.factVisibleInScope(makeScopedFact(3, db.StateFactDismissed, "chal:c-06", "branch-b")) {
		t.Fatal("same-challenge dead-end fact from sibling branch must be shared")
	}
	// 4. Own branch hypothesis is visible.
	if !ts.factVisibleInScope(makeScopedFact(4, db.StateFactHypothesis, "chal:c-06", "branch-a")) {
		t.Fatal("own branch hypothesis must be visible")
	}
	// 5. Sibling branch hypothesis is ISOLATED.
	if ts.factVisibleInScope(makeScopedFact(5, db.StateFactHypothesis, "chal:c-06", "branch-b")) {
		t.Fatal("sibling branch hypothesis must be isolated")
	}
	// 6. Another challenge's confirmed fact is ISOLATED.
	if ts.factVisibleInScope(makeScopedFact(6, db.StateFactConfirmed, "chal:c-09", "branch-x")) {
		t.Fatal("other challenge fact must be isolated")
	}
	// 7. Unscoped ToolSet (planner/global) sees everything.
	global := &ToolSet{}
	if !global.factVisibleInScope(makeScopedFact(7, db.StateFactHypothesis, "chal:c-09", "branch-b")) {
		t.Fatal("unscoped ToolSet must see all facts")
	}
}
