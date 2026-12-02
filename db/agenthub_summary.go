package db

import (
	"database/sql"
	"time"
)

// TaskAgentSessionSummary 是题库与任务列表融合视图所需的单题最新/活跃会话摘要。
type TaskAgentSessionSummary struct {
	SessionID       int64  `json:"session_id"`
	ConnectionID    int64  `json:"connection_id"`
	ConnectionLabel string `json:"connection_label"`
	AdapterKind     string `json:"adapter_kind"`
	Status          string `json:"status"` // open | awaiting_reply | done | failed | canceled | interrupted
	TerminalReason  string `json:"terminal_reason,omitempty"`
	TurnCount       int    `json:"turn_count"`
	UpdatedAt       string `json:"updated_at"`
}

// LatestTaskAgentSessions 批量返回每个 task_id 的最新会话摘要（优先返回活跃 open/awaiting_reply 会话）。
func (d *DB) LatestTaskAgentSessions() (map[int64]TaskAgentSessionSummary, error) {
	rows, err := d.Query(`
		SELECT DISTINCT ON (s.task_id)
			s.task_id,
			s.id,
			s.connection_id,
			COALESCE(c.label, ''),
			COALESCE(c.adapter_kind, ''),
			s.status,
			COALESCE(s.terminal_reason, ''),
			(SELECT COUNT(*) FROM agent_session_turns t WHERE t.session_id = s.id) AS turn_count,
			s.updated_at
		FROM agent_sessions s
		LEFT JOIN agent_connections c ON c.id = s.connection_id
		WHERE s.task_id IS NOT NULL
		ORDER BY s.task_id,
		         CASE WHEN s.status IN ('open', 'awaiting_reply') THEN 0 ELSE 1 END,
		         s.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TaskAgentSessionSummary{}
	for rows.Next() {
		var taskID int64
		var item TaskAgentSessionSummary
		var updatedAt sql.NullTime
		if err := rows.Scan(
			&taskID,
			&item.SessionID,
			&item.ConnectionID,
			&item.ConnectionLabel,
			&item.AdapterKind,
			&item.Status,
			&item.TerminalReason,
			&item.TurnCount,
			&updatedAt,
		); err != nil {
			return nil, err
		}
		if updatedAt.Valid {
			item.UpdatedAt = updatedAt.Time.UTC().Format(time.RFC3339)
		}
		out[taskID] = item
	}
	return out, rows.Err()
}
