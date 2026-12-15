package db

import (
	"context"
	"strconv"
	"time"
)

// A separate read-time projection. Never change the immutable retro evidence.
// No messages, raw errors or metadata cross this boundary.
type QualityEvent struct {
	Seq       string    `json:"seq"`
	Timestamp time.Time `json:"ts"`
	Kind      string    `json:"kind"`
	IsError   *bool     `json:"is_error"`
	Chars     *int      `json:"chars,omitempty"`
}

type RuntimeQualityWindow struct {
	TaskID    string         `json:"task_id"`
	ReportID  string         `json:"report_id"`
	AsOf      time.Time      `json:"as_of"`
	Status    string         `json:"status"`
	Paused    bool           `json:"paused"`
	Queued    bool           `json:"queued"`
	FirstRun  *time.Time     `json:"first_run_at"`
	Completed *time.Time     `json:"completed_at"`
	Truncated bool           `json:"truncated"`
	Events    []QualityEvent `json:"events"`
}

const qualityEventLimit = 4096

// ReadRuntimeQuality checks report and current task ownership in the same
// statement. Project activity only up to report creation. Task state is current.
func (d *DB) ReadRuntimeQuality(ctx context.Context, reportID, viewerID int64) (*RuntimeQualityWindow, error) {
	rows, err := d.QueryContext(ctx, `
 SELECT t.id, r.created_at, t.status, t.paused, t.queued, t.first_run_at,t.completed_at,
        a.id,a.created_at,a.kind,a.is_error,a.chars
 FROM task_runtime_retro_reports r
 JOIN tasks t ON t.id=r.task_id AND t.deleted_at IS NULL
 LEFT JOIN LATERAL (
    SELECT id, created_at, kind, is_error,
      CASE WHEN kind='thinking' THEN char_length(detail) END AS chars
    FROM activity
    WHERE exploration_id=t.exploration_id AND worker='planner'
      AND created_at <= r.created_at AND kind IN ('round','result','thinking')
    ORDER BY id DESC LIMIT $3
 ) a ON true
 WHERE r.id=$1 AND r.owner_id=$2 AND COALESCE(NULLIF(t.owner_id,0),1)=$2
 ORDER BY a.id DESC`, reportID, viewerID, qualityEventLimit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var w *RuntimeQualityWindow
	for rows.Next() {
		if w == nil {
			w = &RuntimeQualityWindow{ReportID: strconv.FormatInt(reportID, 10), Events: []QualityEvent{}}
		}
		var task int64
		var seq *int64
		var ts *time.Time
		var kind *string
		var e QualityEvent
		if err := rows.Scan(&task, &w.AsOf, &w.Status, &w.Paused, &w.Queued, &w.FirstRun, &w.Completed, &seq, &ts, &kind, &e.IsError, &e.Chars); err != nil {
			return nil, err
		}
		w.TaskID = strconv.FormatInt(task, 10)
		if seq == nil {
			continue
		}
		if len(w.Events) == qualityEventLimit {
			w.Truncated = true
			continue
		}
		e.Seq = strconv.FormatInt(*seq, 10)
		e.Timestamp = *ts
		e.Kind = *kind
		w.Events = append(w.Events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if w != nil {
		for i, j := 0, len(w.Events)-1; i < j; i, j = i+1, j-1 {
			w.Events[i], w.Events[j] = w.Events[j], w.Events[i]
		}
	}
	return w, nil
}
