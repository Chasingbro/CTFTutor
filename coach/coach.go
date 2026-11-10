// Package coach 实现路线图 L4 的卡点诊断与复习调度（计划书 §7.5 / §7.6）。
//
// 硬原则：规则先行，LLM 只复核措辞。诊断直接问模型「他卡在哪」只会得到
// 「基础不牢，需要多练」——所以四类卡点全部由轨迹特征判定。
package coach

import (
	"path"
	"strings"
	"time"
)

// BottleneckType 是四类互斥卡点。Unknown 是兜底，需交 LLM 复核且必须引用
// activity.id，LLM 输出不进 CCI。
type BottleneckType string

const (
	TypeT       BottleneckType = "T" // 题型误判：方向完全错
	TypeK       BottleneckType = "K" // 知识缺口：知道要干什么，不知道那个技术
	TypeR       BottleneckType = "R" // 推理断裂：工具都会，串不起来
	TypeX       BottleneckType = "X" // 执行细节：思路对，命令错
	TypeUnknown BottleneckType = "unknown"
)

// Label 返回中文名，复盘报告直接用它。
func (t BottleneckType) Label() string {
	switch t {
	case TypeT:
		return "题型误判"
	case TypeK:
		return "知识缺口"
	case TypeR:
		return "推理断裂"
	case TypeX:
		return "执行细节"
	}
	return "待复核"
}

// Advice 是「该给什么」（计划书 §7.5 第四列）。
func (t BottleneckType) Advice() string {
	switch t {
	case TypeT:
		return "重做 L1 方向提示：只给赛道与题型性质，不给工具名"
	case TypeK:
		return "补知识节点材料，非本题提示"
	case TypeR:
		return "画链路图，让学生自己补缺环"
	case TypeX:
		return "直接指错误点，不扣分"
	}
	return "交 LLM 复核措辞，必须引用轨迹行号"
}

// Activity 是诊断所需的一行轨迹（来自 activity 表的最小子集）。
// Seq 是活动 id，用作「轨迹行号」，报告里引用它。
type Activity struct {
	Seq     int64  `json:"seq"`
	Tool    string `json:"tool"`
	IsError bool   `json:"is_error"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
	// Input 是工具入参摘要（命令、路径等）。用于判定「连续参数错」。
	Input string `json:"input"`
}

// Card 是诊断需要的题目元信息。
type Card struct {
	// MaterialTouched 表示轨迹里是否碰过 assets(role=material)。
	MaterialTouched bool `json:"material_touched"`
	// Checkpoints 按题目定义的顺序排列。
	Checkpoints []string `json:"checkpoints"`
	// HitOrder 是实际命中顺序（按轨迹时间）。
	HitOrder []string `json:"hit_order"`
	// Category 是赛道；用于判定工具与赛道是否匹配。
	Category string `json:"category"`
}

// evidence 是判定依据，报告里要能引用具体行号。
type Evidence struct {
	Seq    int64  `json:"seq"`
	Reason string `json:"reason"`
}

// Diagnosis 是分类结果。
type Diagnosis struct {
	Type     BottleneckType `json:"type"`
	Label    string         `json:"label"`
	Advice   string         `json:"advice"`
	Evidence []Evidence     `json:"evidence"`
	// Remaining 是还差的 checkpoint id 列表。
	Remaining []string `json:"remaining"`
}

// executionTools 是「执行类」工具名集合（用于判定题型误判中的方向错位）。
var executionTools = map[string]bool{
	"bash": true, "http": true, "httpx": true, "curl": true,
	"nmap": true, "write": true, "edit": true, "python": true,
}

// paramErrorTools 是「参数型」工具：报错多为参数/语法问题。
var paramErrorTools = map[string]bool{
	"bash": true, "python": true, "curl": true, "http": true, "nmap": true,
}

// Classify 按计划书 §7.5 的判定顺序执行四类规则。顺序不可调换：
// T 必须先于 K（没看题的人不该被判成知识缺口），X 最后（只差一步最具体）。
func Classify(trace []Activity, card Card) Diagnosis {
	d := Diagnosis{
		Remaining: remainingCheckpoints(card),
	}

	// T · 题型误判：前 8 步没碰过任何 material，或前 5 步没碰 material 且
	// 轨迹太短。这里取更保守的一条：轨迹不足 8 步且没碰 material。
	if !card.MaterialTouched && len(trace) < 8 {
		d.Type = TypeT
		// 报告必须能引用行号：哪怕轨迹为空也要给出一个可追溯的位置（seq=0 表示
		// 「尚无任何工具调用」，前端据此显示为「第 0 行」而不是空白）。
		seq := int64(0)
		if len(trace) > 0 {
			seq = trace[0].Seq
		}
		d.Evidence = []Evidence{{Seq: seq, Reason: "整条轨迹没有接触任何题目附件（material），方向可能从一开始就偏了"}}
		d.finish()
		return d
	}

	// K · 知识缺口：同类命令连续 3 次参数错。
	if seqs := consecutiveParamErrors(trace, 3); len(seqs) > 0 {
		d.Type = TypeK
		for _, s := range seqs {
			d.Evidence = append(d.Evidence, Evidence{Seq: s, Reason: "同类命令连续参数/语法报错"})
		}
		d.finish()
		return d
	}

	// R · 推理断裂：多个 checkpoint 单独命中，但顺序与依赖序不符。
	if len(card.HitOrder) >= 2 && !inDependencyOrder(card.HitOrder, card.Checkpoints) {
		d.Type = TypeR
		d.Evidence = append(d.Evidence, Evidence{
			Seq:    lastSeq(trace),
			Reason: "checkpoint 命中顺序与依赖序不一致：" + strings.Join(card.HitOrder, " → "),
		})
		d.finish()
		return d
	}

	// X · 执行细节：只差最后一步，且错误集中在语法/路径/编码。
	if len(d.Remaining) == 1 && hasExecutionErrors(trace) {
		d.Type = TypeX
		for _, a := range trace {
			if a.IsError && looksLikeSyntaxError(a) {
				d.Evidence = append(d.Evidence, Evidence{Seq: a.Seq, Reason: "最后一步只有语法/路径类报错"})
				break
			}
		}
		d.finish()
		return d
	}

	d.Type = TypeUnknown
	d.Evidence = []Evidence{{Seq: lastSeq(trace), Reason: "四类规则均未命中，需 LLM 复核措辞"}}
	d.finish()
	return d
}

func (d *Diagnosis) finish() {
	d.Label = d.Type.Label()
	d.Advice = d.Type.Advice()
}

func lastSeq(trace []Activity) int64 {
	if len(trace) == 0 {
		return 0
	}
	return trace[len(trace)-1].Seq
}

// consecutiveParamErrors 找「同一工具连续 N 次报错」的窗口，返回窗口内的行号。
// 只统计参数型工具：nmap 连续 DNS 失败是环境问题，不是知识缺口。
func consecutiveParamErrors(trace []Activity, n int) []int64 {
	streakTool := ""
	streak := 0
	var seqs []int64
	for _, a := range trace {
		tool := strings.ToLower(strings.TrimSpace(a.Tool))
		if !a.IsError || !paramErrorTools[tool] {
			streakTool, streak, seqs = "", 0, nil
			continue
		}
		if tool != streakTool {
			streakTool, streak, seqs = tool, 0, nil
		}
		streak++
		seqs = append(seqs, a.Seq)
		if streak >= n {
			return seqs
		}
	}
	return nil
}

// inDependencyOrder 判定命中顺序是否是定义顺序的子序列。
func inDependencyOrder(hitOrder, defined []string) bool {
	rank := make(map[string]int, len(defined))
	for i, id := range defined {
		rank[id] = i
	}
	prev := -1
	for _, id := range hitOrder {
		r, ok := rank[id]
		if !ok {
			continue
		}
		if r < prev {
			return false
		}
		prev = r
	}
	return true
}

func remainingCheckpoints(card Card) []string {
	hit := make(map[string]bool, len(card.HitOrder))
	for _, id := range card.HitOrder {
		hit[id] = true
	}
	var out []string
	for _, id := range card.Checkpoints {
		if !hit[id] {
			out = append(out, id)
		}
	}
	return out
}

// looksLikeSyntaxError 用关键词识别「命令写错」而非「思路错」。
func looksLikeSyntaxError(a Activity) bool {
	text := strings.ToLower(a.Summary + " " + a.Detail + " " + a.Input)
	// "syntaxerror" 与 "syntax error" 都要命中：不同语言/工具的写法不一致。
	for _, kw := range []string{
		"syntax", "command not found", "no such file", "permission denied",
		"invalid option", "unexpected token", "traceback", "not found", "未找到",
		"语法", "路径", "编码", "cannot find", "unknown flag", "invalid",
	} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	// 路径类：出现 Windows 盘符。
	if strings.Contains(text, ":\\") {
		return true
	}
	return false
}

func hasExecutionErrors(trace []Activity) bool {
	for _, a := range trace {
		if a.IsError && looksLikeSyntaxError(a) {
			return true
		}
	}
	return false
}

// TouchedMaterial 用于在构造 Card 时判断轨迹是否碰过附件。
// 判定不看工具名而看路径是否落在附件目录：Bash `cat` 与 Read 都算。
func TouchedMaterial(trace []Activity, materialPaths []string) bool {
	if len(materialPaths) == 0 {
		return false
	}
	for _, a := range trace {
		text := strings.ToLower(a.Input + " " + a.Detail + " " + a.Summary)
		for _, p := range materialPaths {
			if p == "" {
				continue
			}
			if strings.Contains(text, strings.ToLower(path.Clean(p))) {
				return true
			}
		}
	}
	return false
}

// ---------- SM-2 简化版（计划书 §7.6） ----------

// ReviewState 是一个选手在一个知识节点上的复习状态。
type ReviewState struct {
	EF           float64   `json:"ef"`
	IntervalDays int       `json:"interval_days"`
	DueAt        time.Time `json:"due_at"`
	LastResult   string    `json:"last_result"`
}

// NewReviewState 返回初始状态：EF=2.5、间隔 1 天、今天到期。
func NewReviewState(today time.Time) ReviewState {
	return ReviewState{EF: 2.5, IntervalDays: 1, DueAt: today}
}

// UpdateReview 按 SM-2 简化版推进状态。today 由调用方传入，保证测试可复现。
func UpdateReview(s ReviewState, correct bool, today time.Time) ReviewState {
	if correct {
		next := float64(s.IntervalDays) * s.EF
		s.IntervalDays = int(roundHalfUp(next))
		if s.IntervalDays < 1 {
			s.IntervalDays = 1
		}
		s.EF = minFloat(3.0, s.EF+0.1)
		s.LastResult = "correct"
	} else {
		s.IntervalDays = 1
		s.EF = maxFloat(1.3, s.EF-0.2)
		s.LastResult = "wrong"
	}
	if s.IntervalDays > 60 {
		s.IntervalDays = 60
	}
	s.DueAt = today.AddDate(0, 0, s.IntervalDays)
	return s
}

func roundHalfUp(f float64) float64 {
	i := float64(int64(f))
	if f-i >= 0.5 {
		return i + 1
	}
	return i
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// IsDue 报告某节点是否已到复习时间。
func IsDue(s ReviewState, now time.Time) bool {
	return !s.DueAt.After(now)
}

// ---------- 复习题推荐（计划书 §7.6 D6） ----------

// MaterialRef 是知识节点上的一个练习材料。
type MaterialRef struct {
	Kind string `json:"kind"` // doc / challenge / url
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

// RecommendInput 是推荐一次复习题所需的上下文。
type RecommendInput struct {
	// NodeID 是本次错题涉及的知识节点（哑节点如 flag 应已被调用方排除）。
	NodeID string `json:"node_id"`
	// Candidates 是该节点关联的题集。
	Candidates []MaterialRef `json:"candidates"`
	// JustDone 是刚做过的题（推荐时必须排除，避免原题重发）。
	JustDone []string `json:"just_done"`
}

// Recommend 按 §7.6 的四条规则挑一道复习题：
//  1. 取错题涉及的知识节点（调用方已排除哑节点）；
//  2. 从 material 里排除刚做过的题；
//  3. 优先「同一节点 + 不同题型外壳」；
//  4. 没得选就退化成「重做原题但要求零提示」。
//
// 返回的 Reason 说明走了哪条规则，前端直接展示。
func Recommend(in RecommendInput) (pick MaterialRef, reason string, ok bool) {
	done := make(map[string]bool, len(in.JustDone))
	for _, ref := range in.JustDone {
		done[ref] = true
	}
	// 规则 2+3：排除刚做过的，优先 challenge 类（不同题型外壳）。
	var fallback *MaterialRef
	for i := range in.Candidates {
		c := in.Candidates[i]
		if c.Ref == "" || done[c.Ref] {
			continue
		}
		if c.Kind == "challenge" {
			return c, "同知识节点、不同题目的练习", true
		}
		if fallback == nil {
			fallback = &in.Candidates[i]
		}
	}
	if fallback != nil {
		return *fallback, "同知识节点的参考资料（没有其它题目可选）", true
	}
	// 规则 4：退化路径——重做原题，但要求零提示。
	if len(in.JustDone) > 0 {
		return MaterialRef{Kind: "challenge", Ref: in.JustDone[0], Note: "重做原题，要求零提示"},
			"没有其它练习可选，重做原题但要求零提示", true
	}
	return MaterialRef{}, "该节点还没有可用的练习材料", false
}
