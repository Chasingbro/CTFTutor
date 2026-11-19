package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/coach"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	hintMaxRunes    = 1200
	hintMaxTokens   = 800
	hintCallTimeout = 30 * time.Second
)

// errHintRejected 标记「模型输出不可用」。只有这一类错误值得重试一次；
// provider / 网络故障重试只会让请求耗时翻倍，还会附上一句误导性的纠正语。
var errHintRejected = errors.New("hint rejected")

// hintOutputRules 是每次生成都追加的硬约束；教练人格与三档语义来自 coach 提示词本身。
const hintOutputRules = `
━━ 本次输出约束 ━━
1. 只输出一条中文提示正文，不解释自己在做什么，不复述题面。
2. 绝不输出 flag，也不输出任何形如 flag{...} / ctf{...} 的字符串。
3. 不给出可直接提交的完整答案；信息量严格服从给定档位。
4. 提示必须服务于给定 checkpoint；不要使用 Markdown 标题或代码块围栏。`

func hintModeInstruction(mode string) string {
	switch mode {
	case hintModeHintsOnly:
		return "当前子档 hints-only：只说下一小步，一句话，不问就不往下走。"
	case hintModeCompetition:
		return "当前子档 competition：直奔目标，无讲解；仅用于赛后复盘。"
	default:
		return "当前子档 teaching：讲方向、讲为什么，可以提问式引导。"
	}
}

// coachHintSystem 复用后台可覆盖的 coach 人格提示词，再叠加子档与级别约束。
func coachHintSystem(card db.ChallengeCard, level int) string {
	base := ""
	if agent.PromptOverride != nil {
		if v, ok := agent.PromptOverride("coach"); ok {
			base = strings.TrimSpace(v)
		}
	}
	if base == "" {
		base = agent.BuiltinPromptSeeds()["coach"]
	}
	return base + "\n\n" + hintModeInstruction(card.HintMode) + "\n" + hintLevelInstruction(level) + "\n" + hintOutputRules
}

func hintLevelInstruction(level int) string {
	switch level {
	case 1:
		return "只给方向：点出题型与观察入口，不点名具体漏洞或工具。"
	case 2:
		return "给技术点：点名漏洞类别或必须理解的概念，但不给命令。"
	case 3:
		return "给命令骨架：可以给出工具与参数形状，必须留占位让选手自己填。"
	default:
		return "给具体操作步骤，但最后一跳必须留白：不写最终 payload，不写 flag。"
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// pickHintCheckpoint 决定这条提示绑定哪个 checkpoint：显式指定优先，
// 否则第一条未通过，全部通过时退回第一条（复盘场景仍可出提示）。
func pickHintCheckpoint(cps []db.Checkpoint, latest map[string]bool, requested string) (db.Checkpoint, error) {
	if len(cps) == 0 {
		return db.Checkpoint{}, errors.New("本题没有 checkpoint，无法生成提示")
	}
	requested = strings.TrimSpace(requested)
	if requested != "" {
		for _, cp := range cps {
			if cp.ID == requested {
				return cp, nil
			}
		}
		return db.Checkpoint{}, fmt.Errorf("checkpoint %q 不存在", requested)
	}
	for _, cp := range cps {
		if !latest[cp.ID] {
			return cp, nil
		}
	}
	return cps[0], nil
}

// hintMentionsFlag 拒绝三类泄漏：通用 flag 形态、题目自定义 flag_regex、
// 已验证过的 flag 明文。
func hintMentionsFlag(text string, card db.ChallengeCard) bool {
	if reFlagLikeHint.MatchString(text) {
		return true
	}
	if card.VerifiedFlag != "" && strings.Contains(text, card.VerifiedFlag) {
		return true
	}
	if card.FlagRegex != "" {
		if re, err := regexp.Compile(card.FlagRegex); err == nil && re.MatchString(text) {
			return true
		}
	}
	return false
}

// cleanHintText 去掉围栏、限长并做泄漏校验。失败即整条丢弃，不做局部删改。
func cleanHintText(raw string, card db.ChallengeCard) (string, error) {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		lines := strings.Split(text, "\n")
		if len(lines) > 1 {
			lines = lines[1:]
			if last := strings.TrimSpace(lines[len(lines)-1]); strings.HasPrefix(last, "```") {
				lines = lines[:len(lines)-1]
			}
			text = strings.Join(lines, "\n")
		}
	}
	text = strings.TrimSpace(strings.Trim(text, "`"))
	if text == "" {
		return "", fmt.Errorf("%w: 模型返回了空提示", errHintRejected)
	}
	// 必须先查完整文本：截断可能把 flag 切成 `flag{abc`，此时通用正则（要求闭合）
	// 与全串包含都失配，半截 flag 会漏进提示。
	if hintMentionsFlag(text, card) {
		return "", fmt.Errorf("%w: 模型输出包含 flag，已拒绝", errHintRejected)
	}
	if len([]rune(text)) > hintMaxRunes {
		text = string([]rune(text)[:hintMaxRunes])
	}
	return text, nil
}

func formatActivityTrace(rows []db.TaskActivityRow, limit int) string {
	if limit <= 0 {
		limit = 20
	}
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	var b strings.Builder
	for _, row := range rows {
		if row.Kind != "tool_use" && row.Kind != "tool_result" {
			continue
		}
		mark := ""
		if row.IsError {
			mark = " [error]"
		}
		fmt.Fprintf(&b, "- #%d %s %s%s: %s\n", row.ID, row.Worker, row.Tool, mark, truncateRunes(row.Summary, 200))
	}
	return strings.TrimSpace(b.String())
}

func hintUserPrompt(task *Task, card db.ChallengeCard, cp db.Checkpoint, level int, gate HintGate, trace string, diag coach.Diagnosis) string {
	var b strings.Builder
	if strings.TrimSpace(task.Name) != "" {
		fmt.Fprintf(&b, "【题名】%s\n", task.Name)
	}
	b.WriteString("【题目】\n")
	b.WriteString(truncateRunes(task.Description, 1200))
	b.WriteString("\n\n【目标】\n")
	b.WriteString(task.Goal)
	if card.Category != "" || card.Difficulty != "" {
		fmt.Fprintf(&b, "\n\n【赛道/难度】%s / %s", card.Category, card.Difficulty)
	}
	if card.HintMode != "" {
		fmt.Fprintf(&b, "（子档 %s）", card.HintMode)
	}
	fmt.Fprintf(&b, "\n\n【本步 checkpoint】%s（%s）概念=%s", cp.ID, cp.Title, cp.Concept)
	fmt.Fprintf(&b, "\n\n【档位】L%d：%s", level, hintLevelInstruction(level))
	fmt.Fprintf(&b, "\n【预算】已用 %d / %d", gate.Used(), gate.Budget)
	if diag.Label != "" {
		fmt.Fprintf(&b, "\n\n【卡点诊断】%s：%s", diag.Label, diag.Advice)
	}
	if trace != "" {
		b.WriteString("\n\n【最近轨迹】\n")
		b.WriteString(trace)
	}
	fmt.Fprintf(&b, "\n\n请只输出这一条 L%d 提示正文。", level)
	return b.String()
}

func hintLLMStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if isTaskLLMChainExhausted(err) || strings.Contains(err.Error(), "no available fallback LLM provider") {
		return http.StatusServiceUnavailable
	}
	return http.StatusBadGateway
}

func shouldRetryHint(err error) bool {
	return err != nil && errors.Is(err, errHintRejected)
}

type generateHintReq struct {
	Level        int    `json:"level"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	ConfirmL4    bool   `json:"confirm_l4,omitempty"`
}

// POST /api/tasks/{id}/hints/generate — 由教练 agent 生成一条提示并经闸门释放。
// 权限与 requestHint 一致：能访问任务的学员也可请求（学员的提示入口），
// 正文只来自模型，不再由前端伪造。
func (s *Server) generateHint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	var req generateHintReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	unlock := s.hintLocks.lock(taskID)
	defer unlock()

	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 500, "读取题目元数据失败: "+err.Error())
		return
	}
	if mode != challengeModeCoach {
		writeErr(w, 409, "只有 coach 模式可以生成教练提示")
		return
	}
	if card.DispatchedAt == "" {
		writeErr(w, 409, "题目尚未派发，不能生成提示")
		return
	}
	if isTerminalStatus(task.lifecycleSnapshot().Status) {
		writeErr(w, 409, "任务已结束，不能再生成提示")
		return
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	latest, err := s.m.pg.LatestProbePass(taskID)
	if err != nil {
		writeErr(w, 500, "读取探针状态失败: "+err.Error())
		return
	}
	cp, err := pickHintCheckpoint(cps, latest, req.CheckpointID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	gate, err := s.hintGateForTask(task)
	if err != nil {
		writeErr(w, 500, "读取提示状态失败: "+err.Error())
		return
	}
	var gateErr *HintGateError
	if req.Level == 4 && req.ConfirmL4 {
		gateErr = gate.ConfirmL4()
	} else {
		gateErr = gate.Check(req.Level)
	}
	if gateErr != nil {
		writeJSON(w, gateErr.Status, map[string]any{
			"error": gateErr.Message, "missing": gateErr.Missing, "exhausted": gateErr.Exhausted,
		})
		return
	}

	rows, _ := s.m.pg.TaskActivity(task.ExpID, 400)
	trace := formatActivityTrace(rows, 20)
	diag := s.diagnoseTask(task)
	rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "coach"}
	prompt := hintUserPrompt(task, card, cp, req.Level, gate, trace, diag)

	ctx, cancel := context.WithTimeout(r.Context(), hintCallTimeout)
	defer cancel()
	sysPrompt := coachHintSystem(card, req.Level)
	call := func(sys string) (string, error) {
		msg, _, _, err := rt.Complete(ctx, llm.CompletionRequest{
			System:    []string{sys},
			Messages:  []llm.Message{llm.UserText(prompt)},
			MaxTokens: hintMaxTokens,
			Thinking:  "disabled",
		})
		if err != nil {
			return "", err
		}
		return cleanHintText(msg.Text(), card)
	}
	text, err := call(sysPrompt)
	if err != nil {
		// 只在「输出不合法」时重试一次；provider 故障直接报错，避免双倍耗时。
		if ctx.Err() == nil && shouldRetryHint(err) {
			text, err = call(sysPrompt + "\n上一次输出包含 flag 或不可用内容。这次绝对不要输出任何 flag 字符串。")
		}
	}
	if err != nil {
		log.Printf("[hint] task %s 生成失败: %v", task.ID, err)
		writeErr(w, hintLLMStatus(err), "生成提示失败: "+err.Error())
		return
	}

	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		writeErr(w, 503, "探索图不可用")
		return
	}
	payload := map[string]any{
		"text": text, "level": req.Level, "unlocks": []string{cp.ID}, "source": "coach_agent",
	}
	id, err := exp.AddNode(db.KindHint, payload, 0, "consumed", "coach", nil)
	if err != nil {
		writeErr(w, 500, "写入提示失败: "+err.Error())
		return
	}
	gate.Consumed = append(gate.Consumed, req.Level)
	if req.Level == 4 {
		gate.SawL4 = true
	}
	writeJSON(w, 201, map[string]any{
		"hint": hintHistoryItem{
			ID: id, Level: req.Level, Text: text, Unlocks: []string{cp.ID}, CreatedAt: time.Now().UTC(),
		},
		"gate": gate.summary(),
	})
}
