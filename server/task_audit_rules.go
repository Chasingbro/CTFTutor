package server

// 任务级只读运行审计的确定性规则层。
//
// 只把已分类的活动压成有限枚举；上下文重叠等没有确定性依据的类别不猜测。
// 规则只依赖系统审计计划已代码核对的字符串/字段（activity.kind / is_error /
// summary 前缀），不读取 detail/input，也不持久化任何原文。

import (
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// taskAuditCandidate 是规则层输出，字段全部封闭：证据编号只来自 activity id。
type taskAuditCandidate struct {
	EvidenceID    string
	RuleID        string
	Reason        string
	Count         int
	SourceEventID int64
	Coverage      string
}

const (
	// taskAuditPlatformBlockMarker 是 platform 管控 hook 的固定前缀（guard/guard.go）。
	taskAuditPlatformBlockMarker = "Blocked by hook: 【CTFTutor 平台管控"

	// taskAuditCallVolumeDefault 是「异常调用量提示」的固定阈值；这是提示，不是统计异常。
	taskAuditCallVolumeDefault = 50
)

// isPauseOrStop 排除正常暂停/人工停止：它们不是运行异常。
func isPauseOrStop(summary string) bool {
	for _, marker := range []string{"用户暂停", "人工停止", "任务暂停", "paused by user"} {
		if strings.Contains(summary, marker) {
			return true
		}
	}
	return false
}

// isToolFailureSummary 只匹配系统审计已核对的工具失败信号。
func isToolFailureSummary(summary string) bool {
	for _, prefix := range []string{
		"Command timed out",
		"tool execution interrupted",
		"Exit error:",
		"exit status",
		"exit code",
		"Tool unavailable",
		"工具不可用",
		"Failed to start",
	} {
		if strings.HasPrefix(summary, prefix) {
			return true
		}
	}
	return false
}

// classifyTaskAudit 把一次有界回看的活动窗口压成白名单候选。
// coverage 取 db.TaskAuditCoverageComplete / Partial，partial 时额外落观测缺口。
func classifyTaskAudit(rows []db.TaskAuditScanRow, coverage string, callThreshold int) []taskAuditCandidate {
	if callThreshold <= 0 {
		callThreshold = taskAuditCallVolumeDefault
	}
	var (
		toolCount, permCount, runCount int
		toolLast, permLast, runLast    int64
		toolUseCount                   int
		toolUseLast                    int64
	)
	for _, row := range rows {
		switch {
		case row.Kind == "tool_result" && row.IsError && strings.Contains(row.Summary, taskAuditPlatformBlockMarker):
			permCount++
			if row.ID > permLast {
				permLast = row.ID
			}
		case row.Kind == "tool_result" && row.IsError && isToolFailureSummary(row.Summary):
			toolCount++
			if row.ID > toolLast {
				toolLast = row.ID
			}
		case row.Kind == "result" && row.IsError && !isPauseOrStop(row.Summary):
			runCount++
			if row.ID > runLast {
				runLast = row.ID
			}
		case row.Kind == "tool_use":
			toolUseCount++
			if row.ID > toolUseLast {
				toolUseLast = row.ID
			}
		}
	}

	out := make([]taskAuditCandidate, 0, 5)
	add := func(ruleID, reason string, count int, source int64) {
		out = append(out, taskAuditCandidate{
			EvidenceID:    ruleID,
			RuleID:        ruleID,
			Reason:        reason,
			Count:         count,
			SourceEventID: source,
			Coverage:      coverage,
		})
	}
	if toolCount > 0 {
		add(db.TaskAuditRuleToolFailure, db.TaskAuditReasonToolError, toolCount, toolLast)
	}
	if permCount > 0 {
		add(db.TaskAuditRulePermissionBlock, db.TaskAuditReasonPlatformBlock, permCount, permLast)
	}
	if runCount > 0 {
		add(db.TaskAuditRuleRunInterrupted, db.TaskAuditReasonRunError, runCount, runLast)
	}
	if toolUseCount > callThreshold {
		add(db.TaskAuditRuleHighCallVolume, db.TaskAuditReasonCallVolumeHint, toolUseCount, toolUseLast)
	}
	if coverage == db.TaskAuditCoveragePartial {
		add(db.TaskAuditRuleObservationGap, db.TaskAuditReasonCoverageTruncated, 1, 0)
	}
	// 无确定性依据的上下文重叠不生成候选。
	return out
}
