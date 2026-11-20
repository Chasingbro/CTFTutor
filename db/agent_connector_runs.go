package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Windows 本机运行的租约、启动授权领取与停止命令（计划 2026-11-20 U5 / KTD6）。
//
// 两条与平台本地运行不同的合同：
//   - Windows 运行的 execution_owner 是「连接器设备身份」（connector:<id>），
//     租约由设备心跳续租；平台重启不应按「本地进程是否存在」判断它的活性。
//   - 终态必须先在控制通道下发 cancel_run 并等设备 ack。未 ack 的停止命令
//     本身就是平台侧的「停止待确认」状态，ack 之后调用方才落终态。

const connectorExecutionOwnerPrefix = "connector:"

// ConnectorExecutionOwner 返回设备身份字符串；server 与 db 共用同一格式。
func ConnectorExecutionOwner(connectorID int64) string {
	return connectorExecutionOwnerPrefix + strconv.FormatInt(connectorID, 10)
}

// ParseConnectorExecutionOwner 识别 Windows 运行的 owner；其他 owner 返回 false。
func ParseConnectorExecutionOwner(owner string) (int64, bool) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(owner), connectorExecutionOwnerPrefix)
	if !ok || raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ConnectorRunSession 是一次 Windows 运行的归属视图：设备、连接、会话与租约。
// 设备端接口必须用它校验 session+epoch，不能只信请求体里的 session id。
type ConnectorRunSession struct {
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

func (d *DB) ConnectorRunSession(connectorID, sessionID int64) (*ConnectorRunSession, error) {
	var s ConnectorRunSession
	err := d.QueryRow(`SELECT s.id,s.lease_epoch,s.connection_id,s.task_id,s.title,s.status,s.runtime_kind,
			s.execution_owner,s.lease_expires_at
		FROM agent_sessions s JOIN agent_connections c ON c.id=s.connection_id
		WHERE s.id=$2 AND c.connector_id=$1`, connectorID, sessionID).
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

// ClaimAgentConnectorStart 原子领取一条 authorized 的启动授权。
// 同一设备并发领取只会有一个成功（行锁 + SKIP LOCKED）；没有可领取行返回 (nil, nil)。
// 会话已终态或 epoch 不匹配的授权不顺延，留在表里由运维对账。
func (d *DB) ClaimAgentConnectorStart(connectorID int64) (*AgentConnectorStart, error) {
	var id int64
	err := d.QueryRow(`UPDATE agent_connector_starts
		SET status='claimed', claimed_at=now()
		WHERE id = (
			SELECT st.id FROM agent_connector_starts st
			JOIN agent_sessions sess ON sess.id=st.session_id
			WHERE st.connector_id=$1 AND st.status='authorized'
			  AND sess.status IN ('open','awaiting_reply')
			  AND sess.lease_epoch=st.epoch
			ORDER BY st.id
			LIMIT 1
			FOR UPDATE OF st SKIP LOCKED
		)
		RETURNING id`, connectorID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scanAgentConnectorStart(d.QueryRow(`SELECT `+agentConnectorStartCols+`
		FROM agent_connector_starts WHERE id=$1`, id))
}

// MarkAgentConnectorStart 推进启动记录状态；terminal_reason 只写非空值。
func (d *DB) MarkAgentConnectorStart(sessionID, epoch int64, status, reason string) (bool, error) {
	switch status {
	case "claimed", "started", "stopped", "revoked", "failed":
	default:
		return false, fmt.Errorf("未知启动状态: %s", status)
	}
	res, err := d.Exec(`UPDATE agent_connector_starts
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

// RenewConnectorAgentLeases 是「设备心跳续租」：把该设备名下所有在跑的 Windows
// 会话租约推后。只认 execution_owner=connector:<id> 的行，不会顺延平台本地运行。
func (d *DB) RenewConnectorAgentLeases(connectorID int64, ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		ttl = DefaultAgentLeaseTTL
	}
	res, err := d.Exec(`UPDATE agent_sessions sess SET lease_expires_at=now()+make_interval(secs => $3)
		FROM agent_connections c
		WHERE c.id=sess.connection_id AND c.connector_id=$1
		  AND sess.kind='cli' AND sess.status IN ('open','awaiting_reply')
		  AND sess.execution_owner=$2`, connectorID, ConnectorExecutionOwner(connectorID), int(ttl.Seconds()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ConnectorRunStop 是一条已下发的停止命令及其平台侧终态。
type ConnectorRunStop struct {
	CommandID   int64
	SessionID   int64
	Epoch       int64
	FinalStatus string
	Reason      string
}

type connectorStopPayload struct {
	SessionID   int64  `json:"session_id"`
	Epoch       int64  `json:"epoch"`
	FinalStatus string `json:"final_status"`
	Reason      string `json:"reason,omitempty"`
}

// RequestConnectorRunStop 下发停止命令（cancel_run）。已有一条未 ack 的同类命令时
// 直接返回它，不重复入队——平台侧「停止待确认」只对应一条命令。
func (d *DB) RequestConnectorRunStop(connectorID, ownerID, sessionID, epoch int64, finalStatus, reason string) (ConnectorRunStop, bool, error) {
	if _, ok := ParseConnectorExecutionOwner(ConnectorExecutionOwner(connectorID)); !ok || connectorID <= 0 {
		return ConnectorRunStop{}, false, errors.New("连接器 id 无效")
	}
	finalStatus = strings.TrimSpace(finalStatus)
	switch finalStatus {
	case "canceled", "done", "failed":
	default:
		return ConnectorRunStop{}, false, fmt.Errorf("未知停止终态: %q", finalStatus)
	}
	reason = strings.TrimSpace(reason)
	if existing, err := d.PendingConnectorRunStop(connectorID, sessionID, epoch); err != nil {
		return ConnectorRunStop{}, false, err
	} else if existing != nil {
		return *existing, false, nil
	}
	payload, err := json.Marshal(connectorStopPayload{
		SessionID: sessionID, Epoch: epoch, FinalStatus: finalStatus, Reason: reason,
	})
	if err != nil {
		return ConnectorRunStop{}, false, err
	}
	cmd, err := d.EnqueueAgentConnectorCommand(connectorID, ownerID, "cancel_run", string(payload))
	if err != nil {
		return ConnectorRunStop{}, false, err
	}
	return ConnectorRunStop{CommandID: cmd.ID, SessionID: sessionID, Epoch: epoch,
		FinalStatus: finalStatus, Reason: reason}, true, nil
}

// PendingConnectorRunStop 返回该运行尚未 ack 的停止命令；没有则为 (nil, nil)。
func (d *DB) PendingConnectorRunStop(connectorID, sessionID, epoch int64) (*ConnectorRunStop, error) {
	var out ConnectorRunStop
	var raw []byte
	err := d.QueryRow(`SELECT id,payload FROM agent_connector_commands
		WHERE connector_id=$1 AND kind='cancel_run' AND status<>'acked'
		  AND (payload->>'session_id')::bigint=$2 AND (payload->>'epoch')::bigint=$3
		ORDER BY id DESC LIMIT 1`, connectorID, sessionID, epoch).Scan(&out.CommandID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.SessionID, out.Epoch = sessionID, epoch
	var p connectorStopPayload
	if json.Unmarshal(raw, &p) == nil {
		out.FinalStatus = strings.TrimSpace(p.FinalStatus)
		out.Reason = strings.TrimSpace(p.Reason)
	}
	if out.FinalStatus == "" {
		out.FinalStatus = "canceled"
	}
	return &out, nil
}

// AckConnectorRunStop 确认该运行的停止命令；返回被确认的命令数。
func (d *DB) AckConnectorRunStop(connectorID, sessionID, epoch int64) (int64, error) {
	res, err := d.Exec(`UPDATE agent_connector_commands SET status='acked', acked_at=now()
		WHERE connector_id=$1 AND kind='cancel_run' AND status<>'acked'
		  AND (payload->>'session_id')::bigint=$2 AND (payload->>'epoch')::bigint=$3`,
		connectorID, sessionID, epoch)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CreateConnectorAgentConnection 建 Windows 连接：bypass_perms 默认 false，
// 只有连接创建者显式确认（confirmBypass=true）时才按 true 落库。存量本地连接的
// 默认 true 不受影响，仍由 CreateAgentConnection 的旧语义决定。
func (d *DB) CreateConnectorAgentConnection(u AgentConnUpsert, confirmBypass bool) (int64, error) {
	bypass := false
	if confirmBypass {
		bypass = true
	}
	u.BypassPerms = &bypass
	return d.CreateAgentConnection(u)
}
