package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// fencing 意图领取/回写（计划 2026-11-23 U2 / MCP Contract 身份与事务规则）。
//
// 领取/写入/续租在单事务内按 task 行→session 行→意图行 FOR UPDATE 加锁，校验
// 运行活跃、未停止、有效代次后才 CAS。operation_id 幂等经 collab_operations。
// 本文件消费 U1 冻结的 worker_assignments/collab_operations 表，不改 schema。

// ErrIntentNotOpen 表示意图当前不可领取（已被其他 slot 持有或已终态）。
var ErrIntentNotOpen = errors.New("intent not open for claim")

// ErrNoWork 表示本题当前没有 open 意图（队列暂空，不表示运行结束）。
var ErrNoWork = errors.New("no open intent available")

// ErrOperationConflict 表示同 operation_id 异正文（幂等冲突）。
var ErrOperationConflict = errors.New("operation_id conflict")

// ErrWorkerSlotInvalid 表示领取槽位超出运行声明的 worker_limit 并发上限。
var ErrWorkerSlotInvalid = errors.New("worker slot out of run worker_limit")

// ErrWorkerSlotBusy 表示该槽位已有活跃领取（同槽不得同时持多个活跃 assignment）。
var ErrWorkerSlotBusy = errors.New("worker slot already has an active assignment")

// ErrRunStopping 表示运行已请求停止，禁止新领取（停止屏障）。
var ErrRunStopping = errors.New("run stop requested, claim rejected")

// guardClaimSlot 在领取事务内（已持 session 行锁）建立停止屏障与同槽防御：
//   - 运行已请求停止（executor_run_starts stopping/stopped）→ 拒绝新领取，防 guest 收到
//     停止前再领 open 意图、或并发 claim 在收敛后重新产生 running assignment；
//   - 同 session/epoch/slot 已有活跃 assignment → 拒绝（一槽一活跃领取，兑现并发上限）。
//
// 查询错误（非无行）fail-closed 返回错误，不当作可领取。
func guardClaimSlot(tx *sql.Tx, sessionID, epoch int64, slot int) error {
	var runStatus string
	err := tx.QueryRow(`SELECT status FROM executor_run_starts WHERE session_id=$1 AND epoch=$2`, sessionID, epoch).Scan(&runStatus)
	if err == nil {
		if runStatus == "stopping" || runStatus == "stopped" {
			return ErrRunStopping
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var active int
	if err := tx.QueryRow(`SELECT count(*) FROM worker_assignments
		WHERE session_id=$1 AND epoch=$2 AND worker_slot=$3 AND state IN ('running','stopping')`,
		sessionID, epoch, slot).Scan(&active); err != nil {
		return err
	}
	if active > 0 {
		return ErrWorkerSlotBusy
	}
	return nil
}

// WorkerAssignment 镜像 worker_assignments 表。
type WorkerAssignment struct {
	ID         int64     `json:"id"`
	SessionID  int64     `json:"session_id"`
	Epoch      int64     `json:"epoch"`
	IntentID   int64     `json:"intent_id"`
	WorkerSlot int       `json:"worker_slot"`
	Generation int64     `json:"generation"`
	State      string    `json:"state"`
	Expiry     time.Time `json:"expiry"`
	ControlSeq int64     `json:"control_seq"`
	ControlAck int64     `json:"control_ack"`
}

// ClaimWorkRequest 是领取输入。slot 身份由能力推导，不由 LLM 自报。
type ClaimWorkRequest struct {
	SessionID   int64
	Epoch       int64
	IntentID    int64
	WorkerSlot  int
	OperationID string
	LeaseTTL    time.Duration
}

func claimRequestSHA(req ClaimWorkRequest) string {
	b, _ := json.Marshal(req)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ClaimWork 原子领取本题一个 open 意图：任务锁内串行化，同意图竞争只有一个赢家。
// 代次按 (session,epoch,intent) 既有最大代次 +1；停止确认后才可换代重派。
func (d *DB) ClaimWork(req ClaimWorkRequest) (*WorkerAssignment, error) {
	if req.LeaseTTL <= 0 {
		req.LeaseTTL = 30 * time.Second
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// session 行锁 + 活跃态/代次校验。
	var taskID sql.NullInt64
	var sessStatus string
	var leaseEpoch int64
	if err := tx.QueryRow(`SELECT task_id, status, lease_epoch FROM agent_sessions WHERE id=$1 FOR UPDATE`,
		req.SessionID).Scan(&taskID, &sessStatus, &leaseEpoch); err != nil {
		return nil, err
	}
	if sessStatus != "open" && sessStatus != "awaiting_reply" {
		return nil, ErrRunStopped
	}
	if leaseEpoch != req.Epoch || !taskID.Valid {
		return nil, ErrStaleAssignment
	}

	// task 行锁，取 exploration_id 作跨题守卫。
	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 FOR UPDATE`, taskID.Int64).Scan(&expID); err != nil {
		return nil, err
	}

	// 协作运行必须存在（否则不是统一解题运行）。
	var strategy string
	var workerLimit int
	if err := tx.QueryRow(`SELECT strategy, worker_limit FROM collaborative_runs WHERE session_id=$1`, req.SessionID).Scan(&strategy, &workerLimit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRunStopped
		}
		return nil, err
	}
	// worker_limit 服务端双保险：slot 须落在运行声明的并发上限内（guest 限槽之外的防御）。
	if workerLimit > 0 && (req.WorkerSlot < 0 || req.WorkerSlot >= workerLimit) {
		return nil, ErrWorkerSlotInvalid
	}

	// operation_id 幂等：同 ID 同正文返回原结果，异正文冲突。须先于停止/同槽 guard，
	// 否则成功领取后的同 operation_id 重放会被自身活跃 assignment 误拒。
	reqSHA := claimRequestSHA(req)
	if req.OperationID != "" {
		var prevSHA string
		var prevResult []byte
		err := tx.QueryRow(`SELECT request_sha256, result FROM collab_operations
			WHERE session_id=$1 AND epoch=$2 AND tool='claim_intent' AND operation_id=$3`,
			req.SessionID, req.Epoch, req.OperationID).Scan(&prevSHA, &prevResult)
		if err == nil {
			if prevSHA != reqSHA {
				return nil, ErrOperationConflict
			}
			var a WorkerAssignment
			if err := json.Unmarshal(prevResult, &a); err != nil {
				return nil, err
			}
			return &a, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if err := guardClaimSlot(tx, req.SessionID, req.Epoch, req.WorkerSlot); err != nil {
		return nil, err
	}

	// 意图行锁 + 跨题守卫 + 状态校验。
	var intentState string
	var intentExp int64
	if err := tx.QueryRow(`SELECT state, exploration_id FROM exploration_nodes
		WHERE id=$1 AND kind='intent' FOR UPDATE`, req.IntentID).Scan(&intentState, &intentExp); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrIntentNotOpen
		}
		return nil, err
	}
	if intentExp != expID {
		return nil, ErrIntentNotOpen // 跨题意图不可领取
	}
	if intentState != "open" {
		return nil, ErrIntentNotOpen
	}

	var gen int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(generation),0)+1 FROM worker_assignments
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3`, req.SessionID, req.Epoch, req.IntentID).Scan(&gen); err != nil {
		return nil, err
	}

	owner := fmt.Sprintf("w%d", req.WorkerSlot)
	res, err := tx.Exec(`UPDATE exploration_nodes SET state='running', owner=$1, content_version=content_version+1
		WHERE id=$2 AND kind='intent' AND state='open'`, owner, req.IntentID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrIntentNotOpen
	}

	a := WorkerAssignment{
		SessionID: req.SessionID, Epoch: req.Epoch, IntentID: req.IntentID,
		WorkerSlot: req.WorkerSlot, Generation: gen, State: "running",
	}
	if err := tx.QueryRow(`INSERT INTO worker_assignments
		(session_id, epoch, intent_id, worker_slot, generation, state, expiry)
		VALUES ($1,$2,$3,$4,$5,'running',now()+make_interval(secs => $6))
		RETURNING id, expiry`, req.SessionID, req.Epoch, req.IntentID, req.WorkerSlot, gen,
		int(req.LeaseTTL.Seconds())).Scan(&a.ID, &a.Expiry); err != nil {
		return nil, err
	}

	if req.OperationID != "" {
		result, _ := json.Marshal(a)
		if _, err := tx.Exec(`INSERT INTO collab_operations(session_id, epoch, tool, operation_id, request_sha256, result)
			VALUES ($1,$2,'claim_intent',$3,$4,$5)`, req.SessionID, req.Epoch, req.OperationID, reqSHA, result); err != nil {
			return nil, err
		}
	}
	return &a, tx.Commit()
}

// ClaimAnyWork 领取本题任一 open 意图（intent_id=0 语义）：事务内按优先级选一个
// open 意图 FOR UPDATE SKIP LOCKED 后 CAS 领取。队列暂空返回 ErrNoWork（不表示结束）。
func (d *DB) ClaimAnyWork(req ClaimWorkRequest) (*WorkerAssignment, error) {
	if req.LeaseTTL <= 0 {
		req.LeaseTTL = 30 * time.Second
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var taskID sql.NullInt64
	var sessStatus string
	var leaseEpoch int64
	if err := tx.QueryRow(`SELECT task_id, status, lease_epoch FROM agent_sessions WHERE id=$1 FOR UPDATE`,
		req.SessionID).Scan(&taskID, &sessStatus, &leaseEpoch); err != nil {
		return nil, err
	}
	if sessStatus != "open" && sessStatus != "awaiting_reply" {
		return nil, ErrRunStopped
	}
	if leaseEpoch != req.Epoch || !taskID.Valid {
		return nil, ErrStaleAssignment
	}
	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 FOR UPDATE`, taskID.Int64).Scan(&expID); err != nil {
		return nil, err
	}
	var strategy string
	var workerLimit int
	if err := tx.QueryRow(`SELECT strategy, worker_limit FROM collaborative_runs WHERE session_id=$1`, req.SessionID).Scan(&strategy, &workerLimit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRunStopped
		}
		return nil, err
	}
	if workerLimit > 0 && (req.WorkerSlot < 0 || req.WorkerSlot >= workerLimit) {
		return nil, ErrWorkerSlotInvalid
	}

	reqSHA := claimRequestSHA(req)
	if req.OperationID != "" {
		var prevSHA string
		var prevResult []byte
		err := tx.QueryRow(`SELECT request_sha256, result FROM collab_operations
			WHERE session_id=$1 AND epoch=$2 AND tool='claim_intent' AND operation_id=$3`,
			req.SessionID, req.Epoch, req.OperationID).Scan(&prevSHA, &prevResult)
		if err == nil {
			if prevSHA != reqSHA {
				return nil, ErrOperationConflict
			}
			var a WorkerAssignment
			if err := json.Unmarshal(prevResult, &a); err != nil {
				return nil, err
			}
			return &a, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if err := guardClaimSlot(tx, req.SessionID, req.Epoch, req.WorkerSlot); err != nil {
		return nil, err
	}

	// 选一个 open 意图（跳过已被其他事务锁定的）。
	var intentID int64
	err = tx.QueryRow(`SELECT id FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='intent' AND state='open'
		ORDER BY priority DESC, id LIMIT 1 FOR UPDATE SKIP LOCKED`, expID).Scan(&intentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoWork
		}
		return nil, err
	}

	var gen int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(generation),0)+1 FROM worker_assignments
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3`, req.SessionID, req.Epoch, intentID).Scan(&gen); err != nil {
		return nil, err
	}
	owner := fmt.Sprintf("w%d", req.WorkerSlot)
	res, err := tx.Exec(`UPDATE exploration_nodes SET state='running', owner=$1, content_version=content_version+1
		WHERE id=$2 AND kind='intent' AND state='open'`, owner, intentID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrIntentNotOpen
	}
	a := WorkerAssignment{SessionID: req.SessionID, Epoch: req.Epoch, IntentID: intentID,
		WorkerSlot: req.WorkerSlot, Generation: gen, State: "running"}
	if err := tx.QueryRow(`INSERT INTO worker_assignments
		(session_id, epoch, intent_id, worker_slot, generation, state, expiry)
		VALUES ($1,$2,$3,$4,$5,'running',now()+make_interval(secs => $6))
		RETURNING id, expiry`, req.SessionID, req.Epoch, intentID, req.WorkerSlot, gen,
		int(req.LeaseTTL.Seconds())).Scan(&a.ID, &a.Expiry); err != nil {
		return nil, err
	}
	if req.OperationID != "" {
		result, _ := json.Marshal(a)
		if _, err := tx.Exec(`INSERT INTO collab_operations(session_id, epoch, tool, operation_id, request_sha256, result)
			VALUES ($1,$2,'claim_intent',$3,$4,$5)`, req.SessionID, req.Epoch, req.OperationID, reqSHA, result); err != nil {
			return nil, err
		}
	}
	return &a, tx.Commit()
}

// ValidateWork 只读校验领取有效（U4 中继鉴权消费）：session 活跃、代次匹配、
// 领取存在且未停止、未过期。
func (d *DB) ValidateWork(sessionID, epoch, intentID int64, slot int, generation int64) (*WorkerAssignment, error) {
	var a WorkerAssignment
	var expired bool
	err := d.QueryRow(`SELECT a.id, a.session_id, a.epoch, a.intent_id, a.worker_slot, a.generation, a.state, a.expiry, a.control_seq, a.control_ack,
		(a.expiry <= now()) AS expired
		FROM worker_assignments a JOIN agent_sessions s ON s.id=a.session_id
		WHERE a.session_id=$1 AND a.epoch=$2 AND a.intent_id=$3 AND a.worker_slot=$4 AND a.generation=$5
		  AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=$2`,
		sessionID, epoch, intentID, slot, generation).
		Scan(&a.ID, &a.SessionID, &a.Epoch, &a.IntentID, &a.WorkerSlot, &a.Generation, &a.State, &a.Expiry, &a.ControlSeq, &a.ControlAck, &expired)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrStaleAssignment
		}
		return nil, err
	}
	if a.State == "stopped" {
		return nil, ErrRunStopped
	}
	if expired || a.State != "running" {
		return nil, ErrStaleAssignment
	}
	return &a, nil
}

// RenewWork 续领取租约并回报控制序列。state=stopping 时调用方应停止该 slot。
// 领取已过期或代次失效返回 ErrStaleAssignment。
func (d *DB) RenewWork(sessionID, epoch, intentID int64, slot int, generation, ackSeq int64, ttl time.Duration) (*WorkerAssignment, error) {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	var a WorkerAssignment
	err := d.QueryRow(`UPDATE worker_assignments
		SET expiry=now()+make_interval(secs => $6), control_ack=$7
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5
		  AND state='running' AND expiry > now()
		  AND EXISTS(SELECT 1 FROM agent_sessions s WHERE s.id=worker_assignments.session_id
		    AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=worker_assignments.epoch)
		RETURNING id, session_id, epoch, intent_id, worker_slot, generation, state, expiry, control_seq, control_ack`,
		sessionID, epoch, intentID, slot, generation, int(ttl.Seconds()), ackSeq).
		Scan(&a.ID, &a.SessionID, &a.Epoch, &a.IntentID, &a.WorkerSlot, &a.Generation, &a.State, &a.Expiry, &a.ControlSeq, &a.ControlAck)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrStaleAssignment
		}
		return nil, err
	}
	return &a, nil
}

// SetWorkControl 下发 steer/stop 控制命令（U7 远程 kill/steer 消费），递增 control_seq。
// stop=true 把领取推进到 stopping（待停止确认）。
func (d *DB) SetWorkControl(sessionID, epoch, intentID int64, slot int, generation int64, stop bool) (int64, error) {
	var seq int64
	err := d.QueryRow(`UPDATE worker_assignments
		SET control_seq=control_seq+1, state=CASE WHEN $6 THEN 'stopping' ELSE state END
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5 AND state IN ('running','stopping')
		RETURNING control_seq`, sessionID, epoch, intentID, slot, generation, stop).Scan(&seq)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrStaleAssignment
		}
		return 0, err
	}
	return seq, nil
}

// SetWorkControlGuarded 在单一事务中先校验规划租约守卫 guard，再下发远程控制指令。
// 用于协作 planner 的 kill_work/steer_work，确保失租/退役的旧 planner 不能控制运行中的 slot。
func (d *DB) SetWorkControlGuarded(sessionID, epoch, intentID int64, stop bool, guard func(*sql.Tx) error) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if guard != nil {
		if err := guard(tx); err != nil {
			return 0, err
		}
	}
	var slot int
	var generation int64
	err = tx.QueryRow(`SELECT worker_slot, generation FROM worker_assignments
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND state='running' AND expiry > now()
		ORDER BY generation DESC LIMIT 1 FOR UPDATE`, sessionID, epoch, intentID).Scan(&slot, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, tx.Commit()
	}
	if err != nil {
		return 0, err
	}
	var seq int64
	if err := tx.QueryRow(`UPDATE worker_assignments
		SET control_seq=control_seq+1, state=CASE WHEN $6 THEN 'stopping' ELSE state END
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5 AND state IN ('running','stopping')
		RETURNING control_seq`, sessionID, epoch, intentID, slot, generation, stop).Scan(&seq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrStaleAssignment
		}
		return 0, err
	}
	return seq, tx.Commit()
}

// ConfirmSlotStop 确认 slot 已物理停止：stopping→stopped，并把意图 running→stopped。
// 只有确认后 planner 才可重开意图换代重派（过期不等于已停止）。
func (d *DB) ConfirmSlotStop(sessionID, epoch, intentID int64, slot int, generation int64) (bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE worker_assignments SET state='stopped'
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5 AND state='stopping'`,
		sessionID, epoch, intentID, slot, generation)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes SET state='stopped', content_version=content_version+1, completed_at=now()
		WHERE id=$1 AND kind='intent' AND state='running'`, intentID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// CompleteWork 完成意图：CAS running→终态（done/blocked/exhausted），领取置 stopped，
// summary 落库。operation_id 幂等（同 ID 同正文返回原结果，异正文冲突）。
// 代次失效/过期或意图非 running 返回 false（迟到完成不改终态）。
func (d *DB) CompleteWork(sessionID, epoch, intentID int64, slot int, generation int64, finalState, operationID, summary string) (bool, error) {
	if finalState != "done" && finalState != "blocked" && finalState != "exhausted" {
		return false, fmt.Errorf("非法完成态 %q", finalState)
	}
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	// 先锁领取行（即使已 stopped 也锁）串行化并发完成/重放，使幂等判断原子。
	var st string
	var valid bool
	err = tx.QueryRow(`SELECT a.state, (a.expiry > now() AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=$2)
		FROM worker_assignments a JOIN agent_sessions s ON s.id=a.session_id
		WHERE a.session_id=$1 AND a.epoch=$2 AND a.intent_id=$3 AND a.worker_slot=$4 AND a.generation=$5
		FOR UPDATE OF a`, sessionID, epoch, intentID, slot, generation).Scan(&st, &valid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}

	reqSHA := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%d|%s|%s", intentID, generation, slot, finalState, summary)))
	shaHex := hex.EncodeToString(reqSHA[:])
	if operationID != "" {
		var prevSHA string
		var prevResult []byte
		err := tx.QueryRow(`SELECT request_sha256, result FROM collab_operations
			WHERE session_id=$1 AND epoch=$2 AND tool='complete_intent' AND operation_id=$3`,
			sessionID, epoch, operationID).Scan(&prevSHA, &prevResult)
		if err == nil {
			if prevSHA != shaHex {
				return false, ErrOperationConflict
			}
			var out struct {
				Completed bool `json:"completed"`
			}
			_ = json.Unmarshal(prevResult, &out)
			return out.Completed, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}

	// 领取必须仍是该代次 running 且未过期，session 活跃。
	if st != "running" || !valid {
		return false, nil
	}
	res, err := tx.Exec(`UPDATE exploration_nodes SET state=$1, content_version=content_version+1, completed_at=now(),
		payload=jsonb_set(payload,'{summary}',to_jsonb($3::text))
		WHERE id=$2 AND kind='intent' AND state='running'`, finalState, intentID, summary)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE worker_assignments SET state='stopped'
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5`,
		sessionID, epoch, intentID, slot, generation); err != nil {
		return false, err
	}
	if operationID != "" {
		result, _ := json.Marshal(map[string]any{"completed": true})
		if _, err := tx.Exec(`INSERT INTO collab_operations(session_id, epoch, tool, operation_id, request_sha256, result)
			VALUES ($1,$2,'complete_intent',$3,$4,$5)`, sessionID, epoch, operationID, shaHex, result); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// SteerNote 把 planner 的转向提示写成锚定意图的 fact（guest 经 work context 读取，
// 在下一工具边界注入）。不改变意图状态。
func (d *DB) SteerNote(sessionID, epoch, intentID int64, msg string) (int64, error) {
	return d.SteerNoteAndControlGuarded(sessionID, epoch, intentID, msg, nil)
}

// SteerNoteAndControlGuarded 在单一事务中校验规划租约守卫（若提供）、定位活跃领取、
// 写入锚定意图的 steer fact 并 bump control_seq。任一前置条件不满足时原子拒绝或幂等跳过。
func (d *DB) SteerNoteAndControlGuarded(sessionID, epoch, intentID int64, msg string, guard func(*sql.Tx) error) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if guard != nil {
		if err := guard(tx); err != nil {
			return 0, err
		}
	}
	if guard != nil {
		var slot int
		var generation int64
		err = tx.QueryRow(`SELECT worker_slot, generation FROM worker_assignments
			WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND state='running' AND expiry > now()
			ORDER BY generation DESC LIMIT 1 FOR UPDATE`, sessionID, epoch, intentID).Scan(&slot, &generation)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, tx.Commit()
		}
		if err != nil {
			return 0, err
		}
		var expID int64
		if err := tx.QueryRow(`SELECT exploration_id FROM exploration_nodes WHERE id=$1 AND kind='intent'`, intentID).Scan(&expID); err != nil {
			return 0, err
		}
		payload, _ := json.Marshal(map[string]any{"summary": msg, "steer": true})
		var factID int64
		if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
			VALUES ($1,'fact',$2,0,'confirmed','planner') RETURNING id`, expID, string(payload)).Scan(&factID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
			VALUES ($1,$2,'yields',$3) ON CONFLICT DO NOTHING`, expID, intentID, factID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE worker_assignments SET control_seq=control_seq+1
			WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND worker_slot=$4 AND generation=$5 AND state IN ('running','stopping')`,
			sessionID, epoch, intentID, slot, generation); err != nil {
			return 0, err
		}
		return factID, tx.Commit()
	}
	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM exploration_nodes WHERE id=$1 AND kind='intent'`, intentID).Scan(&expID); err != nil {
		return 0, err
	}
	payload, _ := json.Marshal(map[string]any{"summary": msg, "steer": true})
	var factID int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
		VALUES ($1,'fact',$2,0,'confirmed','planner') RETURNING id`, expID, string(payload)).Scan(&factID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
		VALUES ($1,$2,'yields',$3) ON CONFLICT DO NOTHING`, expID, intentID, factID); err != nil {
		return 0, err
	}
	return factID, tx.Commit()
}

// ActiveAssignmentForIntent 返回本题该意图当前 running 且未过期的领取（远程 kill/steer
// 定位 slot/generation 用）；无活跃领取返回 sql.ErrNoRows。
func (d *DB) ActiveAssignmentForIntent(sessionID, epoch, intentID int64) (*WorkerAssignment, error) {
	var a WorkerAssignment
	err := d.QueryRow(`SELECT id, session_id, epoch, intent_id, worker_slot, generation, state, expiry, control_seq, control_ack
		FROM worker_assignments
		WHERE session_id=$1 AND epoch=$2 AND intent_id=$3 AND state='running' AND expiry > now()
		ORDER BY generation DESC LIMIT 1`, sessionID, epoch, intentID).
		Scan(&a.ID, &a.SessionID, &a.Epoch, &a.IntentID, &a.WorkerSlot, &a.Generation, &a.State, &a.Expiry, &a.ControlSeq, &a.ControlAck)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// RecoverDeadEpoch 跨运行回收：关闭死代次遗留领取并把其 running 意图置回 open，
// 使新运行能正常领取（不走 ResetRunningIntents、不放宽 CAS）。
func (d *DB) RecoverDeadEpoch(sessionID, epoch int64) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`UPDATE worker_assignments SET state='stopped'
		WHERE session_id=$1 AND epoch=$2 AND state IN ('running','stopping') RETURNING intent_id`, sessionID, epoch)
	if err != nil {
		return 0, err
	}
	var intents []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		intents = append(intents, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var reopened int64
	for _, id := range intents {
		res, err := tx.Exec(`UPDATE exploration_nodes SET state='open', completed_at=NULL, blocked_reason=NULL, content_version=content_version+1
			WHERE id=$1 AND kind='intent' AND state='running'`, id)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		reopened += n
	}
	return reopened, tx.Commit()
}

// StopCollaborativeRun 是取消/运行停止的终态收敛（区别于 RecoverDeadEpoch 的重启重领）：
// 活跃 assignment（running/stopping）→stopped，对应 running intent→stopped（**不重开**），
// 保留已完成的 done/blocked/exhausted。事务内先锁 assignment 再锁 intent，与 CompleteWork
// 同锁序形成明确胜负：完成先提交则保留结果，取消先提交则迟到完成不改终态。
func (d *DB) StopCollaborativeRun(sessionID, epoch int64) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// session 行锁与 claim 串行化：claim 持 session 锁建 running assignment，本收敛持同锁
	// 后置 stopped。无论谁先提交，收敛后不得残留 running（claim 先提交则被收敛，收敛先提交
	// 则 claim guard 读 stopping 拒领）。
	if _, err := tx.Exec(`SELECT id FROM agent_sessions WHERE id=$1 FOR UPDATE`, sessionID); err != nil {
		return 0, err
	}
	rows, err := tx.Query(`UPDATE worker_assignments SET state='stopped'
		WHERE session_id=$1 AND epoch=$2 AND state IN ('running','stopping') RETURNING intent_id`, sessionID, epoch)
	if err != nil {
		return 0, err
	}
	var intents []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		intents = append(intents, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var stopped int64
	for _, id := range intents {
		res, err := tx.Exec(`UPDATE exploration_nodes SET state='stopped', completed_at=now(), content_version=content_version+1
			WHERE id=$1 AND kind='intent' AND state='running'`, id)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		stopped += n
	}
	return stopped, tx.Commit()
}