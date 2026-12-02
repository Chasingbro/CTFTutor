package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// 协作 MCP 端点（计划 2026-11-23 U3 / MCP Contract / KTD6）。
//
// /mcp/worker 只认 aud=mcp_worker 的协作能力令牌（U1 IssueWorkerCapability 签发），
// 与旧 /mcp 的会话 agent token 分开：旧 token 不自动获得协作工具，模型/设备 token
// 互调拒绝。九工具由 executor.CollabTools 单一 registry 生成；handler 薄封装 U2
// CollabService，身份（session/epoch/slot）从能力推导，不由 LLM 自报。
// 协作模式不暴露靶机 probe/extend_env（旧七工具仅 direct_cli 可见）。

func (s *Server) workerMCP(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if tok == "" {
		writeErr(w, 401, "缺少协作能力令牌")
		return
	}
	cap, err := s.ConsumeWorkerCapability(tok, AudMCPWorker)
	if err != nil {
		// audience 不符/无效/过期统一 404，不暴露令牌是否存在。
		writeErr(w, 404, "协作能力令牌无效或已失效")
		return
	}
	// 多 slot 运行：executor 按 guest 帧注入 slot（能力令牌绑定运行，slot 由帧推导）。
	if raw := r.Header.Get("X-CTF-Worker-Slot"); raw != "" {
		if slot, perr := strconv.Atoi(raw); perr == nil && slot >= 0 {
			cap.Slot = slot
		}
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(202)
		return
	}
	result, rpcErr := s.dispatchWorkerMCP(r.Context(), cap, req.Method, req.Params)
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	writeJSON(w, 200, resp)
}

func (s *Server) dispatchWorkerMCP(ctx context.Context, cap WorkerCapability, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "ctftutor-worker", "version": BuildVersion},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": executor.CollabToolDefs()}, nil
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil || call.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call 参数错误"}
		}
		if !executor.IsCollabTool(call.Name) {
			// 协作 capability 只见九工具；旧七工具（probe/extend_env 等）不可见。
			return nil, &rpcError{Code: -32601, Message: "not_found"}
		}
		out, bizErr := s.callWorkerTool(ctx, cap, call.Name, call.Arguments)
		if bizErr != nil {
			return nil, collabRPCError(bizErr)
		}
		text, _ := json.Marshal(out)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
			"isError": false,
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "未知方法"}
	}
}

// collabRPCError 把 U2 哨兵映射到固定错误码（不回 SQL/路径/key）。
func collabRPCError(err error) *rpcError {
	switch {
	case errors.Is(err, db.ErrStaleAssignment):
		return &rpcError{Code: -32001, Message: "stale_assignment"}
	case errors.Is(err, db.ErrRunStopped):
		return &rpcError{Code: -32002, Message: "stopped"}
	case errors.Is(err, ErrFlagNotVerified):
		return &rpcError{Code: -32003, Message: "forbidden"}
	case errors.Is(err, db.ErrIntentNotOpen):
		return &rpcError{Code: -32004, Message: "not_found"}
	case errors.Is(err, db.ErrOperationConflict):
		return &rpcError{Code: -32009, Message: "conflict"}
	case errors.Is(err, db.ErrWorkerInputInvalid):
		return &rpcError{Code: -32602, Message: "retryable"}
	default:
		return &rpcError{Code: -32000, Message: "retryable"}
	}
}

func (s *Server) callWorkerTool(ctx context.Context, cap WorkerCapability, name string, args json.RawMessage) (any, error) {
	svc := s.CollabService()
	switch name {
	case "claim_intent":
		var in struct {
			OperationID string `json:"operation_id"`
			IntentID    int64  `json:"intent_id"`
		}
		_ = json.Unmarshal(args, &in)
		if in.IntentID == 0 {
			a, err := svc.ClaimAnyWork(cap, in.OperationID, 30*time.Second)
			if errors.Is(err, db.ErrNoWork) {
				return map[string]any{"wait": true}, nil // 队列暂空，不表示运行结束
			}
			if err != nil {
				return nil, err
			}
			return a, nil
		}
		a, err := svc.ClaimWork(cap, in.IntentID, in.OperationID, 30*time.Second)
		if err != nil {
			return nil, err
		}
		return a, nil
	case "get_work_context":
		var in struct {
			IntentID   int64  `json:"intent_id"`
			Generation int64  `json:"generation"`
			Cursor     string `json:"cursor"`
			Limit      int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		return svc.GetWorkContext(ctx, cap, in.IntentID, in.Generation, in.Cursor, in.Limit)
	case "renew_work":
		var in struct {
			IntentID   int64 `json:"intent_id"`
			Generation int64 `json:"generation"`
			ControlSeq int64 `json:"control_seq"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		return svc.RenewWork(cap, in.IntentID, in.Generation, in.ControlSeq, 30*time.Second)
	case "list_assets":
		var in struct {
			Cursor int64 `json:"cursor"`
			Limit  int   `json:"limit"`
		}
		_ = json.Unmarshal(args, &in)
		return svc.ListAssets(ctx, cap, in.Cursor, in.Limit)
	case "get_finding":
		var in struct {
			FindingID int64 `json:"finding_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || in.FindingID <= 0 {
			return nil, db.ErrWorkerInputInvalid
		}
		return svc.GetFinding(ctx, cap, in.FindingID)
	case "record_fact":
		var in struct {
			OperationID   string         `json:"operation_id"`
			IntentID      int64          `json:"intent_id"`
			Generation    int64          `json:"generation"`
			Fact          map[string]any `json:"fact"`
			ParentNodeIDs []int64        `json:"parent_node_ids"`
			State         string         `json:"state"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		id, err := svc.RecordFactWithOptions(cap, in.IntentID, in.Generation, in.OperationID, in.Fact, in.ParentNodeIDs, in.State)
		if err != nil {
			return nil, err
		}
		return map[string]any{"fact_id": id}, nil
	case "mark_intel_dead_end":
		var in struct {
			OperationID string `json:"operation_id"`
			IntentID    int64  `json:"intent_id"`
			Generation  int64  `json:"generation"`
			NodeID      int64  `json:"node_id"`
			Reason      string `json:"reason"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		ok, err := svc.MarkIntelDeadEnd(cap, in.IntentID, in.Generation, in.OperationID, in.NodeID, in.Reason)
		if err != nil {
			return nil, err
		}
		return map[string]any{"marked": ok}, nil
	case "intel_graph_summary":
		var in struct {
			FocusNodeID int64 `json:"focus_node_id"`
			MaxNodes    int   `json:"max_nodes"`
		}
		_ = json.Unmarshal(args, &in)
		sess, err := s.m.pg.AgentSessionByID(cap.SessionID)
		if err != nil || sess.TaskID == nil || *sess.TaskID <= 0 {
			return nil, db.ErrStaleAssignment
		}
		task, err := s.m.pg.GetTask(*sess.TaskID)
		if err != nil || task == nil || task.ExplorationID <= 0 {
			return nil, db.ErrStaleAssignment
		}
		return s.m.pg.Exploration(task.ExplorationID).IntelGraphSummary(in.FocusNodeID, in.MaxNodes)
	case "kb_search":
		var in struct {
			Category string `json:"category"`
			Query    string `json:"query"`
			Limit    int    `json:"limit"`
		}
		_ = json.Unmarshal(args, &in)
		return s.m.pg.SearchPublishedKB(in.Category, in.Query, in.Limit)
	case "kb_node_neighbors":
		var in struct {
			NodeID string `json:"node_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.NodeID) == "" {
			return nil, db.ErrWorkerInputInvalid
		}
		res, err := s.m.pg.PublishedKBNeighbors(in.NodeID)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return map[string]any{"found": false}, nil
		}
		return res, nil
	case "record_assets":
		var in struct {
			OperationID string                `json:"operation_id"`
			IntentID    int64                 `json:"intent_id"`
			Generation  int64                 `json:"generation"`
			Assets      []db.WorkerAssetInput `json:"assets"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		return svc.RecordAssets(ctx, cap, in.IntentID, in.Generation, in.OperationID, in.Assets)
	case "record_finding":
		var in struct {
			OperationID string             `json:"operation_id"`
			IntentID    int64              `json:"intent_id"`
			Generation  int64              `json:"generation"`
			Finding     RecordFindingInput `json:"finding"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		return svc.RecordFinding(ctx, cap, in.IntentID, in.Generation, in.OperationID, in.Finding)
	case "complete_intent":
		var in struct {
			OperationID string `json:"operation_id"`
			IntentID    int64  `json:"intent_id"`
			Generation  int64  `json:"generation"`
			FinalState  string `json:"final_state"`
			Summary     string `json:"summary"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, db.ErrWorkerInputInvalid
		}
		ok, err := svc.CompleteIntent(cap, in.IntentID, in.Generation, in.FinalState, in.OperationID, in.Summary)
		if err != nil {
			return nil, err
		}
		if ok {
			// guest 完成意图即唤醒平台 planner 续规划，不等最低 600s 心跳。
			if sess, e := s.m.pg.AgentSessionByID(cap.SessionID); e == nil && sess.TaskID != nil {
				if t, found := s.m.Task(strconv.FormatInt(*sess.TaskID, 10)); found {
					t.NotifyDone(in.IntentID)
				}
			}
		}
		return map[string]any{"completed": ok}, nil
	default:
		return nil, db.ErrWorkerInputInvalid
	}
}