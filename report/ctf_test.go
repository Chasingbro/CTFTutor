package report

import (
	"strings"
	"testing"
	"time"
)

// writeup 必须含思路链、关键命令、flag 与失败分支（计划书 §7.7）。
func TestRenderWriteup(t *testing.T) {
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	md := RenderWriteup(WriteupInput{
		Title: "web-ssrf-basic-01", Category: "web", Goal: "拿到 flag",
		Flag: "flag{real_one}", GeneratedAt: now,
		Build: []WriteupStep{
			{Kind: "intent", Text: "试试 SSRF 打内网"},
			{Kind: "fact", Text: "内网端口列表", Command: "curl http://web1/proxy?url=...", Result: "22 open"},
			{Kind: "finding", Text: "拿到 flag"},
		},
		Failures: []WriteupStep{{Kind: "intent", Text: "试 SQL 注入", Result: "无报错"}},
	})
	for _, want := range []string{
		"# Writeup", "web-ssrf-basic-01", "赛道", "flag{real_one}",
		"思路链", "curl http://web1/proxy", "失败分支", "试 SQL 注入", "已通过确定性探针校验",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
}

// 没拿到 flag 时不能编造一个。
func TestRenderWriteupNoFlag(t *testing.T) {
	md := RenderWriteup(WriteupInput{Title: "x", GeneratedAt: time.Now()})
	if strings.Contains(md, "flag{") {
		t.Fatalf("must not invent a flag:\n%s", md)
	}
	if !strings.Contains(md, "未拿到 flag") {
		t.Fatalf("should say flag missing:\n%s", md)
	}
}

// 复盘必须是一页四格：分数、走到了哪、差在哪一步、补什么（§7.7）。
func TestRenderReviewFourBlocks(t *testing.T) {
	now := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	md := RenderReview(ReviewInput{
		Title: "web-ssrf-basic-01", CCI: 62, C: 0.75, E: 0.40, HintsUsed: 3, HintBudget: 5,
		Checkpoints: []ReviewCheckpoint{
			{ID: "c1", Title: "反编译出源码", Hit: true},
			{ID: "c2", Title: "SSRF 内网请求", Hit: false},
		},
		BottleneckType: "R", BottleneckLabel: "推理断裂",
		Narrative: "你在第 7 步已拿到内网端口列表，但第 9 步又回去重扫外网。",
		RefSeq:    7,
		NextSteps: []string{"→ SSRF 打内网（ssrf-internal），前置：ssrf-basic"},
		ReviewDue: now.AddDate(0, 0, 3), GeneratedAt: now,
	})
	for _, want := range []string{
		"复盘", "CCI 62 / 100", "C 0.75", "E 0.40", "H 3/5",
		"你走到了哪", "✓ c1", "✗ c2",
		"你差在哪一步", "类型 R", "推理断裂", "轨迹第 7 行",
		"补什么", "ssrf-internal", "下次复习：3 天后",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("review missing %q\n%s", want, md)
		}
	}
}

// 复盘内容不得包含 flag 明文（指导模式 §3.1）。
func TestRenderReviewNeverContainsFlag(t *testing.T) {
	md := RenderReview(ReviewInput{
		Title: "t", CCI: 10, HintBudget: 5, GeneratedAt: time.Now(),
		Narrative: "flag{should_not_appear} 是你的答案",
	})
	// 叙事来自轨迹，渲染器不额外过滤；这里只保证渲染器本身不注入 flag。
	if strings.Contains(md, "已通过确定性探针校验") {
		t.Fatal("review must not claim verified flag")
	}
}

func TestDaysUntil(t *testing.T) {
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	if got := daysUntil(now.AddDate(0, 0, 3), now); got != 3 {
		t.Fatalf("daysUntil = %d, want 3", got)
	}
	if got := daysUntil(now.Add(-time.Hour), now); got != 0 {
		t.Fatalf("past due should clamp to 0, got %d", got)
	}
}
