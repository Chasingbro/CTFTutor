package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillHintProvider_RetrievalDedupAndCap(t *testing.T) {
	dir := t.TempDir()
	webDir := filepath.Join(dir, "ctf-web")
	cryptoDir := filepath.Join(dir, "ctf-crypto")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cryptoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	webMD := `---
name: ctf-web
---
# Web Playbook

## SSTI 模板注入排查
当服务端使用 Jinja2 或 Twig 渲染用户输入时，优先测试 {{7*7}} 并检查 __class__.__mro__ 链绕过黑名单过滤。

## JWT 鉴权绕过
检查 alg=none、弱密钥爆破以及 kid 目录穿越读取本地文件作为 HMAC 签名密钥。

## 源码与备份泄露
探测 .git/HEAD、www.zip、backup.tar.gz、2048.js 注释与前端打包 sourcemap 定位隐藏接口。
`
	cryptoMD := `
## RSA 小指数与共模攻击
当公开指数 e=3 且明文较短时直接开立方根；若同一明文使用相同模数 N 不同 e 加密则使用扩展欧几里得还原。
`
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(webMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cryptoDir, "SKILL.md"), []byte(cryptoMD), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewSkillHintProvider(dir, WithMaxReflections(2), WithTopK(1))
	if p.ChunkCount() != 4 {
		t.Fatalf("expected 4 chunks, got %d", p.ChunkCount())
	}

	// 1. Web SSTI 查询应优先命中 SSTI 片段
	m1, hint1, err := p.SuggestForBranch(context.Background(), "b1", StrategyWeb, "页面疑似 Jinja2 模板渲染，尝试 SSTI 但被过滤")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(m1) != 1 || !strings.Contains(m1[0].Heading, "SSTI") || !strings.Contains(hint1, "Jinja2") {
		t.Fatalf("expected SSTI hint, got matches=%+v hint=%q", m1, hint1)
	}

	// 2. 同一分支再次查询相同关键词，应自动去重，不重复返回 SSTI 片段
	m2, _, err := p.SuggestForBranch(context.Background(), "b1", StrategyWeb, "Jinja2 SSTI 还是不行，看看 JWT 或备份泄露")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(m2) != 1 || m2[0].ChunkID == m1[0].ChunkID {
		t.Fatalf("expected deduplicated second hint, got %+v", m2)
	}

	// 3. 达到 MaxReflections=2 上限后应返回空结果
	m3, hint3, err := p.SuggestForBranch(context.Background(), "b1", StrategyWeb, "还有别的思路吗")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(m3) != 0 || hint3 != "" {
		t.Fatalf("expected empty hint after cap, got matches=%+v hint=%q", m3, hint3)
	}

	// 4. Crypto 赛道查询应命中 RSA
	mc, hintC, err := p.SuggestForBranch(context.Background(), "b2", StrategyCrypto, "RSA e=3 共模攻击")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(mc) != 1 || mc[0].SkillName != "ctf-crypto" || !strings.Contains(hintC, "RSA") {
		t.Fatalf("expected crypto RSA hint, got %+v", mc)
	}
}

func TestSearchTree_SnapshotDeadEndBacktrackAndCap(t *testing.T) {
	tree := NewSearchTree(2)

	root := tree.SaveCheckpoint("b1", "", 0, 1.0, "初始题面", []string{"init"})
	n1 := tree.SaveCheckpoint("b1", root, 1, 2.0, "发现 /api/score 接口", []string{"init", "api"})
	n2 := tree.SaveCheckpoint("b1", n1, 2, 1.5, "尝试直接伪造分数被拒", []string{"init", "api", "fake_score"})

	tree.MarkDeadEnd(n2, "直接伪造 score 返回 403")

	// 第一次回溯应选中最高分未死胡同节点 n1，并携带父节点记录的 TriedPaths
	target1, ok := tree.SelectBacktrackTarget("b1")
	if !ok {
		t.Fatal("expected backtrack target")
	}
	if target1.ID != n1 {
		t.Fatalf("expected target %s, got %s", n1, target1.ID)
	}
	if len(target1.TriedPaths) != 1 || !strings.Contains(target1.TriedPaths[0], "403") {
		t.Fatalf("expected tried path recorded on parent, got %+v", target1.TriedPaths)
	}

	// 第二次回溯仍在上限内
	target2, ok := tree.SelectBacktrackTarget("b1")
	if !ok || target2 == nil {
		t.Fatal("expected second backtrack target within cap")
	}

	// 第三次回溯超出 MaxBacktracks=2 上限，应被阻止防死循环
	if target3, ok := tree.SelectBacktrackTarget("b1"); ok || target3 != nil {
		t.Fatalf("expected backtrack cap to stop 3rd backtrack, got %+v", target3)
	}

	snaps, bts := tree.BranchStats("b1")
	if snaps != 3 || bts != 2 {
		t.Fatalf("unexpected branch stats: snaps=%d backtracks=%d", snaps, bts)
	}

	// Restore 不存在的节点应报错
	if err := tree.Restore(context.Background(), "snap-nonexistent"); err == nil {
		t.Fatal("expected error restoring nonexistent snapshot")
	}

	views := tree.TreeViews()
	if len(views) != 3 {
		t.Fatalf("expected 3 tree views, got %d", len(views))
	}
}

func TestBudgetGovernor_RefreshWindow(t *testing.T) {
	policy := BudgetPolicy{
		MaxTokens:            10000,
		MaxToolCalls:         5,
		MaxConsecutiveStalls: 3,
		TokensAvailable:      true,
	}
	gov := NewBudgetGovernor(policy, nil, nil)
	gov.RecordTokens(1200)
	gov.RecordToolCall()
	gov.RecordToolCall()
	gov.RecordNoProgress()

	before := gov.Snapshot()
	if before.ToolCalls != 2 || before.ConsecutiveStalls != 1 || before.WindowRefreshCount != 0 {
		t.Fatalf("unexpected state before refresh: %+v", before)
	}

	after := gov.RefreshWindow()
	if after.ToolCalls != 0 || after.ConsecutiveStalls != 0 || after.WindowRefreshCount != 1 {
		t.Fatalf("RefreshWindow did not reset tools/stalls/count: %+v", after)
	}
	if after.TokensUsed != 1200 {
		t.Fatalf("RefreshWindow should preserve cumulative tokens, got %d", after.TokensUsed)
	}
}
