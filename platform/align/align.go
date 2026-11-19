// Package align 是平台字段 → 本地字段的纯函数映射；未知值进 pending，
// 绝不静默归 misc（D2 spec §6）。
package align

import (
	"strings"

	"github.com/Chasingbro/ctftutor/platform"
)

type FieldStatus string

const (
	Aligned FieldStatus = "aligned"
	Pending FieldStatus = "pending"
)

type Field struct {
	Raw    any         `json:"raw"`
	Mapped any         `json:"mapped"`
	Status FieldStatus `json:"status"`
	Reason string      `json:"reason"`
}

type Result struct {
	Fields         map[string]Field `json:"fields"`
	SuiteMode      string           `json:"suite_mode"`
	SubmissionType string           `json:"submission_type"`
	Status         string           `json:"status"`
}

var categories = map[string]string{
	"web": "web", "pwn": "pwn", "rev": "rev", "reverse": "rev", "re": "rev",
	"crypto": "crypto", "misc": "misc", "forensics": "forensics", "forensic": "forensics",
}

func CanonicalCategory(raw string) (string, bool) {
	v, ok := categories[strings.ToLower(strings.TrimSpace(raw))]
	return v, ok
}

var difficulties = map[string]string{
	"easy": "easy", "简单": "easy", "入门": "easy",
	"medium": "medium", "中等": "medium", "normal": "medium",
	"hard": "hard", "困难": "hard", "difficult": "hard",
}

func Evaluate(ch platform.Challenge) Result {
	r := Result{Fields: map[string]Field{}, SubmissionType: "unknown", SuiteMode: "unknown"}
	if cat, ok := CanonicalCategory(ch.Category); ok {
		r.Fields["category"] = Field{Raw: ch.Category, Mapped: cat, Status: Aligned}
	} else {
		r.Fields["category"] = Field{Raw: ch.Category, Status: Pending, Reason: "未知赛道，需人工 override"}
	}
	if diff, ok := difficulties[strings.ToLower(strings.TrimSpace(ch.Difficulty))]; ok {
		r.Fields["difficulty"] = Field{Raw: ch.Difficulty, Mapped: diff, Status: Aligned}
	} else {
		r.Fields["difficulty"] = Field{Raw: ch.Difficulty, Status: Pending, Reason: "未知难度，需人工 override"}
	}
	// 中立 DTO 的 SubmissionType 可能为空（平台未提供），缺省按 flag（R4 裁定）。
	st := strings.TrimSpace(ch.SubmissionType)
	if st == "" {
		st = "flag"
	}
	if st == "flag" {
		r.SubmissionType = "flag"
		r.Fields["submission"] = Field{Raw: st, Mapped: "flag", Status: Aligned}
	} else {
		r.Fields["submission"] = Field{Raw: st, Status: Pending, Reason: "v1 仅支持 flag 题"}
	}
	ids := map[string]bool{}
	dup := false
	for _, sf := range ch.SubFlags {
		if sf.ID == "" || ids[sf.ID] {
			dup = true
		}
		ids[sf.ID] = true
	}
	switch {
	case len(ch.SubFlags) == 0:
		r.SuiteMode = "single"
	case dup:
		r.SuiteMode = "unknown"
		r.Fields["suite"] = Field{Raw: len(ch.SubFlags), Status: Pending, Reason: "sub_flags id 缺失或重复"}
	case ch.FlagCompletionMode == "any":
		r.SuiteMode = "any"
	case ch.FlagCompletionMode == "all":
		r.SuiteMode = "all"
	default:
		r.SuiteMode = "unknown"
		r.Fields["suite"] = Field{Raw: ch.FlagCompletionMode, Status: Pending, Reason: "未知 flag_completion_mode"}
	}
	r.Status = statusOf(r.Fields)
	return r
}

func ApplyOverride(r Result, ov map[string]string) Result {
	// 深拷贝 fields：调用方的原 Result 必须保持不变（同一账本可能被多个 override 复用）。
	fields := make(map[string]Field, len(r.Fields))
	for k, v := range r.Fields {
		fields[k] = v
	}
	r.Fields = fields
	for key, val := range ov {
		f, ok := r.Fields[key]
		if !ok || f.Status != Pending {
			continue
		}
		switch key {
		case "category":
			if v, ok := CanonicalCategory(val); ok {
				f.Mapped, f.Status, f.Reason = v, Aligned, "人工 override"
				r.Fields[key] = f
			}
		case "difficulty":
			if v, ok := difficulties[strings.ToLower(strings.TrimSpace(val))]; ok {
				f.Mapped, f.Status, f.Reason = v, Aligned, "人工 override"
				r.Fields[key] = f
			}
		}
	}
	r.Status = statusOf(r.Fields)
	return r
}

func statusOf(fields map[string]Field) string {
	for _, f := range fields {
		if f.Status == Pending {
			return "pending"
		}
	}
	return "aligned"
}
