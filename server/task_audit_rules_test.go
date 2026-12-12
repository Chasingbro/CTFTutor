package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func ruleIDs(cands []taskAuditCandidate) map[string]taskAuditCandidate {
	out := make(map[string]taskAuditCandidate, len(cands))
	for _, c := range cands {
		out[c.RuleID] = c
	}
	return out
}

func TestClassifyTaskAuditRules(t *testing.T) {
	rows := []db.TaskAuditScanRow{
		{ID: 11, Kind: "tool_result", IsError: true, Summary: "Command timed out after 30s"},
		{ID: 12, Kind: "tool_result", IsError: true, Summary: "Blocked by hook: 【CTFTutor 平台管控：越界目标】"},
		{ID: 13, Kind: "result", IsError: true, Summary: "worker 异常终止"},
		{ID: 14, Kind: "result", IsError: true, Summary: "用户暂停当前任务"},
		{ID: 15, Kind: "tool_use", IsError: false},
		{ID: 16, Kind: "tool_result", IsError: true, Summary: "Exit error: exit status 2"},
	}
	cands := ruleIDs(classifyTaskAudit(rows, db.TaskAuditCoverageComplete, 100))

	tf, ok := cands[db.TaskAuditRuleToolFailure]
	if !ok {
		t.Fatal("expected tool_failure candidate")
	}
	if tf.SourceEventID != 16 {
		t.Fatalf("tool_failure source = %d, want latest failure 16", tf.SourceEventID)
	}
	if tf.Count != 2 {
		t.Fatalf("tool_failure count = %d, want 2 (timeout + exit)", tf.Count)
	}

	pb, ok := cands[db.TaskAuditRulePermissionBlock]
	if !ok || pb.Reason != db.TaskAuditReasonPlatformBlock {
		t.Fatalf("permission block missing: %+v", pb)
	}
	if pb.SourceEventID != 12 {
		t.Fatalf("permission block source = %d, want 12", pb.SourceEventID)
	}

	ri, ok := cands[db.TaskAuditRuleRunInterrupted]
	if !ok || ri.SourceEventID != 13 {
		t.Fatalf("run_interrupted = %+v, want only event 13 (pause at 14 excluded)", ri)
	}
	if ri.Count != 1 {
		t.Fatalf("run_interrupted count = %d, want 1", ri.Count)
	}

	if _, ok := cands[db.TaskAuditRuleHighCallVolume]; ok {
		t.Fatal("one tool_use must not trip the volume hint")
	}
	if _, ok := cands[db.TaskAuditRuleObservationGap]; ok {
		t.Fatal("complete coverage must not emit observation_gap")
	}
	// 无确定性依据的上下文重叠不得被猜测出来。
	for id := range cands {
		switch id {
		case db.TaskAuditRuleToolFailure, db.TaskAuditRulePermissionBlock,
			db.TaskAuditRuleRunInterrupted, db.TaskAuditRuleHighCallVolume,
			db.TaskAuditRuleObservationGap:
		default:
			t.Fatalf("unexpected rule id %q", id)
		}
	}
}

func TestClassifyTaskAuditVolumeAndGap(t *testing.T) {
	var rows []db.TaskAuditScanRow
	for i := int64(1); i <= 5; i++ {
		rows = append(rows, db.TaskAuditScanRow{ID: i, Kind: "tool_use"})
	}
	cands := ruleIDs(classifyTaskAudit(rows, db.TaskAuditCoveragePartial, 3))

	vol, ok := cands[db.TaskAuditRuleHighCallVolume]
	if !ok || vol.Reason != db.TaskAuditReasonCallVolumeHint {
		t.Fatalf("volume hint missing: %+v", vol)
	}
	if vol.Count != 5 {
		t.Fatalf("volume count = %d, want 5", vol.Count)
	}
	gap, ok := cands[db.TaskAuditRuleObservationGap]
	if !ok || gap.Reason != db.TaskAuditReasonCoverageTruncated {
		t.Fatalf("observation gap missing: %+v", gap)
	}
}
