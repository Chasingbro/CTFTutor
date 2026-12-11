package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// TestKBUsageAPI_Shape 验证统计接口：需登录；返回 total 与 nodes 数组，
// 且 nodes 按 calls 降序、包含未调用节点（calls=0）。
func TestKBUsageAPI_Shape(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)

	// 无 token → 401（spCall 用小写 token，走 requireAuth）。
	if code, _ := spCall(t, s, "", "GET", "/api/kb/usage", nil); code != 401 {
		t.Fatalf("no-token usage = %d, want 401", code)
	}

	_, tok := spOwner(t, s, "kbusage")
	_ = s.m.pg.UpsertKBNode(db.KBNode{ID: "zz-use-hot", Name: "热度节点", Category: "web", Kind: "technique", Status: "published"})
	_ = s.m.pg.UpsertKBNode(db.KBNode{ID: "zz-use-cold", Name: "冷门节点", Category: "misc", Kind: "concept", Status: "published"})
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM kb_node_usage WHERE node_id IN ('zz-use-hot','zz-use-cold')`)
		_, _ = s.m.pg.Exec(`DELETE FROM kb_nodes WHERE id IN ('zz-use-hot','zz-use-cold')`)
	})
	for i := 0; i < 2; i++ {
		if err := s.m.pg.InsertKBNodeUsage(&db.KBNodeUsage{NodeID: "zz-use-hot", Origin: "search_local_kb"}); err != nil {
			t.Fatalf("insert usage: %v", err)
		}
	}

	code, out := spCall(t, s, tok, "GET", "/api/kb/usage", nil)
	if code != 200 {
		t.Fatalf("usage = %d %v", code, out)
	}
	if _, ok := out["total"].(float64); !ok {
		t.Fatalf("missing total: %v", out)
	}
	nodes, ok := out["nodes"].([]any)
	if !ok || len(nodes) == 0 {
		t.Fatalf("missing nodes array: %v", out)
	}
	first := nodes[0].(map[string]any)
	if first["node_id"] != "zz-use-hot" {
		t.Fatalf("expected zz-use-hot first, got %v", first["node_id"])
	}
	if c, _ := first["calls"].(float64); c < 2 {
		t.Fatalf("hot calls = %v, want >=2", first["calls"])
	}
	// 冷门节点应以 calls=0 出现。
	found := false
	for _, n := range nodes {
		m := n.(map[string]any)
		if m["node_id"] == "zz-use-cold" {
			found = true
			if c, _ := m["calls"].(float64); c != 0 {
				t.Fatalf("cold calls = %v, want 0", m["calls"])
			}
		}
	}
	if !found {
		t.Fatalf("cold node missing from usage list (should appear with calls=0)")
	}
}
