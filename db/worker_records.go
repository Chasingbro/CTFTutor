package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// 协作事实回写（计划 2026-11-23 U2 / record_fact）。
// 事务内校验领取代次 + operation_id 幂等，再写 fact 节点与 intent→fact 血缘边。
// 不做跨 worker 内容去重/节点复用（本轮 Considered and not built）。

// RecordFactRequest 是事实回写输入。
type RecordFactRequest struct {
	SessionID   int64
	Epoch       int64
	IntentID    int64
	WorkerSlot  int
	Generation  int64
	OperationID string
	Fact        map[string]any
}

// RecordFact 幂等写入一个 fact 节点并挂到当前意图。返回 fact 节点 id。
// 领取失效（代次/停止）拒绝；同 operation_id 同正文返回原结果，异正文冲突。
func (d *DB) RecordFact(req RecordFactRequest) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// 领取必须仍是该代次 running，且 session 活跃；取意图 exploration_id 作跨题守卫。
	var expID int64
	err = tx.QueryRow(`SELECT n.exploration_id FROM worker_assignments a
		JOIN agent_sessions s ON s.id=a.session_id
		JOIN exploration_nodes n ON n.id=a.intent_id
		WHERE a.session_id=$1 AND a.epoch=$2 AND a.intent_id=$3 AND a.worker_slot=$4 AND a.generation=$5
		  AND a.state='running' AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=$2`,
		req.SessionID, req.Epoch, req.IntentID, req.WorkerSlot, req.Generation).Scan(&expID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrStaleAssignment
		}
		return 0, err
	}

	body, _ := json.Marshal(req.Fact)
	reqSHA := sha256.Sum256(append(body, []byte(req.OperationID)...))
	shaHex := hex.EncodeToString(reqSHA[:])
	if req.OperationID != "" {
		var prevSHA string
		var prevResult []byte
		err := tx.QueryRow(`SELECT request_sha256, result FROM collab_operations
			WHERE session_id=$1 AND epoch=$2 AND tool='record_fact' AND operation_id=$3`,
			req.SessionID, req.Epoch, req.OperationID).Scan(&prevSHA, &prevResult)
		if err == nil {
			if prevSHA != shaHex {
				return 0, ErrOperationConflict
			}
			var id int64
			if err := json.Unmarshal(prevResult, &id); err != nil {
				return 0, err
			}
			return id, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}

	var factID int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
		VALUES ($1,'fact',$2,0,'confirmed','worker') RETURNING id`, expID, string(body)).Scan(&factID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
		VALUES ($1,$2,'yields',$3) ON CONFLICT DO NOTHING`, expID, req.IntentID, factID); err != nil {
		return 0, err
	}

	if req.OperationID != "" {
		result, _ := json.Marshal(factID)
		if _, err := tx.Exec(`INSERT INTO collab_operations(session_id, epoch, tool, operation_id, request_sha256, result)
			VALUES ($1,$2,'record_fact',$3,$4,$5)`, req.SessionID, req.Epoch, req.OperationID, shaHex, result); err != nil {
			return 0, err
		}
	}
	return factID, tx.Commit()
}