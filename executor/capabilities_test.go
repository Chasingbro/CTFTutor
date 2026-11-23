package executor

import (
	"context"
	"encoding/json"
	"testing"
)

// U3：CollabMCP 白名单由 registry 生成，非协作工具在发起网络前拒绝。
func TestCollabMCPWhitelistRejectsNonCollab(t *testing.T) {
	p := fixtureRunStart()
	p.RuntimeKind = KindBuiltinWorker
	m, err := NewCollabMCP("http://127.0.0.1:1", p)
	if err != nil {
		t.Fatalf("new collab mcp: %v", err)
	}
	for _, legacy := range []string{"probe", "extend_env", "submit_flag", "get_task_brief"} {
		params, _ := json.Marshal(map[string]any{"name": legacy, "arguments": map[string]any{}})
		if _, err := m.Call(context.Background(), "tools/call", params); err == nil || err.Error() != "MCP tool rejected" {
			t.Fatalf("legacy tool %s must be rejected before network, got %v", legacy, err)
		}
	}
	// 非 tools/call 方法拒绝。
	if _, err := m.Call(context.Background(), "tools/list", nil); err == nil {
		t.Fatal("non tools/call method must be rejected")
	}
}

func TestNewCollabMCPBindingValidation(t *testing.T) {
	p := fixtureRunStart()
	p.MCP = nil
	if _, err := NewCollabMCP("http://127.0.0.1:1", p); err == nil {
		t.Fatal("missing MCP capability must be rejected")
	}
	p = fixtureRunStart()
	p.MCP.EndpointID = MCPEndpointWorkerModel
	if _, err := NewCollabMCP("http://127.0.0.1:1", p); err == nil {
		t.Fatal("model endpoint must not bind collab MCP")
	}
}