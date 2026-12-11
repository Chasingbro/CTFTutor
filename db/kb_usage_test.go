package db

import "testing"

func TestInsertAndAggregateKBNodeUsage(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	// 用独立 id 前缀，避免污染。
	const a, b = "zz-usage-a", "zz-usage-b"
	_, _ = d.Exec(`DELETE FROM kb_node_usage WHERE node_id IN ($1,$2)`, a, b)
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM kb_node_usage WHERE node_id IN ($1,$2)`, a, b) })

	for i := 0; i < 3; i++ {
		if err := d.InsertKBNodeUsage(&KBNodeUsage{NodeID: a, TaskID: int64(i + 1), AgentKey: "worker", Origin: "search_local_kb"}); err != nil {
			t.Fatalf("insert a: %v", err)
		}
	}
	if err := d.InsertKBNodeUsage(&KBNodeUsage{NodeID: b, TaskID: 9, AgentKey: "planner", Origin: "mcp_kb_search"}); err != nil {
		t.Fatalf("insert b: %v", err)
	}

	stats, err := d.KBNodeUsageStats()
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	byID := map[string]KBNodeUsageStat{}
	for _, s := range stats {
		byID[s.NodeID] = s
	}
	if byID[a].Calls != 3 {
		t.Fatalf("node a calls = %d, want 3", byID[a].Calls)
	}
	if byID[b].Calls != 1 {
		t.Fatalf("node b calls = %d, want 1", byID[b].Calls)
	}
	// 降序：a 在 b 之前
	if stats[0].NodeID != a {
		t.Fatalf("stats not sorted desc: first=%s", stats[0].NodeID)
	}
}
