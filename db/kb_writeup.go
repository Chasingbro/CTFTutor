package db

import (
	"encoding/json"
	"strings"
)

// KBLogFindingMax 是单步日志解读的条数上限（计划书 §5）。
const KBLogFindingMax = 6

// KBPackDecision 是 report.decisions 的一项：某步看到什么、怎么判断、选了哪条路。
type KBPackDecision struct {
	StepNo    int    `json:"step_no"`
	Signal    string `json:"signal"`
	Judgement string `json:"judgement"`
	Choice    string `json:"choice"`
}

// KBPackPitfall 是 report.pitfalls 的一项：现象、原因、修法。
type KBPackPitfall struct {
	Symptom string `json:"symptom"`
	Cause   string `json:"cause"`
	Fix     string `json:"fix"`
}

// KBPackReport 是知识包的整篇报告（goal/environment/prerequisites/plan/
// decisions/pitfalls/conclusion/reuse），JSON tag 即 API 与库内字段名。
type KBPackReport struct {
	Goal          string           `json:"goal"`
	Environment   []string         `json:"environment"`
	Prerequisites []string         `json:"prerequisites"`
	Plan          []string         `json:"plan"`
	Decisions     []KBPackDecision `json:"decisions"`
	Pitfalls      []KBPackPitfall  `json:"pitfalls"`
	Conclusion    string           `json:"conclusion"`
	Reuse         []string         `json:"reuse"`
}

// KBLogFinding 是一条关键日志行与它的解读；Line 可为空，表示不带具体行的总体解读。
type KBLogFinding struct {
	Line    string `json:"line"`
	Meaning string `json:"meaning"`
}

// ParseKBPackReport 解析报告 JSON；非法 JSON 返回归一后的空结构。
func ParseKBPackReport(raw json.RawMessage) KBPackReport {
	var r KBPackReport
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &r)
	}
	return NormalizeKBPackReport(r)
}

// NormalizeKBPackReport 去空白、丢空条目，并把 nil 切片归一成空数组。
func NormalizeKBPackReport(r KBPackReport) KBPackReport {
	r.Goal = strings.TrimSpace(r.Goal)
	r.Environment = nonEmpty(r.Environment)
	r.Prerequisites = nonEmpty(r.Prerequisites)
	r.Plan = nonEmpty(r.Plan)
	r.Conclusion = strings.TrimSpace(r.Conclusion)
	r.Reuse = nonEmpty(r.Reuse)
	if r.Environment == nil {
		r.Environment = []string{}
	}
	if r.Prerequisites == nil {
		r.Prerequisites = []string{}
	}
	if r.Plan == nil {
		r.Plan = []string{}
	}
	if r.Reuse == nil {
		r.Reuse = []string{}
	}

	decisions := make([]KBPackDecision, 0, len(r.Decisions))
	for _, d := range r.Decisions {
		d.Signal = strings.TrimSpace(d.Signal)
		d.Judgement = strings.TrimSpace(d.Judgement)
		d.Choice = strings.TrimSpace(d.Choice)
		if d.Signal == "" && d.Judgement == "" && d.Choice == "" {
			continue
		}
		decisions = append(decisions, d)
	}
	r.Decisions = decisions

	pitfalls := make([]KBPackPitfall, 0, len(r.Pitfalls))
	for _, p := range r.Pitfalls {
		p.Symptom = strings.TrimSpace(p.Symptom)
		p.Cause = strings.TrimSpace(p.Cause)
		p.Fix = strings.TrimSpace(p.Fix)
		if p.Symptom == "" && p.Cause == "" && p.Fix == "" {
			continue
		}
		pitfalls = append(pitfalls, p)
	}
	r.Pitfalls = pitfalls
	return r
}

// ValidateKBPackReport 返回硬性错误（goal/plan/conclusion 必填）。stepCount 与
// KBPackReportWarnings 保持同签名；步骤引用越界只作 warning 处理。
func ValidateKBPackReport(r KBPackReport, stepCount int) []string {
	r = NormalizeKBPackReport(r)
	var errs []string
	if r.Goal == "" {
		errs = append(errs, "report.goal 不能为空")
	}
	if len(r.Plan) == 0 {
		errs = append(errs, "report.plan 至少 1 条")
	}
	if r.Conclusion == "" {
		errs = append(errs, "report.conclusion 不能为空")
	}
	return errs
}

// KBPackReportWarnings 返回不阻断发布、但审阅时应展示的粒度提醒。
func KBPackReportWarnings(r KBPackReport, stepCount int) []string {
	r = NormalizeKBPackReport(r)
	var warns []string
	if len(r.Plan) > 0 && len(r.Plan) < 3 {
		warns = append(warns, "report.plan 少于 3 条，建议补齐总体思路")
	}
	if len(r.Plan) > 6 {
		warns = append(warns, "report.plan 超过 6 条，建议合并")
	}
	for _, d := range r.Decisions {
		if stepCount > 0 && (d.StepNo < 1 || d.StepNo > stepCount) {
			warns = append(warns, "report.decisions 引用了不存在的步骤")
			break
		}
	}
	return warns
}

// ParseKBLogFindings 解析 log_findings JSON 并归一；非法 JSON 返回空切片。
func ParseKBLogFindings(raw json.RawMessage) []KBLogFinding {
	var items []KBLogFinding
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &items)
	}
	return NormalizeKBLogFindings(items)
}

// NormalizeKBLogFindings 去空白、丢掉空 meaning 的条目并截到 KBLogFindingMax 条，保持原顺序。
func NormalizeKBLogFindings(items []KBLogFinding) []KBLogFinding {
	out := make([]KBLogFinding, 0, len(items))
	for _, f := range items {
		f.Line = strings.TrimSpace(f.Line)
		f.Meaning = strings.TrimSpace(f.Meaning)
		if f.Meaning == "" {
			continue
		}
		out = append(out, f)
		if len(out) >= KBLogFindingMax {
			break
		}
	}
	return out
}

// KBLogFindingsJSON 归一后序列化为 JSON 文本，用于写库。
func KBLogFindingsJSON(items []KBLogFinding) string {
	items = NormalizeKBLogFindings(items)
	raw, _ := json.Marshal(items)
	return string(raw)
}
