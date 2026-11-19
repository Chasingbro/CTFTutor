package db

// 启动回收：cli 运行租约的跨实例清理。
//
// agent_lease.go 里的 InterruptExpiredCLIRuns 只处理已过期的租约，而服务重启后
// 旧实例可能留下尚未过期的租约（例如刚崩溃、或 TTL 还长）。旧进程已经不在，
// 这些会话既不会被续租也不会被取消，如果继续按活跃处理，同任务的新运行会被
// 拒绝、UI 也会永久显示「进行中」。因此启动时要按执行实例 owner 收一遍。

// InterruptForeignCLIRuns 把由其它实例持有的活跃 cli 运行置为 interrupted，
// 不看租约是否过期；返回被处置的会话 id。无 owner 的存量行走旧的 12 小时清扫，
// 这里不动它们。
func (d *DB) InterruptForeignCLIRuns(self string) ([]int64, error) {
	rows, err := d.Query(`UPDATE agent_sessions
		SET status='interrupted', ended_at=now(), lease_expires_at=NULL,
		    terminal_reason=CASE WHEN terminal_reason='' THEN 'lease_lost_instance' ELSE terminal_reason END
		WHERE kind='cli' AND status IN ('open','awaiting_reply')
		  AND execution_owner <> '' AND execution_owner <> $1
		RETURNING id`, self)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
