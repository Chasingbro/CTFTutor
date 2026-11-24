package agent

import "testing"

// U7/KTD8/R6：协作 planner 只用领域工具（PlannerTools），不含宿主执行工具。
// 限制路径（restrictHostTools）以 PlannerTools() 为唯一工具集，不追加 DefaultTools/
// AugmentTools，故此断言保证协作 planner 无 Bash/Read/Write/WebFetch 等宿主能力。
func TestCollaborativePlannerDomainToolsHostFree(t *testing.T) {
	ts := NewToolSet(nil, "planner")
	tools := ts.PlannerTools()
	if len(tools) == 0 {
		t.Fatal("planner domain tools must not be empty")
	}
	hostTools := map[string]bool{
		"Bash": true, "Read": true, "Write": true, "Edit": true, "MultiEdit": true,
		"LS": true, "Glob": true, "Grep": true, "WebFetch": true, "WebSearch": true,
	}
	hasKill, hasSteer, hasIntent := false, false, false
	for _, tool := range tools {
		name := tool.Name()
		if hostTools[name] {
			t.Fatalf("collaborative planner domain tools must not include host tool %q", name)
		}
		switch name {
		case "kill_work":
			hasKill = true
		case "steer_work":
			hasSteer = true
		case "add_intent":
			hasIntent = true
		}
	}
	if !hasKill || !hasSteer || !hasIntent {
		t.Fatalf("domain tools must keep work-control + intent management: kill=%v steer=%v intent=%v", hasKill, hasSteer, hasIntent)
	}
}