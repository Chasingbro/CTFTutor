package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

type SessionMCP struct {
	client *HTTPClient
	epoch  int64
}

func NewSessionMCP(base string, p RunStartPayload) (*SessionMCP, error) {
	if p.SessionID <= 0 || p.Epoch <= 0 || p.MCP == nil || p.MCP.EndpointID != MCPEndpointSession {
		return nil, errors.New("invalid session MCP binding")
	}
	c, err := NewClient(base, p.MCP.Token)
	if err != nil {
		return nil, err
	}
	return &SessionMCP{client: c, epoch: p.Epoch}, nil
}
func (s *SessionMCP) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != "tools/call" {
		return nil, errors.New("MCP method rejected")
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := DecodeRunRequest(bytes.NewReader(params), &call); err != nil {
		return nil, errors.New("invalid MCP call")
	}
	switch call.Name {
	case "get_task_brief", "list_scope", "get_attachment", "submit_flag", "report_progress":
	default:
		return nil, errors.New("MCP tool rejected")
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": call})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.base+"/mcp", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.client.token)
	req.Header.Set("X-CTF-Run-Epoch", strconv.FormatInt(s.epoch, 10))
	res, err := s.client.http.Do(req)
	if err != nil {
		return nil, errors.New("MCP transport failed")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxClientResponseBytes+1))
	if err != nil || len(b) > MaxClientResponseBytes || res.StatusCode != 200 {
		return nil, errors.New("MCP response rejected")
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(b, &envelope) != nil || len(envelope.Result) == 0 || len(envelope.Error) > 0 {
		return nil, errors.New("MCP response invalid")
	}
	return envelope.Result, nil
}

// CollabMCP 是 builtin_worker 的协作 MCP 中继（计划 2026-11-23 U3/KTD6）：
// 白名单由 CollabTools 单一 registry 生成（九工具），端点 /mcp/worker，
// 令牌是 aud=mcp_worker 的协作能力（不是设备 token，也不是旧会话 agent token）。
type CollabMCP struct {
	client *HTTPClient
	epoch  int64
}

func NewCollabMCP(base string, p RunStartPayload) (*CollabMCP, error) {
	if p.SessionID <= 0 || p.Epoch <= 0 || p.MCP == nil || p.MCP.EndpointID != MCPEndpointSession {
		return nil, errors.New("invalid collab MCP binding")
	}
	c, err := NewClient(base, p.MCP.Token)
	if err != nil {
		return nil, err
	}
	return &CollabMCP{client: c, epoch: p.Epoch}, nil
}

func (s *CollabMCP) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != "tools/call" {
		return nil, errors.New("MCP method rejected")
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := DecodeRunRequest(bytes.NewReader(params), &call); err != nil {
		return nil, errors.New("invalid MCP call")
	}
	if !IsCollabTool(call.Name) {
		return nil, errors.New("MCP tool rejected")
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": call})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.base+"/mcp/worker", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.client.token)
	req.Header.Set("X-CTF-Run-Epoch", strconv.FormatInt(s.epoch, 10))
	res, err := s.client.http.Do(req)
	if err != nil {
		return nil, errors.New("MCP transport failed")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxClientResponseBytes+1))
	if err != nil || len(b) > MaxClientResponseBytes || res.StatusCode != 200 {
		return nil, errors.New("MCP response rejected")
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(b, &envelope) != nil || len(envelope.Result) == 0 || len(envelope.Error) > 0 {
		return nil, errors.New("MCP response invalid")
	}
	return envelope.Result, nil
}
