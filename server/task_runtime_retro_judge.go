package server

// 任务复盘 LLM Judge（P3）：异步深度复盘 + 三类提案人工采纳落盘。
// 计划：docs/plans/2026-12-14-retro-judge-skills-regression.md。
//
// 边界（与 server/task_runtime_retro.go 的确定性快照刻意不同）：
//   - 本文件会读活动轨迹与工具输入/输出，但一律先 kbRedact 脱敏再按 rune 截断，
//     总量硬上限 retroJudgeEvidenceMaxBytes；产物只是「提案」，绝不写回
//     evidence / recommendations。
//   - 提案只停在待审态：KB 落 draft、Skill 进既有 skill_proposals 队列（仍需既有
//     审批才写盘）、策略只改该任务的 strategy_config。没有任何路径自动改写
//     已发布知识库或 skills/ 目录。
//   - 归属口径与既有复盘一致：越权、不存在、任务已删、任务换归属一律 404。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	retroJudgeEvidenceMaxBytes = 24 * 1024
	retroJudgeTimeout          = 5 * time.Minute
	// 推理/思考模型（如 glm-5.3-f / deepseek-v4.1-flash）会把 reasoning_tokens 与正文合算进 MaxTokens，
	// 2000 极易被思维链吃空导致正文截断；提到 8192 确保思考后仍有充足预算输出完整 JSON。
	retroJudgeMaxTokens        = 8192
	retroJudgeMaxPerCategory   = 8
	retroJudgeMaxEvidenceRefs  = 6
	retroJudgeSummaryMaxRunes  = 300
	retroJudgeDetailMaxRunes   = 1200
	retroJudgeContentMaxRunes  = 2000
	retroJudgeNameMaxRunes     = 120
	retroJudgeCategoryMaxRunes = 40
	retroJudgeSectionMaxRunes  = 80
	retroJudgeReasonMaxRunes   = 300
	retroJudgeIntentLimit      = 40
	retroJudgeErrorLimit       = 20
	retroJudgeQueryLimit       = 20
	retroJudgeHitLimit         = 20
	retroJudgeFindingLimit     = 20
)

// retroJudgeKBKinds 是复盘 KB 提案允许的 kind 白名单，与 db/schema.sql 的
// kb_nodes_kind_check 一致（K4 在旧四类上新增 playbook / antipattern）。
var retroJudgeKBKinds = map[string]bool{
	db.KBKindConcept:   true,
	db.KBKindTechnique: true,
	db.KBKindTool:      true,
	db.KBKindHeuristic: true,
	"playbook":         true,
	"antipattern":      true,
}

var (
	errRetroJudgeNoLLM  = fmt.Errorf("未配置可用的 LLM")
	errRetroJudgeNoJSON = fmt.Errorf("模型未返回合法 JSON 对象")
	retroJudgePIDRe     = regexp.MustCompile(`^(kb|skill|strategy)-[0-9]{1,3}$`)
	retroJudgeRefRe     = regexp.MustCompile(`^(intent:[0-9]{1,12}|tool:[A-Za-z0-9_.-]{1,40})$`)
)

// ---------- 结构化输出契约 ----------

type retroJudgeRootCause struct {
	ID       string   `json:"id"`
	Summary  string   `json:"summary"`
	Detail   string   `json:"detail"`
	Evidence []string `json:"evidence"`
}

type retroJudgeKBProposal struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Content  string `json:"content"`
	// Playbook 是可选结构化实战卡（playbook/antipattern 提案携带 fingerprints /
	// verify_cmd / exploit_steps / pitfalls 等）；不强制必填。
	Playbook json.RawMessage `json:"playbook,omitempty"`
}

type retroJudgeSkillProposal struct {
	ID           string `json:"id"`
	SkillName    string `json:"skill_name"`
	Section      string `json:"section"`
	Patch        string `json:"patch"`
	PatchSummary string `json:"patch_summary"`
}

type retroJudgeStrategyProposal struct {
	ID     string          `json:"id"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Reason string          `json:"reason"`
}

type retroJudgePayload struct {
	Model             string                       `json:"model"`
	GeneratedAt       time.Time                    `json:"generated_at"`
	EvidenceBytes     int                          `json:"evidence_bytes"`
	RootCauses        []retroJudgeRootCause        `json:"root_causes"`
	KBProposals       []retroJudgeKBProposal       `json:"kb_proposals"`
	SkillProposals    []retroJudgeSkillProposal    `json:"skill_proposals"`
	StrategyProposals []retroJudgeStrategyProposal `json:"strategy_proposals"`
	RejectedFields    []string                     `json:"rejected_fields"`
}

type retroJudgeDecision struct {
	State  string         `json:"state"`
	At     time.Time      `json:"at"`
	Result map[string]any `json:"result,omitempty"`
}

const retroJudgeSystemPrompt = `你是 CTF 解题平台的复盘分析器。输入是一份有界、已脱敏的任务运行证据（意图终态、失败工具调用、高频工具、search_local_kb 查询与命中、findings、可用技能列表）。
只根据证据诊断，不臆造输入里没有的事实；不要输出 flag、凭据或可直接执行的利用步骤。
只输出一个 JSON 对象，不要任何多余文字：
{"root_causes":[{"summary":"","detail":"","evidence":["intent:12","tool:nmap"]}],
 "kb_proposals":[{"name":"","category":"","kind":"concept|technique|tool|heuristic|playbook|antipattern","content":"","playbook":{"fingerprints":[],"verify_cmd":"","exploit_steps":[],"expected_signal":"","pitfalls":[]}}],
 "skill_proposals":[{"skill_name":"","section":"","patch":"","patch_summary":""}],
 "strategy_proposals":[{"key":"","value":null,"reason":""}]}
约束：
- 每类最多 8 条；没有依据的类别给空数组。
- root_causes[].evidence 只能引用输入里出现过的 intent:<id> 或 tool:<name>。
- kb_proposals[].kind 只能是 concept/technique/tool/heuristic/playbook/antipattern；playbook 与 antipattern 提案应尽量在 playbook 字段给出 fingerprints/verify_cmd/exploit_steps/pitfalls 等结构化内容（antipattern 另给 alternative_action 思路更佳），其余 kind 可省略 playbook。
- skill_proposals[].skill_name 必须来自输入的「可用技能」列表；patch 是不含 frontmatter 的 markdown 小节正文，不超过 2000 字节。
- strategy_proposals[].key 只能是 attitude_strategy(easy_first|hard_first|score_ratio|balanced)、scout_first(true|false)、easy_concurrency|medium_concurrency|hard_concurrency(1-3 整数)、scout_slots(0-2 整数)、network_mode(auto|local_online|remote_offline)。`

// ---------- 证据采集（只读 / 脱敏 / 有界） ----------

// retroJudgeText 先脱敏再截断：脱敏必须发生在截断之前，否则被截掉的半截
// 凭据/flag 可能正好绕开正则。
func retroJudgeText(s string, maxRunes int) string {
	s = strings.TrimSpace(kbRedact(s))
	if utf8.RuneCountInString(s) > maxRunes {
		r := []rune(s)
		s = string(r[:maxRunes]) + "…"
	}
	return strings.Join(strings.Fields(s), " ")
}

func retroJudgePayloadText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	for _, k := range []string{"text", "summary", "goal", "intent", "description", "title"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// retroJudgeExtractKBQuery 从 search_local_kb 的 tool_use 行稳定提取真实查询文本。
// agent/capture.go 把工具入参写入 detail（完整 JSON 输入）与 summary（"search_local_kb
// {json...}"）；旧版曾误读从未写入的 metadata->>'input'，导致 #2775 复盘里 51 次调用
// 的查询内容全空（rc-4）。这里先按 JSON 的 query 字段取，再回退到 summary 原文。
func retroJudgeExtractKBQuery(summary, detail string) string {
	for _, raw := range []string{detail, summary} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		// summary 形如 "search_local_kb {...}"：剥掉工具名前缀，从首个 { 开始解析。
		if i := strings.Index(raw, "{"); i > 0 {
			raw = raw[i:]
		}
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil {
			if q, ok := m["query"].(string); ok && strings.TrimSpace(q) != "" {
				return strings.TrimSpace(q)
			}
		}
	}
	// 兜底：detail 是实质内容则用它，否则退回 summary 原文（避免只剩工具名）。
	if d := strings.TrimSpace(detail); d != "" && d != "{}" {
		return d
	}
	return strings.TrimSpace(summary)
}

// retroJudgeSkillNames 列出磁盘上真实存在的技能名，作为 skill_proposals 的白名单。
func (s *Server) retroJudgeSkillNames() []string {
	if strings.TrimSpace(s.skillDir) == "" {
		return nil
	}
	entries, err := os.ReadDir(s.skillDir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(s.skillDir + string(os.PathSeparator) + e.Name() + string(os.PathSeparator) + "SKILL.md"); err != nil {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func (s *Server) retroJudgeSkillExists(name string) bool {
	if strings.TrimSpace(s.skillDir) == "" {
		return false
	}
	p, err := resolveSkillFilePath(s.skillDir, name)
	if err != nil {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// buildRetroJudgeEvidence 采集喂给 Judge 的有界文本证据；返回文本与字节数。
// 任何一段查询失败都不让整个复盘失败：缺的段落写「（读取失败）」，让 Judge 知道
// 证据不完整，而不是把基础设施抖动伪装成「没有证据」。
func (s *Server) buildRetroJudgeEvidence(ctx context.Context, taskID int64) (string, int, error) {
	pg := s.m.pg
	if pg == nil {
		return "", 0, fmt.Errorf("数据库不可用")
	}
	var (
		name, goal, status string
		expID              int64
	)
	if err := pg.QueryRowContext(ctx, `
SELECT name, goal, status, exploration_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`,
		taskID).Scan(&name, &goal, &status, &expID); err != nil {
		return "", 0, fmt.Errorf("读取任务失败: %w", err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "## 任务\nid=%d status=%s name=%s\ngoal=%s\n", taskID, status,
		retroJudgeText(name, retroJudgeNameMaxRunes), retroJudgeText(goal, retroJudgeSummaryMaxRunes))

	b.WriteString("\n## 意图终态（最近优先）\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT id, state, COALESCE(blocked_reason,''), payload
FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent'
ORDER BY id DESC LIMIT $2`, expID, retroJudgeIntentLimit); err != nil {
		b.WriteString("（读取失败）\n")
	} else {
		for rows.Next() {
			var id int64
			var state, blocked string
			var payload []byte
			if rows.Scan(&id, &state, &blocked, &payload) != nil {
				continue
			}
			line := fmt.Sprintf("intent:%d state=%s", id, state)
			if blocked != "" {
				line += " blocked=" + retroJudgeText(blocked, retroJudgeSummaryMaxRunes)
			}
			if txt := retroJudgePayloadText(payload); txt != "" {
				line += " text=" + retroJudgeText(txt, retroJudgeSummaryMaxRunes)
			}
			b.WriteString(line + "\n")
		}
		rows.Close()
	}

	b.WriteString("\n## 失败工具调用（最近优先）\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT COALESCE(tool,''), COALESCE(summary,'')
FROM activity WHERE exploration_id=$1 AND is_error
ORDER BY id DESC LIMIT $2`, expID, retroJudgeErrorLimit); err != nil {
		b.WriteString("（读取失败）\n")
	} else {
		for rows.Next() {
			var tool, summary string
			if rows.Scan(&tool, &summary) != nil {
				continue
			}
			fmt.Fprintf(&b, "tool:%s %s\n", retroJudgeText(tool, 40), retroJudgeText(summary, retroJudgeSummaryMaxRunes))
		}
		rows.Close()
	}

	b.WriteString("\n## 高频工具调用\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT COALESCE(tool,''), count(*) FROM activity
WHERE exploration_id=$1 AND kind='tool_use'
GROUP BY 1 ORDER BY 2 DESC LIMIT 10`, expID); err != nil {
		b.WriteString("（读取失败）\n")
	} else {
		for rows.Next() {
			var tool string
			var n int
			if rows.Scan(&tool, &n) != nil {
				continue
			}
			fmt.Fprintf(&b, "tool:%s count=%d\n", retroJudgeText(tool, 40), n)
		}
		rows.Close()
	}

	b.WriteString("\n## search_local_kb 查询（最近优先）\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT COALESCE(summary,''), COALESCE(detail,'')
FROM activity WHERE exploration_id=$1 AND tool='search_local_kb' AND kind='tool_use'
ORDER BY id DESC LIMIT $2`, expID, retroJudgeQueryLimit); err != nil {
		b.WriteString("（读取失败）\n")
	} else {
		wrote := false
		for rows.Next() {
			var summary, detail string
			if rows.Scan(&summary, &detail) != nil {
				continue
			}
			q := retroJudgeExtractKBQuery(summary, detail)
			if strings.TrimSpace(q) == "" {
				q = "(空查询)"
			}
			b.WriteString(retroJudgeText(q, retroJudgeSummaryMaxRunes) + "\n")
			wrote = true
		}
		rows.Close()
		if !wrote {
			b.WriteString("（无）\n")
		}
	}

	b.WriteString("\n## 已命中的技能与知识节点\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT skill, count(*) FROM skill_usage WHERE task_id=$1 AND found
GROUP BY 1 ORDER BY 2 DESC LIMIT $2`, taskID, retroJudgeHitLimit); err != nil {
		b.WriteString("（技能命中读取失败）\n")
	} else {
		for rows.Next() {
			var skill string
			var n int
			if rows.Scan(&skill, &n) != nil {
				continue
			}
			fmt.Fprintf(&b, "skill:%s count=%d\n", retroJudgeText(skill, 64), n)
		}
		rows.Close()
	}
	if rows, err := pg.QueryContext(ctx, `
SELECT node_id, count(*) FROM task_kb_node_hits WHERE task_id=$1
GROUP BY 1 ORDER BY 2 DESC LIMIT $2`, taskID, retroJudgeHitLimit); err != nil {
		b.WriteString("（知识节点命中读取失败）\n")
	} else {
		for rows.Next() {
			var node string
			var n int
			if rows.Scan(&node, &n) != nil {
				continue
			}
			fmt.Fprintf(&b, "kb:%s count=%d\n", retroJudgeText(node, 80), n)
		}
		rows.Close()
	}

	b.WriteString("\n## findings\n")
	if rows, err := pg.QueryContext(ctx, `
SELECT name, vulnclass, severity, status, summary FROM findings
WHERE task_id=$1 ORDER BY id DESC LIMIT $2`, taskID, retroJudgeFindingLimit); err != nil {
		b.WriteString("（读取失败）\n")
	} else {
		for rows.Next() {
			var fname, vuln, sev, st, summary string
			if rows.Scan(&fname, &vuln, &sev, &st, &summary) != nil {
				continue
			}
			fmt.Fprintf(&b, "%s | %s | %s | %s | %s\n", retroJudgeText(fname, retroJudgeNameMaxRunes),
				retroJudgeText(vuln, 40), retroJudgeText(sev, 20), retroJudgeText(st, 20),
				retroJudgeText(summary, retroJudgeSummaryMaxRunes))
		}
		rows.Close()
	}

	b.WriteString("\n## 题目级活态战果与多阶段效能\n")
	if states, serr := pg.ListTaskChallengeStates(taskID); serr == nil && len(states) > 0 {
		sum := aggregateChallengeStates(states)
		fmt.Fprintf(&b, "汇总: 题数=%d Phase1=%d Phase2=%d 通关=%d Flag=%d/%d 热复用=%d 重启=%d(复用率=%.0f%%) 自动续命=%d 里程碑重置=%d 熔断=%d\n",
			sum.TotalChallenges, sum.Phase1Count, sum.Phase2Count, sum.CompletedCount,
			sum.FlagsSolved, sum.FlagsTotal, sum.HotReuses, sum.ContainerRestarts,
			sum.HotReuseRate*100, sum.AutoContinuations, sum.MilestoneBonuses, sum.CircuitBreaks)
		for _, st := range states {
			fmt.Fprintf(&b, "- %s | phase=%s | flags=%d/%d | footholds=%d tunnels=%d creds=%d hosts=%d | repro=%s\n",
				retroJudgeText(st.ChallengeKey, 40), st.Phase, st.FlagsSolved, st.FlagsTotal,
				len(st.Footholds), len(st.Tunnels), len(st.Creds), len(st.Hosts),
				retroJudgeText(st.ReproScript, 80))
		}
	} else {
		b.WriteString("（无）\n")
	}

	b.WriteString("\n## 可用技能\n")
	names := s.retroJudgeSkillNames()
	if len(names) == 0 {
		b.WriteString("（无）\n")
	}
	for _, n := range names {
		b.WriteString(n + "\n")
	}

	text := b.String()
	if len(text) > retroJudgeEvidenceMaxBytes {
		// 按字节上限截断，但退到最近的 rune 起点，保证不切碎 UTF-8；
		// 截断这一事实必须告诉 Judge，否则它会把「没看到」当成「没发生」。
		cut := retroJudgeEvidenceMaxBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "\n…（证据超限已截断）"
	}
	return text, len(text), nil
}

// ---------- LLM 调用与结构化解析 ----------

func (s *Server) callRetroJudgeLLM(ctx context.Context, evidence string) (string, string, error) {
	prov, cfg, ok := s.globalProvider()
	if !ok {
		return "", "", errRetroJudgeNoLLM
	}
	msg, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
		System:    []string{retroJudgeSystemPrompt},
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock(evidence)}}},
		MaxTokens: retroJudgeMaxTokens,
	})
	if err != nil {
		return "", cfg.Model, err
	}
	var sb strings.Builder
	var thinkSB strings.Builder
	for _, blk := range msg.Content {
		switch blk.Type {
		case llm.BlockText:
			sb.WriteString(blk.Text)
		case llm.BlockThinking:
			thinkSB.WriteString(blk.Text)
		}
	}
	out := strings.TrimSpace(sb.String())
	if out == "" && thinkSB.Len() > 0 {
		// 极少数推理模型误把 JSON 输出在 thinking 块末尾时做只读兜底提取，仍过同一白名单校验。
		out = thinkSB.String()
	}
	return out, cfg.Model, nil
}

// retroJudgeStrategyPatch 把一条策略提案转成 db.TaskStrategyConfig 补丁。
// 键与取值范围与 NormalizeStrategyConfig 对齐；非法一律 false（提案被丢弃），
// 绝不把模型臆造的键写进任务配置。
func retroJudgeStrategyPatch(key string, raw json.RawMessage) (db.TaskStrategyConfig, string, bool) {
	var patch db.TaskStrategyConfig
	switch key {
	case "attitude_strategy":
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return patch, "", false
		}
		switch v {
		case "easy_first", "hard_first", "score_ratio", "balanced":
		default:
			return patch, "", false
		}
		patch.AttitudeStrategy = v
		return patch, v, true
	case "scout_first":
		var v bool
		if json.Unmarshal(raw, &v) != nil {
			return patch, "", false
		}
		patch.ScoutFirst = &v
		return patch, strconv.FormatBool(v), true
	case "easy_concurrency", "medium_concurrency", "hard_concurrency":
		var v int
		if json.Unmarshal(raw, &v) != nil || v < 1 || v > 3 {
			return patch, "", false
		}
		switch key {
		case "easy_concurrency":
			patch.EasyConcurrency = v
		case "medium_concurrency":
			patch.MediumConcurrency = v
		default:
			patch.HardConcurrency = v
		}
		return patch, strconv.Itoa(v), true
	case "scout_slots":
		var v int
		if json.Unmarshal(raw, &v) != nil || v < 0 || v > 2 {
			return patch, "", false
		}
		patch.ScoutSlots = v
		return patch, strconv.Itoa(v), true
	case "network_mode":
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return patch, "", false
		}
		switch v {
		case "auto", "local_online", "remote_offline":
		default:
			return patch, "", false
		}
		patch.NetworkMode = v
		return patch, v, true
	default:
		return patch, "", false
	}
}

var retroThinkTagRe = regexp.MustCompile(`(?is)<think>.*?</think>`)

func stripThinkingTags(s string) string {
	out := retroThinkTagRe.ReplaceAllString(s, "")
	// 若模型未闭合 <think> 且在后面跟了 JSON，保底保留从首个 `{` 开始的内容。
	if idx := strings.Index(strings.ToLower(out), "<think>"); idx >= 0 {
		out = out[:idx] + out[idx+len("<think>"):]
	}
	return strings.TrimSpace(out)
}

// parseRetroJudgeReply 截取 JSON 对象、做字段白名单与取值校验，并给每条提案
// 分配稳定 id（rc-N / kb-N / skill-N / strategy-N）。不合规的条目直接丢弃并记入
// rejected_fields——绝不把模型原文原样落库。
func (s *Server) parseRetroJudgeReply(reply, model string, evidenceBytes int) (retroJudgePayload, error) {
	out := retroJudgePayload{
		Model:             model,
		GeneratedAt:       time.Now().UTC(),
		EvidenceBytes:     evidenceBytes,
		RootCauses:        []retroJudgeRootCause{},
		KBProposals:       []retroJudgeKBProposal{},
		SkillProposals:    []retroJudgeSkillProposal{},
		StrategyProposals: []retroJudgeStrategyProposal{},
		RejectedFields:    []string{},
	}
	cleaned := stripThinkingTags(reply)
	cleaned = stripJSONFence(cleaned)
	start, end := strings.Index(cleaned, "{"), strings.LastIndex(cleaned, "}")
	if start < 0 || end <= start {
		log.Printf("[retro-judge] model=%s returned no JSON object (len=%d)", model, len(reply))
		return out, errRetroJudgeNoJSON
	}
	body := cleaned[start : end+1]

	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		log.Printf("[retro-judge] model=%s JSON unmarshal failed (len=%d): %v", model, len(body), err)
		return out, errRetroJudgeNoJSON
	}
	for key := range top {
		switch key {
		case "root_causes", "kb_proposals", "skill_proposals", "strategy_proposals":
		default:
			out.RejectedFields = append(out.RejectedFields, key)
		}
	}

	var raw struct {
		RootCauses []struct {
			Summary  string   `json:"summary"`
			Detail   string   `json:"detail"`
			Evidence []string `json:"evidence"`
		} `json:"root_causes"`
		KBProposals []struct {
			Name     string          `json:"name"`
			Category string          `json:"category"`
			Kind     string          `json:"kind"`
			Content  string          `json:"content"`
			Playbook json.RawMessage `json:"playbook"`
		} `json:"kb_proposals"`
		SkillProposals []struct {
			SkillName    string `json:"skill_name"`
			Section      string `json:"section"`
			Patch        string `json:"patch"`
			PatchSummary string `json:"patch_summary"`
		} `json:"skill_proposals"`
		StrategyProposals []struct {
			Key    string          `json:"key"`
			Value  json.RawMessage `json:"value"`
			Reason string          `json:"reason"`
		} `json:"strategy_proposals"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return out, errRetroJudgeNoJSON
	}

	for i, rc := range raw.RootCauses {
		if len(out.RootCauses) >= retroJudgeMaxPerCategory {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("root_causes[%d](超出上限)", i))
			break
		}
		summary := retroJudgeText(rc.Summary, retroJudgeSummaryMaxRunes)
		if summary == "" {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("root_causes[%d].summary", i))
			continue
		}
		refs := make([]string, 0, retroJudgeMaxEvidenceRefs)
		for _, ref := range rc.Evidence {
			ref = strings.TrimSpace(ref)
			if len(refs) >= retroJudgeMaxEvidenceRefs {
				break
			}
			if retroJudgeRefRe.MatchString(ref) {
				refs = append(refs, ref)
			}
		}
		out.RootCauses = append(out.RootCauses, retroJudgeRootCause{
			ID:       fmt.Sprintf("rc-%d", len(out.RootCauses)+1),
			Summary:  summary,
			Detail:   retroJudgeText(rc.Detail, retroJudgeDetailMaxRunes),
			Evidence: refs,
		})
	}

	for i, p := range raw.KBProposals {
		if len(out.KBProposals) >= retroJudgeMaxPerCategory {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("kb_proposals[%d](超出上限)", i))
			break
		}
		name := retroJudgeText(p.Name, retroJudgeNameMaxRunes)
		content := retroJudgeText(p.Content, retroJudgeContentMaxRunes)
		if name == "" || content == "" {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("kb_proposals[%d].name/content", i))
			continue
		}
		kind := strings.TrimSpace(p.Kind)
		if kind == "" {
			kind = db.KBKindConcept
		}
		if !retroJudgeKBKinds[kind] {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("kb_proposals[%d].kind", i))
			continue
		}
		category := retroJudgeText(p.Category, retroJudgeCategoryMaxRunes)
		if category == "" {
			category = "misc"
		}
		var playbook json.RawMessage
		if rawPB := strings.TrimSpace(string(p.Playbook)); rawPB != "" && rawPB != "null" && json.Valid(p.Playbook) {
			playbook = p.Playbook
		}
		out.KBProposals = append(out.KBProposals, retroJudgeKBProposal{
			ID:       fmt.Sprintf("kb-%d", len(out.KBProposals)+1),
			Name:     name,
			Category: category,
			Kind:     kind,
			Content:  content,
			Playbook: playbook,
		})
	}

	for i, p := range raw.SkillProposals {
		if len(out.SkillProposals) >= retroJudgeMaxPerCategory {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("skill_proposals[%d](超出上限)", i))
			break
		}
		skill := strings.TrimSpace(p.SkillName)
		patch := strings.TrimSpace(kbRedact(p.Patch))
		if skill == "" || patch == "" {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("skill_proposals[%d].skill_name/patch", i))
			continue
		}
		// 补丁只会「追加进已存在的 SKILL.md」，不能新建技能：目标不存在就丢弃，
		// 否则提案进了队列也永远应用不了。
		if !s.retroJudgeSkillExists(skill) {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("skill_proposals[%d].skill_name", i))
			continue
		}
		if len(patch) > skillProposalApplyMaxBytes {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("skill_proposals[%d].patch(超长)", i))
			continue
		}
		summary := retroJudgeText(p.PatchSummary, retroJudgeSummaryMaxRunes)
		if summary == "" {
			summary = retroJudgeText(patch, retroJudgeSectionMaxRunes)
		}
		out.SkillProposals = append(out.SkillProposals, retroJudgeSkillProposal{
			ID:           fmt.Sprintf("skill-%d", len(out.SkillProposals)+1),
			SkillName:    skill,
			Section:      retroJudgeText(p.Section, retroJudgeSectionMaxRunes),
			Patch:        patch,
			PatchSummary: summary,
		})
	}

	for i, p := range raw.StrategyProposals {
		if len(out.StrategyProposals) >= retroJudgeMaxPerCategory {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("strategy_proposals[%d](超出上限)", i))
			break
		}
		key := strings.TrimSpace(p.Key)
		if _, _, ok := retroJudgeStrategyPatch(key, p.Value); !ok {
			out.RejectedFields = append(out.RejectedFields, fmt.Sprintf("strategy_proposals[%d].key/value", i))
			continue
		}
		out.StrategyProposals = append(out.StrategyProposals, retroJudgeStrategyProposal{
			ID:     fmt.Sprintf("strategy-%d", len(out.StrategyProposals)+1),
			Key:    key,
			Value:  p.Value,
			Reason: retroJudgeText(p.Reason, retroJudgeReasonMaxRunes),
		})
	}

	sort.Strings(out.RejectedFields)
	return out, nil
}

// ---------- 异步状态机 ----------

func (s *Server) runRuntimeRetroJudge(reportID, taskID int64) {
	go func() {
		pg := s.m.pg
		fail := func(msg string) {
			// 失败回写用独立短 ctx：主 ctx 可能已超时，不能因此把失败状态也丢掉。
			fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := pg.FailRuntimeRetroJudge(fctx, reportID, msg); err != nil {
				log.Printf("[retro-judge] 报告 #%d 写失败状态出错: %v", reportID, err)
			}
		}
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[retro-judge] 报告 #%d 崩溃: %v", reportID, rec)
				fail(fmt.Sprintf("Judge 崩溃: %v", rec))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), retroJudgeTimeout)
		defer cancel()

		if err := pg.SetRuntimeRetroJudgeRunning(ctx, reportID); err != nil {
			fail("标记运行中失败: " + err.Error())
			return
		}
		evidence, n, err := s.buildRetroJudgeEvidence(ctx, taskID)
		if err != nil {
			fail("采集复盘证据失败: " + err.Error())
			return
		}
		reply, model, err := s.callRetroJudgeLLM(ctx, evidence)
		if err != nil {
			fail("调用模型失败: " + err.Error())
			return
		}
		payload, err := s.parseRetroJudgeReply(reply, model, n)
		if err != nil {
			fail(err.Error())
			return
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			fail("序列化结果失败: " + err.Error())
			return
		}
		if err := pg.FinishRuntimeRetroJudge(ctx, reportID, raw); err != nil {
			log.Printf("[retro-judge] 报告 #%d 落结果失败: %v", reportID, err)
		}
	}()
}

// POST /api/runtime-retros/{id}/judge — 启动异步 Judge。
func (s *Server) postRuntimeRetroJudge(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	reportID, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	// 归属必须先判：越权/不存在/任务已删一律 404，且要在「有没有模型」之前——否则
	// 没配模型的部署会用一个 503 把「这份复盘存在」泄漏给越权者。
	judge, err := pg.GetRuntimeRetroJudge(r.Context(), reportID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘失败: "+err.Error())
		return
	}
	if judge == nil {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	// 再确认有可用模型才认领：没有模型时不能把状态改成 queued 假装在跑。
	if _, _, ok := s.globalProvider(); !ok {
		writeErr(w, http.StatusServiceUnavailable, "未配置可用的 LLM")
		return
	}
	claimed, notFound, err := pg.ClaimRuntimeRetroJudge(r.Context(), reportID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "启动复盘 Judge 失败: "+err.Error())
		return
	}
	if notFound {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	if !claimed {
		writeErr(w, http.StatusConflict, "复盘 Judge 正在运行")
		return
	}
	// 认领只改 judge_* 列，task_id 不变，沿用上面读到的任务号，不再多查一次。
	s.runRuntimeRetroJudge(reportID, judge.TaskID)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "judge_status": db.RuntimeRetroJudgeQueued})
}

// runtimeRetroJudgeView 把 Judge 状态拼进报告详情；报告不可见时返回 nil。
func (s *Server) runtimeRetroJudgeView(ctx context.Context, reportID, viewerID int64) (map[string]any, error) {
	judge, err := s.m.pg.GetRuntimeRetroJudge(ctx, reportID, viewerID)
	if err != nil || judge == nil {
		return nil, err
	}
	out := map[string]any{
		"status":     judge.Status,
		"error":      judge.Error,
		"updated_at": judge.UpdatedAt,
		"payload":    nil,
		"decisions":  json.RawMessage(judge.Decisions),
	}
	if judge.Status == db.RuntimeRetroJudgeDone && len(judge.Payload) > 0 {
		out["payload"] = json.RawMessage(judge.Payload)
	}
	return out, nil
}

// ---------- 提案人工决策 ----------

// runtimeRetroProposal 找到提案并确认它还没被决策过；返回 (judge, payload, 提案定位)。
func (s *Server) runtimeRetroProposal(w http.ResponseWriter, r *http.Request) (*db.RuntimeRetroJudge, retroJudgePayload, string, bool) {
	pg := s.pg(w)
	if pg == nil {
		return nil, retroJudgePayload{}, "", false
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return nil, retroJudgePayload{}, "", false
	}
	reportID, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return nil, retroJudgePayload{}, "", false
	}
	pid := strings.TrimSpace(r.PathValue("pid"))
	if !retroJudgePIDRe.MatchString(pid) {
		writeErr(w, http.StatusNotFound, "提案不存在")
		return nil, retroJudgePayload{}, "", false
	}
	judge, err := pg.GetRuntimeRetroJudge(r.Context(), reportID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘 Judge 失败: "+err.Error())
		return nil, retroJudgePayload{}, "", false
	}
	if judge == nil {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return nil, retroJudgePayload{}, "", false
	}
	if judge.Status != db.RuntimeRetroJudgeDone {
		writeErr(w, http.StatusConflict, "复盘 Judge 尚未完成")
		return nil, retroJudgePayload{}, "", false
	}
	var decisions map[string]json.RawMessage
	if len(judge.Decisions) > 0 {
		_ = json.Unmarshal(judge.Decisions, &decisions)
	}
	if _, done := decisions[pid]; done {
		writeErr(w, http.StatusConflict, "该提案已处理")
		return nil, retroJudgePayload{}, "", false
	}
	var payload retroJudgePayload
	if err := json.Unmarshal(judge.Payload, &payload); err != nil {
		writeErr(w, http.StatusInternalServerError, "复盘结果损坏")
		return nil, retroJudgePayload{}, "", false
	}
	return judge, payload, pid, true
}

func (s *Server) postRuntimeRetroProposalIgnore(w http.ResponseWriter, r *http.Request) {
	judge, _, pid, ok := s.runtimeRetroProposal(w, r)
	if !ok {
		return
	}
	v, _ := viewerFrom(r)
	decision := retroJudgeDecision{State: "ignored", At: time.Now().UTC()}
	s.finishRetroJudgeDecision(w, r, judge.ReportID, v.ID, pid, decision)
}

func (s *Server) postRuntimeRetroProposalAdopt(w http.ResponseWriter, r *http.Request) {
	judge, payload, pid, ok := s.runtimeRetroProposal(w, r)
	if !ok {
		return
	}
	v, _ := viewerFrom(r)
	var (
		result map[string]any
		err    error
	)
	switch {
	case strings.HasPrefix(pid, "kb-"):
		result, err = s.adoptRetroJudgeKB(r.Context(), judge.ReportID, payload, pid)
	case strings.HasPrefix(pid, "skill-"):
		result, err = s.adoptRetroJudgeSkill(r.Context(), judge.ReportID, v.ID, payload, pid)
	case strings.HasPrefix(pid, "strategy-"):
		result, err = s.adoptRetroJudgeStrategy(judge.TaskID, payload, pid)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "采纳失败: "+err.Error())
		return
	}
	decision := retroJudgeDecision{State: "adopted", At: time.Now().UTC(), Result: result}
	s.finishRetroJudgeDecision(w, r, judge.ReportID, v.ID, pid, decision)
}

func (s *Server) finishRetroJudgeDecision(w http.ResponseWriter, r *http.Request, reportID, viewerID int64, pid string, decision retroJudgeDecision) {
	raw, err := json.Marshal(decision)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "序列化决策失败")
		return
	}
	recorded, notFound, err := s.m.pg.RecordRuntimeRetroJudgeDecision(r.Context(), reportID, viewerID, pid, raw)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "记录决策失败: "+err.Error())
		return
	}
	if notFound {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	if !recorded {
		writeErr(w, http.StatusConflict, "该提案已处理")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "decision": decision})
}

// adoptRetroJudgeKB 把 KB 提案落成 draft 节点。id 带报告与提案命名空间，重复采纳
// 幂等；status 显式写 draft（normalizeKBNode 会把空 status 补成 published）。
func (s *Server) adoptRetroJudgeKB(ctx context.Context, reportID int64, payload retroJudgePayload, pid string) (map[string]any, error) {
	var p *retroJudgeKBProposal
	for i := range payload.KBProposals {
		if payload.KBProposals[i].ID == pid {
			p = &payload.KBProposals[i]
			break
		}
	}
	if p == nil {
		return nil, fmt.Errorf("提案不存在")
	}
	nodeID := fmt.Sprintf("judge-%d-%s", reportID, pid)
	material, err := json.Marshal([]db.KBMaterial{{
		Kind: "doc",
		Ref:  p.Content,
		Note: fmt.Sprintf("LLM Judge 复盘提案（报告 #%d）", reportID),
	}})
	if err != nil {
		return nil, err
	}
	node := db.KBNode{
		ID: nodeID, Name: p.Name, Category: p.Category, Kind: p.Kind,
		Status: db.KBStatusDraft, Source: "agent", Material: material,
	}
	if err := s.m.pg.UpsertKBNode(node); err != nil {
		return nil, err
	}
	return map[string]any{"kind": "kb", "node_id": nodeID, "status": db.KBStatusDraft}, nil
}

// adoptRetroJudgeSkill 把 Skill 提案送进既有 skill_proposals 队列（status=proposed）。
// 落盘仍走既有审批流（POST /api/ctf/skill-proposals/{id}/state），这里绝不直接改
// skills/ 目录。skill_proposals.batch_id 非空外键，因此为该报告建一个专用批次容器
// （request_id 幂等）；它不是评测批次，status 置 canceled 并写明原因，避免被调度。
func (s *Server) adoptRetroJudgeSkill(ctx context.Context, reportID, ownerID int64, payload retroJudgePayload, pid string) (map[string]any, error) {
	var p *retroJudgeSkillProposal
	for i := range payload.SkillProposals {
		if payload.SkillProposals[i].ID == pid {
			p = &payload.SkillProposals[i]
			break
		}
	}
	if p == nil {
		return nil, fmt.Errorf("提案不存在")
	}
	if !s.retroJudgeSkillExists(p.SkillName) {
		return nil, fmt.Errorf("技能不存在: %s", p.SkillName)
	}
	pg := s.m.pg
	requestID := fmt.Sprintf("retro-judge-%d", reportID)
	var batchID int64
	err := pg.QueryRowContext(ctx,
		`SELECT id FROM evaluation_batches WHERE owner_id=$1 AND request_id=$2`, ownerID, requestID).Scan(&batchID)
	if err != nil {
		if err := pg.QueryRowContext(ctx, `
INSERT INTO evaluation_batches(owner_id,title,status,runtime_kind,attempt_timeout_seconds,request_id,block_reason)
VALUES ($1,$2,'canceled','llm_judge',0,$3,'LLM Judge 复盘提案容器：非评测批次，不参与调度')
RETURNING id`, ownerID, fmt.Sprintf("LLM Judge 复盘提案（报告 #%d）", reportID), requestID).Scan(&batchID); err != nil {
			return nil, err
		}
	}
	finding, err := json.Marshal(map[string]any{
		"source":      "llm_judge",
		"report_id":   reportID,
		"proposal_id": pid,
		"summary":     p.PatchSummary,
		"edit":        map[string]any{"section": p.Section},
	})
	if err != nil {
		return nil, err
	}
	// 幂等：同一报告的同一提案已入队就直接返回，不重复落行。
	var existing int64
	if err := pg.QueryRowContext(ctx, `
SELECT id FROM skill_proposals
WHERE owner_id=$1 AND finding->>'source'='llm_judge'
  AND finding->>'report_id'=$2::text AND finding->>'proposal_id'=$3`,
		ownerID, reportID, pid).Scan(&existing); err == nil {
		return map[string]any{"kind": "skill", "proposal_id": existing, "batch_id": batchID, "status": db.SkillProposalProposed}, nil
	}
	id, err := pg.CreateSkillProposal(ownerID, batchID, finding, p.SkillName, p.Patch)
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": "skill", "proposal_id": id, "batch_id": batchID, "status": db.SkillProposalProposed}, nil
}

// adoptRetroJudgeStrategy 把一条策略提案合并进该任务的 strategy_config。
// 只改这一个键；模板侧没有 strategy 存储列，因此不做模板回填。
func (s *Server) adoptRetroJudgeStrategy(taskID int64, payload retroJudgePayload, pid string) (map[string]any, error) {
	var p *retroJudgeStrategyProposal
	for i := range payload.StrategyProposals {
		if payload.StrategyProposals[i].ID == pid {
			p = &payload.StrategyProposals[i]
			break
		}
	}
	if p == nil {
		return nil, fmt.Errorf("提案不存在")
	}
	patch, value, ok := retroJudgeStrategyPatch(p.Key, p.Value)
	if !ok {
		return nil, fmt.Errorf("非法策略键或取值: %s", p.Key)
	}
	updated, _, err := s.updateTaskStrategyConfig(nil, taskID, patch)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"kind":     "strategy",
		"task_id":  idString(taskID),
		"key":      p.Key,
		"value":    value,
		"strategy": updated,
	}, nil
}
