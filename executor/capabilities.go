package executor

// 协作 MCP 工具共享 registry（计划 2026-11-23 U3 / MCP Contract）。
//
// 九工具的 schema、guest 工具声明与 executor 中继白名单由本单一源生成，
// 消除平台/执行器多处手写漂移。协作工具只对 planner_worker 能力（aud=mcp_worker）
// 可见；direct_cli 旧七工具（含 probe/extend_env）不经此 registry，行为不变。

// CollabTool 是一个协作工具的登记项。
type CollabTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func collabObj(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

// CollabTools 返回九工具登记（单一事实源）。
func CollabTools() []CollabTool {
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	obj := map[string]any{"type": "object"}
	arr := map[string]any{"type": "array"}
	return []CollabTool{
		{Name: "claim_intent", Description: "原子领取本题一个 open 意图；无工作返回 wait（不表示运行结束）。slot 由能力推导。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num})},
		{Name: "get_work_context", Description: "读取意图锚定资产、本题 fact/finding 与约束（分页、脱敏投影）。",
			InputSchema: collabObj(map[string]any{"intent_id": num, "generation": num, "cursor": str, "limit": num}, "intent_id", "generation")},
		{Name: "renew_work", Description: "续领取租约并回报 steer/stop 控制序列（supervisor 固定轮询，不占 LLM 轮次）。",
			InputSchema: collabObj(map[string]any{"intent_id": num, "generation": num, "control_seq": num}, "intent_id", "generation")},
		{Name: "list_assets", Description: "分页列出本题授权资产；不扩 scope、不查全公司。",
			InputSchema: collabObj(map[string]any{"cursor": num, "limit": num})},
		{Name: "get_finding", Description: "读取本题一条 finding 的摘要与证据引用（不含任意文件/流量密文/凭据）。",
			InputSchema: collabObj(map[string]any{"finding_id": num}, "finding_id")},
		{Name: "record_fact", Description: "幂等回写一条事实并挂到当前意图（可选 parent_node_ids 串因果链，state 支持 confirmed/hypothesis）。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num, "generation": num, "fact": obj, "parent_node_ids": arr, "state": str}, "intent_id", "generation", "fact")},
		{Name: "mark_intel_dead_end", Description: "幂等证伪一条非人工/非探针的 fact 或 finding 并记录原因，避免后续 worker 重复踩坑。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num, "generation": num, "node_id": num, "reason": str}, "intent_id", "generation", "node_id", "reason")},
		{Name: "intel_graph_summary", Description: "读取本题精简情报图（含人类活跃批注、焦点、有效主干、已证伪死路）；可选 focus_node_id 看 2-hop 邻域。",
			InputSchema: collabObj(map[string]any{"focus_node_id": num, "max_nodes": num})},
		{Name: "kb_search", Description: "只读检索已发布跨题知识库节点与通用步骤（严格脱敏白名单投影）。",
			InputSchema: collabObj(map[string]any{"category": str, "query": str, "limit": num})},
		{Name: "kb_node_neighbors", Description: "只读查询某个已发布知识库节点的 1-hop 邻接手法与前置依赖。",
			InputSchema: collabObj(map[string]any{"node_id": str}, "node_id")},
		{Name: "record_assets", Description: "幂等回写本题观测资产（不构成出站授权）。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num, "generation": num, "assets": arr}, "intent_id", "generation", "assets")},
		{Name: "record_finding", Description: "幂等回写 finding；flag 类必须经服务端探针裁决通过才接受。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num, "generation": num, "finding": obj}, "intent_id", "generation", "finding")},
		{Name: "complete_intent", Description: "完成意图（done/blocked/exhausted）；不接受 task=done，终态由探针约束。",
			InputSchema: collabObj(map[string]any{"operation_id": str, "intent_id": num, "generation": num, "final_state": str, "summary": str}, "intent_id", "generation", "final_state")},
	}
}

// CollabToolNames 返回协作工具白名单（executor 中继与 guest 声明共用）。
func CollabToolNames() []string {
	tools := CollabTools()
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	return names
}

// IsCollabTool 报告工具名是否属于协作九工具。
func IsCollabTool(name string) bool {
	for _, t := range CollabTools() {
		if t.Name == name {
			return true
		}
	}
	return false
}

// CollabToolDefs 返回 MCP tools/list 形态（name/description/inputSchema）。
func CollabToolDefs() []map[string]any {
	tools := CollabTools()
	defs := make([]map[string]any, len(tools))
	for i, t := range tools {
		defs[i] = map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema}
	}
	return defs
}