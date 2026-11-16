package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

// ---------- 会话级 MCP 令牌（P2） ----------
//
// 令牌只在内存 map 与 spawn 的 --mcp-config 临时文件里存在；不落库、
// 不进 turns/audit/日志。绑定 session→task：consume 时再查一次会话状态，
// 终态（done/failed/canceled/interrupted）后令牌立即失效。

const agentTokenTTL = 24 * time.Hour

type agentTokenEntry struct {
	sessionID int64
	expires   time.Time
}

// issueAgentToken 生成 32B 随机令牌（hex），登记到内存表。
func (s *Server) issueAgentToken(sessionID int64) string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	s.agentTokensMu.Lock()
	if s.agentTokens == nil {
		s.agentTokens = map[string]agentTokenEntry{}
	}
	s.agentTokens[tok] = agentTokenEntry{sessionID: sessionID, expires: time.Now().Add(agentTokenTTL)}
	s.agentTokensMu.Unlock()
	return tok
}

// revokeAgentToken 让某会话的全部令牌立即失效（取消/收尾/孤儿处置）。
func (s *Server) revokeAgentToken(sessionID int64) {
	s.agentTokensMu.Lock()
	defer s.agentTokensMu.Unlock()
	for tok, e := range s.agentTokens {
		if e.sessionID == sessionID {
			delete(s.agentTokens, tok)
		}
	}
}

// consumeAgentToken 校验令牌存在、未过期，且对应会话仍处于活跃态。
func (s *Server) consumeAgentToken(tok string) (int64, bool) {
	s.agentTokensMu.Lock()
	e, ok := s.agentTokens[tok]
	if ok && time.Now().After(e.expires) {
		delete(s.agentTokens, tok)
		ok = false
	}
	s.agentTokensMu.Unlock()
	if !ok {
		return 0, false
	}
	sess, err := s.m.pg.AgentSessionByID(e.sessionID)
	if err != nil {
		return 0, false
	}
	switch sess.Status {
	case "open", "awaiting_reply":
		return sess.ID, true
	default:
		return 0, false
	}
}

// agentMCPToolDefs 返回七工具 schema（实现在 Task 6/7）。
func agentMCPToolDefs() []map[string]any {
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	return []map[string]any{
		{"name": "get_task_brief", "description": "读取当前指派的题卡摘要、checkpoint 列表、scope 与附件名（不含 expected flag）。",
			"inputSchema": obj(map[string]any{})},
		{"name": "list_scope", "description": "列出本任务登记的允许出站目标（host/CIDR 与用途）。",
			"inputSchema": obj(map[string]any{})},
		{"name": "probe", "description": "执行确定性探针（如 port_open、flag_match）；scope 强制取本任务登记值。",
			"inputSchema": obj(map[string]any{"kind": str, "target": str, "port": num}, "kind")},
		{"name": "submit_flag", "description": "提交 flag 候选；裁决只由本平台探针完成，返回 matched/rejected/error。",
			"inputSchema": obj(map[string]any{"flag": str}, "flag")},
		{"name": "report_progress", "description": "上报当前解题阶段与一句话说明，供会话视图展示。",
			"inputSchema": obj(map[string]any{"phase": str, "note": str}, "phase")},
		{"name": "extend_env", "description": "平台题环境即将到期时续期；返回新的到期时间。",
			"inputSchema": obj(map[string]any{})},
		{"name": "get_attachment", "description": "按文件名读取题目附件内容（base64，仅限 brief 列出的附件）。",
			"inputSchema": obj(map[string]any{"name": str}, "name")},
	}
}

// agentMCP 是入站 MCP 端点：会话令牌 → JSON-RPC 子集。端点已在 requireAuth
// 按精确路径豁免（见 auth.go）。
func (s *Server) agentMCP(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if tok == "" {
		writeErr(w, 401, "缺少会话令牌")
		return
	}
	sessID, ok := s.consumeAgentToken(tok)
	if !ok {
		writeErr(w, 404, "会话令牌无效或已失效")
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Method == "notifications/initialized" {
		w.WriteHeader(202)
		return
	}
	result, rpcErr := s.dispatchAgentMCP(sessID, req.Method, req.Params)
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	writeJSON(w, 200, resp)
}

func (s *Server) dispatchAgentMCP(sessID int64, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "ctftutor-agent", "version": BuildVersion},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": agentMCPToolDefs()}, nil
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil || call.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call 参数错误"}
		}
		sess, err := s.m.pg.AgentSessionByID(sessID)
		if err != nil {
			return nil, &rpcError{Code: -32001, Message: "会话不存在"}
		}
		text, isErr := s.agentMCPCallTool(sess, call.Name, call.Arguments)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "未知方法"}
	}
}

// agentMCPCallTool 在本 Task 只有占位实现；真实工具在 Task 6/7 接入。
func (s *Server) agentMCPCallTool(sess db.AgentSession, name string, args json.RawMessage) (string, bool) {
	return "未知工具: " + name, true
}
