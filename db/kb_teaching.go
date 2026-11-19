package db

import (
	"encoding/json"
	"fmt"
	"strings"
)

// KBTeachingExample 是 teaching.examples 的一项。
type KBTeachingExample struct {
	PackID      int64   `json:"pack_id,omitempty"`
	TaskID      int64   `json:"task_id,omitempty"`
	StepNo      int     `json:"step_no,omitempty"`
	ActivityIDs []int64 `json:"activity_ids,omitempty"`
}

// KBTeaching 是 kb_nodes.teaching 的结构（计划书 §6.3 / §6.8）。
type KBTeaching struct {
	Definition  string              `json:"definition"`
	Recognition []string            `json:"recognition"`
	Procedure   []string            `json:"procedure"`
	Tools       []string            `json:"tools"`
	Pitfalls    []string            `json:"pitfalls"`
	Examples    []KBTeachingExample `json:"examples"`
	Confidence  float64             `json:"confidence,omitempty"`
}

// ParseKBTeaching 解析 teaching JSON；非法 JSON 返回空结构。
func ParseKBTeaching(raw json.RawMessage) KBTeaching {
	var t KBTeaching
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &t)
	}
	return t
}

func nonEmpty(items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// NormalizeKBTeaching 去掉空白项并把 nil 切片归一成空数组。
func NormalizeKBTeaching(t KBTeaching) KBTeaching {
	t.Definition = strings.TrimSpace(t.Definition)
	t.Recognition = nonEmpty(t.Recognition)
	t.Procedure = nonEmpty(t.Procedure)
	t.Tools = nonEmpty(t.Tools)
	t.Pitfalls = nonEmpty(t.Pitfalls)
	if t.Recognition == nil {
		t.Recognition = []string{}
	}
	if t.Procedure == nil {
		t.Procedure = []string{}
	}
	if t.Tools == nil {
		t.Tools = []string{}
	}
	if t.Pitfalls == nil {
		t.Pitfalls = []string{}
	}
	if t.Examples == nil {
		t.Examples = []KBTeachingExample{}
	}
	return t
}

// ValidateKBTeaching 返回硬性错误（发布前必须为空）。粒度上下限用
// Warnings 报告，严重超限由调用方决定是否拒绝。
func ValidateKBTeaching(kind string, t KBTeaching) []string {
	t = NormalizeKBTeaching(t)
	var errs []string
	if !ValidKBKind(kind) {
		errs = append(errs, "kind 必须是 concept/technique/tool/heuristic")
	}
	if t.Definition == "" {
		errs = append(errs, "definition 不能为空")
	} else if len([]rune(t.Definition)) > 120 {
		errs = append(errs, "definition 超过 120 字")
	}
	if len(t.Recognition) == 0 {
		errs = append(errs, "recognition 至少 1 条")
	}
	if len(t.Recognition) > 3 {
		errs = append(errs, "recognition 最多 3 条")
	}
	minProc := 3
	if kind == KBKindTool || kind == KBKindHeuristic {
		minProc = 1
	}
	if len(t.Procedure) < minProc {
		errs = append(errs, fmt.Sprintf("procedure 至少 %d 步", minProc))
	}
	if len(t.Procedure) > 8 {
		errs = append(errs, "procedure 最多 8 步")
	}
	if len(t.Pitfalls) == 0 {
		errs = append(errs, "pitfalls 至少 1 条")
	}
	if len(t.Pitfalls) > 3 {
		errs = append(errs, "pitfalls 最多 3 条")
	}
	if len(t.Tools) > 3 {
		errs = append(errs, "tools 最多 3 个")
	}
	if kind == KBKindTechnique && len(t.Tools) == 0 {
		errs = append(errs, "technique 至少绑定 1 个工具")
	}
	return errs
}

// KBTeachingWarnings 返回不阻断发布、但审阅时应展示的粒度提醒。
func KBTeachingWarnings(kind string, t KBTeaching) []string {
	t = NormalizeKBTeaching(t)
	var warns []string
	if len(t.Procedure) > 6 && kind != KBKindTool {
		warns = append(warns, "procedure 超过 6 步，考虑拆分节点")
	}
	if len(t.Recognition) > 2 {
		warns = append(warns, "recognition 超过 2 条，注意保持识别信号简短")
	}
	if len(t.Pitfalls) > 2 {
		warns = append(warns, "pitfalls 超过 2 条，优先保留高频坑")
	}
	return warns
}

// KBTeachingComplete 报告六项必填是否齐全（用于发布前检查）。
func KBTeachingComplete(kind string, raw json.RawMessage) bool {
	return len(ValidateKBTeaching(kind, ParseKBTeaching(raw))) == 0
}
