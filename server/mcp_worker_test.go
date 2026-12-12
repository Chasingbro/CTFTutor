package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// U3：协作 registry 单一源一致性，旧七工具不属于协作工具集。
func TestCollabRegistryConsistency(t *testing.T) {
	tools := executor.CollabTools()
	if len(tools) != 13 {
		t.Fatalf("expected 13 collab tools, got %d", len(tools))
	}
	names := executor.CollabToolNames()
	defs := executor.CollabToolDefs()
	if len(names) != 13 || len(defs) != 13 {
		t.Fatalf("registry sources disagree: names=%d defs=%d", len(names), len(defs))
	}
	for i, tool := range tools {
		if names[i] != tool.Name || defs[i]["name"] != tool.Name {
			t.Fatalf("registry drift at %d", i)
		}
		if !executor.IsCollabTool(tool.Name) {
			t.Fatalf("%s must be collab tool", tool.Name)
		}
	}
	for _, legacy := range []string{"probe", "extend_env", "submit_flag", "get_task_brief"} {
		if executor.IsCollabTool(legacy) {
			t.Fatalf("legacy tool %s must not be a collab tool", legacy)
		}
	}
}

// U3：协作 MCP 分发——audience 隔离、协作工具集可见、旧工具不可见、claim 经能力推导。
func TestWorkerMCPDispatchAndAudience(t *testing.T) {
	s, _ := newCTFTestServer(t)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "mcp-worker-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("mcp worker", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "mcp-worker-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{SessionID: sessID, Strategy: db.StrategyPlannerWorker, WorkerLimit: 2}); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(task.ExplorationID).AddIntent(map[string]any{"summary": "i"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	future := time.Now().Add(time.Hour)
	mcpTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "o", Slot: 0, Deadline: future})
	if err != nil {
		t.Fatal(err)
	}
	cap, err := s.ConsumeWorkerCapability(mcpTok, AudMCPWorker)
	if err != nil {
		t.Fatal(err)
	}

	// 模型令牌调 MCP audience 拒绝。
	modelTok, _ := s.IssueWorkerCapability(WorkerCapability{Aud: AudWorkerModel, SessionID: sessID, Epoch: 1, Owner: "o", Slot: -1, Deadline: future})
	if _, err := s.ConsumeWorkerCapability(modelTok, AudMCPWorker); err == nil {
		t.Fatal("model token must not authenticate on mcp audience")
	}

	// tools/list 返回协作工具集，不含 probe/extend_env。
	listRes, rpcErr := s.dispatchWorkerMCP(t.Context(), cap, "tools/list", nil)
	if rpcErr != nil {
		t.Fatalf("tools/list: %v", rpcErr)
	}
	tools := listRes.(map[string]any)["tools"].([]map[string]any)
	if len(tools) != 13 {
		t.Fatalf("tools/list must return 13, got %d", len(tools))
	}
	for _, tool := range tools {
		if tool["name"] == "probe" || tool["name"] == "extend_env" {
			t.Fatal("collab tools/list must not expose probe/extend_env")
		}
	}

	// 旧工具 probe 对协作 capability 不可见。
	probeArgs, _ := json.Marshal(map[string]any{"name": "probe", "arguments": map[string]any{}})
	if _, rpcErr := s.dispatchWorkerMCP(t.Context(), cap, "tools/call", probeArgs); rpcErr == nil || rpcErr.Message != "not_found" {
		t.Fatalf("probe must be not_found for collab capability, got %v", rpcErr)
	}

	// claim_intent 经能力推导领取成功。
	claimArgs, _ := json.Marshal(map[string]any{"name": "claim_intent", "arguments": map[string]any{"intent_id": intentID, "operation_id": "mcp-claim-1"}})
	claimRes, rpcErr := s.dispatchWorkerMCP(t.Context(), cap, "tools/call", claimArgs)
	if rpcErr != nil {
		t.Fatalf("claim_intent: %v", rpcErr)
	}
	content := claimRes.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	var a db.WorkerAssignment
	if err := json.Unmarshal([]byte(content), &a); err != nil || a.IntentID != intentID || a.WorkerSlot != 0 {
		t.Fatalf("claim result must derive slot from capability: %s %v", content, err)
	}
}

// U3：planner_worker capability 装配签发 aud=mcp_worker，跨 audience 拒绝、过期拒绝。
func TestIssueCollabMCPCapability(t *testing.T) {
	s, _ := newCTFTestServer(t)
	future := time.Now().Add(time.Hour)
	run := &db.ExecutorRunSession{SessionID: 1, Epoch: 1, ExecutionOwner: "executor:1", LeaseExpiresAt: &future}
	cap, err := s.issueCollabMCPCapability(run, future, 0)
	if err != nil || cap.EndpointID != executor.MCPEndpointSession {
		t.Fatalf("issue collab capability: %+v %v", cap, err)
	}
	got, err := s.ConsumeWorkerCapability(cap.Token, AudMCPWorker)
	if err != nil || got.Slot != 0 || got.SessionID != 1 {
		t.Fatalf("consume collab capability: %+v %v", got, err)
	}
	if _, err := s.ConsumeWorkerCapability(cap.Token, AudWorkerModel); err == nil {
		t.Fatal("collab mcp token must not authenticate on model audience")
	}
	past := time.Now().Add(-time.Hour)
	if _, err := s.issueCollabMCPCapability(run, past, 0); err == nil {
		t.Fatal("expired deadline must be rejected")
	}
}