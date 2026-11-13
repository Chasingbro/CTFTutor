package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestKBPublishIssuesV2RequiresReportAndLogFinding(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK",
			LogFindings: nil, Decision: "",
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	joined := strings.Join(issues, " ")
	for _, want := range []string{"report.goal", "日志解读", "判断与下一步"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %v", want, issues)
		}
	}
}

func TestKBPublishIssuesV2ExemptsFoldedStepsFromLogGate(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, Folded: true,
			LogFull: "HTTP/1.1 404 Not Found", LogFindings: nil, Decision: "",
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if len(issues) != 0 {
		t.Fatalf("folded step should not trip the writeup gate: %v", issues)
	}
}

func TestKBPublishIssuesV2StillBlocksUnfoldedLog(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, Folded: false,
			LogFull: "HTTP/1.1 404 Not Found", LogFindings: nil, Decision: "",
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	joined := strings.Join(issues, " ")
	for _, want := range []string{"日志解读", "判断与下一步"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %v", want, issues)
		}
	}
}

func TestKBPublishIssuesV2RequiresSnapshotForToolStep(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1},
			Goal: "确认目录可枚举", Decision: "换字典继续扫",
		}},
	}
	issues := kbWriteupPublishIssues(detail, kbTestRedactor())
	if !strings.Contains(strings.Join(issues, " "), "缺少命令或日志快照") {
		t.Fatalf("tool step without snapshot should be rejected: %v", issues)
	}
}

func TestKBPublishIssuesV2RequiresReasoningGoalAndDecision(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: nil, Goal: "", Decision: "",
		}},
	}
	issues := kbWriteupPublishIssues(detail, kbTestRedactor())
	if !strings.Contains(strings.Join(issues, " "), "纯推理步骤缺少目的或判断") {
		t.Fatalf("reasoning step without goal/decision should be rejected: %v", issues)
	}

	detail.Steps[0].Goal = "先判断是否值得尝试备份目录"
	detail.Steps[0].Decision = "值得，下一步直接请求备份文件"
	if issues := kbWriteupPublishIssues(detail, kbTestRedactor()); len(issues) != 0 {
		t.Fatalf("complete reasoning step should publish: %v", issues)
	}
}

func TestKBPublishIssuesV1Unchanged(t *testing.T) {
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: "kb-extract-v1"},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK",
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if len(issues) != 0 {
		t.Fatalf("v1 should not get v2 issues: %v", issues)
	}
}

func TestKBStepInputFromPatchPreservesWriteupFields(t *testing.T) {
	old := &db.KBStep{
		Goal: "old goal", Command: "old cmd", LogFull: "old log", LogTruncated: true,
		LogFindings: []db.KBLogFinding{{Line: "line", Meaning: "m"}},
		Decision:    "old decision",
	}
	in := kbStepInputFromPatch(kbStepPatch{StepNo: 1, Title: "t"}, old)
	if in.Goal != old.Goal || in.Command != old.Command || in.LogFull != old.LogFull ||
		!in.LogTruncated || len(in.LogFindings) != 1 || in.Decision != old.Decision {
		t.Fatalf("writeup fields not preserved: %+v", in)
	}

	empty := ""
	in2 := kbStepInputFromPatch(kbStepPatch{StepNo: 1, Goal: &empty}, old)
	if in2.Goal != "" {
		t.Fatalf("explicit empty goal should win: %+v", in2)
	}
}
