package db

import (
	"database/sql"
	"errors"
	"time"
)

// TaskBenchmarkSnapshot 返回任务最近一次成功拉取的平台题单快照。
// raw 为空表示从未拉到过，at 为 nil。
func (d *DB) TaskBenchmarkSnapshot(taskID int64) (raw []byte, at *time.Time, err error) {
	err = d.QueryRow(`SELECT benchmark_snapshot, benchmark_snapshot_at FROM tasks WHERE id=$1`, taskID).
		Scan(&raw, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return raw, at, nil
}

// SetTaskBenchmarkSnapshot 覆盖写入题单快照。只在平台返回 200 且解析成功时调用，
// 失败响应绝不落库，否则会把错误响应当成题单存下来。
func (d *DB) SetTaskBenchmarkSnapshot(taskID int64, raw []byte, at time.Time) error {
	_, err := d.Exec(`UPDATE tasks SET benchmark_snapshot=$2::jsonb, benchmark_snapshot_at=$3 WHERE id=$1`,
		taskID, string(raw), at)
	return err
}
