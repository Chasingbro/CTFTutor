package db

import (
	"database/sql"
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
