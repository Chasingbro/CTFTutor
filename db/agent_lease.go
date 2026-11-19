package db

import (
	"database/sql"
	"errors"
	"time"
)

// 运行租约：一次 CLI 执行 = 一个 agent_sessions 行。execution_owner 是服务实例
// 标识，lease_epoch 在每次取得执行权时递增；所有状态/证据/回合写入都应带
// owner+epoch，避免旧实例或迟到的退出回调覆盖新运行。

const DefaultAgentLeaseTTL = 5 * time.Minute

// ErrTaskBusy 表示同一任务已有进行中的执行，新启动必须被拒绝。
var ErrTaskBusy = errors.New("任务已有进行中的执行")

type AdmitCLIRunReq struct {
	ConnID      int64
	TaskID      int64
	Kind        string
	RuntimeKind string
	Title       string
	CreatedBy   int64
	Owner       string
	// RequestID 非空时作为幂等键：同一任务同一请求返回已有会话。
	RequestID string
	LeaseTTL  time.Duration
}

// AdmitCLIRun 在一个事务里锁任务行、检查执行态与活跃运行，然后创建会话。
// 任务行锁让同一任务的并发启动（跨实例）串行化；租约过期的旧行不阻挡新运行。
func (d *DB) AdmitCLIRun(req AdmitCLIRunReq) (int64, error) {
	if req.LeaseTTL <= 0 {
		req.LeaseTTL = DefaultAgentLeaseTTL
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var status string
	var queued bool
	if err := tx.QueryRow(`SELECT status, queued FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`,
		req.TaskID).Scan(&status, &queued); err != nil {
		return 0, err
	}
	switch status {
	case "running", "paused", "done", "failed", "timeout":
		return 0, ErrTaskBusy
	}
	if queued {
		return 0, ErrTaskBusy
	}

	if req.RequestID != "" {
		var existing int64
		err := tx.QueryRow(`SELECT id FROM agent_sessions WHERE task_id=$1 AND client_request_id=$2`,
			req.TaskID, req.RequestID).Scan(&existing)
		if err == nil {
			return existing, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}

	var active int
	if err := tx.QueryRow(`SELECT count(*) FROM agent_sessions
		WHERE task_id=$1 AND kind='cli' AND status IN ('open','awaiting_reply')
		  AND (lease_expires_at IS NULL OR lease_expires_at > now())`, req.TaskID).Scan(&active); err != nil {
		return 0, err
	}
	if active > 0 {
		return 0, ErrTaskBusy
	}

	var id int64
	err = tx.QueryRow(`INSERT INTO agent_sessions(connection_id, task_id, kind, title, runtime_kind,
			created_by, client_request_id, execution_owner, lease_epoch, lease_expires_at, started_at)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,0),$7,$8,1,now()+make_interval(secs => $9),now()) RETURNING id`,
		req.ConnID, req.TaskID, req.Kind, req.Title, req.RuntimeKind, req.CreatedBy, req.RequestID,
		req.Owner, int(req.LeaseTTL.Seconds())).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// RenewAgentLease 续租并报告租约是否仍属于该实例/epoch。
// 返回 false 表示已被取消、被新运行取代或租约被回收，调用方应停止进程。
func (d *DB) RenewAgentLease(sessionID int64, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		ttl = DefaultAgentLeaseTTL
	}
	res, err := d.Exec(`UPDATE agent_sessions SET lease_expires_at = now()+make_interval(secs => $4)
		WHERE id=$1 AND execution_owner=$2 AND lease_epoch=$3 AND status IN ('open','awaiting_reply')`,
		sessionID, owner, epoch, int(ttl.Seconds()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TouchAgentOutput 记录最近一次真实输出时间（进程存活与出字是两件事）。
func (d *DB) TouchAgentOutput(sessionID int64, owner string, epoch int64) error {
	_, err := d.Exec(`UPDATE agent_sessions SET last_output_at = now()
		WHERE id=$1 AND execution_owner=$2 AND lease_epoch=$3 AND status IN ('open','awaiting_reply')`,
		sessionID, owner, epoch)
	return err
}

// CloseAgentRun 以守卫条件落终态：owner+epoch 不匹配（旧实例/迟到回调）时不写。
// 无 owner 的存量行（租约上线前创建）保留旧的按状态收尾语义，避免历史会话永远停在活跃。
func (d *DB) CloseAgentRun(sessionID int64, owner string, epoch int64, status, reason string) (bool, error) {
	res, err := d.Exec(`UPDATE agent_sessions
		SET status=$4, terminal_reason=$5, ended_at=now(), lease_expires_at=NULL
		WHERE id=$1 AND status IN ('open','awaiting_reply')
		  AND ((execution_owner=$2 AND lease_epoch=$3) OR execution_owner='')`,
		sessionID, owner, epoch, status, reason)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// InterruptExpiredCLIRuns 回收租约已过期的活跃 cli 运行（服务崩溃/重启后的遗留）。
// 只处理显式带租约的行；无租约的存量行仍走 MarkCLISessionsInterrupted 的旧清扫。
func (d *DB) InterruptExpiredCLIRuns() ([]int64, error) {
	rows, err := d.Query(`UPDATE agent_sessions
		SET status='interrupted', ended_at=now(), lease_expires_at=NULL,
		    terminal_reason=CASE WHEN terminal_reason='' THEN 'lease_expired' ELSE terminal_reason END
		WHERE kind='cli' AND status IN ('open','awaiting_reply')
		  AND lease_expires_at IS NOT NULL AND lease_expires_at < now()
		RETURNING id`)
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

// SetAgentNativeSessionID 记录客户端原生 session 标识（pi session header / Claude 输出）。
// 仅用于追溯与日后显式 resume，不代表执行可自动续跑。
func (d *DB) SetAgentNativeSessionID(sessionID int64, owner string, epoch int64, nativeID string) error {
	_, err := d.Exec(`UPDATE agent_sessions SET native_session_id=$4
		WHERE id=$1 AND execution_owner=$2 AND lease_epoch=$3`, sessionID, owner, epoch, nativeID)
	return err
}

// HasActiveCLIRun 供内置引擎启动前检查：同一任务有活跃且未过期租约的 cli 运行时不启动。
func (d *DB) HasActiveCLIRun(taskID int64) (bool, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM agent_sessions
		WHERE task_id=$1 AND kind='cli' AND status IN ('open','awaiting_reply')
		  AND (lease_expires_at IS NULL OR lease_expires_at > now())`, taskID).Scan(&n)
	return n > 0, err
}
