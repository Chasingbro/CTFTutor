package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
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

func TestKBPublishIssuesV3StillGated(t *testing.T) {
	detail := &db.KBPackDetail{
		Pack:  db.KBPack{PromptVersion: "kb-extract-v3"},
		Steps: []db.KBStep{{StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK"}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if !hasIssueMentioning(issues, "report") {
		t.Fatalf("v3 pack with empty report must be gated: %v", issues)
	}
}

func TestKBPublishIssuesUnknownVersionFailsClosed(t *testing.T) {
	detail := &db.KBPackDetail{
		Pack:  db.KBPack{PromptVersion: "custom-format"},
		Steps: []db.KBStep{{StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK"}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if !hasIssueMentioning(issues, "report") {
		t.Fatalf("unknown non-empty version must be gated: %v", issues)
	}
}

func hasIssueMentioning(issues []string, substr string) bool {
	for _, issue := range issues {
		if strings.Contains(issue, substr) {
			return true
		}
	}
	return false
}

// 日志解读的 line 以 "token=" 结尾、meaning 以中文开头，拼接后会被误判成凭据赋值；
// 逐字段扫描后不得再产生「凭据字段」类问题。
func TestKBPublishIssuesV2DoesNotCrossJoinLogFindings(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1},
			LogFull: "GET /api?token=",
			LogFindings: []db.KBLogFinding{{
				Line:    "token=",
				Meaning: "正则没匹配到 user_token，需要看源码",
			}},
			Decision: "正则没匹配到 user_token，需要看源码",
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if joined := strings.Join(issues, " "); strings.Contains(joined, "凭据字段") {
		t.Fatalf("field boundary should not be treated as a secret assignment: %v", issues)
	}
}

// 报告 goal 里的 "flag{" 与另一字段里的 "}" 拼接后会被当成 flag 形态；
// 逐字段扫描后不得再产生「包含 flag 形态」问题。
func TestKBPublishIssuesV2DoesNotCrossJoinReportFields(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "命中 flag{ 作为成功判据",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接拿到目标文件}",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
	}
	issues := kbWriteupPublishIssues(detail, kbTestRedactor())
	if joined := strings.Join(issues, " "); strings.Contains(joined, "包含 flag 形态") {
		t.Fatalf("report fields should be scanned separately: %v", issues)
	}
}

// 真实的 Bearer 凭据仍必须在逐字段扫描下被拦住。
func TestKBPublishIssuesV2StillFlagsBearerInStep(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1},
			Command:  `curl -H "Authorization: Bearer abcdefghijklmnop" /api/me`,
			LogFull:  "HTTP/1.1 200 OK",
			Decision: "拿到当前用户信息，下一步换 id 试越权",
		}},
	}
	issues := kbWriteupPublishIssues(detail, kbTestRedactor())
	if joined := strings.Join(issues, " "); !strings.Contains(joined, "Bearer 凭据") {
		t.Fatalf("real bearer credential should still be blocked: %v", issues)
	}
}

// kbNodeScanTeaching 造一份 teaching 完整、可用于发布校验的节点内容。
func kbNodeScanTeaching(def string, proc []string, recognition string) json.RawMessage {
	raw, _ := json.Marshal(db.KBTeaching{
		Definition:  def,
		Recognition: []string{recognition},
		Procedure:   proc,
		Tools:       []string{"curl"},
		Pitfalls:    []string{"编码不一致导致回显判断错位"},
	})
	return raw
}

// teaching 是 JSON：definition 里的 "flag{" 与 procedure 独立项 "}" 属于不同字段，
// 逐字段扫描后不得拼成 flag 形态。
func TestKBPublishIssuesV2DoesNotCrossJoinTeachingFields(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, Folded: true,
			LogFull: "HTTP/1.1 404 Not Found",
		}},
		Nodes: []db.KBNode{{
			ID: "concept-field-boundary", Name: "字段边界", Kind: db.KBKindConcept,
			Teaching: kbNodeScanTeaching("命中 flag{ 作为判据", []string{"准备字典", "发送请求", "}"}, "响应体回显可控"),
		}},
		PackNodes: []db.KBPackNode{{
			NodeID: "concept-field-boundary", Role: "introduced",
			Evidence: json.RawMessage(`{"activity_ids":[1]}`),
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if joined := strings.Join(issues, " "); strings.Contains(joined, "未脱敏") {
		t.Fatalf("teaching fields should be scanned separately: %v", issues)
	}
}

// 逐字段扫描不能放过单字段内真实的 flag 形态。
func TestKBPublishIssuesV2StillFlagsFlagInTeachingField(t *testing.T) {
	report, _ := json.Marshal(db.KBPackReport{
		Goal:       "读取 robots.txt 后找到备份目录并拿到 flag",
		Plan:       []string{"端口与目录枚举", "尝试失败路径并记录", "读取备份文件"},
		Conclusion: "备份目录未做访问控制，直接读到 flag",
	})
	detail := &db.KBPackDetail{
		Pack: db.KBPack{PromptVersion: kbPromptVersion, Report: report},
		Steps: []db.KBStep{{
			StepNo: 1, ActivityIDs: []int64{1}, Folded: true,
			LogFull: "HTTP/1.1 404 Not Found",
		}},
		Nodes: []db.KBNode{{
			ID: "concept-real-flag", Name: "真实 flag", Kind: db.KBKindConcept,
			Teaching: kbNodeScanTeaching("提交 flag{abc123} 通过", []string{"准备字典", "发送请求", "读取响应"}, "响应体含目标串"),
		}},
		PackNodes: []db.KBPackNode{{
			NodeID: "concept-real-flag", Role: "introduced",
			Evidence: json.RawMessage(`{"activity_ids":[1]}`),
		}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	joined := strings.Join(issues, " ")
	if !strings.Contains(joined, "节点 concept-real-flag 未脱敏") {
		t.Fatalf("real flag in a teaching field should still be blocked: %v", issues)
	}
	if n := strings.Count(joined, "未脱敏"); n != 1 {
		t.Fatalf("hit should be reported once, got %d: %v", n, issues)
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
