package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------- 任务运行 Trace 一键导出（JSONL / JSON） ----------
//
// GET /api/tasks/{id}/trace/export?format=jsonl|json
// 导出完整可复盘的运行轨迹：
//  1. 顶层汇总（任务元数据、总工具调用/报错数、Token 消耗、按意图维度的耗时/报错/状态拆解）；
//  2. 全量探索图节点（exploration_nodes，含 origin/goal/intent/fact/finding/guidance）；
//  3. 按时间顺序的完整执行活动（activity，含每轮思考、工具入参/输出摘要、报错标志、Token）。
// 仅已鉴权且对任务有访问权的用户可导出；工具输出超长时单条截断到 8KB，不回显凭据明文。

const maxTraceExportDetailBytes = 8 * 1024

type traceExportIntentSummary struct {
	IntentID      int64  `json:"intent_id"`
	Summary       string `json:"summary"`
	State         string `json:"state"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	ToolCalls     int    `json:"tool_calls"`
	ErrorCalls    int    `json:"error_calls"`
	InputTokens   int64  `json:"input_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
	CreatedAt     string `json:"created_at"`
	CompletedAt   string `json:"completed_at,omitempty"`
}

type traceExportNode struct {
	Type          string          `json:"type"`
	ID            int64           `json:"id"`
	Kind          string          `json:"kind"`
	State         string          `json:"state"`
	Origin        string          `json:"origin,omitempty"`
	Owner         string          `json:"owner,omitempty"`
	BlockedReason string          `json:"blocked_reason,omitempty"`
	Payload       json.RawMessage `json:"payload"`
	CreatedAt     string          `json:"created_at"`
	CompletedAt   string          `json:"completed_at,omitempty"`
}

type traceExportActivity struct {
	Type         string `json:"type"`
	ID           int64  `json:"id"`
	NodeID       int64  `json:"node_id,omitempty"`
	Worker       string `json:"worker,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Tool         string `json:"tool,omitempty"`
	IsError      bool   `json:"is_error,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Detail       string `json:"detail,omitempty"`
	InputTokens  int    `json:"input_tokens,omitempty"`
	OutputTokens int    `json:"output_tokens,omitempty"`
	CacheRead    int    `json:"cache_read_tokens,omitempty"`
	CreatedAt    string `json:"created_at"`
}

func (s *Server) exportTaskTrace(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	dbTask, err := s.m.pg.GetTask(taskID)
	if err != nil || dbTask == nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "jsonl"
	}
	if format != "jsonl" && format != "json" {
		writeErr(w, 400, "format 仅支持 jsonl 或 json")
		return
	}

	nodes := []traceExportNode{}
	intentsByID := map[int64]*traceExportIntentSummary{}
	intentOrder := []int64{}
	nodeCounts := map[string]int{}

	if dbTask.ExplorationID > 0 {
		rows, err := s.m.pg.Query(`
			SELECT id, kind, state, COALESCE(origin,''), COALESCE(owner,''), COALESCE(blocked_reason,''),
			       payload, created_at, completed_at
			FROM exploration_nodes
			WHERE exploration_id=$1
			ORDER BY id ASC`, dbTask.ExplorationID)
		if err != nil {
			writeErr(w, 500, "读取探索图节点失败: "+err.Error())
			return
		}
		for rows.Next() {
			var n traceExportNode
			var payload []byte
			var createdAt time.Time
			var completedAt sql.NullTime
			if err := rows.Scan(&n.ID, &n.Kind, &n.State, &n.Origin, &n.Owner, &n.BlockedReason, &payload, &createdAt, &completedAt); err != nil {
				rows.Close()
				writeErr(w, 500, "扫描节点失败: "+err.Error())
				return
			}
			n.Type = "node"
			n.Payload = json.RawMessage(payload)
			n.CreatedAt = createdAt.UTC().Format(time.RFC3339)
			if completedAt.Valid {
				n.CompletedAt = completedAt.Time.UTC().Format(time.RFC3339)
			}
			nodes = append(nodes, n)
			nodeCounts[n.Kind]++
			if n.Kind == "intent" {
				var p struct {
					Summary string `json:"summary"`
					Text    string `json:"text"`
				}
				_ = json.Unmarshal(payload, &p)
				sum := strings.TrimSpace(p.Summary)
				if sum == "" {
					sum = strings.TrimSpace(p.Text)
				}
				intentsByID[n.ID] = &traceExportIntentSummary{
					IntentID:      n.ID,
					Summary:       sum,
					State:         n.State,
					BlockedReason: n.BlockedReason,
					CreatedAt:     n.CreatedAt,
					CompletedAt:   n.CompletedAt,
				}
				intentOrder = append(intentOrder, n.ID)
			}
		}
		rows.Close()
	}

	activities := []traceExportActivity{}
	var totalToolCalls, totalErrorCalls int
	var totalInputTokens, totalOutputTokens, totalCacheRead int64

	if dbTask.ExplorationID > 0 {
		rows, err := s.m.pg.Query(`
			SELECT id, COALESCE(node_id,0), COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''),
			       is_error, COALESCE(summary,''), COALESCE(detail,''),
			       COALESCE(input_tokens,0), COALESCE(output_tokens,0), COALESCE(cache_read_tokens,0),
			       created_at
			FROM activity
			WHERE exploration_id=$1
			ORDER BY id ASC`, dbTask.ExplorationID)
		if err != nil {
			writeErr(w, 500, "读取执行活动失败: "+err.Error())
			return
		}
		for rows.Next() {
			var a traceExportActivity
			var createdAt time.Time
			if err := rows.Scan(
				&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool,
				&a.IsError, &a.Summary, &a.Detail,
				&a.InputTokens, &a.OutputTokens, &a.CacheRead,
				&createdAt,
			); err != nil {
				rows.Close()
				writeErr(w, 500, "扫描执行活动失败: "+err.Error())
				return
			}
			a.Type = "activity"
			a.CreatedAt = createdAt.UTC().Format(time.RFC3339)
			if len(a.Detail) > maxTraceExportDetailBytes {
				a.Detail = a.Detail[:maxTraceExportDetailBytes] + "\n...[truncated]"
			}
			// 兜底脱敏，防止导出文件中夹带凭据或 Bearer token。
			a.Summary = redactToolText(a.Summary)
			a.Detail = redactToolText(a.Detail)

			if a.Kind == "tool_use" {
				totalToolCalls++
				if isum, ok := intentsByID[a.NodeID]; ok {
					isum.ToolCalls++
				}
			}
			if a.IsError {
				totalErrorCalls++
				if isum, ok := intentsByID[a.NodeID]; ok {
					isum.ErrorCalls++
				}
			}
			totalInputTokens += int64(a.InputTokens)
			totalOutputTokens += int64(a.OutputTokens)
			totalCacheRead += int64(a.CacheRead)
			if isum, ok := intentsByID[a.NodeID]; ok {
				isum.InputTokens += int64(a.InputTokens)
				isum.OutputTokens += int64(a.OutputTokens)
			}
			activities = append(activities, a)
		}
		rows.Close()
	}

	intents := make([]traceExportIntentSummary, 0, len(intentOrder))
	for _, id := range intentOrder {
		intents = append(intents, *intentsByID[id])
	}

	flagPool := s.loadFlagPool(taskID)
	summary := map[string]any{
		"type":        "summary",
		"exported_at": time.Now().UTC().Format(time.RFC3339),
		"task_id":     taskID,
		"name":        dbTask.Name,
		"status":      dbTask.Status,
		"stats": map[string]any{
			"total_nodes":         len(nodes),
			"node_counts":         nodeCounts,
			"total_activities":    len(activities),
			"total_tool_calls":    totalToolCalls,
			"total_error_calls":   totalErrorCalls,
			"total_input_tokens":  totalInputTokens,
			"total_output_tokens": totalOutputTokens,
			"total_cache_read":    totalCacheRead,
			"recorded_flag_count": len(flagPool.Candidates),
		},
		"intents": intents,
	}

	if format == "json" {
		writeJSON(w, 200, map[string]any{
			"summary":    summary,
			"nodes":      nodes,
			"activities": activities,
		})
		return
	}

	filename := fmt.Sprintf("task-%s-trace.jsonl", strconv.FormatInt(taskID, 10))
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(summary)
	for _, n := range nodes {
		_ = enc.Encode(n)
	}
	for _, a := range activities {
		_ = enc.Encode(a)
	}
}
