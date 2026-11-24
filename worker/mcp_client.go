package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Chasingbro/ctftutor/executor"
)

// CollabClient 是 guest 侧协作 MCP 客户端（计划 2026-11-23 U5/U3）：经 executor
// 受信中继调平台 /mcp/worker 九工具（aud=mcp_worker）。身份由能力令牌推导，guest
// 不持 DB 凭据。白名单由 executor.CollabTools 单一 registry 约束。

// Assignment 是领取结果的 guest 侧投影（不导入 db 包）。
type Assignment struct {
	ID         int64  `json:"id"`
	SessionID  int64  `json:"session_id"`
	Epoch      int64  `json:"epoch"`
	IntentID   int64  `json:"intent_id"`
	WorkerSlot int    `json:"worker_slot"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	ControlSeq int64  `json:"control_seq"`
	ControlAck int64  `json:"control_ack"`
}

// CollabClient 封装协作 MCP 中继。
type CollabClient struct {
	mcp *executor.CollabMCP
}

// NewCollabClient 构造协作客户端。baseURL/token 来自 supervisor 握手。
func NewCollabClient(baseURL, token string, sessionID, epoch int64) (*CollabClient, error) {
	p := executor.RunStartPayload{
		SessionID: sessionID, Epoch: epoch,
		MCP: &executor.RunMCPCapability{EndpointID: executor.MCPEndpointSession, Token: token},
	}
	m, err := executor.NewCollabMCP(baseURL, p)
	if err != nil {
		return nil, err
	}
	return &CollabClient{mcp: m}, nil
}

// callTool 调一个协作工具并取出 content[0].text 载荷（平台 handler 的 JSON 输出）。
func (c *CollabClient) callTool(ctx context.Context, tool string, args any) (json.RawMessage, error) {
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	result, err := c.mcp.Call(ctx, "tools/call", params)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		return nil, err
	}
	if envelope.IsError {
		return nil, fmt.Errorf("collab tool %s rejected", tool)
	}
	if len(envelope.Content) == 0 {
		return nil, errors.New("empty collab tool result")
	}
	return json.RawMessage(envelope.Content[0].Text), nil
}

// ClaimIntent 领取本题一个 open 意图（slot 由能力推导）。
func (c *CollabClient) ClaimIntent(ctx context.Context, operationID string, intentID int64) (*Assignment, error) {
	raw, err := c.callTool(ctx, "claim_intent", map[string]any{"operation_id": operationID, "intent_id": intentID})
	if err != nil {
		return nil, err
	}
	var a Assignment
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// RenewWork 续租并回报控制序列。
func (c *CollabClient) RenewWork(ctx context.Context, intentID, generation, ackSeq int64) (*Assignment, error) {
	raw, err := c.callTool(ctx, "renew_work", map[string]any{"intent_id": intentID, "generation": generation, "control_seq": ackSeq})
	if err != nil {
		return nil, err
	}
	var a Assignment
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// RecordFact 幂等回写事实。
func (c *CollabClient) RecordFact(ctx context.Context, operationID string, intentID, generation int64, fact map[string]any) (int64, error) {
	raw, err := c.callTool(ctx, "record_fact", map[string]any{"operation_id": operationID, "intent_id": intentID, "generation": generation, "fact": fact})
	if err != nil {
		return 0, err
	}
	var out struct {
		FactID int64 `json:"fact_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, err
	}
	return out.FactID, nil
}

// CompleteIntent 完成意图（done/blocked/exhausted）。
func (c *CollabClient) CompleteIntent(ctx context.Context, operationID string, intentID, generation int64, finalState, summary string) (bool, error) {
	raw, err := c.callTool(ctx, "complete_intent", map[string]any{"operation_id": operationID, "intent_id": intentID, "generation": generation, "final_state": finalState, "summary": summary})
	if err != nil {
		return false, err
	}
	var out struct {
		Completed bool `json:"completed"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, err
	}
	return out.Completed, nil
}

// GetWorkContext 读取意图上下文投影（原始 JSON，guest 按需解析）。
func (c *CollabClient) GetWorkContext(ctx context.Context, intentID, generation int64, cursor string, limit int) (json.RawMessage, error) {
	return c.callTool(ctx, "get_work_context", map[string]any{"intent_id": intentID, "generation": generation, "cursor": cursor, "limit": limit})
}