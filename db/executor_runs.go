package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 隔离执行器运行命名空间（计划 2026-11-20 U6 / KTD2）。
//
// 与 Windows 连接器的运行表刻意分开：
//   - execution_owner 是「受信执行器设备身份」（executor:<id>），不是 connector:<id>，
//     现有 isConnectorRunSession / Windows 停止命令路径完全不受影响；
//   - 启动授权在独立表 executor_run_starts 里，领取语义与 Windows 相同（行锁 +
//     SKIP LOCKED，一次只有一个执行器领取成功），但查询只认 container/linux_vm 连接；
//   - 停止意图落在启动行上（status=stopping + 平台终态），不写设备控制命令队列，
//     避免同一设备的 Windows 客户端误领隔离运行的停止命令。
//
// 环境账本（execution_environments）仍是清理状态的唯一权威：会话终态不等于环境清理。

const executorExecutionOwnerPrefix = "executor:"

// ExecutorExecutionOwner 返回受信执行器设备身份字符串。
func ExecutorExecutionOwner(connectorID int64) string {
	return executorExecutionOwnerPrefix + strconv.FormatInt(connectorID, 10)
}

// ParseExecutorExecutionOwner 只识别隔离执行器 owner；其他 owner 返回 false。
func ParseExecutorExecutionOwner(owner string) (int64, bool) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(owner), executorExecutionOwnerPrefix)
	if !ok || raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ErrExecutorRunNotFound 表示该连接器名下没有这次运行（含跨 owner/跨设备）。
// 设备端一律映射为 404，不暴露资源是否存在。
var ErrExecutorRunNotFound = errors.New("isolated executor run not found")

var (
	ErrExecutorRunStopInvalid = errors.New("isolated executor stop status invalid")
	ErrExecutorRunStartState  = errors.New("isolated executor start status invalid")
)

const executorRunStartCols = `id,connector_id,connection_id,session_id,task_id,owner_id,epoch,
 status,stop_final_status,stop_reason,claimed_at`

// ExecutorRunStart 是一条隔离运行的启动授权与停止意图。
type ExecutorRunStart struct {
	ID              int64
	ConnectorID     int64
	ConnectionID    int64
	SessionID       int64
	TaskID          *int64
	OwnerID         int64
	Epoch           int64
	Status          string
	StopFinalStatus string
	StopReason      string
	ClaimedAt       *time.Time
}

func scanExecutorRunStart(row interface{ Scan(...any) error }) (*ExecutorRunStart, error) {
	var st ExecutorRunStart
	err := row.Scan(&st.ID, &st.ConnectorID, &st.ConnectionID, &st.SessionID, &st.TaskID, &st.OwnerID,
		&st.Epoch, &st.Status, &st.StopFinalStatus, &st.StopReason, &st.ClaimedAt)
	if err != nil {
		return nil, err
	}
	return &st, nil
}

type ExecutorRunStartReq struct {
	ConnectorID  int64
	ConnectionID int64
	SessionID    int64
	TaskID       int64
	OwnerID      int64
	Epoch        int64
}

// CreateExecutorRunStart 幂等登记授权：同一 session/epoch 重放返回既有行。
func (d *DB) CreateExecutorRunStart(r ExecutorRunStartReq) (*ExecutorRunStart, error) {
	if r.ConnectorID <= 0 || r.ConnectionID <= 0 || r.SessionID <= 0 || r.OwnerID <= 0 || r.Epoch <= 0 {
		return nil, fmt.Errorf("%w: 缺少连接器/连接/会话/归属/epoch", ErrExecutorRunStartState)
	}
	if _, err := d.Exec(`INSERT INTO executor_run_starts(connector_id,connection_id,session_id,task_id,owner_id,epoch)
		VALUES ($1,$2,$3,NULLIF($4,0),$5,$6) ON CONFLICT (session_id,epoch) DO NOTHING`,
		r.ConnectorID, r.ConnectionID, r.SessionID, r.TaskID, r.OwnerID, r.Epoch); err != nil {
		return nil, err
	}
	st, err := scanExecutorRunStart(d.QueryRow(`SELECT `+executorRunStartCols+`
		FROM executor_run_starts WHERE session_id=$1 AND epoch=$2`, r.SessionID, r.Epoch))
	if err != nil {
		return nil, err
	}
	if st.ConnectorID != r.ConnectorID || st.ConnectionID != r.ConnectionID {
		return nil, ErrExecutionConflict
	}
	return st, nil
}

// ClaimExecutorRunStart 原子领取一条 authorized 授权；只认 container/linux_vm 连接，
// 且会话必须仍是该执行器持有的活跃租约。没有可领取行返回 (nil, nil)。
func (d *DB) ClaimExecutorRunStart(connectorID int64) (*ExecutorRunStart, error) {
	if connectorID <= 0 {
		return nil, ErrExecutorRunNotFound
	}
	var id int64
	err := d.QueryRow(`UPDATE executor_run_starts
		SET status='claimed', claimed_at=now()
		WHERE id = (
			SELECT st.id FROM executor_run_starts st
			JOIN agent_sessions sess ON sess.id=st.session_id
			JOIN agent_connections c ON c.id=st.connection_id
			WHERE st.connector_id=$1 AND st.status='authorized'
			  AND c.execution_location IN ('container','linux_vm')
			  AND sess.status IN ('open','awaiting_reply')
			  AND sess.lease_epoch=st.epoch
			  AND sess.execution_owner=$2
			ORDER BY st.id
			LIMIT 1
			FOR UPDATE OF st SKIP LOCKED
		)
		RETURNING id`, connectorID, ExecutorExecutionOwner(connectorID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scanExecutorRunStart(d.QueryRow(`SELECT `+executorRunStartCols+`
		FROM executor_run_starts WHERE id=$1`, id))
}

// MarkExecutorRunStart 推进启动记录状态；terminal_reason 只写非空值。
func (d *DB) MarkExecutorRunStart(sessionID, epoch int64, status, reason string) (bool, error) {
	switch status {
	case "claimed", "started", "stopped", "failed", "revoked":
	default:
		return false, fmt.Errorf("%w: %s", ErrExecutorRunStartState, status)
	}
	res, err := d.Exec(`UPDATE executor_run_starts
		SET status=$3,
		    terminal_reason=CASE WHEN $4='' THEN terminal_reason ELSE $4 END,
		    ended_at=CASE WHEN $3 IN ('stopped','failed','revoked') THEN now() ELSE ended_at END
		WHERE session_id=$1 AND epoch=$2`, sessionID, epoch, status, strings.TrimSpace(reason))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ExecutorRunSession 是隔离运行的归属视图：只对绑定该连接器的隔离连接可见。
type ExecutorRunSession struct {
	SessionID      int64
	Epoch          int64
	ConnectionID   int64
	TaskID         *int64
	Title          string
	Status         string
	RuntimeKind    string
	ExecutionOwner string
	LeaseExpiresAt *time.Time
}

func (d *DB) ExecutorRunSession(connectorID, sessionID int64) (*ExecutorRunSession, error) {
	var s ExecutorRunSession
	err := d.QueryRow(`SELECT s.id,s.lease_epoch,s.connection_id,s.task_id,s.title,s.status,s.runtime_kind,
			s.execution_owner,s.lease_expires_at
		FROM agent_sessions s JOIN agent_connections c ON c.id=s.connection_id
		WHERE s.id=$2 AND c.connector_id=$1
		  AND c.execution_location IN ('container','linux_vm')
		  AND s.execution_owner=$3`, connectorID, sessionID, ExecutorExecutionOwner(connectorID)).
		Scan(&s.SessionID, &s.Epoch, &s.ConnectionID, &s.TaskID, &s.Title, &s.Status, &s.RuntimeKind,
			&s.ExecutionOwner, &s.LeaseExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// ExecutorRunStop 是一条停止意图：Settled=true 表示授权尚未被领取，没有进程要停，
// 调用方直接收敛会话与环境，不必等待执行器确认。
type ExecutorRunStop struct {
	SessionID   int64
	Epoch       int64
	FinalStatus string
	Reason      string
	Settled     bool
}

func validExecutorStopStatus(status string) bool {
	switch status {
	case "canceled", "done", "failed":
		return true
	}
	return false
}

// RequestExecutorRunStop 记录停止意图。首条意图生效：重复请求返回同一条，
// 不会把 done 覆盖成 canceled。
func (d *DB) RequestExecutorRunStop(connectorID, sessionID, epoch int64, finalStatus, reason string) (ExecutorRunStop, error) {
	if connectorID <= 0 || sessionID <= 0 || epoch <= 0 {
		return ExecutorRunStop{}, ErrExecutorRunNotFound
	}
	finalStatus = strings.TrimSpace(finalStatus)
	if !validExecutorStopStatus(finalStatus) {
		return ExecutorRunStop{}, fmt.Errorf("%w: %q", ErrExecutorRunStopInvalid, finalStatus)
	}
	reason = strings.TrimSpace(reason)
	tx, err := d.Begin()
	if err != nil {
		return ExecutorRunStop{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock($1)`, sessionID); err != nil {
		return ExecutorRunStop{}, err
	}
	var status, curFinal, curReason string
	err = tx.QueryRow(`SELECT status,stop_final_status,stop_reason FROM executor_run_starts
		WHERE session_id=$2 AND epoch=$3 AND connector_id=$1 FOR UPDATE`,
		connectorID, sessionID, epoch).Scan(&status, &curFinal, &curReason)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutorRunStop{}, ErrExecutorRunNotFound
	}
	if err != nil {
		return ExecutorRunStop{}, err
	}
	switch status {
	case "authorized":
		// 未被领取：没有进程，直接收敛为 stopped，并告调用方无需等待 ack。
		if _, err = tx.Exec(`UPDATE executor_run_starts
			SET status='stopped',stop_final_status=$3,stop_reason=$4,ended_at=now()
			WHERE session_id=$1 AND epoch=$2`, sessionID, epoch, finalStatus, reason); err != nil {
			return ExecutorRunStop{}, err
		}
		return ExecutorRunStop{SessionID: sessionID, Epoch: epoch, FinalStatus: finalStatus, Reason: reason, Settled: true}, tx.Commit()
	case "claimed", "started":
		if _, err = tx.Exec(`UPDATE executor_run_starts
			SET status='stopping',stop_final_status=$3,stop_reason=$4
			WHERE session_id=$1 AND epoch=$2`, sessionID, epoch, finalStatus, reason); err != nil {
			return ExecutorRunStop{}, err
		}
		return ExecutorRunStop{SessionID: sessionID, Epoch: epoch, FinalStatus: finalStatus, Reason: reason}, tx.Commit()
	case "stopping":
		// 已有未确认的停止意图：复用第一条，平台侧只对应一个等待态。
		if strings.TrimSpace(curFinal) == "" {
			curFinal = "canceled"
		}
		return ExecutorRunStop{SessionID: sessionID, Epoch: epoch, FinalStatus: curFinal, Reason: curReason}, tx.Commit()
	default:
		// stopped/failed/revoked：已终态，没有可停的运行。
		if strings.TrimSpace(curFinal) == "" {
			curFinal = "canceled"
		}
		return ExecutorRunStop{SessionID: sessionID, Epoch: epoch, FinalStatus: curFinal, Reason: curReason, Settled: true}, tx.Commit()
	}
}

// PendingExecutorRunStop 返回尚未被确认的停止意图；没有则为 (nil, nil)。
func (d *DB) PendingExecutorRunStop(connectorID, sessionID, epoch int64) (*ExecutorRunStop, error) {
	var final, reason string
	err := d.QueryRow(`SELECT stop_final_status,stop_reason FROM executor_run_starts
		WHERE session_id=$2 AND epoch=$3 AND connector_id=$1 AND status='stopping'`,
		connectorID, sessionID, epoch).Scan(&final, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(final) == "" {
		final = "canceled"
	}
	return &ExecutorRunStop{SessionID: sessionID, Epoch: epoch, FinalStatus: final, Reason: reason}, nil
}

// AckExecutorRunStop 确认停止：status 只能是 stopped（正常停止）或 failed。
func (d *DB) AckExecutorRunStop(connectorID, sessionID, epoch int64, status, reason string) (bool, error) {
	if status != "stopped" && status != "failed" {
		return false, fmt.Errorf("%w: %s", ErrExecutorRunStartState, status)
	}
	res, err := d.Exec(`UPDATE executor_run_starts
		SET status=$4,
		    terminal_reason=CASE WHEN $5='' THEN terminal_reason ELSE $5 END,
		    ended_at=now()
		WHERE session_id=$1 AND epoch=$2 AND connector_id=$3 AND status='stopping'`,
		sessionID, epoch, connectorID, status, strings.TrimSpace(reason))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
