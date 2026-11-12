package db

import (
	"time"
)

// TaskActivityFullRow 是未截断的轨迹行，供知识提取使用。
// 旧的 TaskActivity 保持 4000 字符截断，不要合并两种用途。
type TaskActivityFullRow struct {
	ID        int64     `json:"id"`
	Worker    string    `json:"worker"`
	Kind      string    `json:"kind"`
	Tool      string    `json:"tool"`
	IsError   bool      `json:"is_error"`
	Summary   string    `json:"summary"`
	Detail    string    `json:"detail"`
	Input     string    `json:"input"`
	CreatedAt time.Time `json:"created_at"`
}

// kbActivityCharCap 是单次提取读取轨迹的总字符硬上限（计划书 §8.2）。
const kbActivityCharCap = 200_000

// TaskActivityFull 按 id 顺序读取某探索的轨迹，detail/metadata.input 不截断。
// 累计字符超过 200k 时在工具调用边界停止，保证每次提取的输入可控。
func (d *DB) TaskActivityFull(expID int64, limit int) ([]TaskActivityFullRow, error) {
	if limit <= 0 || limit > 5000 {
		limit = 2000
	}
	rows, err := d.Query(`
SELECT id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error,
       COALESCE(summary,''), COALESCE(detail,''), COALESCE(metadata->>'input',''), created_at
FROM activity WHERE exploration_id=$1
ORDER BY id LIMIT $2`, expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskActivityFullRow
	total := 0
	for rows.Next() {
		var r TaskActivityFullRow
		if err := rows.Scan(&r.ID, &r.Worker, &r.Kind, &r.Tool, &r.IsError,
			&r.Summary, &r.Detail, &r.Input, &r.CreatedAt); err != nil {
			return nil, err
		}
		total += len(r.Detail) + len(r.Input) + len(r.Summary)
		out = append(out, r)
		if total >= kbActivityCharCap {
			break
		}
	}
	return out, rows.Err()
}

// CountActivities 返回某探索的 activity 行数。
func (d *DB) CountActivities(expID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1`, expID).Scan(&n)
	return n, err
}

// ActivityIDsForTask 返回某探索全部 activity id 的集合，用于证据存在性校验。
func (d *DB) ActivityIDsForTask(expID int64) (map[int64]bool, error) {
	rows, err := d.Query(`SELECT id FROM activity WHERE exploration_id=$1`, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ActivitySnippets 按 id 返回脱敏前的原始片段；调用方负责脱敏。
func (d *DB) ActivitySnippets(ids []int64) ([]TaskActivityFullRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.Query(`
SELECT id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error,
       COALESCE(summary,''), COALESCE(left(detail, 4000), ''), COALESCE(left(metadata->>'input', 2000), ''), created_at
FROM activity WHERE id = ANY($1::bigint[]) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskActivityFullRow
	for rows.Next() {
		var r TaskActivityFullRow
		if err := rows.Scan(&r.ID, &r.Worker, &r.Kind, &r.Tool, &r.IsError,
			&r.Summary, &r.Detail, &r.Input, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
