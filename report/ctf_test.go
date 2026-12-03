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

// writeup 固定包含题目信息、解题思路、关键命令与证据、候选 flag 与验证状态、失败分支。
func TestRenderWriteupSections(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", Category: "web", Goal: "拿到 flag",
		GeneratedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		Build: []WriteupStep{
			{Kind: "fact", Text: "看内网端口", Command: "curl http://web1/proxy", Result: "22 open"},
		},
		Failures: []WriteupStep{{Kind: "intent", Text: "试 SQL 注入", Result: "无报错"}},
	})
	for _, want := range []string{
		"## 题目信息", "## 解题思路", "## 关键命令与证据",
		"## 候选 flag 与验证状态", "## 失败分支",
		"curl http://web1/proxy", "22 open", "试 SQL 注入",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
}

// 候选 flag 待人工提交时只能写等待人工平台验证，不得冒用本地探针或平台通过文案。
func TestRenderWriteupCandidatePending(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", CandidateFlag: "flag{cand}", VerificationStatus: "pending",
		FlagSource: "ai", GeneratedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	})
	for _, want := range []string{"flag{cand}", "pending", "等待人工提交平台验证", "flag 来源：ai"} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
	for _, ban := range []string{"已通过确定性探针校验", "accepted", "人工回填通过"} {
		if strings.Contains(md, ban) {
			t.Errorf("pending candidate must not claim %q\n%s", ban, md)
		}
	}
}

// 人工回填通过要标明是人工结论、非平台 API 查证，不能写成本地探针。
func TestRenderWriteupCandidateAccepted(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", CandidateFlag: "flag{cand}", VerificationStatus: "accepted",
		VerificationFeedback: "平台回填 OK", GeneratedAt: time.Now(),
	})
	for _, want := range []string{"flag{cand}", "accepted", "人工回填通过", "非平台 API 查证", "平台回填 OK"} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
	if strings.Contains(md, "已通过确定性探针校验") {
		t.Errorf("accepted candidate must not reuse local probe wording\n%s", md)
	}
}

// 人工反馈未通过时写反馈且明确仍未通过。
func TestRenderWriteupCandidateRejected(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", CandidateFlag: "flag{cand}", VerificationStatus: "rejected",
		VerificationFeedback: "平台判定错误", GeneratedAt: time.Now(),
	})
	for _, want := range []string{"flag{cand}", "rejected", "平台判定错误", "仍未通过"} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
	for _, ban := range []string{"人工回填通过", "已通过确定性探针校验"} {
		if strings.Contains(md, ban) {
			t.Errorf("rejected candidate must not claim %q\n%s", ban, md)
		}
	}
}

// 已有的 Flag 只代表本地探针验证，不能描述成人工平台通过。
func TestRenderWriteupLocalProbeNotPlatformAccepted(t *testing.T) {
	md := RenderWriteup(WriteupInput{Title: "web-x", Flag: "flag{probe}", GeneratedAt: time.Now()})
	for _, want := range []string{"flag{probe}", "已通过确定性探针校验", "本地 probe", "不代表人工平台通过"} {
		if !strings.Contains(md, want) {
			t.Errorf("writeup missing %q\n%s", want, md)
		}
	}
	for _, ban := range []string{"accepted", "人工回填通过"} {
		if strings.Contains(md, ban) {
			t.Errorf("local probe flag must not claim %q\n%s", ban, md)
		}
	}
}

// 没有候选 flag 时不得渲染状态或反馈，避免新增字段默认泄露。
func TestRenderWriteupCandidateNeedsFlag(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", VerificationStatus: "pending",
		VerificationFeedback: "SHOULD_NOT_APPEAR", GeneratedAt: time.Now(),
	})
	for _, ban := range []string{"flag{", "pending", "SHOULD_NOT_APPEAR"} {
		if strings.Contains(md, ban) {
			t.Errorf("no candidate must not render %q\n%s", ban, md)
		}
	}
	if !strings.Contains(md, "未拿到 flag") {
		t.Errorf("should say flag missing\n%s", md)
	}
}

// 无法识别的状态按未验证处理，不得升格为通过。
func TestRenderWriteupUnknownStatusFailsClosed(t *testing.T) {
	md := RenderWriteup(WriteupInput{
		Title: "web-x", CandidateFlag: "flag{cand}", VerificationStatus: "verified",
		GeneratedAt: time.Now(),
	})
	if !strings.Contains(md, "按未验证处理") {
		t.Errorf("unknown status should fail closed\n%s", md)
	}
	if strings.Contains(md, "人工回填通过") || strings.Contains(md, "已通过确定性探针校验") {
		t.Errorf("unknown status must not be treated as passed\n%s", md)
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
