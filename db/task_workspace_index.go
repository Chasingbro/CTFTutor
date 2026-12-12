package db

import (
	"database/sql"
	"errors"
	"time"
)

// WorkspaceIndexEntry 是任务工作区里一个文件的索引行。
// 语义字段（intent_id / unique_code / purpose / sensitive）由 agent 登记覆盖，
// 扫描只提供基线，保证不漏文件的同时保留 agent 的解释。
type WorkspaceIndexEntry struct {
	TaskID     int64     `json:"task_id"`
	RelPath    string    `json:"rel_path"`
	SizeBytes  int64     `json:"size_bytes"`
	SHA256     string    `json:"sha256,omitempty"`
	MTime      time.Time `json:"mtime"`
	Kind       string    `json:"kind"`
	IntentID   int64     `json:"intent_id,omitempty"`
	UniqueCode string    `json:"unique_code,omitempty"`
	Purpose    string    `json:"purpose,omitempty"`
	Sensitive  bool      `json:"sensitive"`
	Source     string    `json:"source"`
}

const workspaceIndexCols = `task_id,rel_path,size_bytes,sha256,mtime,kind,intent_id,unique_code,purpose,sensitive,source`

// ListWorkspaceIndex 返回任务的全部索引行，按修改时间升序，便于按时间线复盘。
func (d *DB) ListWorkspaceIndex(taskID int64) ([]WorkspaceIndexEntry, error) {
	rows, err := d.Query(`SELECT `+workspaceIndexCols+`
FROM task_workspace_index WHERE task_id=$1 ORDER BY mtime, rel_path`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceIndexEntry{}
	for rows.Next() {
		var e WorkspaceIndexEntry
		if err := rows.Scan(&e.TaskID, &e.RelPath, &e.SizeBytes, &e.SHA256, &e.MTime,
			&e.Kind, &e.IntentID, &e.UniqueCode, &e.Purpose, &e.Sensitive, &e.Source); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ReplaceWorkspaceIndexScan 用一次完整扫描的结果刷新索引。
// 已存在且 source='agent' 的行保留其语义字段与来源；敏感标记只增不减。
// 只清理 source='scan' 的陈旧行：agent 登记过的文件即使已从磁盘消失也留着，
// 那是审计线索，不能因为一次扫描就抹掉。
func (d *DB) ReplaceWorkspaceIndexScan(taskID int64, entries []WorkspaceIndexEntry) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	keep := make([]string, 0, len(entries))
	for _, e := range entries {
		keep = append(keep, e.RelPath)
		if _, err := tx.Exec(`
INSERT INTO task_workspace_index (`+workspaceIndexCols+`)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'scan')
ON CONFLICT (task_id, rel_path) DO UPDATE SET
    size_bytes  = EXCLUDED.size_bytes,
    sha256      = EXCLUDED.sha256,
    mtime       = EXCLUDED.mtime,
    kind        = EXCLUDED.kind,
    intent_id   = CASE WHEN task_workspace_index.source='agent' THEN task_workspace_index.intent_id ELSE EXCLUDED.intent_id END,
    unique_code = CASE WHEN task_workspace_index.source='agent' THEN task_workspace_index.unique_code ELSE EXCLUDED.unique_code END,
    purpose     = CASE WHEN task_workspace_index.source='agent' THEN task_workspace_index.purpose ELSE EXCLUDED.purpose END,
    sensitive   = task_workspace_index.sensitive OR EXCLUDED.sensitive,
    source      = CASE WHEN task_workspace_index.source='agent' THEN 'agent' ELSE 'scan' END,
    updated_at  = now()`,
			taskID, e.RelPath, e.SizeBytes, e.SHA256, e.MTime, e.Kind,
			e.IntentID, e.UniqueCode, e.Purpose, e.Sensitive); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`
DELETE FROM task_workspace_index
WHERE task_id=$1 AND source='scan' AND NOT (rel_path = ANY($2::text[]))`,
		taskID, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertWorkspaceIndexAgent 写入一条 agent 登记，语义字段以 agent 为准。
func (d *DB) UpsertWorkspaceIndexAgent(e WorkspaceIndexEntry) error {
	_, err := d.Exec(`
INSERT INTO task_workspace_index (`+workspaceIndexCols+`)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'agent')
ON CONFLICT (task_id, rel_path) DO UPDATE SET
    size_bytes  = EXCLUDED.size_bytes,
    sha256      = EXCLUDED.sha256,
    mtime       = EXCLUDED.mtime,
    kind        = EXCLUDED.kind,
    intent_id   = EXCLUDED.intent_id,
    unique_code = EXCLUDED.unique_code,
    purpose     = EXCLUDED.purpose,
    sensitive   = EXCLUDED.sensitive,
    source      = 'agent',
    updated_at  = now()`,
		e.TaskID, e.RelPath, e.SizeBytes, e.SHA256, e.MTime, e.Kind,
		e.IntentID, e.UniqueCode, e.Purpose, e.Sensitive)
	return err
}

// SetTaskFlagPoolSnapshot 保存一份 flag 候选池副本，供归档后与审计查询。
// 文件本身仍是 agent 共享黑板，这里不替代它。
func (d *DB) SetTaskFlagPoolSnapshot(taskID int64, payload []byte) error {
	_, err := d.Exec(`
INSERT INTO task_flag_pool_snapshots(task_id, payload, updated_at)
VALUES ($1, $2::jsonb, now())
ON CONFLICT (task_id) DO UPDATE SET payload=EXCLUDED.payload, updated_at=now()`,
		taskID, string(payload))
	return err
}

// TaskFlagPoolSnapshot 读取 flag 候选池副本；没有副本时返回空。
func (d *DB) TaskFlagPoolSnapshot(taskID int64) ([]byte, time.Time, error) {
	var raw []byte
	var at time.Time
	err := d.QueryRow(`SELECT payload, updated_at FROM task_flag_pool_snapshots WHERE task_id=$1`, taskID).
		Scan(&raw, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return raw, at, nil
}
