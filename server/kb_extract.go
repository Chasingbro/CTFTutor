package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	kbPromptVersion  = "kb-extract-v2"
	kbExtractTimeout = 5 * time.Minute
	kbPassAMaxTokens = 10000
	kbPassBMaxTokens = 8000
	kbTraceCapPassA  = 90_000
	kbTraceCapPassB  = 45_000
	kbMaxSteps       = 20
	kbMinSteps       = 3
	kbMaxNodes       = 12
	kbMaxPredictions = 3
	kbMaxStepConcept = 6

	kbCommandMaxRunes = 4000
	kbLogMaxRunes     = 12000

	// writeup 字段长度上限：提取截断与发布闸门共用同一组常量，
	// 避免「写入按 n 截断、校验判 > n」的错位把整包卡死在超限一步上。
	kbGoalMaxRunes             = 600
	kbDecisionMaxRunes         = 800
	kbLogLineMaxRunes          = 300
	kbLogMeaningMaxRunes       = 500
	kbReportGoalMaxRunes       = 600
	kbReportConclusionMaxRunes = 600
	kbReportItemMaxRunes       = 300
)

// errKBInvalidOutput 标记「模型输出不可用（JSON/校验失败）」。只有这一类错误
// 值得带错误说明重试一次；provider 故障直接失败，避免双倍耗时。
var errKBInvalidOutput = errors.New("kb extraction output invalid")

// ── 模型输出结构 ────────────────────────────────────────────────

type kbStepDraft struct {
	StepNo            int               `json:"step_no"`
	Title             string            `json:"title"`
	Goal              string            `json:"goal"`
	Observation       string            `json:"observation"`
	Hypothesis        string            `json:"hypothesis"`
	Action            string            `json:"action"`
	Result            string            `json:"result"`
	CommandActivityID int64             `json:"command_activity_id"`
	LogActivityID     int64             `json:"log_activity_id"`
	LogFindings       []db.KBLogFinding `json:"log_findings"`
	Decision          string            `json:"decision"`
	Tool              string            `json:"tool"`
	ActivityIDs       []int64           `json:"activity_ids"`
	IsKeyStep         bool              `json:"is_key_step"`
	Folded            bool              `json:"folded"`
}

type kbPassA struct {
	Title   string          `json:"title"`
	Summary string          `json:"summary"`
	Report  db.KBPackReport `json:"report"`
	Steps   []kbStepDraft   `json:"steps"`
}

type kbNodeDraft struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	Category    string          `json:"category"`
	Aliases     []string        `json:"aliases"`
	Role        string          `json:"role"`
	StepNos     []int           `json:"step_nos"`
	ActivityIDs []int64         `json:"activity_ids"`
	Teaching    json.RawMessage `json:"teaching"`
}

type kbEdgeDraft struct {
	Src         string  `json:"src"`
	Dst         string  `json:"dst"`
	Kind        string  `json:"kind"`
	ActivityIDs []int64 `json:"activity_ids"`
	Reason      string  `json:"reason"`
}

type kbStepMetaDraft struct {
	StepNo           int      `json:"step_no"`
	ConceptIDs       []string `json:"concept_ids"`
	ToolNodeID       string   `json:"tool_node_id"`
	PredictionPrompt string   `json:"prediction_prompt"`
	PredictionAnswer string   `json:"prediction_answer"`
}

type kbPassB struct {
	Title   string            `json:"title"`
	Summary string            `json:"summary"`
	Nodes   []kbNodeDraft     `json:"nodes"`
	Edges   []kbEdgeDraft     `json:"edges"`
	Steps   []kbStepMetaDraft `json:"steps"`
}

// ── 提示词 ─────────────────────────────────────────────────────

const kbPassASystem = `你是 CTF 解题教学的 writeup 分析器。输入是一段已经通过确定性探针的解题轨迹（工具调用与输出，已脱敏）。
你的输出会直接给学生阅读；读者懂 HTTP/SQL/Linux 基本名词，但没有独立打过 CTF。

硬性规则：
1. 只输出一个 JSON 对象，不要 Markdown、不要解释、不要代码围栏。
2. report 必填：goal、plan（3–6 条）、conclusion；environment、prerequisites、decisions、pitfalls、reuse 尽量补齐。
3. 每个步骤先写 goal（这一步要解决什么问题），再写 observation/hypothesis/action/result 四句摘要。
4. command_activity_id 必须指向本步的 tool_use；log_activity_id 必须指向本步的 tool_result；没有就填 0。
5. log_findings 每个条目：
   - line：只能从轨迹原文复制的单行（≤300 字），不得改写、拼接或翻译；没有可引用行时留空。
   - meaning：说明这行证明了什么（≤500 字），不能只复述。
6. decision 必须写「结果支持/否定假设 → 下一步做什么 → 为什么」。
7. 术语第一次出现时用一句话解释；不要假设读者知道工具默认行为。
8. activity_ids 只能引用轨迹中出现过的编号；每个步骤至少 1 个，最多 8 个。
9. 失败或回退的尝试 folded=true，不计入关键步骤数；关键步骤 6–12 个，总数不超过 20。
10. 不输出 flag、flag 哈希、凭据、真实靶场地址；命令保留结构，敏感值已用 [REDACTED_FLAG] / [TARGET] 占位。
11. 按真实执行顺序编号 step_no，从 1 开始连续。

输出结构：
{"title":"题目知识包标题","summary":"两三句话概括解题主线",
 "report":{"goal":"…","environment":["…"],"prerequisites":["…"],"plan":["…"],"decisions":[{"step_no":1,"signal":"…","judgement":"…","choice":"…"}],"pitfalls":[{"symptom":"…","cause":"…","fix":"…"}],"conclusion":"…","reuse":["…"]},
 "steps":[{"step_no":1,"title":"短标题","goal":"…","observation":"…","hypothesis":"…","action":"…","result":"…","command_activity_id":101,"log_activity_id":102,"log_findings":[{"line":"…","meaning":"…"}],"decision":"…","tool":"curl","activity_ids":[101,102],"is_key_step":true,"folded":false}]}`

const kbPassBSystem = `你是 CTF 知识图谱构建器。输入是已切分的解题步骤、脱敏后的轨迹摘要与现有知识库节点表。
提取本题的元概念、工具与关系，并补全每个步骤的预测追问。

硬性规则：
1. 只输出一个 JSON 对象，不要 Markdown、不要解释、不要代码围栏。
2. 概念节点 5–9 个（工具节点另计，最多 8 个）。kind 取 concept / technique / tool / heuristic。
3. 优先复用「现有知识库节点」的 id；确实没有对应节点才新建 kebab-case id（小写字母、数字、连字符）。
4. role：新建节点写 introduced；复用已有节点写 used。已有节点不要改名、改 kind。
5. teaching 六项：definition（一句话，≤120 字）、recognition（1–3 条识别信号）、
   procedure（concept/technique 3–8 步；tool/heuristic 1–8 步）、tools（≤3 个）、pitfalls（1–3 条）。
6. 边 kind 取 prereq（前置）/ part_of（组成）/ alternative（替代）/ uses（某步骤真实用到工具）。
   uses 边必须给出 activity_ids 证据；不要造节点表之外的 id，不要自环。
7. 每个引入节点必须给出 step_nos 或 activity_ids 证据。
8. 为 2–3 个关键步骤写 prediction_prompt（追问下一步为什么这样做）与 prediction_answer（≤120 字）。
9. 不输出 flag、flag 哈希、凭据、真实靶场地址。

输出结构：
{"title":"…","summary":"…",
 "nodes":[{"id":"union-based-extraction","name":"UNION 联合查询提取","kind":"technique","category":"web",
   "aliases":["union注入"],"role":"introduced","step_nos":[3,4],"activity_ids":[101],
   "teaching":{"definition":"…","recognition":["…"],"procedure":["…","…","…"],"tools":["curl"],"pitfalls":["…"]}}],
 "edges":[{"src":"sqli-basic","dst":"union-based-extraction","kind":"prereq","activity_ids":[101],"reason":"…"}],
 "steps":[{"step_no":3,"concept_ids":["union-based-extraction"],"tool_node_id":"curl",
   "prediction_prompt":"…","prediction_answer":"…"}]}`

func kbPromptHeader(task *Task, card db.ChallengeCard) string {
	var b strings.Builder
	if task != nil {
		fmt.Fprintf(&b, "【题名】%s\n", task.Name)
		if task.Goal != "" {
			fmt.Fprintf(&b, "【目标】%s\n", truncateRunes(task.Goal, 600))
		}
		if task.Description != "" {
			fmt.Fprintf(&b, "【题面摘要】%s\n", truncateRunes(task.Description, 1200))
		}
	}
	if card.Category != "" || card.Difficulty != "" {
		fmt.Fprintf(&b, "【赛道/难度】%s / %s\n", card.Category, card.Difficulty)
	}
	return strings.TrimSpace(b.String())
}

func kbRedactedTrace(rows []db.TaskActivityFullRow, red *kbRedactor) string {
	var b strings.Builder
	for _, row := range rows {
		if row.Kind != "tool_use" && row.Kind != "tool_result" && row.Kind != "message" {
			continue
		}
		mark := ""
		if row.IsError {
			mark = " [error]"
		}
		fmt.Fprintf(&b, "#%d %s/%s %s%s\n", row.ID, row.Worker, row.Kind, row.Tool, mark)
		if s := strings.TrimSpace(row.Summary); s != "" {
			b.WriteString("summary: ")
			b.WriteString(red.Redact(truncateRunes(s, 600)))
			b.WriteString("\n")
		}
		if s := strings.TrimSpace(row.Input); s != "" {
			b.WriteString("input: ")
			b.WriteString(red.Redact(truncateRunes(s, 3000)))
			b.WriteString("\n")
		}
		if s := strings.TrimSpace(row.Detail); s != "" {
			// 头 2/3 + 尾 1/3：长输出的末尾常是关键报错或 flag 行，不能只留开头。
			clipped, _ := kbClipRunes(red.Redact(s), 6000)
			b.WriteString("output: ")
			b.WriteString(clipped)
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// kbClipTrace 保留开头与结尾，中间省略；解题前期侦察与收尾 flag 验证都不能丢。
func kbClipTrace(trace string, cap int) string {
	r := []rune(trace)
	if len(r) <= cap {
		return trace
	}
	head := cap * 2 / 3
	tail := cap - head
	return string(r[:head]) + "\n…（中间轨迹省略）…\n" + string(r[len(r)-tail:])
}

var kbANSIPattern = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")

func kbCleanTrace(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = kbANSIPattern.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func kbClipRunes(s string, cap int) (string, bool) {
	r := []rune(s)
	if cap <= 0 || len(r) <= cap {
		return s, false
	}
	head := cap * 2 / 3
	tail := cap - head
	return string(r[:head]) + "\n…（中间已省略）…\n" + string(r[len(r)-tail:]), true
}

// kbLimitRunes 返回至多 n 个 rune。截断时保留 n-1 个 rune 加省略号，
// 结果长度恒 ≤ n，发布闸门的「超过 n 字」判断因此永远不会命中自己写下的值。
func kbLimitRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	return string(r[:n-1]) + "…"
}

// kbPrefixRunes 返回前 n 个 rune，不加省略号；结果仍是原串的子串。
func kbPrefixRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func kbLimitStrings(items []string, n int) []string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = kbLimitRunes(s, n)
	}
	return out
}

func kbNormalizeLogLine(s string) string {
	return strings.Join(strings.Fields(kbCleanTrace(s)), " ")
}

func kbPickActivity(in kbBuildInput, acts []int64, kind string, preferred int64) (db.TaskActivityFullRow, bool) {
	if preferred > 0 {
		if row, ok := in.Activities[preferred]; ok && row.Kind == kind {
			for _, id := range acts {
				if id == preferred {
					return row, true
				}
			}
		}
	}
	for _, id := range acts {
		if row, ok := in.Activities[id]; ok && row.Kind == kind {
			return row, true
		}
	}
	return db.TaskActivityFullRow{}, false
}

// kbCommandFromJSON 从 tool_use 的完整入参里取可执行命令。真实轨迹把工具入参
// 存在 activity.detail（如 {"command":"curl ..."}），metadata->>'input' 通常为空，
// summary 只是约 200 字的预览，因此不能直接当命令用。非 JSON 或无匹配字段时返回空。
func kbCommandFromJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "url"} {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func kbAttachStepTrace(in kbBuildInput, st kbStepDraft, acts []int64, red *kbRedactor) (string, string, bool, []db.KBLogFinding, int) {
	if len(in.Activities) == 0 {
		return "", "", false, nil, 0
	}

	command := ""
	if row, ok := kbPickActivity(in, acts, "tool_use", st.CommandActivityID); ok {
		raw := row.Input
		if strings.TrimSpace(raw) == "" {
			raw = row.Detail
		}
		if strings.TrimSpace(raw) == "" {
			raw = row.Summary
		}
		if cmd := kbCommandFromJSON(raw); cmd != "" {
			raw = cmd
		}
		command, _ = kbClipRunes(red.Redact(kbCleanTrace(raw)), kbCommandMaxRunes)
	}

	logFull := ""
	truncated := false
	if row, ok := kbPickActivity(in, acts, "tool_result", st.LogActivityID); ok {
		raw := row.Detail
		if strings.TrimSpace(raw) == "" {
			raw = row.Summary
		}
		logFull, truncated = kbClipRunes(red.Redact(kbCleanTrace(raw)), kbLogMaxRunes)
	}

	findings := db.NormalizeKBLogFindings(st.LogFindings)
	out := make([]db.KBLogFinding, 0, len(findings))
	dropped := 0
	normalizedLog := kbNormalizeLogLine(logFull)
	for _, f := range findings {
		// 先用完整行做子串核验，核验通过后再按上限取前缀：
		// 先截断会让 300–350 字的合法长行对不上 log_full 而被整条丢弃。
		rawLine := red.Redact(kbCleanTrace(f.Line))
		f.Meaning = kbLimitRunes(red.Redact(kbCleanTrace(f.Meaning)), kbLogMeaningMaxRunes)
		if rawLine == "" {
			f.Line = ""
			out = append(out, f)
			continue
		}
		if normalizedLog != "" && strings.Contains(normalizedLog, kbNormalizeLogLine(rawLine)) {
			f.Line = kbPrefixRunes(rawLine, kbLogLineMaxRunes)
			out = append(out, f)
			continue
		}
		dropped++
	}
	return command, logFull, truncated, out, dropped
}

func kbFormatExistingNodes(nodes []db.KBNode, max int) string {
	if max <= 0 {
		max = 160
	}
	if len(nodes) > max {
		nodes = nodes[:max]
	}
	var b strings.Builder
	for _, n := range nodes {
		fmt.Fprintf(&b, "- %s（%s）%s", n.ID, n.Kind, n.Name)
		if len(n.Aliases) > 0 {
			fmt.Fprintf(&b, "；别名：%s", strings.Join(n.Aliases, "、"))
		}
		if t := db.ParseKBTeaching(n.Teaching); t.Definition != "" {
			fmt.Fprintf(&b, "；定义：%s", truncateRunes(t.Definition, 60))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

func (s *Server) kbRunPassA(ctx context.Context, rt *taskLLMRuntime, task *Task, card db.ChallengeCard, trace, repair string) (kbPassA, llm.Usage, error) {
	var pass kbPassA
	var b strings.Builder
	b.WriteString(kbPromptHeader(task, card))
	b.WriteString("\n\n【轨迹】\n")
	b.WriteString(kbClipTrace(trace, kbTraceCapPassA))
	if repair != "" {
		b.WriteString("\n\n【上一次输出的问题】\n")
		b.WriteString(repair)
	}
	raw, usage, err := s.kbComplete(ctx, rt, kbPassASystem, b.String(), kbPassAMaxTokens)
	if err != nil {
		return pass, usage, err
	}
	if err := decodeKBJSON(raw, &pass); err != nil {
		return pass, usage, fmt.Errorf("%w: %v", errKBInvalidOutput, err)
	}
	return pass, usage, nil
}

func (s *Server) kbRunPassB(ctx context.Context, rt *taskLLMRuntime, task *Task, card db.ChallengeCard,
	passA kbPassA, existing []db.KBNode, trace, repair string) (kbPassB, llm.Usage, error) {
	var pass kbPassB
	stepsJSON, _ := json.Marshal(passA.Steps)
	var b strings.Builder
	b.WriteString(kbPromptHeader(task, card))
	b.WriteString("\n\n【解题步骤】\n")
	b.WriteString(string(stepsJSON))
	b.WriteString("\n\n【现有知识库节点】\n")
	b.WriteString(kbFormatExistingNodes(existing, 160))
	b.WriteString("\n\n【轨迹摘要】\n")
	b.WriteString(kbClipTrace(trace, kbTraceCapPassB))
	if repair != "" {
		b.WriteString("\n\n【上一次输出的问题】\n")
		b.WriteString(repair)
	}
	raw, usage, err := s.kbComplete(ctx, rt, kbPassBSystem, b.String(), kbPassBMaxTokens)
	if err != nil {
		return pass, usage, err
	}
	if err := decodeKBJSON(raw, &pass); err != nil {
		return pass, usage, fmt.Errorf("%w: %v", errKBInvalidOutput, err)
	}
	return pass, usage, nil
}

func (s *Server) kbComplete(ctx context.Context, rt *taskLLMRuntime, sys, user string, maxTokens int) (string, llm.Usage, error) {
	temp := 0.2
	msg, _, usage, err := rt.Complete(ctx, llm.CompletionRequest{
		System:      []string{sys},
		Messages:    []llm.Message{llm.UserText(user)},
		MaxTokens:   maxTokens,
		Temperature: &temp,
		Thinking:    "disabled",
	})
	if err != nil {
		return "", usage, err
	}
	return msg.Text(), usage, nil
}

// decodeKBJSON 容忍代码围栏与前后解释，截取最外层 JSON 对象。
func decodeKBJSON(raw string, v any) error {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		if i := strings.Index(text, "\n"); i >= 0 {
			text = text[i+1:]
		}
		text = strings.TrimPrefix(strings.TrimSpace(text), "json")
		if i := strings.LastIndex(text, "```"); i >= 0 {
			text = text[:i]
		}
	}
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return errors.New("模型没有返回 JSON 对象")
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), v); err != nil {
		return fmt.Errorf("JSON 解析失败: %v", err)
	}
	return nil
}

// ── 确定性构建与校验 ────────────────────────────────────────────

var kbNodeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)

func kbNormalizeNodeID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == ' ' || r == '.' || r == '/':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

type kbBuildInput struct {
	TaskName    string
	Category    string
	Existing    map[string]db.KBNode
	ActivityIDs map[int64]bool
	Activities  map[int64]db.TaskActivityFullRow
	Redactor    *kbRedactor
}

func kbValidIDs(ids []int64, valid map[int64]bool) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if valid[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func kbDedupStrings(items []string, max int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if max > 0 && len(out) >= max {
			break
		}
	}
	return out
}

// kbBuildPackExtraction 把两遍模型输出合并成可落库结构，并做确定性校验。
// 返回的 warnings 只记录、不阻断；error 会触发一次带说明的重试。
func kbBuildPackExtraction(in kbBuildInput, passA kbPassA, passB kbPassB) (db.KBPackExtraction, []string, error) {
	var out db.KBPackExtraction
	var warnings []string
	red := in.Redactor

	report := kbRedactReport(red, passA.Report)
	if errs := db.ValidateKBPackReport(report, len(passA.Steps)); len(errs) > 0 {
		return out, warnings, fmt.Errorf("%w: report 不合格：%s", errKBInvalidOutput, strings.Join(errs, "；"))
	}
	for _, w := range db.KBPackReportWarnings(report, len(passA.Steps)) {
		warnings = append(warnings, w)
	}

	if len(passA.Steps) == 0 {
		return out, warnings, fmt.Errorf("%w: 没有切分出任何步骤", errKBInvalidOutput)
	}
	if len(passA.Steps) > kbMaxSteps {
		return out, warnings, fmt.Errorf("%w: 步骤数 %d 超过上限 %d", errKBInvalidOutput, len(passA.Steps), kbMaxSteps)
	}
	if len(passA.Steps) < kbMinSteps {
		return out, warnings, fmt.Errorf("%w: 步骤数 %d 少于下限 %d", errKBInvalidOutput, len(passA.Steps), kbMinSteps)
	}

	// 1) 节点：先规整 id/kind，建立可用 id 集合。
	nodeByID := map[string]db.KBNodeInput{}
	nodeActivity := map[string][]int64{}
	nodeOrder := make([]string, 0, len(passB.Nodes))
	for _, n := range passB.Nodes {
		id := kbNormalizeNodeID(n.ID)
		if !kbNodeIDRe.MatchString(id) {
			return out, warnings, fmt.Errorf("%w: 节点 id %q 不合法（需 kebab-case）", errKBInvalidOutput, n.ID)
		}
		if _, dup := nodeByID[id]; dup {
			warnings = append(warnings, "节点 id 重复已合并："+id)
			continue
		}
		kind := strings.TrimSpace(n.Kind)
		if !db.ValidKBKind(kind) {
			return out, warnings, fmt.Errorf("%w: 节点 %s 的 kind %q 不合法", errKBInvalidOutput, id, n.Kind)
		}
		existing, exists := in.Existing[id]
		role := strings.TrimSpace(n.Role)
		if exists {
			role = "used"
			kind = existing.Kind // 已有节点不改 kind/name
		} else if role != "introduced" {
			role = "used"
		}
		name := strings.TrimSpace(n.Name)
		if exists {
			name = existing.Name
		}
		if name == "" {
			return out, warnings, fmt.Errorf("%w: 节点 %s 缺少 name", errKBInvalidOutput, id)
		}
		category := strings.TrimSpace(n.Category)
		if category == "" {
			category = in.Category
		}
		if category == "" && exists {
			category = existing.Category
		}
		teaching := n.Teaching
		needsTeaching := !exists || len(db.ParseKBTeaching(existing.Teaching).Definition) == 0
		if needsTeaching {
			if len(teaching) == 0 {
				return out, warnings, fmt.Errorf("%w: 节点 %s 缺少 teaching", errKBInvalidOutput, id)
			}
			parsed := db.NormalizeKBTeaching(db.ParseKBTeaching(teaching))
			if errs := db.ValidateKBTeaching(kind, parsed); len(errs) > 0 {
				return out, warnings, fmt.Errorf("%w: 节点 %s teaching 不合格：%s", errKBInvalidOutput, id, strings.Join(errs, "；"))
			}
			if errs := db.KBTeachingWarnings(kind, parsed); len(errs) > 0 {
				for _, e := range errs {
					warnings = append(warnings, id+"："+e)
				}
			}
			raw, _ := json.Marshal(parsed)
			teaching = json.RawMessage(red.Redact(string(raw)))
		}
		aliases := kbDedupStrings(redStrings(red, n.Aliases), 6)
		material := json.RawMessage(`[]`)
		if exists {
			material = existing.Material
		}
		node := db.KBNode{
			ID: id, Name: red.Redact(name), Category: category, Kind: kind,
			Aliases: aliases, Teaching: teaching, Material: material, Source: "agent",
		}
		nodeByID[id] = db.KBNodeInput{Node: node, Role: role, StepNos: n.StepNos}
		nodeActivity[id] = kbValidIDs(n.ActivityIDs, in.ActivityIDs)
		nodeOrder = append(nodeOrder, id)
	}
	if len(nodeByID) == 0 {
		return out, warnings, fmt.Errorf("%w: 没有提取出任何知识节点", errKBInvalidOutput)
	}
	if len(nodeByID) > kbMaxNodes {
		return out, warnings, fmt.Errorf("%w: 节点数 %d 超过上限 %d", errKBInvalidOutput, len(nodeByID), kbMaxNodes)
	}

	knownNode := func(id string) bool {
		if _, ok := nodeByID[id]; ok {
			return true
		}
		_, ok := in.Existing[id]
		return ok
	}
	nodeKind := func(id string) string {
		if n, ok := nodeByID[id]; ok {
			return n.Node.Kind
		}
		return in.Existing[id].Kind
	}

	// 2) 步骤：过滤证据、合并 pass B 的元信息。
	metaByStep := map[int]kbStepMetaDraft{}
	for _, m := range passB.Steps {
		if _, dup := metaByStep[m.StepNo]; !dup {
			metaByStep[m.StepNo] = m
		}
	}
	keySteps := 0
	predictions := 0
	stepActivities := map[int][]int64{}
	for i, st := range passA.Steps {
		title := strings.TrimSpace(st.Title)
		if title == "" {
			title = fmt.Sprintf("步骤 %d", i+1)
		}
		acts := kbValidIDs(st.ActivityIDs, in.ActivityIDs)
		if len(acts) == 0 {
			return out, warnings, fmt.Errorf("%w: 步骤 %d（%s）没有有效的 activity 证据", errKBInvalidOutput, st.StepNo, title)
		}
		command, logFull, logTruncated, findings, dropped := kbAttachStepTrace(in, st, acts, red)
		if dropped > 0 {
			warnings = append(warnings, fmt.Sprintf("步骤 %d 有 %d 条日志解读引用了不存在的行，已丢弃", st.StepNo, dropped))
		}
		if logFull != "" && len(findings) == 0 {
			warnings = append(warnings, fmt.Sprintf("步骤 %d 缺少可核验的日志解读", st.StepNo))
		}
		meta := metaByStep[st.StepNo]
		concepts := make([]string, 0, len(meta.ConceptIDs))
		for _, c := range kbDedupStrings(meta.ConceptIDs, kbMaxStepConcept) {
			cid := kbNormalizeNodeID(c)
			if nodeByID[cid].Node.Kind == db.KBKindTool {
				continue
			}
			if knownNode(cid) {
				concepts = append(concepts, cid)
			}
		}
		if len(concepts) == 0 {
			warnings = append(warnings, fmt.Sprintf("步骤 %d 没有绑定概念", st.StepNo))
		}
		toolID := kbNormalizeNodeID(meta.ToolNodeID)
		if toolID != "" {
			n, ok := nodeByID[toolID]
			if !ok {
				if ex, exists := in.Existing[toolID]; exists && ex.Kind == db.KBKindTool {
					ok = true
				}
			}
			if !ok || (n.Node.Kind != "" && n.Node.Kind != db.KBKindTool) {
				warnings = append(warnings, fmt.Sprintf("步骤 %d 的工具节点 %s 不存在，已忽略", st.StepNo, meta.ToolNodeID))
				toolID = ""
			}
		}
		prompt := strings.TrimSpace(meta.PredictionPrompt)
		answer := strings.TrimSpace(meta.PredictionAnswer)
		if prompt == "" || answer == "" {
			prompt, answer = "", ""
		} else if predictions >= kbMaxPredictions {
			warnings = append(warnings, fmt.Sprintf("步骤 %d 的预测点超过 %d 个，已忽略", st.StepNo, kbMaxPredictions))
			prompt, answer = "", ""
		} else {
			predictions++
		}
		if st.IsKeyStep && !st.Folded {
			keySteps++
		}
		stepActivities[st.StepNo] = acts
		out.Steps = append(out.Steps, db.KBStepInput{
			StepNo:           i + 1,
			Title:            red.Redact(truncateRunes(title, 120)),
			Observation:      red.Redact(truncateRunes(strings.TrimSpace(st.Observation), 1500)),
			Hypothesis:       red.Redact(truncateRunes(strings.TrimSpace(st.Hypothesis), 1200)),
			Action:           red.Redact(truncateRunes(strings.TrimSpace(st.Action), 2000)),
			Result:           red.Redact(truncateRunes(strings.TrimSpace(st.Result), 2000)),
			Goal:             red.Redact(kbLimitRunes(strings.TrimSpace(st.Goal), kbGoalMaxRunes)),
			Command:          command,
			LogFull:          logFull,
			LogTruncated:     logTruncated,
			LogFindings:      findings,
			Decision:         red.Redact(kbLimitRunes(strings.TrimSpace(st.Decision), kbDecisionMaxRunes)),
			ToolNodeID:       toolID,
			ConceptIDs:       concepts,
			ActivityIDs:      acts,
			IsKeyStep:        st.IsKeyStep && !st.Folded,
			PredictionPrompt: red.Redact(truncateRunes(prompt, 500)),
			PredictionAnswer: red.Redact(truncateRunes(answer, 600)),
			Folded:           st.Folded,
		})
	}
	if keySteps < 2 {
		warnings = append(warnings, fmt.Sprintf("关键步骤只有 %d 个，建议 3–6 个", keySteps))
	}

	// 3) 节点证据：引入节点必须能从步骤或自身 activity 找到出处。
	stepNoMap := map[int]int{}
	for i, st := range passA.Steps {
		stepNoMap[st.StepNo] = i + 1
	}
	for _, id := range nodeOrder {
		pn := nodeByID[id]
		var stepNos []int
		var evidenceIDs []int64
		for _, no := range pn.StepNos {
			if mapped, ok := stepNoMap[no]; ok {
				stepNos = append(stepNos, mapped)
				evidenceIDs = append(evidenceIDs, stepActivities[no]...)
			}
		}
		evidenceIDs = append(evidenceIDs, nodeActivity[id]...)
		evidenceIDs = kbValidIDs(evidenceIDs, in.ActivityIDs)
		if pn.Role == "introduced" && len(stepNos) == 0 && len(evidenceIDs) == 0 {
			return out, warnings, fmt.Errorf("%w: 引入节点 %s 没有步骤或 activity 证据", errKBInvalidOutput, id)
		}
		pn.StepNos = stepNos
		pn.Evidence = kbEvidenceJSON(evidenceIDs, nil, "")
		out.Nodes = append(out.Nodes, pn)
	}

	// 4) 边：端点必须已知；uses 必须有 activity 证据。
	for _, e := range passB.Edges {
		src := kbNormalizeNodeID(e.Src)
		dst := kbNormalizeNodeID(e.Dst)
		kind := strings.TrimSpace(e.Kind)
		if !db.ValidKBEdgeKind(kind) {
			return out, warnings, fmt.Errorf("%w: 边 %s→%s 的 kind %q 不合法", errKBInvalidOutput, e.Src, e.Dst, e.Kind)
		}
		if src == dst || !knownNode(src) || !knownNode(dst) {
			warnings = append(warnings, fmt.Sprintf("边 %s→%s 端点未知或自环，已忽略", e.Src, e.Dst))
			continue
		}
		ev := kbValidIDs(e.ActivityIDs, in.ActivityIDs)
		if kind == "uses" && len(ev) == 0 {
			warnings = append(warnings, fmt.Sprintf("uses 边 %s→%s 缺少 activity 证据，已忽略", src, dst))
			continue
		}
		if kind == "uses" {
			// uses 边语义固定为「概念/手法 → 工具」。模型常把方向写反，按节点 kind 归一。
			if nodeKind(dst) != db.KBKindTool && nodeKind(src) == db.KBKindTool {
				src, dst = dst, src
			}
			if nodeKind(dst) != db.KBKindTool {
				warnings = append(warnings, fmt.Sprintf("uses 边 %s→%s 的目标不是工具节点，已忽略", src, dst))
				continue
			}
		}
		out.Edges = append(out.Edges, db.KBEdgeInput{
			SrcID: src, DstID: dst, Kind: kind,
			Evidence: kbEvidenceJSON(ev, nil, red.Redact(strings.TrimSpace(e.Reason))),
		})
	}

	title := strings.TrimSpace(passB.Title)
	if title == "" {
		title = strings.TrimSpace(passA.Title)
	}
	if title == "" {
		title = in.TaskName + " 解题知识包"
	}
	summary := strings.TrimSpace(passB.Summary)
	if summary == "" {
		summary = strings.TrimSpace(passA.Summary)
	}
	out.Title = red.Redact(truncateRunes(title, 160))
	out.Summary = red.Redact(truncateRunes(summary, 800))

	// 5) 报告决策链：模型引用的是原始 step_no，需映射为重编号后的步骤号。
	mapped := make([]db.KBPackDecision, 0, len(report.Decisions))
	for _, d := range report.Decisions {
		no, ok := stepNoMap[d.StepNo]
		if !ok {
			warnings = append(warnings, fmt.Sprintf("报告决策链引用了不存在的步骤 %d，已丢弃", d.StepNo))
			continue
		}
		d.StepNo = no
		mapped = append(mapped, d)
	}
	report.Decisions = mapped
	out.Report = report

	if hits := kbScanPackTexts(red, out.Steps, out.Nodes, out.Edges, out.Report, out.Title, out.Summary); len(hits) > 0 {
		return out, warnings, fmt.Errorf("%w: 脱敏复查未通过（%s）", errKBInvalidOutput, strings.Join(hits, "、"))
	}
	return out, warnings, nil
}

// kbRedactReport 对整篇报告逐字段脱敏，并按发布闸门的同一组上限截断，最后归一空条目。
func kbRedactReport(red *kbRedactor, r db.KBPackReport) db.KBPackReport {
	r.Goal = kbLimitRunes(red.Redact(r.Goal), kbReportGoalMaxRunes)
	r.Environment = kbLimitStrings(redStrings(red, r.Environment), kbReportItemMaxRunes)
	r.Prerequisites = kbLimitStrings(redStrings(red, r.Prerequisites), kbReportItemMaxRunes)
	r.Plan = kbLimitStrings(redStrings(red, r.Plan), kbReportItemMaxRunes)
	for i := range r.Decisions {
		r.Decisions[i].Signal = kbLimitRunes(red.Redact(r.Decisions[i].Signal), kbReportItemMaxRunes)
		r.Decisions[i].Judgement = kbLimitRunes(red.Redact(r.Decisions[i].Judgement), kbReportItemMaxRunes)
		r.Decisions[i].Choice = kbLimitRunes(red.Redact(r.Decisions[i].Choice), kbReportItemMaxRunes)
	}
	for i := range r.Pitfalls {
		r.Pitfalls[i].Symptom = kbLimitRunes(red.Redact(r.Pitfalls[i].Symptom), kbReportItemMaxRunes)
		r.Pitfalls[i].Cause = kbLimitRunes(red.Redact(r.Pitfalls[i].Cause), kbReportItemMaxRunes)
		r.Pitfalls[i].Fix = kbLimitRunes(red.Redact(r.Pitfalls[i].Fix), kbReportItemMaxRunes)
	}
	r.Conclusion = kbLimitRunes(red.Redact(r.Conclusion), kbReportConclusionMaxRunes)
	r.Reuse = kbLimitStrings(redStrings(red, r.Reuse), kbReportItemMaxRunes)
	return db.NormalizeKBPackReport(r)
}

func redStrings(red *kbRedactor, items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		out = append(out, red.Redact(s))
	}
	return out
}

func kbEvidenceJSON(activityIDs []int64, stepNos []int, reason string) json.RawMessage {
	payload := map[string]any{}
	if len(activityIDs) > 0 {
		payload["activity_ids"] = activityIDs
	}
	if len(stepNos) > 0 {
		payload["step_nos"] = stepNos
	}
	if reason != "" {
		payload["reason"] = reason
	}
	if len(payload) == 0 {
		return json.RawMessage(`{}`)
	}
	raw, _ := json.Marshal(payload)
	return raw
}

// ── 异步编排 ───────────────────────────────────────────────────

// startKBExtraction 创建 pack 并异步跑提取。调用方已完成权限与 checkpoint 校验。
func (s *Server) startKBExtraction(task *Task, card db.ChallengeCard) (*db.KBPack, error) {
	rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "kb-extract"}
	model := ""
	if cfg, ok := rt.activeCfg(); ok {
		model = cfg.Model
	}
	pack, err := s.m.pg.CreateKBPack(mustParseInt64(task.ID), task.ExpID, model, kbPromptVersion)
	if err != nil {
		return nil, err
	}
	go s.runKBExtraction(task, pack.ID)
	return pack, nil
}

func (s *Server) runKBExtraction(task *Task, packID int64) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[kb] pack %d 提取 panic: %v", packID, rec)
			_ = s.m.pg.FinishKBPackFailed(packID, "提取过程异常终止")
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), kbExtractTimeout)
	defer cancel()

	taskID := mustParseInt64(task.ID)
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		_ = s.m.pg.FinishKBPackFailed(packID, "读取题目元数据失败")
		log.Printf("[kb] pack %d 读取题目元数据失败: %v", packID, err)
		return
	}
	rows, err := s.m.pg.TaskActivityFull(task.ExpID, 2000)
	if err != nil {
		_ = s.m.pg.FinishKBPackFailed(packID, "读取解题轨迹失败")
		log.Printf("[kb] pack %d 读取轨迹失败: %v", packID, err)
		return
	}
	if len(rows) == 0 {
		_ = s.m.pg.FinishKBPackFailed(packID, "没有可提取的解题轨迹")
		return
	}
	activityRows := make(map[int64]db.TaskActivityFullRow, len(rows))
	for _, row := range rows {
		activityRows[row.ID] = row
	}
	activityIDs, err := s.m.pg.ActivityIDsForTask(task.ExpID)
	if err != nil {
		_ = s.m.pg.FinishKBPackFailed(packID, "读取轨迹编号失败")
		log.Printf("[kb] pack %d 读取 activity 编号失败: %v", packID, err)
		return
	}
	published, err := s.m.pg.ListPublishedKBNodes("")
	if err != nil {
		_ = s.m.pg.FinishKBPackFailed(packID, "读取知识库节点失败")
		log.Printf("[kb] pack %d 读取知识节点失败: %v", packID, err)
		return
	}
	existing := make(map[string]db.KBNode, len(published))
	for _, n := range published {
		existing[n.ID] = n
	}
	red := newKBRedactor(card)
	trace := kbRedactedTrace(rows, red)
	rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "kb-extract"}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		repair := ""
		if lastErr != nil && errors.Is(lastErr, errKBInvalidOutput) {
			repair = strings.TrimPrefix(lastErr.Error(), errKBInvalidOutput.Error()+": ")
		}
		passA, usageA, err := s.kbRunPassA(ctx, rt, task, card, trace, repair)
		if usageA.InputTokens > 0 || usageA.OutputTokens > 0 {
			log.Printf("[kb] pack %d passA tokens in=%d out=%d", packID, usageA.InputTokens, usageA.OutputTokens)
		}
		if err != nil {
			lastErr = err
			if !errors.Is(err, errKBInvalidOutput) {
				break
			}
			continue
		}
		passB, usageB, err := s.kbRunPassB(ctx, rt, task, card, passA, published, trace, repair)
		if usageB.InputTokens > 0 || usageB.OutputTokens > 0 {
			log.Printf("[kb] pack %d passB tokens in=%d out=%d", packID, usageB.InputTokens, usageB.OutputTokens)
		}
		if err != nil {
			lastErr = err
			if !errors.Is(err, errKBInvalidOutput) {
				break
			}
			continue
		}
		ex, warnings, err := kbBuildPackExtraction(kbBuildInput{
			TaskName: task.Name, Category: card.Category,
			Existing: existing, ActivityIDs: activityIDs,
			Activities: activityRows, Redactor: red,
		}, passA, passB)
		if err != nil {
			lastErr = err
			if !errors.Is(err, errKBInvalidOutput) {
				break
			}
			continue
		}
		for _, w := range warnings {
			log.Printf("[kb] pack %d 提醒: %s", packID, w)
		}
		if err := s.m.pg.SaveKBPackExtraction(packID, ex); err != nil {
			lastErr = fmt.Errorf("保存提取结果失败: %w", err)
			log.Printf("[kb] pack %d 保存失败: %v", packID, err)
			break
		}
		log.Printf("[kb] pack %d 提取完成：%d 步 / %d 节点 / %d 边", packID, len(ex.Steps), len(ex.Nodes), len(ex.Edges))
		return
	}
	_ = s.m.pg.FinishKBPackFailed(packID, kbFailureMessage(lastErr))
}

// kbFailureMessage 只给审阅者短原因，不写入 provider 细节。
func kbFailureMessage(err error) string {
	if err == nil {
		return "提取失败"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "提取超时（5 分钟）"
	}
	if errors.Is(err, errKBInvalidOutput) {
		msg := strings.TrimPrefix(err.Error(), errKBInvalidOutput.Error()+": ")
		return truncateRunes("提取结果未通过校验："+msg, 500)
	}
	if strings.Contains(err.Error(), "保存提取结果失败") {
		return "保存提取结果失败"
	}
	return "模型调用失败"
}
