package db

import (
	"testing"
)

// TestSearchPublishedKB_KindPriority 钉住排序：同一匹配下，technique/concept 这类
// 精编知识应排在 heuristic 原子（长尾）之前，避免大量原子稀释检索结果首屏。
func TestSearchPublishedKB_KindPriority(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	// 清理测试可能残留。
	_, _ = d.Exec(`DELETE FROM kb_nodes WHERE id IN ('zz-atom','zz-card','zz-concept')`)
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM kb_nodes WHERE id IN ('zz-atom','zz-card','zz-concept')`) })

	// 都命中关键词 zzprio，但 kind 不同；原子 id 字典序更靠前。
	mustUpsert := func(n KBNode) {
		if err := d.UpsertKBNode(n); err != nil {
			t.Fatalf("upsert %s: %v", n.ID, err)
		}
	}
	mustUpsert(KBNode{ID: "zz-atom", Name: "zzprio 原子", Category: "misc", Kind: "heuristic", Status: "published"})
	mustUpsert(KBNode{ID: "zz-card", Name: "zzprio 技法卡", Category: "misc", Kind: "technique", Status: "published"})
	mustUpsert(KBNode{ID: "zz-concept", Name: "zzprio 概念", Category: "misc", Kind: "concept", Status: "published"})

	res, err := d.SearchPublishedKB("", "zzprio", 10)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(res.Nodes) != 3 {
		t.Fatalf("expected 3 nodes, got %d", len(res.Nodes))
	}
	// 第一个不应是 heuristic 原子。
	if res.Nodes[0].ID == "zz-atom" {
		t.Fatalf("heuristic atom must not rank first; order=%v", ids(res.Nodes))
	}
	// technique 与 concept 应排在 heuristic 前。
	pos := map[string]int{}
	for i, n := range res.Nodes {
		pos[n.ID] = i
	}
	if pos["zz-atom"] < pos["zz-card"] || pos["zz-atom"] < pos["zz-concept"] {
		t.Fatalf("heuristic should rank after technique/concept; order=%v", ids(res.Nodes))
	}
}

func ids(nodes []SharedKBNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.ID
	}
	return out
}

// TestSearchPublishedKB_ExposesKind 检索结果要带上 kind，前端据此区分技法卡/原子。
func TestSearchPublishedKB_ExposesKind(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	_, _ = d.Exec(`DELETE FROM kb_nodes WHERE id IN ('zz-kind-card','zz-kind-atom')`)
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM kb_nodes WHERE id IN ('zz-kind-card','zz-kind-atom')`) })
	_ = d.UpsertKBNode(KBNode{ID: "zz-kind-card", Name: "zzkind 卡", Category: "web", Kind: "technique", Status: "published"})
	_ = d.UpsertKBNode(KBNode{ID: "zz-kind-atom", Name: "zzkind 原子", Category: "web", Kind: "heuristic", Status: "published"})

	res, err := d.SearchPublishedKB("", "zzkind", 10)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	got := map[string]string{}
	for _, n := range res.Nodes {
		got[n.ID] = n.Kind
	}
	if got["zz-kind-card"] != "technique" || got["zz-kind-atom"] != "heuristic" {
		t.Fatalf("kind not exposed: %+v", got)
	}
}
