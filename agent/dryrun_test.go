package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// resultHasText 在 Result 的文本块里查找子串。
func resultHasText(res actool.Result, sub string) bool {
	for _, block := range res.Content {
		if block.Type == "text" && strings.Contains(block.Text, sub) {
			return true
		}
	}
	return false
}

// fakeTool 是只记录是否被调用的最小 CoreTool。
type fakeTool struct {
	name string
	hit  *bool
}

func (f fakeTool) Name() string                           { return f.name }
func (f fakeTool) Description() string                    { return "fake" }
func (f fakeTool) InputSchema() map[string]any            { return map[string]any{"type": "object"} }
func (f fakeTool) Prompt() string                         { return "" }
func (f fakeTool) IsReadOnly(json.RawMessage) bool        { return false }
func (f fakeTool) IsConcurrencySafe(json.RawMessage) bool { return false }
func (f fakeTool) CheckPermissions(context.Context, json.RawMessage, permission.Context) permission.Decision {
	return permission.Allowed()
}
func (f fakeTool) Call(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
	if f.hit != nil {
		*f.hit = true
	}
	return actool.Text("real output"), nil
}

// 执行类工具在 dry-run 下必须被模拟：底层 handler 不被调用，返回 dry-run 说明。
func TestDryRunSimulatesExecutionTools(t *testing.T) {
	for _, name := range []string{"Bash", "Write", "Edit", "http", "port_open", "report_finding"} {
		hit := false
		wrapped := DryRunTools([]actool.CoreTool{fakeTool{name: name, hit: &hit}})
		if len(wrapped) != 1 {
			t.Fatalf("%s: wrapper count %d", name, len(wrapped))
		}
		if wrapped[0].Name() != name {
			t.Fatalf("%s: identity changed to %s", name, wrapped[0].Name())
		}
		res, err := wrapped[0].Call(context.Background(), json.RawMessage(`{}`), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if hit {
			t.Fatalf("%s: underlying handler must not run in dry-run", name)
		}
		if !resultHasText(res, "dry-run") {
			t.Fatalf("%s: missing dry-run notice", name)
		}
	}
}

// 读类与写图类必须真实执行——否则探索图没有诊断数据（计划书 §12.1）。
func TestDryRunKeepsReadAndGraphTools(t *testing.T) {
	for _, name := range []string{"Read", "LS", "record_fact", "add_hint", "graph_overview", "list_assets"} {
		hit := false
		wrapped := DryRunTools([]actool.CoreTool{fakeTool{name: name, hit: &hit}})
		if _, err := wrapped[0].Call(context.Background(), json.RawMessage(`{}`), nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !hit {
			t.Fatalf("%s: must still execute in dry-run", name)
		}
		if IsDryRunSimulated(name) {
			t.Fatalf("%s should not be classified as simulated", name)
		}
	}
}

// 教练提示词必须含三档模式与四条硬禁止（计划书 C2 验收）。
func TestCoachPromptContainsHardRules(t *testing.T) {
	prompt, ok := BuiltinPromptSeeds()["coach"]
	if !ok || prompt == "" {
		t.Fatal("coach prompt seed missing")
	}
	for _, want := range []string{"teaching", "hints-only", "competition", "review",
		"不能跳级", "unlocks", "hint_budget", "flag"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("coach prompt missing %q", want)
		}
	}
}

// coach 角色必须出现在内置工具绑定里（C1）。
func TestCoachToolBinding(t *testing.T) {
	tools := builtinToolsByAgent()["coach"]
	if len(tools) == 0 {
		t.Fatal("coach has no bound tools")
	}
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.Name()] = true
	}
	if !names["add_hint"] {
		t.Fatalf("coach must own add_hint: %v", names)
	}
	if names["report_finding"] || names["Bash"] {
		t.Fatalf("coach must not own execution/finding tools: %v", names)
	}
}

// hint ladder 扩展：带 level 但不带 unlocks 必须被拒（§6.2 硬规则 2）。
func TestAddOneHintRequiresUnlocksForLevel(t *testing.T) {
	ts := NewToolSet(nil, "coach")
	if _, err := ts.addOneHint(hintItem{Text: "方向", Level: 1}); err == nil {
		t.Fatal("hint with level but no unlocks must be rejected")
	}
	ts2 := NewToolSet(nil, "coach")
	if _, err := ts2.addOneHint(hintItem{Text: "方向", Level: 5, Unlocks: []string{"c1"}}); err == nil {
		t.Fatal("level out of range must be rejected")
	}
}

// CTF 模式下 flag 类 finding 必须附探针证据（计划书 B5）。
func TestFlagFindingRequiresProbeEvidence(t *testing.T) {
	// 用一个最小 ToolSet 只验证闸门逻辑：不开 CTF 模式时放行到后续「需要任务上下文」，
	// 开了之后在解析完参数时就以 flag 为由拒绝。
	on := true
	ts := NewToolSet(nil, "worker")
	ts.SetRequireProbeEvidence(func() bool { return on })
	tool := ts.addFinding()
	body := json.RawMessage(`{"vulnclass":"flag","severity":"high","summary":"got the flag","evidence":"flag{abc}"}`)
	res, err := tool.Call(context.Background(), body, nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !resultHasText(res, "探针") {
		t.Fatalf("flag finding must be blocked with probe guidance, got %+v", res)
	}

	// 非 flag 结论不受此闸门影响（会走到「需要任务上下文」那条错误）。
	body2 := json.RawMessage(`{"vulnclass":"sql","severity":"high","summary":"sqli","evidence":"error based"}`)
	res2, _ := tool.Call(context.Background(), body2, nil)
	if resultHasText(res2, "探针") {
		t.Fatalf("non-flag finding must not be blocked by probe gate: %+v", res2)
	}
}
