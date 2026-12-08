package agent

import (
	"testing"
)

func TestWorkerGraphToolsExposed(t *testing.T) {
	ts := NewToolSet(nil, "worker")
	tools := ts.WorkerTools()
	got := map[string]bool{}
	for _, tl := range tools {
		got[tl.Name()] = true
	}
	for _, want := range []string{"graph_overview", "list_facts", "record_fact", "update_fact_state", "node_detail", "list_findings", "report_finding"} {
		if !got[want] {
			t.Fatalf("WorkerTools missing expected shared-graph tool %q (got=%v)", want, got)
		}
	}
	// 守住 Planner 独占边界：Worker 不应拿到派发意图或结单工具。
	for _, forbidden := range []string{"add_intent", "prove_goal", "kill_work"} {
		if got[forbidden] {
			t.Fatalf("WorkerTools must not expose planner-only tool %q", forbidden)
		}
	}
}
