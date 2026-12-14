package db

import (
	"testing"
)

// 验证 RelContinues 边落盘、同 challenge_key 自动串联、ResolveNodeChallengeKey 继承与 HasOpenIntentForChallenge。
func TestIntelContinuationLineageAndQueries(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	expID, err := d.CreateExploration("continuation-test", "test goal")
	if err != nil {
		t.Fatalf("CreateExploration: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	es := d.Exploration(expID)

	// 1) 首轮意图（带 challenge_key）→ 写回一个不带 challenge_key 的 fact → 终态 exhausted。
	i1, err := es.AddIntentWithLineage(map[string]any{
		"summary":       "round 1 recon",
		"challenge_key": "chal:b-03",
	}, 5, nil, nil, "planner")
	if err != nil {
		t.Fatalf("AddIntentWithLineage i1: %v", err)
	}
	hasOpen, err := es.HasOpenIntentForChallenge("chal:b-03")
	if err != nil || !hasOpen {
		t.Fatalf("expected open intent for chal:b-03, got %v err=%v", hasOpen, err)
	}
	fact1, err := es.AddNode(KindFact, map[string]any{"summary": "found /admin/login.php"}, 5, StateFactConfirmed, "worker", nil)
	if err != nil {
		t.Fatalf("AddNode fact1: %v", err)
	}
	if err := es.Link(i1, RelYields, fact1); err != nil {
		t.Fatalf("Link yields: %v", err)
	}
	// ResolveNodeChallengeKey 应沿 yields 追溯出 i1 的 chal:b-03。
	if ck := es.ResolveNodeChallengeKey(fact1); ck != "chal:b-03" {
		t.Fatalf("ResolveNodeChallengeKey(fact1) = %q, want chal:b-03", ck)
	}
	// 置 i1 为 exhausted。
	if _, err := d.Exec(`UPDATE exploration_nodes SET state='exhausted' WHERE id=$1`, i1); err != nil {
		t.Fatal(err)
	}
	hasOpenAfter, err := es.HasOpenIntentForChallenge("chal:b-03")
	if err != nil || hasOpenAfter {
		t.Fatalf("expected no open intent after exhausted, got %v err=%v", hasOpenAfter, err)
	}

	// 2) 创建第二轮意图（同 challenge_key）→ 应自动生成 i1 --continues--> i2。
	i2, err := es.AddIntentWithLineage(map[string]any{
		"summary":            "round 2 continue",
		"challenge_key":      "chal:b-03",
		"continuation_depth": 1,
	}, 6, nil, []int64{fact1}, "worker")
	if err != nil {
		t.Fatalf("AddIntentWithLineage i2: %v", err)
	}
	edges, err := es.Edges(100)
	if err != nil {
		t.Fatal(err)
	}
	foundContinues := false
	for _, e := range edges {
		if e.From == i1 && e.Rel == RelContinues && e.To == i2 {
			foundContinues = true
		}
	}
	if !foundContinues {
		t.Fatalf("expected edge %d --continues--> %d, got edges=%+v", i1, i2, edges)
	}

	// 3) RecentChallengeIntents + IntentYieldedNodes 供接力 Worker 构建上下文。
	preds, err := es.RecentChallengeIntents("chal:b-03", i2, 3)
	if err != nil || len(preds) != 1 || preds[0].ID != i1 {
		t.Fatalf("RecentChallengeIntents = %+v err=%v", preds, err)
	}
	yielded, err := es.IntentYieldedNodes(i1, 6)
	if err != nil || len(yielded) != 1 || yielded[0].ID != fact1 {
		t.Fatalf("IntentYieldedNodes = %+v err=%v", yielded, err)
	}
}
