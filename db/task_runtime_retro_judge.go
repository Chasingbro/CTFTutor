package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// 异步 LLM Judge 复盘（P3）。只描述「对一份不可变快照的 AI 复盘」：
// 不改写 evidence / recommendations，提案是否落盘由 judge_decisions 记录的人工
// 决策决定。计划：docs/plans/2026-12-14-retro-judge-skills-regression.md。

const (
	RuntimeRetroJudgeNone    = "none"
	RuntimeRetroJudgeQueued  = "queued"
	RuntimeRetroJudgeRunning = "running"
	RuntimeRetroJudgeDone    = "done"
	RuntimeRetroJudgeFailed  = "failed"
)

// RuntimeRetroJudge 是报告上的 Judge 状态与结果（只读视图）。
// Payload / Decisions 是原始 JSONB；空对象表示尚无内容。
type RuntimeRetroJudge struct {
	ReportID  int64
	TaskID    int64
	Status    string
	Error     string
	Payload   json.RawMessage
	Decisions json.RawMessage
	UpdatedAt *time.Time
}

// runtimeRetroJudgeScope 是 Judge 侧唯一的归属口径，与 GetTaskRuntimeRetro 一致：
// 报告属于 viewer、任务未删除、任务归属没有换人。越权与不存在都表现为「查不到行」。
const runtimeRetroJudgeScope = `
FROM task_runtime_retro_reports r
JOIN tasks t ON t.id = r.task_id
WHERE r.id = $1 AND r.owner_id = $2
  AND t.deleted_at IS NULL
  AND COALESCE(NULLIF(t.owner_id,0),1) = $2`

// ClaimRuntimeRetroJudge 把报告的 Judge 置为 queued；已在 queued/running 时不重复
// 认领（避免两个 goroutine 同时跑同一份复盘）。返回 (claimed, notFound, err)：
// notFound 覆盖越权、不存在、任务已删与任务换归属，调用方一律回 404。
func (d *DB) ClaimRuntimeRetroJudge(ctx context.Context, reportID, viewerID int64) (bool, bool, error) {
	var id int64
	err := d.QueryRowContext(ctx, `
UPDATE task_runtime_retro_reports r
SET judge_status = 'queued', judge_error = '', judge_updated_at = now()
FROM tasks t
WHERE r.id = $1 AND r.owner_id = $2
  AND t.id = r.task_id AND t.deleted_at IS NULL
  AND COALESCE(NULLIF(t.owner_id,0),1) = $2
  AND r.judge_status NOT IN ('queued','running')
RETURNING r.id`, reportID, viewerID).Scan(&id)
	if err == nil {
		return true, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	// 没更新到：要么查不到（越权/不存在），要么已经在跑。用同口径再读一次区分。
	var status string
	qerr := d.QueryRowContext(ctx, `SELECT r.judge_status `+runtimeRetroJudgeScope, reportID, viewerID).Scan(&status)
	if errors.Is(qerr, sql.ErrNoRows) {
		return false, true, nil
	}
	if qerr != nil {
		return false, false, qerr
	}
	return false, false, nil
}

// SetRuntimeRetroJudgeRunning 把 queued 推进到 running（后台 goroutine 认领后调用）。
func (d *DB) SetRuntimeRetroJudgeRunning(ctx context.Context, reportID int64) error {
	_, err := d.ExecContext(ctx, `
UPDATE task_runtime_retro_reports SET judge_status='running', judge_updated_at=now()
WHERE id=$1 AND judge_status='queued'`, reportID)
	return err
}

// FinishRuntimeRetroJudge 落一份结构化结果并置 done。payload 必须是已校验的 JSON。
func (d *DB) FinishRuntimeRetroJudge(ctx context.Context, reportID int64, payload json.RawMessage) error {
	_, err := d.ExecContext(ctx, `
UPDATE task_runtime_retro_reports
SET judge_status='done', judge_error='', judge_payload=$2::jsonb, judge_updated_at=now()
WHERE id=$1`, reportID, string(payload))
	return err
}

// FailRuntimeRetroJudge 记录失败原因并置 failed；错误信息按 rune 截断，避免把
// 整段模型原文或栈写进一行。
func (d *DB) FailRuntimeRetroJudge(ctx context.Context, reportID int64, msg string) error {
	const maxRunes = 500
	r := []rune(msg)
	if len(r) > maxRunes {
		msg = string(r[:maxRunes]) + "…"
	}
	_, err := d.ExecContext(ctx, `
UPDATE task_runtime_retro_reports
SET judge_status='failed', judge_error=$2, judge_updated_at=now()
WHERE id=$1`, reportID, msg)
	return err
}

// GetRuntimeRetroJudge 读回 Judge 状态与结果；越权/不存在/任务已删返回 (nil, nil)。
func (d *DB) GetRuntimeRetroJudge(ctx context.Context, reportID, viewerID int64) (*RuntimeRetroJudge, error) {
	var (
		out                   RuntimeRetroJudge
		payload, decisions    []byte
		updatedAt             sql.NullTime
	)
	err := d.QueryRowContext(ctx, `
SELECT r.id, r.task_id, r.judge_status, r.judge_error, r.judge_payload, r.judge_decisions, r.judge_updated_at `+
		runtimeRetroJudgeScope, reportID, viewerID).Scan(
		&out.ReportID, &out.TaskID, &out.Status, &out.Error, &payload, &decisions, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.Payload = json.RawMessage(payload)
	out.Decisions = json.RawMessage(decisions)
	if updatedAt.Valid {
		t := updatedAt.Time
		out.UpdatedAt = &t
	}
	return &out, nil
}

// RecordRuntimeRetroJudgeDecision 记一条提案的人工决策（adopted / ignored）。
// 条件更新保证同一条提案只会被决策一次：已有该 pid 时返回 (false, false, nil)，
// 报告越权/不存在返回 (false, true, nil)。调用方据此回 409 / 404。
func (d *DB) RecordRuntimeRetroJudgeDecision(ctx context.Context, reportID, viewerID int64, pid string, decision json.RawMessage) (bool, bool, error) {
	var id int64
	err := d.QueryRowContext(ctx, `
UPDATE task_runtime_retro_reports r
SET judge_decisions = jsonb_set(COALESCE(r.judge_decisions,'{}'::jsonb), ARRAY[$3], $4::jsonb, true),
    judge_updated_at = now()
FROM tasks t
WHERE r.id = $1 AND r.owner_id = $2
  AND t.id = r.task_id AND t.deleted_at IS NULL
  AND COALESCE(NULLIF(t.owner_id,0),1) = $2
  AND NOT (COALESCE(r.judge_decisions,'{}'::jsonb) ? $3)
RETURNING r.id`, reportID, viewerID, pid, string(decision)).Scan(&id)
	if err == nil {
		return true, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	var decided bool
	qerr := d.QueryRowContext(ctx,
		`SELECT (COALESCE(r.judge_decisions,'{}'::jsonb) ? $3) `+runtimeRetroJudgeScope,
		reportID, viewerID, pid).Scan(&decided)
	if errors.Is(qerr, sql.ErrNoRows) {
		return false, true, nil
	}
	if qerr != nil {
		return false, false, qerr
	}
	return false, false, nil
}
