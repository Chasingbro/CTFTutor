package db

import "context"

// ImportCLITurnsToActivity projects already-redacted CLI tool inputs into the
// task's activity stream. Outputs are deliberately NOT projected: they are
// discarded at ingestion time (server/agenthub_dispatch.go redactToolEvents).
// Idempotent via uq_act_cli_bridge. Returns the number of newly inserted rows.
//
// The import is intentionally unbounded: a row cap here would freeze the
// projection after the first call (every later call would re-select the same
// capped slice, conflict, and insert nothing), and the newest events of a long
// run would never land. Duplicates are handled by uq_act_cli_bridge and volume
// is capped by the downstream reader (TaskActivityFull).
func (d *DB) ImportCLITurnsToActivity(ctx context.Context, expID, taskID int64) (int, error) {
	if expID <= 0 || taskID <= 0 {
		return 0, nil
	}
	res, err := d.ExecContext(ctx, `
INSERT INTO activity(exploration_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, created_at)
SELECT $1,
       'cli:' || COALESCE(NULLIF(s.runtime_kind,''),'unknown'),
       'tool_use',
       e.t->>'name',
       'cli:' || s.id::text || ':' || turn.id::text || ':' || e.ord::text,
       false,
       '外部 CLI 工具调用（输出未采集）',
       COALESCE(e.t->>'input',''),
       jsonb_build_object('input', COALESCE(e.t->>'input',''), 'cli_bridge', true,
                          'session_id', s.id, 'turn_id', turn.id,
                          'runtime', COALESCE(s.runtime_kind,''), 'output_collected', false),
       turn.created_at
FROM agent_sessions s
JOIN agent_session_turns turn ON turn.session_id = s.id
CROSS JOIN LATERAL jsonb_array_elements(turn.tool_events) WITH ORDINALITY AS e(t, ord)
WHERE s.task_id = $2
  AND s.kind = 'cli'
  AND COALESCE(e.t->>'name','') <> ''
  AND COALESCE(e.t->>'name','') <> 'progress'
ORDER BY s.id, turn.id, e.ord
ON CONFLICT (exploration_id, tool_use_id)
    WHERE tool_use_id IS NOT NULL AND tool_use_id LIKE 'cli:%'
    DO NOTHING`, expID, taskID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
