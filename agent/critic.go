package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// CriticEnabled 由 server 按设置注入；nil 表示关闭。
var CriticEnabled func() bool

// criticHooks 是一个有界的反向证伪钩子：连续 3 次执行失败后，注入一次
// 「最可能的前提错误 + 一条最小证伪实验」，并拦下紧接着的盲目重试一次。
// 它只改变执行节奏，不判定任何结论（flag / checkpoint 仍走 probe）。
const (
	criticFailureThreshold = 3   // 连续失败几次触发
	criticMaxTriggers      = 2   // 单次 run 内最多触发几次
	criticDossierSamples   = 3   // 证伪提示里最多引用几次失败样本
	criticOutputRunes      = 520 // 单条失败输出保留的最大字符数
	criticInputRunes       = 200 // 单条失败输入的保留上限（命令可能很长）
	criticAdvisorTimeout   = 20 * time.Second
	criticReminderPrefix   = "【Critic 反向证伪提醒】\n"
)

type criticSample struct {
	Tool   string
	Input  string
	Output string
}

type criticHooks struct {
	inner       harness.HookRunner
	advisor     func(ctx context.Context, dossier string) (string, error)
	emit        func(db.Activity)
	taskID      int64
	intentID    int64
	skillSearch func(query string) string // 实例级本地技能检索；nil = 不启用

	mu        sync.Mutex
	streak    int            // 当前连续失败次数
	samples   []criticSample // 最近 criticDossierSamples 次失败，用于组证伪提示
	pending   string         // 尚未送达的证伪提示
	critiques int            // 本次 run 已触发次数
}

// criticMonitoredTools 只有执行类工具计入连续失败。读类工具、写图类工具、
// 探针工具都不算——它们的失败不代表「同一个动作重试」。
var criticMonitoredTools = map[string]bool{"Bash": true, "Write": true, "Edit": true}

// criticFailureSignals 是结果文本里的失败特征。命中其一即视为该步失败，
// 因为很多 CLI 吞掉退出码、只把报错打在 stdout/stderr 里。
var criticFailureSignals = []string{
	"Traceback (most recent call last)",
	"Segmentation fault",
	"stack smashing detected",
	"Connection refused",
	"502 Bad Gateway",
	"Operation timed out",
	"EOFError",
	"BrokenPipeError",
}

// criticPivotTools 是「换方向」的工具：它们不可能是盲目重试，放行且不消耗提醒。
var criticPivotTools = map[string]bool{
	"record_fact":    true,
	"insert_assets":  true,
	"report_finding": true,
	"run_probe":      true,
	"graph_overview": true,
}

// criticFallbackReminder 在没有可用模型时使用：确定性文本，不猜测具体原因。
const criticFallbackReminder = `连续 3 次执行失败，先做反向证伪再继续：
1. 写下这些尝试共同依赖、但从未被证实的那一条前提（某端口开放 / 某参数可控 / 某目录存在 / 某响应代表成功）。
2. 用一条命令或一个请求判定该前提真假，输出必须有可区分的信号；不要重复上一次动作。
3. 若前提被否定，放弃当前路径，用 record_fact 写回「为何不可行」，再换方向。`

// criticSystemPrompt 让顾问只做证伪分析，禁止鼓励与过程复述。
const criticSystemPrompt = `你给一个刚连续失败 3 次的 CTF 解题执行者做反向证伪。不要鼓励、不要复述过程、不要给通用建议。
只回答三件事，各一行：
(a) 最可能的前提错误：这些尝试共同依赖、却从未被证实的那条假设。
(b) 一条最小证伪实验：一个命令或一个请求即可判定 (a) 真假，输出必须有可区分的信号。
(c) 是否放弃当前路径：保留 / 放弃，并给出判据（出现什么信号就换路）。
不超过 200 字。`

// newCriticHooks 组装一个有界 critic。prov 为 nil（未配置模型）时用确定性提醒兜底；
// taskID / intentID 只用于在证伪提示里标明上下文。skillSearch 是实例级本地技能
// 检索（nil = 不启用），不再依赖包级全局变量，避免多实例互相覆盖。
func newCriticHooks(inner harness.HookRunner, prov llm.Provider, emit func(db.Activity), taskID, intentID int64, skillSearch func(string) string) *criticHooks {
	return &criticHooks{
		inner:       inner,
		advisor:     criticAdvisor(prov),
		emit:        emit,
		taskID:      taskID,
		intentID:    intentID,
		skillSearch: skillSearch,
	}
}

// criticAdvisor 把 provider 包成一个只取文本的顾问；prov 为 nil 返回 nil，
// 由 criticHooks.advise 回落到确定性提醒。
func criticAdvisor(prov llm.Provider) func(ctx context.Context, dossier string) (string, error) {
	if prov == nil {
		return nil
	}
	zero := 0.0
	return func(ctx context.Context, dossier string) (string, error) {
		msg, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
			System:      []string{criticSystemPrompt},
			Messages:    []llm.Message{llm.UserText(dossier)},
			MaxTokens:   700,
			Temperature: &zero,
			Thinking:    "disabled",
		})
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(msg.Text()), nil
	}
}

// PreToolUse 先交给内层钩子；内层放行后，若存在待送达的证伪提示且本次不是换向工具，
// 消耗该提示并拦下一次调用，避免在提示没被读到时直接重跑同一动作。
func (c *criticHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	var updated []byte
	if c.inner != nil {
		block, msg, up := c.inner.PreToolUse(ctx, name, input)
		if block {
			return block, msg, up
		}
		updated = up
	}
	if criticPivotTools[name] {
		return false, "", updated
	}
	c.mu.Lock()
	reminder := c.pending
	c.pending = ""
	c.mu.Unlock()
	if reminder == "" {
		return false, "", updated
	}
	return true, criticReminderPrefix + reminder, updated
}

// PostToolUse 先交给内层钩子，再更新连续失败状态。
func (c *criticHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if c.inner != nil {
		c.inner.PostToolUse(ctx, name, input, result, isErr)
	}
	if criticProgressTool(name, isErr) {
		c.resetStreak()
		return
	}
	if !criticFailure(name, result, isErr) {
		// 执行类工具成功一次即打断连败：阈值语义是「连续」失败，
		// 不是整个 run 内累计失败次数。
		if criticMonitoredTools[name] {
			c.resetStreak()
		}
		return
	}
	c.recordFailure(ctx, name, input, result)
}

// Stop 先交给内层钩子；内层不终止时，若还有未送达的证伪提示，用 blockingError
// 注入一次而不是让 agent 直接收工。
func (c *criticHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	var prevent bool
	var blocking []string
	var msg string
	if c.inner != nil {
		prevent, blocking, msg = c.inner.Stop(ctx, messages)
	}
	if prevent {
		return true, blocking, msg
	}
	c.mu.Lock()
	reminder := c.pending
	c.pending = ""
	c.mu.Unlock()
	if reminder == "" {
		return false, blocking, msg
	}
	return false, []string{criticReminderPrefix + reminder}, ""
}

// criticFailure 判断一次工具调用是否算失败：执行类工具的错误，或结果文本里
// 出现明确的失败特征（很多命令吞退出码，只打日志）。
func criticFailure(name string, result []byte, isErr bool) bool {
	if !criticMonitoredTools[name] {
		return false
	}
	if isErr {
		return true
	}
	s := string(result)
	for _, sig := range criticFailureSignals {
		if strings.Contains(s, sig) {
			return true
		}
	}
	return false
}

// criticProgressTool 判断这次调用是否算「有进展」：写回图或探针成功，说明
// 执行者已经换了方向，连续失败清零。
func criticProgressTool(name string, isErr bool) bool {
	if isErr {
		return false
	}
	switch name {
	case "record_fact", "insert_assets", "report_finding", "run_probe":
		return true
	}
	return false
}

func (c *criticHooks) resetStreak() {
	c.mu.Lock()
	c.streak, c.samples = 0, nil
	c.mu.Unlock()
}

// recordFailure 记录一次失败；凑满阈值且未超上限时触发一次证伪提示。
// 顾问调用（可能有最多 20s 网络等待）在锁外执行。
func (c *criticHooks) recordFailure(ctx context.Context, name string, input, result []byte) {
	c.mu.Lock()
	c.streak++
	c.samples = append(c.samples, criticSample{
		Tool:   name,
		Input:  criticTruncate(string(input), criticInputRunes),
		Output: criticTruncate(string(result), criticOutputRunes),
	})
	if len(c.samples) > criticDossierSamples {
		c.samples = c.samples[len(c.samples)-criticDossierSamples:]
	}
	if c.streak < criticFailureThreshold || c.critiques >= criticMaxTriggers {
		c.mu.Unlock()
		return
	}
	// 本次连败到此为止：下一次触发要重新凑满阈值，
	// 且不能把上一轮的失败样本混进新的证伪提示。
	c.streak = 0
	dossier := c.dossierLocked()
	samples := append([]criticSample(nil), c.samples...)
	c.samples = nil
	c.mu.Unlock()

	text := c.advise(ctx, dossier)
	if extra := c.skillHintsForSamples(samples); extra != "" {
		text += "\n\n" + extra
	}

	c.mu.Lock()
	c.critiques++
	n := c.critiques
	c.pending = text
	c.mu.Unlock()

	if c.emit != nil {
		c.emit(db.Activity{
			Worker:  "critic",
			Kind:    "critic",
			Summary: fmt.Sprintf("Critic 触发第 %d 次反向证伪", n),
			Detail:  text,
		})
	}
}

// advise 调顾问模型；无模型、超时、报错或空回复时回落到确定性提醒。
func (c *criticHooks) advise(ctx context.Context, dossier string) string {
	if c.advisor == nil {
		return criticFallbackReminder
	}
	actx, cancel := context.WithTimeout(ctx, criticAdvisorTimeout)
	defer cancel()
	text, err := c.advisor(actx, dossier)
	if err != nil || strings.TrimSpace(text) == "" {
		return criticFallbackReminder
	}
	return strings.TrimSpace(text)
}

// dossierLocked 把最近几次失败样本拼成顾问输入；调用方须持锁。
func (c *criticHooks) dossierLocked() string {
	var b strings.Builder
	fmt.Fprintf(&b, "任务 #%d / 意图 #%d：同一执行者连续 %d 次执行失败。", c.taskID, c.intentID, criticFailureThreshold)
	fmt.Fprintf(&b, "以下是最近 %d 次失败的工具调用：\n", len(c.samples))
	for i, s := range c.samples {
		fmt.Fprintf(&b, "\n[%d] 工具 %s\n输入：%s\n输出：%s\n", i+1, s.Tool, s.Input, s.Output)
	}
	return b.String()
}

// criticTruncate 按字符（rune）截断，避免把多字节字符切成半个。
func criticTruncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}

// criticSkillHintMaxRunes 限制拼入的 skills 片段总长，避免撑大证伪提醒。
const criticSkillHintMaxRunes = 600

// criticSkillQuery 从最近失败样本拼出用于 skills 检索的关键词：
// 取最后 1-2 条的工具输出最前面一段；没有样本或全空返回空串。
func criticSkillQuery(samples []criticSample) string {
	if len(samples) == 0 {
		return ""
	}
	start := 0
	if len(samples) > 2 {
		start = len(samples) - 2
	}
	var b strings.Builder
	for _, s := range samples[start:] {
		out := strings.TrimSpace(s.Output)
		if out == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(criticTruncate(out, 200))
	}
	return b.String()
}

// skillHintsForSamples 用失败样本拼 query 调本实例注入的技能检索；
// 未注入、无 query 或无命中时返回空串（保持原 critic 行为）。
func (c *criticHooks) skillHintsForSamples(samples []criticSample) string {
	if c.skillSearch == nil {
		return ""
	}
	q := criticSkillQuery(samples)
	if q == "" {
		return ""
	}
	extra := strings.TrimSpace(c.skillSearch(q))
	if extra == "" {
		return ""
	}
	return criticTruncate(extra, criticSkillHintMaxRunes)
}
