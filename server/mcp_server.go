package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/report"
)

const mcpProtocolVersion = "2025-06-18"

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// pgPlatformMCP 是入站 MCP 端点：grant 鉴权 → 合成 viewer → JSON-RPC 子集。
// 端点已在 requireAuth 里按精确路径豁免（见 auth.go）。
func (s *Server) pgPlatformMCP(w http.ResponseWriter, r *http.Request) {
	g, err := s.authenticateGrant(r)
	if err != nil {
		writeMCPAuthError(w, err)
		return
	}
	viewerReq, ok := s.withGrantViewer(r, g)
	if !ok {
		writeMCPAuthError(w, errGrantUnauthorized)
		return
	}
	s.m.pg.TouchMCPGrant(g.ID)

	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(viewerReq.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Method == "notifications/initialized" {
		w.WriteHeader(202)
		return
	}
	start := time.Now()
	result, rpcErr := s.dispatchMCP(viewerReq, &g, req.Method, req.Params)
	code := ""
	if rpcErr != nil {
		code = "rpc_" + strconv.Itoa(rpcErr.Code)
	}
	s.m.pg.RecordGrantCall(g.ID, req.Method, sha256Hex(string(req.Params)), rpcErr == nil, code, int(time.Since(start)/time.Millisecond))

	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	writeJSON(w, 200, resp)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *Server) dispatchMCP(r *http.Request, g *db.MCPGrant, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "ctftutor", "version": BuildVersion},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpToolDefs()}, nil
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil || call.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call 参数错误"}
		}
		text, isErr, scopeMiss := s.callMCPTool(r, g, call.Name, call.Arguments)
		if scopeMiss {
			return nil, &rpcError{Code: -32003, Message: "scope 不足"}
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "未知方法"}
	}
}

func mcpToolDefs() []map[string]any {
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	return []map[string]any{
		{"name": "ctftutor_whoami", "description": "返回 grant 名、scopes、owner、过期时间、server 版本。",
			"inputSchema": obj(map[string]any{})},
		{"name": "ctftutor_list_tasks", "description": "列出可见任务（id/name/mode/category/difficulty/status）。",
			"inputSchema": obj(map[string]any{"status": str, "category": str, "limit": num, "offset": num})},
		{"name": "ctftutor_get_challenge", "description": "读取任务题面、赛道/难度、靶机地址与 checkpoint 标题/状态。",
			"inputSchema": obj(map[string]any{"task_id": num}, "task_id")},
		{"name": "ctftutor_get_probe_status", "description": "读取 checkpoint 最新 pass/fail 与耗时。",
			"inputSchema": obj(map[string]any{"task_id": num, "checkpoint_id": str}, "task_id")},
		{"name": "ctftutor_export_writeup", "description": "导出已完成任务的 Markdown writeup（不含 flag/token）。",
			"inputSchema": obj(map[string]any{"task_id": num, "format": str}, "task_id")},
		{"name": "ctftutor_submit_flag", "description": "提议平台 flag 提交候选（仅落 state=intent 待人工审批，不直接判对也不直连平台提交）。",
			"inputSchema": obj(map[string]any{"task_id": num, "flag": str, "sub_flag_id": str}, "task_id", "flag")},
		{"name": "ctftutor_get_hint", "description": "只读获取任务当前提示档位与已释放提示（不扣分、不生成新提示）。",
			"inputSchema": obj(map[string]any{"task_id": num}, "task_id")},
	}
}

// callMCPTool 返回 (文本, isError, scope不够)。越权一律按「不存在」处理。
func (s *Server) callMCPTool(r *http.Request, g *db.MCPGrant, name string, args json.RawMessage) (string, bool, bool) {
	switch name {
	case "ctftutor_whoami":
		expires := ""
		if g.ExpiresAt != nil {
			expires = g.ExpiresAt.Format(time.RFC3339)
		}
		return jsonText(map[string]any{
			"grant": g.Name, "scopes": g.Scopes, "owner_id": g.OwnerID,
			"expires_at": expires, "server_version": BuildVersion,
		}), false, false
	case "ctftutor_list_tasks":
		if !s.grantHasScope(*g, "tasks:read") {
			return "", true, true
		}
		var in struct {
			Status   string `json:"status"`
			Category string `json:"category"`
			Limit    int    `json:"limit"`
			Offset   int    `json:"offset"`
		}
		_ = json.Unmarshal(args, &in)
		if in.Limit <= 0 || in.Limit > 200 {
			in.Limit = 50
		}
		owners, unrestricted := s.scopeOwnerIDs(r)
		var tasks []*db.Task
		var err error
		if unrestricted {
			tasks, err = s.m.pg.ListTasks()
		} else {
			tasks, err = s.m.pg.ListTasksByOwners(owners)
		}
		if err != nil {
			return err.Error(), true, false
		}
		items := []map[string]any{}
		for _, t := range tasks {
			if len(items) >= in.Limit+in.Offset {
				break
			}
			card, mode, _, err := s.m.pg.TaskChallengeMeta(t.ID)
			if err != nil || (mode != "solve" && mode != "coach") {
				continue
			}
			if in.Status != "" && t.Status != in.Status {
				continue
			}
			if in.Category != "" && card.Category != in.Category {
				continue
			}
			items = append(items, map[string]any{
				"id": t.ID, "name": t.Name, "mode": mode, "category": card.Category,
				"difficulty": card.Difficulty, "status": t.Status,
			})
		}
		if in.Offset < len(items) {
			items = items[in.Offset:]
		}
		return jsonText(map[string]any{"items": items}), false, false
	case "ctftutor_get_challenge":
		if !s.grantHasScope(*g, "challenges:read") {
			return "", true, true
		}
		var in struct {
			TaskID int64 `json:"task_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.TaskID <= 0 || !s.canAccessTask(r, in.TaskID) {
			return "任务不存在", true, false
		}
		card, mode, _, err := s.m.pg.TaskChallengeMeta(in.TaskID)
		if err != nil || (mode != "solve" && mode != "coach") {
			return "任务不存在", true, false
		}
		cps, _ := s.m.pg.ListCheckpoints(in.TaskID)
		passMap, _ := s.m.pg.LatestProbePass(in.TaskID)
		cpOut := []map[string]any{}
		for _, cp := range cps {
			cpOut = append(cpOut, map[string]any{"id": cp.ID, "title": cp.Title, "pass": passMap[cp.ID]})
		}
		return jsonText(map[string]any{
			"task_id": in.TaskID, "category": card.Category, "difficulty": card.Difficulty,
			"connection_info": card.ConnectionInfo, "notes": card.Notes, "checkpoints": cpOut,
		}), false, false
	case "ctftutor_get_probe_status":
		if !s.grantHasScope(*g, "probes:read") {
			return "", true, true
		}
		var in struct {
			TaskID       int64  `json:"task_id"`
			CheckpointID string `json:"checkpoint_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.TaskID <= 0 || !s.canAccessTask(r, in.TaskID) {
			return "任务不存在", true, false
		}
		results, err := s.m.pg.ListProbeResults(in.TaskID, in.CheckpointID, 50)
		if err != nil {
			return err.Error(), true, false
		}
		out := []map[string]any{}
		for _, pr := range results {
			out = append(out, map[string]any{
				"probe_id": pr.ProbeID, "pass": pr.Pass, "elapsed_ms": pr.ElapsedMs,
				"error": pr.Error, "ran_at": pr.RanAt,
			})
		}
		return jsonText(map[string]any{"items": out}), false, false
	case "ctftutor_export_writeup":
		if !s.grantHasScope(*g, "writeups:read") {
			return "", true, true
		}
		var in struct {
			TaskID int64 `json:"task_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.TaskID <= 0 || !s.canAccessTask(r, in.TaskID) {
			return "任务不存在", true, false
		}
		md, err := s.platformWriteupMarkdown(in.TaskID)
		if err != nil {
			return err.Error(), true, false
		}
		return md, false, false
	case "ctftutor_submit_flag":
		if !s.grantHasScope(*g, "flags:write") {
			return "", true, true
		}
		var in struct {
			TaskID    int64  `json:"task_id"`
			Flag      string `json:"flag"`
			SubFlagID string `json:"sub_flag_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.TaskID <= 0 || !s.canAccessTask(r, in.TaskID) {
			return "任务不存在", true, false
		}
		task, ok := s.m.Task(strconv.FormatInt(in.TaskID, 10))
		if !ok || task == nil {
			return "任务不存在", true, false
		}
		v, _ := viewerFrom(r)
		sub, created, err := s.proposePlatformIntent(task, in.Flag, in.SubFlagID, "worker", v.ID)
		if err != nil {
			return err.Error(), true, false
		}
		msg := "已登记平台提交候选，等待人工审批"
		if !created {
			msg = "候选已存在，等待人工审批"
		}
		// 合规红线：grant 通道绝不向外部 agent 暴露 approved/correct 等内部审批态，
		// 即使命中既有活跃候选也固定返回 state=intent。
		return jsonText(map[string]any{
			"intent_id": sub.ID,
			"state":     db.SubStateIntent,
			"message":   msg,
		}), false, false
	case "ctftutor_get_hint":
		if !s.grantHasScope(*g, "hints:read") {
			return "", true, true
		}
		var in struct {
			TaskID int64 `json:"task_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.TaskID <= 0 || !s.canAccessTask(r, in.TaskID) {
			return "任务不存在", true, false
		}
		task, ok := s.m.Task(strconv.FormatInt(in.TaskID, 10))
		if !ok || task == nil {
			return "任务不存在", true, false
		}
		gate, err := s.hintGateForTask(task)
		if err != nil {
			return err.Error(), true, false
		}
		released := []map[string]any{}
		if exp := s.m.pg.Exploration(task.ExpID); exp != nil {
			if hints, herr := exp.ListByKind(db.KindHint, 1000); herr == nil {
				for _, h := range hints {
					if h.State != "consumed" {
						continue
					}
					var payload struct {
						Level int    `json:"level"`
						Text  string `json:"text"`
					}
					_ = json.Unmarshal(h.Payload, &payload)
					level := payload.Level
					if level <= 0 {
						level = 1
					}
					released = append(released, map[string]any{
						"id":    h.ID,
						"level": level,
						"text":  payload.Text,
					})
				}
			}
		}
		return jsonText(map[string]any{
			"task_id":        in.TaskID,
			"gate":           gate.summary(),
			"released_hints": released,
		}), false, false
	default:
		return "未知工具: " + name, true, false
	}
}

// platformWriteupMarkdown 与 GET /api/tasks/{id}/writeup 同源，但绝不带 flag。
func (s *Server) platformWriteupMarkdown(taskID int64) (string, error) {
	task, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || task == nil {
		return "", fmt.Errorf("任务不存在")
	}
	if task.Status != "done" {
		return "", fmt.Errorf("任务未完成，不能导出 writeup")
	}
	card, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if !validTaskMode(mode) {
		return "", fmt.Errorf("该任务不生成 Writeup")
	}
	in := report.WriteupInput{Title: task.Name, Category: card.Category, Goal: task.Goal, GeneratedAt: time.Now()}
	if in.Title == "" {
		in.Title = task.Description
	}
	exp := s.m.pg.Exploration(task.ExpID)
	if exp != nil {
		for _, kind := range []string{db.KindIntent, db.KindFact, db.KindFinding} {
			nodes, err := exp.ListByKind(kind, 500)
			if err != nil {
				continue
			}
			for _, n := range nodes {
				var payload struct {
					Text    string `json:"text"`
					Summary string `json:"summary"`
					PoC     string `json:"poc"`
				}
				_ = json.Unmarshal(n.Payload, &payload)
				text := payload.Text
				if text == "" {
					text = payload.Summary
				}
				step := report.WriteupStep{Kind: kind, Text: text, Command: payload.PoC}
				if n.State == "dismissed" || n.State == "exhausted" || n.State == "blocked" {
					in.Failures = append(in.Failures, step)
					continue
				}
				in.Build = append(in.Build, step)
			}
		}
	}
	// 刻意不传 Flag：入站 writeup 一律不含 flag（spec §8.3）。
	return report.RenderWriteup(in), nil
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
