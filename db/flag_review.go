package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// 候选 flag 人工平台验证账本（schema.sql §S）。
//
// 设计要点：
//   - 候选值只以 server 侧 platformBox 的密文（flag_enc）落库，本包不接触明文；
//     flag_hmac 只用于去重，同一候选在同一题只登记一次。
//   - 同一题同一时刻只允许一个 pending（部分唯一索引），人一次只验一个。
//   - 结论只从 pending 迁移一次（CAS）；重复提交返回未变更而不是覆盖。
//   - accepted 与 done、审计在同一事务里提交；rejected 在同一事务里清掉旧
//     verified flag 与 flag checkpoint 的完成事实，但不改写探针历史。

const (
	FlagReviewPending  = "pending"
	FlagReviewAccepted = "accepted"
	FlagReviewRejected = "rejected"

	FlagReviewSourceSubmitFlag      = "submit_flag"
	FlagReviewSourceManualProbe     = "manual_probe"
	FlagReviewSourceDispatch        = "agenthub_dispatch"
	FlagReviewSourceWorkerFinding   = "worker_finding"
	FlagReviewSourceActivityCapture = "activity_capture"
)

// maxFlagReviewFeedbackBytes 限制人工反馈正文，避免异常请求把审计表撑爆。
const maxFlagReviewFeedbackBytes = 8 << 10

var (
	// ErrFlagReviewPending 表示该题已有待人工验证的候选，新候选必须等结论。
	ErrFlagReviewPending = errors.New("该任务已有待人工验证的候选 flag")
	// ErrFlagReviewNotFound 表示复核记录不存在或不属于该任务。
	ErrFlagReviewNotFound = errors.New("候选 flag 验证记录不存在")
	// ErrFlagReviewInvalid 表示入参不合法（状态、来源、密文或操作者）。
	ErrFlagReviewInvalid = errors.New("候选 flag 验证参数不合法")
)

// TaskFlagReview 是一行复核记录；FlagEnc 是密文，绝不参与 JSON 输出。
type TaskFlagReview struct {
	ID         int64
	TaskID     int64
	OwnerID    int64
	FlagHMAC   string
	FlagEnc    string
	Source     string
	ActivityID *int64
	State      string
	Feedback   string
	ReviewedBy *int64
	CreatedAt  time.Time
	ReviewedAt *time.Time
}

// FlagReviewCreate 是一次登记请求；调用方已完成加密与 HMAC。
type FlagReviewCreate struct {
	TaskID     int64
	OwnerID    int64
	FlagHMAC   string
	FlagEnc    string
	Source     string
	ActivityID *int64
}

// FlagReviewDecision 是一条人工结论。
type FlagReviewDecision struct {
	TaskID   int64
	ReviewID int64
	ActorID  int64
	Decision string
	Feedback string
}

// FlagReviewDecisionResult 报告结论落库结果；Changed=false 表示记录已结束，
// State 是当前真实状态（幂等重放与旧结果冲突都靠它区分）。
type FlagReviewDecisionResult struct {
	State    string
	Changed  bool
	TaskDone bool
}

func validFlagReviewSource(source string) bool {
	switch source {
	case FlagReviewSourceSubmitFlag, FlagReviewSourceManualProbe, FlagReviewSourceDispatch,
		FlagReviewSourceWorkerFinding, FlagReviewSourceActivityCapture:
		return true
	}
	return false
}

func validFlagReviewDecision(decision string) bool {
	return decision == FlagReviewAccepted || decision == FlagReviewRejected
}

const taskFlagReviewCols = `id, task_id, owner_id, flag_hmac, flag_enc, source, activity_id,
	state, feedback, reviewed_by, created_at, reviewed_at`

func scanTaskFlagReview(sc interface{ Scan(...any) error }) (*TaskFlagReview, error) {
	var r TaskFlagReview
	var activityID, reviewedBy sql.NullInt64
	var reviewedAt sql.NullTime
	if err := sc.Scan(&r.ID, &r.TaskID, &r.OwnerID, &r.FlagHMAC, &r.FlagEnc, &r.Source,
		&activityID, &r.State, &r.Feedback, &reviewedBy, &r.CreatedAt, &reviewedAt); err != nil {
		return nil, err
	}
	if activityID.Valid {
		v := activityID.Int64
		r.ActivityID = &v
	}
	if reviewedBy.Valid {
		v := reviewedBy.Int64
		r.ReviewedBy = &v
	}
	if reviewedAt.Valid {
		v := reviewedAt.Time
		r.ReviewedAt = &v
	}
	return &r, nil
}

// CreateTaskFlagReview 登记一个 pending 候选。同一候选（同 hmac）重复登记
// 返回已有行且 created=false；已有其他 pending 时返回 ErrFlagReviewPending。
func (d *DB) CreateTaskFlagReview(in FlagReviewCreate) (*TaskFlagReview, bool, error) {
	if in.TaskID <= 0 || in.OwnerID <= 0 || len(in.FlagHMAC) != 64 ||
		in.FlagEnc == "" || !validFlagReviewSource(in.Source) {
		return nil, false, ErrFlagReviewInvalid
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	row, err := scanTaskFlagReview(tx.QueryRow(`
INSERT INTO task_flag_reviews(task_id, owner_id, flag_hmac, flag_enc, source, activity_id)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (task_id, flag_hmac) DO NOTHING
RETURNING `+taskFlagReviewCols,
		in.TaskID, in.OwnerID, in.FlagHMAC, in.FlagEnc, in.Source, in.ActivityID))
	if errors.Is(err, sql.ErrNoRows) {
		existing, qerr := scanTaskFlagReview(tx.QueryRow(
			`SELECT `+taskFlagReviewCols+` FROM task_flag_reviews WHERE task_id=$1 AND flag_hmac=$2`,
			in.TaskID, in.FlagHMAC))
		if qerr != nil {
			return nil, false, qerr
		}
		return existing, false, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, false, ErrFlagReviewPending
		}
		return nil, false, err
	}
	detail, _ := json.Marshal(map[string]any{
		"source": in.Source, "activity_id": in.ActivityID, "state": FlagReviewPending,
	})
	if _, err := tx.Exec(`INSERT INTO task_flag_review_events(review_id, task_id, actor_id, event, detail)
		VALUES ($1,$2,$3,'registered',$4)`, row.ID, in.TaskID, in.OwnerID, string(detail)); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// PendingTaskFlagReview 返回该题唯一的 pending 候选；没有返回 nil。
func (d *DB) PendingTaskFlagReview(taskID int64) (*TaskFlagReview, error) {
	row, err := scanTaskFlagReview(d.QueryRow(
		`SELECT `+taskFlagReviewCols+` FROM task_flag_reviews WHERE task_id=$1 AND state='pending'`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// LatestTaskFlagReview 返回该题最新一条复核记录；没有返回 nil。
func (d *DB) LatestTaskFlagReview(taskID int64) (*TaskFlagReview, error) {
	row, err := scanTaskFlagReview(d.QueryRow(
		`SELECT `+taskFlagReviewCols+` FROM task_flag_reviews WHERE task_id=$1 ORDER BY id DESC LIMIT 1`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// ListTaskFlagReviews 返回该题全部复核记录，新记录在前。
func (d *DB) ListTaskFlagReviews(taskID int64) ([]TaskFlagReview, error) {
	rows, err := d.Query(`SELECT `+taskFlagReviewCols+` FROM task_flag_reviews
WHERE task_id=$1 ORDER BY id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskFlagReview{}
	for rows.Next() {
		row, err := scanTaskFlagReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	return out, rows.Err()
}

// TaskFlagReviewBlocksDone 报告该题最近一次结论是否禁止落 done：pending（等人）
// 与 rejected（人工已判未通过）都禁止，只有 accepted 或从未登记才放行。
func (d *DB) TaskFlagReviewBlocksDone(taskID int64) (bool, string, error) {
	var state string
	err := d.QueryRow(`SELECT state FROM task_flag_reviews WHERE task_id=$1 ORDER BY id DESC LIMIT 1`, taskID).
		Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return state != FlagReviewAccepted, state, nil
}

// DecideTaskFlagReview 以 pending→结论 的 CAS 提交人工结论。
//
// accepted：同一事务内把任务落 done（已终态则保留原状态）并写审计。
// rejected：同一事务内清掉 challenge_card.verified_flag 与本题 flag_match
// checkpoint 的完成事实，保留其他 checkpoint 证据与探针历史，并写审计。
// 非 pending 记录返回 Changed=false + 当前 State，由调用方区分幂等与 409。
// rejected 在真正迁移时必须带反馈说明（空白反馈返回 ErrFlagReviewInvalid）；
// 已结束记录的重放不做该校验。
func (d *DB) DecideTaskFlagReview(in FlagReviewDecision) (FlagReviewDecisionResult, error) {
	if in.TaskID <= 0 || in.ReviewID <= 0 || in.ActorID <= 0 || !validFlagReviewDecision(in.Decision) {
		return FlagReviewDecisionResult{}, ErrFlagReviewInvalid
	}
	if len(in.Feedback) > maxFlagReviewFeedbackBytes {
		return FlagReviewDecisionResult{}, fmt.Errorf("%w: feedback 过长", ErrFlagReviewInvalid)
	}
	tx, err := d.Begin()
	if err != nil {
		return FlagReviewDecisionResult{}, err
	}
	defer tx.Rollback()

	var id int64
	err = tx.QueryRow(`
UPDATE task_flag_reviews
   SET state=$4, feedback=$5, reviewed_by=$3, reviewed_at=now()
 WHERE id=$1 AND task_id=$2 AND state='pending'
 RETURNING id`, in.ReviewID, in.TaskID, in.ActorID, in.Decision, in.Feedback).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		var cur string
		qerr := tx.QueryRow(`SELECT state FROM task_flag_reviews WHERE id=$1 AND task_id=$2`,
			in.ReviewID, in.TaskID).Scan(&cur)
		if errors.Is(qerr, sql.ErrNoRows) {
			return FlagReviewDecisionResult{}, ErrFlagReviewNotFound
		}
		if qerr != nil {
			return FlagReviewDecisionResult{}, qerr
		}
		return FlagReviewDecisionResult{State: cur, Changed: false}, nil
	}
	if err != nil {
		return FlagReviewDecisionResult{}, err
	}

	// rejected 必须说明理由，否则 planner 无法据此重解。只在真正迁移时校验：
	// 已结束记录的重放仍按「未变更 + 当前状态」返回，不影响幂等与 409 判定。
	if in.Decision == FlagReviewRejected && strings.TrimSpace(in.Feedback) == "" {
		return FlagReviewDecisionResult{}, fmt.Errorf("%w: rejected 需要反馈说明", ErrFlagReviewInvalid)
	}

	detail, _ := json.Marshal(map[string]any{"decision": in.Decision})
	if _, err := tx.Exec(`INSERT INTO task_flag_review_events(review_id, task_id, actor_id, event, detail)
		VALUES ($1,$2,$3,$4,$5)`, in.ReviewID, in.TaskID, in.ActorID, in.Decision, string(detail)); err != nil {
		return FlagReviewDecisionResult{}, err
	}

	out := FlagReviewDecisionResult{State: in.Decision, Changed: true}
	switch in.Decision {
	case FlagReviewAccepted:
		res, err := tx.Exec(`
UPDATE tasks
   SET status='done', completed_at=COALESCE(completed_at, now()),
       paused=false, queued=false, queued_at=NULL, queue_mode=''
 WHERE id=$1 AND status NOT IN ('done','failed','timeout')`, in.TaskID)
		if err != nil {
			return FlagReviewDecisionResult{}, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			out.TaskDone = true
		}
	case FlagReviewRejected:
		// 旧完成证据整体作废：verified flag 与 flag checkpoint 的 fact 一起清掉。
		// 探针历史不改写：它仍是「当时本地跑过」的审计，但不再能支撑完成。
		if _, err := tx.Exec(`
UPDATE tasks SET challenge_card = COALESCE(challenge_card,'{}'::jsonb) - 'verified_flag' WHERE id=$1`,
			in.TaskID); err != nil {
			return FlagReviewDecisionResult{}, err
		}
		if _, err := tx.Exec(`
DELETE FROM exploration_nodes n
USING tasks t
WHERE t.id=$1 AND n.exploration_id=t.exploration_id
  AND n.kind='fact' AND n.payload ? 'checkpoint_id'
  AND n.payload->>'checkpoint_id' IN (
      SELECT cp.checkpoint_id FROM task_checkpoints cp
       WHERE cp.task_id=t.id AND cp.probe->>'type'='flag_match')`, in.TaskID); err != nil {
			return FlagReviewDecisionResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return FlagReviewDecisionResult{}, err
	}
	return out, nil
}
