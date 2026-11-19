// Package score 实现路线图 L3 的部分给分（计划书 §7.4）。
//
// 确定性保证：所有输入显式传入，Compute 内无时间依赖、无随机、无 LLM、
// 不查数据库。同一轨迹两次计算必然相同，这直接满足验收判据 G3。
package score

import (
	"errors"
	"math"
	"sort"
)

// Weights 是 CCI 的三项权重。默认 (0.60, 0.20, 0.20)。
type Weights struct {
	C float64 `json:"c"`
	E float64 `json:"e"`
	H float64 `json:"h"`
}

// 权重档位（计划书 §7.4，沿用路线图的调整区间）。
var (
	WeightsBeginner    = Weights{C: 0.50, E: 0.10, H: 0.40} // 入门
	WeightsDefault     = Weights{C: 0.60, E: 0.20, H: 0.20} // 默认
	WeightsCompetition = Weights{C: 0.55, E: 0.35, H: 0.10} // 备赛
)

// Normalize 把权重归一化到和为 1；非法输入回落到默认档。
func (w Weights) Normalize() Weights {
	total := w.C + w.E + w.H
	if total <= 0 || math.IsNaN(total) || math.IsInf(total, 0) {
		return WeightsDefault
	}
	return Weights{C: w.C / total, E: w.E / total, H: w.H / total}
}

// Checkpoint 是评分视角的一个可判定进度及其贡献。
type Checkpoint struct {
	ID     string  `json:"id"`
	Weight float64 `json:"weight"`
	Hit    bool    `json:"hit"`
}

// Input 是计算 CCI 所需的全部数据，全部来自数据库的已存值。
type Input struct {
	Checkpoints  []Checkpoint `json:"checkpoints"`
	Steps        int          `json:"steps"`         // activity 中 tool_use 去重计数
	ShortestPath int          `json:"shortest_path"` // challenge_card.shortest_path
	HintsUsed    int          `json:"hints_used"`    // consumed hint 节点数
	HintBudget   int          `json:"hint_budget"`   // challenge_card.hint_budget
	Weights      Weights      `json:"weights"`
	// HintCapped 为 true 时总分封顶 40（计划书 §6.2 L4 与预算耗尽）。
	HintCapped bool `json:"hint_capped"`
}

// Breakdown 是 CCI 的中间量，展示与复盘都需要逐项可见。
type Breakdown struct {
	CCI          float64 `json:"cci"`
	C            float64 `json:"c"`
	E            float64 `json:"e"`
	H            float64 `json:"h"`
	HintsUsed    int     `json:"hints_used"`
	HintBudget   int     `json:"hint_budget"`
	Steps        int     `json:"steps"`
	ShortestPath int     `json:"shortest_path"`
	Capped       bool    `json:"capped"`
}

// hintCapCCI 是提示相关的总分上限（计划书 §6.2）。
const hintCapCCI = 40.0

// ErrNoCheckpoints 表示题目没定义 checkpoint，无法计算覆盖率项。
var ErrNoCheckpoints = errors.New("题目未定义 checkpoint，无法评分")

// Compute 计算简化的 CCI：
//
//	CCI = 100 × ( wC·C + wE·E + wH·(1 − H/Hmax) )
//	C = Σ(hit_i · w_i) / Σ(w_i)
//	E = min(1, shortest_path / steps)
//	H = 已用提示数 / hint_budget
func Compute(in Input) (Breakdown, error) {
	if len(in.Checkpoints) == 0 {
		return Breakdown{}, ErrNoCheckpoints
	}
	out := Breakdown{
		HintsUsed: in.HintsUsed, HintBudget: in.HintBudget,
		Steps: in.Steps, ShortestPath: in.ShortestPath,
	}

	// C：加权 checkpoint 覆盖率。权重缺失按 1 计，保证分母不为 0。
	var hitWeight, totalWeight float64
	for _, cp := range in.Checkpoints {
		w := cp.Weight
		if w <= 0 {
			w = 1
		}
		totalWeight += w
		if cp.Hit {
			hitWeight += w
		}
	}
	if totalWeight > 0 {
		out.C = hitWeight / totalWeight
	}

	// E：路径效率。没有标最短路径时按中性值 1 处理（不奖励也不惩罚）；
	// steps=0 时同样不惩罚——零步通常意味着轨迹还没开始。
	if in.ShortestPath > 0 && in.Steps > 0 {
		out.E = math.Min(1, float64(in.ShortestPath)/float64(in.Steps))
	} else {
		out.E = 1
	}

	// H：提示消耗比。预算为 0 时视作用满（防止除零，也符合「无预算=不能要提示」）。
	if in.HintBudget <= 0 {
		out.H = 1
	} else {
		out.H = math.Min(1, float64(in.HintsUsed)/float64(in.HintBudget))
	}

	w := in.Weights.Normalize()
	raw := 100 * (w.C*out.C + w.E*out.E + w.H*(1-out.H))
	if in.HintCapped && raw > hintCapCCI {
		raw = hintCapCCI
		out.Capped = true
	}
	// 保留两位小数，避免浮点尾差让「同一轨迹两次分数差 = 0」的断言变得脆弱。
	out.CCI = math.Round(raw*100) / 100
	return out, nil
}

// HintCapFor 返回某题目下的 CCI 封顶值。预算耗尽或看过 L4 时封顶 40，
// 其余情况不封顶（返回 100）。
func HintCapFor(hintsUsed, hintBudget int, sawL4 bool) float64 {
	if sawL4 || (hintBudget > 0 && hintsUsed >= hintBudget) {
		return hintCapCCI
	}
	return 100
}

// Anchors 是三档基准轨迹，用于单调性校准（计划书 §7.4 验收项）。
type Anchor struct {
	Name  string  `json:"name"`
	Input Input   `json:"input"`
	CCI   float64 `json:"cci"`
}

// Calibrate 计算三条锚点并检查单调性 CCI(新手) < CCI(中等) < CCI(高手)。
// 不成立时返回 false 与原因——此时应该调权重，不要改公式结构。
func Calibrate(anchors []Input) ([]Anchor, bool, string) {
	names := []string{"新手", "中等", "高手"}
	out := make([]Anchor, 0, len(anchors))
	for i, in := range anchors {
		b, err := Compute(in)
		if err != nil {
			return nil, false, err.Error()
		}
		name := "轨迹"
		if i < len(names) {
			name = names[i]
		}
		out = append(out, Anchor{Name: name, Input: in, CCI: b.CCI})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CCI < out[j].CCI })
	for i := 1; i < len(out); i++ {
		if !(out[i-1].CCI < out[i].CCI) {
			return out, false, "锚点分数未单调递增"
		}
	}
	return out, true, ""
}
