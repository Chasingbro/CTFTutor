package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// ErrAlreadySubmitted 表示同幂等键已有 submitted 行——必须 409，不新建。
var ErrAlreadySubmitted = errors.New("该 flag 已提交过")

func (d *DB) ActiveSubmissionByKey(key string) (PlatformSubmission, bool, error) {
	var s PlatformSubmission
	err := d.QueryRow(`SELECT id,state FROM platform_submissions
		WHERE idempotency_key=$1 AND state IN ('intent','approved','submitting','unknown')
		ORDER BY id DESC LIMIT 1`, key).Scan(&s.ID, &s.State)
	if errors.Is(err, sql.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

// IdempotentPropose 实现 propose 的幂等矩阵（spec §7.5.1）：
// active 同键 → 既有行；仅 rejected/canceled 存在 → 新行；submitted → ErrAlreadySubmitted。
func (d *DB) IdempotentPropose(s PlatformSubmission) (PlatformSubmission, bool, error) {
	if existing, found, err := d.ActiveSubmissionByKey(s.IdempotencyKey); err != nil {
		return existing, false, err
	} else if found {
		return existing, false, nil
	}
	var submittedID int64
	err := d.QueryRow(`SELECT id FROM platform_submissions WHERE idempotency_key=$1 AND state='submitted' LIMIT 1`,
		s.IdempotencyKey).Scan(&submittedID)
	if err == nil {
		return PlatformSubmission{}, false, ErrAlreadySubmitted
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return PlatformSubmission{}, false, err
	}
	id, err := d.InsertPlatformSubmission(s)
	if err != nil {
		// 并发撞 partial unique：重查既有行按幂等返回。
		if strings.Contains(err.Error(), "uq_platform_submissions_idem_active") || strings.Contains(err.Error(), "duplicate key") {
			if existing, found, e := d.ActiveSubmissionByKey(s.IdempotencyKey); e == nil && found {
				return existing, false, nil
			}
		}
		return PlatformSubmission{}, false, err
	}
	s.ID = id
	return s, true, nil
}

func (d *DB) ListSubmissionsForTask(taskID int64) ([]PlatformSubmission, error) {
	rows, err := d.Query(`SELECT id,task_id,platform_challenge_id,sub_flag_id,flag_hmac,flag_enc,state,source,
		COALESCE(requested_by,0),COALESCE(approved_by,0),idempotency_key,fail_count,retry_after_ms,last_error_code
		FROM platform_submissions WHERE task_id=$1 ORDER BY id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlatformSubmission{}
	for rows.Next() {
		var s PlatformSubmission
		if err := rows.Scan(&s.ID, &s.TaskID, &s.PlatformChallenge, &s.SubFlagID, &s.FlagHMAC, &s.FlagEnc,
			&s.State, &s.Source, &s.RequestedBy, &s.ApprovedBy, &s.IdempotencyKey, &s.FailCount,
			&s.RetryAfterMs, &s.LastErrorCode); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// MarkSubmitting 把 intent/approved 原子迁到 submitting；首审写 approved_by/at。
func (d *DB) MarkSubmitting(id int64, first bool, actor int64) error {
	res, err := d.Exec(`UPDATE platform_submissions SET
		state='submitting',
		approved_by = CASE WHEN $2 THEN NULLIF($3,0) ELSE approved_by END,
		approved_at = CASE WHEN $2 THEN now() ELSE approved_at END
		WHERE id=$1 AND state IN ('intent','approved')`, id, first, actor)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errStateConflict
	}
	return nil
}

var errStateConflict = errors.New("提交状态已变化，请刷新")

// ApplySubmitOutcome 写回平台调用结果（终态清 flag_enc）。
type SubmitOutcome struct {
	State                string
	PlatformSubmissionID string
	Attempt              int
	Accepted             bool
	IsSolved             bool
	ErrorCode            string
	RetryAfterMs         int
	IncrementFail        bool
	ResetFail            bool
}

func (d *DB) ApplySubmitOutcome(id int64, o SubmitOutcome) error {
	_, err := d.Exec(`UPDATE platform_submissions SET
		state=$2,
		platform_submission_id=CASE WHEN $3<>'' THEN $3 ELSE platform_submission_id END,
		attempt=CASE WHEN $4>0 THEN $4 ELSE attempt END,
		accepted=$5, is_solved=$6,
		last_error_code=$7,
		retry_after_ms=$8,
		fail_count=CASE WHEN $9 THEN fail_count+1 WHEN $10 THEN 0 ELSE fail_count END,
		flag_enc=CASE WHEN $2 IN ('submitted','rejected') THEN '' ELSE flag_enc END
		WHERE id=$1`,
		id, o.State, o.PlatformSubmissionID, o.Attempt, o.Accepted, o.IsSolved,
		o.ErrorCode, o.RetryAfterMs, o.IncrementFail, o.ResetFail)
	return err
}

// CancelSubmission 只允许 intent/approved → canceled（reject）。
func (d *DB) CancelSubmission(id int64) error {
	res, err := d.Exec(`UPDATE platform_submissions SET state='canceled', flag_enc='' WHERE id=$1 AND state IN ('intent','approved')`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errStateConflict
	}
	return nil
}

// PlatformSubmissionFacts 返回某平台 checkpoint 所需的 facts：
// sub_flag_id → 最新提交状态，外加 suite mode（来自探针 spec）。
func (d *DB) PlatformSubmissionFacts(taskID int64, spec map[string]any) (map[string]string, string, error) {
	mode, _ := spec["mode"].(string)
	var pcID int64
	switch v := spec["platform_challenge_id"].(type) {
	case float64:
		pcID = int64(v)
	case int64:
		pcID = v
	case json.Number:
		pcID, _ = v.Int64()
	}
	states := map[string]string{}
	rows, err := d.Query(`SELECT DISTINCT ON (sub_flag_id) sub_flag_id, state
		FROM platform_submissions WHERE task_id=$1 AND platform_challenge_id=$2
		ORDER BY sub_flag_id, id DESC`, taskID, pcID)
	if err != nil {
		return nil, mode, err
	}
	defer rows.Close()
	for rows.Next() {
		var sf, st string
		if err := rows.Scan(&sf, &st); err != nil {
			return nil, mode, err
		}
		states[sf] = st
	}
	if mode == "single" {
		// single 探针用键 ""；若历史行带 sub_flag_id，取其中一条的最终状态。
		if _, ok := states[""]; !ok {
			for _, v := range states {
				states = map[string]string{"": v}
				break
			}
		}
	}
	return states, mode, rows.Err()
}
