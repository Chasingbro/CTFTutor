// Package report 的 CTF 部分：按 tasks.mode 分支输出 writeup 或复盘报告
// （计划书 §7.7）。两个渲染器都是纯函数，输入显式传入，便于单测与可复算。
package report

import (
	"fmt"
	"strings"
	"time"
)

// WriteupInput 是解题模式 writeup 的全部素材。
type WriteupInput struct {
	Title       string
	Category    string
	Goal        string
	Flag        string // 已通过探针校验的 flag；空表示未拿到
	Build       []WriteupStep
	Failures    []WriteupStep
	GeneratedAt time.Time
}

// WriteupStep 是思路链上的一步：intent → fact → finding 的投影。
type WriteupStep struct {
	Kind    string `json:"kind"` // intent / fact / finding
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
	Result  string `json:"result,omitempty"`
}

// RenderWriteup 生成解题模式的 writeup：思路链 + 关键命令 + flag + 失败分支。
func RenderWriteup(in WriteupInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Writeup — %s\n\n", nz(in.Title, "未命名题目"))
	if in.Category != "" {
		fmt.Fprintf(&b, "- **赛道**：%s\n", in.Category)
	}
	fmt.Fprintf(&b, "- **目标**：%s\n", nz(in.Goal, "（未指定）"))
	fmt.Fprintf(&b, "- **生成时间**：%s\n\n", stamp(in.GeneratedAt))

	fmt.Fprintf(&b, "## 结果\n\n")
	if in.Flag != "" {
		fmt.Fprintf(&b, "**flag**：`%s`（已通过确定性探针校验）\n\n", in.Flag)
	} else {
		fmt.Fprintf(&b, "本题未拿到 flag。以下记录已确认的进展与失败分支。\n\n")
	}

	fmt.Fprintf(&b, "## 思路链\n\n")
	if len(in.Build) == 0 {
		fmt.Fprintf(&b, "_（无记录）_\n\n")
	}
	for i, step := range in.Build {
		fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, kindLabel(step.Kind), step.Text)
		if step.Command != "" {
			fmt.Fprintf(&b, "   ```\n   %s\n   ```\n", strings.TrimSpace(step.Command))
		}
		if step.Result != "" {
			fmt.Fprintf(&b, "   → %s\n", strings.TrimSpace(step.Result))
		}
	}

	fmt.Fprintf(&b, "\n## 失败分支\n\n")
	if len(in.Failures) == 0 {
		fmt.Fprintf(&b, "_（未记录失败分支）_\n")
	}
	for _, step := range in.Failures {
		fmt.Fprintf(&b, "- [%s] %s", kindLabel(step.Kind), step.Text)
		if step.Result != "" {
			fmt.Fprintf(&b, " → %s", strings.TrimSpace(step.Result))
		}
		fmt.Fprintf(&b, "\n")
	}
	return b.String()
}

func kindLabel(kind string) string {
	switch kind {
	case "intent":
		return "思路"
	case "fact":
		return "事实"
	case "finding":
		return "突破"
	}
	return kind
}

// ReviewInput 是指导模式复盘报告的全部素材（一页四格）。
type ReviewInput struct {
	Title       string
	CCI         float64
	C           float64
	E           float64
	HintsUsed   int
	HintBudget  int
	Checkpoints []ReviewCheckpoint
	// BottleneckLabel / Evidence 来自 coach.Classify。
	BottleneckLabel string
	BottleneckType  string
	Narrative       string
	// RefSeq 是引用的轨迹行号（activity.id）。
	RefSeq      int64
	NextSteps   []string
	ReviewDue   time.Time
	GeneratedAt time.Time
}

// ReviewCheckpoint 是复盘里的一个 checkpoint 命中状态。
type ReviewCheckpoint struct {
	ID    string
	Title string
	Hit   bool
}

// RenderReview 生成严格一页四格的复盘报告（计划书 §7.7）。十页分析没人会
// 看第二遍，所以这里只保留四个小块。
func RenderReview(in ReviewInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s · 复盘\n\n", nz(in.Title, "未命名题目"))

	// 格 1：分数
	fmt.Fprintf(&b, "**CCI %.0f / 100**（C %.2f · E %.2f · H %d/%d）\n\n",
		in.CCI, in.C, in.E, in.HintsUsed, in.HintBudget)

	// 格 2：走到了哪
	fmt.Fprintf(&b, "**你走到了哪**\n\n")
	if len(in.Checkpoints) == 0 {
		fmt.Fprintf(&b, "  _（本题没有定义 checkpoint）_\n")
	}
	for _, cp := range in.Checkpoints {
		mark := "✗"
		if cp.Hit {
			mark = "✓"
		}
		fmt.Fprintf(&b, "  %s %s %s\n", mark, cp.ID, cp.Title)
	}

	// 格 3：差在哪一步
	fmt.Fprintf(&b, "\n**你差在哪一步**（类型 %s · %s）\n\n", nz(in.BottleneckType, "?"), nz(in.BottleneckLabel, "待复核"))
	if in.Narrative != "" {
		fmt.Fprintf(&b, "  %s\n", in.Narrative)
	}
	// 依据必须始终可见：seq=0 表示「尚无工具调用」，同样写出来，
	// 否则「你差在哪一步」会变成一块空白（§7.5 要求能引用行号）。
	fmt.Fprintf(&b, "  依据：轨迹第 %d 行\n", in.RefSeq)

	// 格 4：补什么
	fmt.Fprintf(&b, "\n**补什么**\n\n")
	if len(in.NextSteps) == 0 {
		fmt.Fprintf(&b, "  _（暂无建议）_\n")
	}
	for _, s := range in.NextSteps {
		fmt.Fprintf(&b, "  → %s\n", s)
	}
	if !in.ReviewDue.IsZero() {
		days := daysUntil(in.ReviewDue, in.GeneratedAt)
		if days <= 0 {
			fmt.Fprintf(&b, "\n**下次复习：今天**\n")
		} else {
			fmt.Fprintf(&b, "\n**下次复习：%d 天后**\n", days)
		}
	}
	return b.String()
}

func daysUntil(due, now time.Time) int {
	if due.IsZero() {
		return 0
	}
	if now.IsZero() {
		now = time.Now()
	}
	d := int(due.Sub(now).Hours() / 24)
	if d < 0 {
		return 0
	}
	return d
}

func stamp(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.Format("2006-01-02 15:04:05")
}
