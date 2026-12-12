package db

// 任务级只读运行审计的持久化契约（计划 2026-12-11-task-audit-agent，第一轮修复）。
//
// 事实源是 activity 表。本文件只从已提交的 activity 做白名单投影，落成少量
// 枚举 + 计数 + 服务端证据编号，供人和后续计划读取。不持久化命令、工具输出、
// 文件、凭据、flag 或题目正文。
//
// 快照语义（第一轮修复）：每次扫描只读取一次有界窗口，ledger 与 state 在同一
// 事务里覆盖为该快照，不做跨窗口累加（不再用 GREATEST）。evidence_id 以规则
// 为稳定身份，窗口边界 window_min_id/window_max_id/window_digest/window_size
// 随快照持久化；窗口内任何成员变化（含迟到的中间事件）都会改变 digest。
// PG 的 BIGSERIAL 不是提交顺序，因此固定回看最近 window 行；窗口外是否漏看
// 用 coverage=partial 显式表示，绝不声称连续历史。
//
// 并发：claim 递增 generation 作为 fencing token；快照提交与模型选择只接受
// 当前 generation，超时旧代不能覆盖新证据。任务在提交时复核未删除。
//
// 计划 6 的读取入口是 TaskRuntimeAudit(ctx, taskID)：context 可取消、只读，
// 不触发扫描或模型调用。

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// TaskAuditRuleVersion 标在每条证据上；规则语义变化时必须换版本号。
	TaskAuditRuleVersion = "runtime-audit-v1"

	// TaskAuditMaxModelCalls 是每个任务终身的模型整理预算（跨重启持久化）。
	TaskAuditMaxModelCalls = 3

	// taskAuditSummaryMaxRunes 限制单行 summary 的读取长度：规则只用前缀，限制
	// 读取量避免超长输出进入进程内存。
	taskAuditSummaryMaxRunes = 1024

	// 规则 id：有限枚举，报告只输出这些值。
	TaskAuditRuleToolFailure     = "tool_failure"
	TaskAuditRulePermissionBlock = "permission_block"
	TaskAuditRuleRunInterrupted  = "run_interrupted"
	TaskAuditRuleHighCallVolume  = "high_call_volume"
	TaskAuditRuleObservationGap  = "observation_gap"

	// 原因枚举：比规则更细一档的机器可读原因，仍然封闭。
	TaskAuditReasonToolError         = "tool_error"
	TaskAuditReasonPlatformBlock     = "platform_block"
	TaskAuditReasonRunError          = "run_error"
	TaskAuditReasonCallVolumeHint    = "call_volume_hint"
	TaskAuditReasonCoverageTruncated = "coverage_truncated"

	// 覆盖状态：complete=同一次可见快照无截断（不代表连续历史）；
	// partial=窗口被截断，窗口外未知；unknown=尚未扫描。
	TaskAuditCoverageComplete = "complete"
	TaskAuditCoveragePartial  = "partial"
	TaskAuditCoverageUnknown  = "unknown"

	// 模型整理状态（持久化到 state.last_model_status），失败/跳过都不影响规则证据。
	TaskAuditModelStatusNone                  = ""
	TaskAuditModelStatusApplied               = "applied"
	TaskAuditModelStatusSkippedReviewer       = "skipped_reviewer_missing"
	TaskAuditModelStatusSkippedUnknown        = "skipped_independence_unknown"
	TaskAuditModelStatusSkippedNotIndependent = "skipped_not_independent"
	TaskAuditModelStatusBudgetExhausted       = "budget_exhausted"
	TaskAuditModelStatusNoCandidates          = "no_candidates"
	TaskAuditModelStatusFailed                = "failed"
)

// ErrTaskAuditFenced 表示本次写入的 generation 已被更新的一次 claim 取代。
var ErrTaskAuditFenced = errors.New("task audit generation fenced")

// ErrTaskAuditTaskGone 表示任务已被删除，禁止再落审计证据。
var ErrTaskAuditTaskGone = errors.New("task audit task deleted")

// TaskRuntimeAuditEntry 是一条已持久化的只读审计证据（最近一次快照）。
// EvidenceID 以规则为稳定身份；Count 是本次窗口快照内的匹配数，不是累计。
type TaskRuntimeAuditEntry struct {
	ID            int64     `json:"id"`
	TaskID        int64     `json:"task_id"`
	EvidenceID    string    `json:"evidence_id"`
	RuleVersion   string    `json:"rule_version"`
	RuleID        string    `json:"rule_id"`
	Reason        string    `json:"reason"`
	Count         int       `json:"count"`
	Coverage      string    `json:"coverage"`
	SourceEventID int64     `json:"source_event_id"`
	WindowMinID   int64     `json:"window_min_id"`
	WindowMaxID   int64     `json:"window_max_id"`
	WindowSize    int       `json:"window_size"`
	WindowDigest  string    `json:"window_digest"`
	ModelRank     int       `json:"model_rank"`
	ModelSelected bool      `json:"model_selected"`
	FirstSeenAt   time.Time `json:"first_seen_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
}

// TaskRuntimeAuditState 是某任务的扫描/覆盖/预算/围栏状态。
type TaskRuntimeAuditState struct {
	TaskID          int64      `json:"task_id"`
	LastProcessedAt *time.Time `json:"last_processed_at,omitempty"`
	ScannedMaxID    int64      `json:"scanned_max_id"`
	CoveredFromID   int64      `json:"covered_from_id"`
	// ActivityTotal 是「观察到的下界」，不是精确全量：截断时等于 window+1，
	// 未截断时才等于实际行数。读侧不得据此声称精确总数。
	ActivityTotal  int    `json:"activity_total"`
	Coverage       string `json:"coverage"`
	ModelStatus    string `json:"model_status"`
	ModelCallsUsed int    `json:"model_calls_used"`
	WindowMinID    int64  `json:"window_min_id"`
	WindowMaxID    int64  `json:"window_max_id"`
	WindowSize     int    `json:"window_size"`
	WindowDigest   string `json:"window_digest"`
	// 任务状态/暂停/规则版本用于读侧（6A）比较陈旧时隙：与任务当前值不一致
	// 表示上次快照可能已过期，降级为 unknown/partial 而非当作最新。
	TaskStatus  string `json:"task_status"`
	TaskPaused  bool   `json:"task_paused"`
	RuleVersion string `json:"rule_version"`
	Generation  int64  `json:"-"`
}

// TaskAuditScanRow 是分类所需的最小活动列。Summary 只在内存中参与前缀匹配，
// 由调用方负责绝不写回持久化审计表。
type TaskAuditScanRow struct {
	ID      int64
	Kind    string
	IsError bool
	Summary string
}

// TaskAuditWindow 是一次单语句快照的结果。Total 是观察到的下界（window+1 或
// 实际行数），不是全历史精确计数；Truncated 表示窗口只覆盖最近 window 行，
// 窗口外未知。
type TaskAuditWindow struct {
	Rows      []TaskAuditScanRow
	Total     int
	Truncated bool
	MinID     int64
	MaxID     int64
	Size      int
	Digest    string
}

// TaskAuditCandidateTask 是一个可以进入本轮审计的任务。
type TaskAuditCandidateTask struct {
	TaskID        int64
	ExplorationID int64
}

// TaskAuditCommitResult 汇总一次快照提交后的判定依据。
type TaskAuditCommitResult struct {
	Changed      bool
	PrevCoverage string
}

// taskAuditReader 让读取逻辑既能在普通连接、也能在只读一致性事务里复用。
type taskAuditReader interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// TaskRuntimeAudit 按 task ID 读取最近一次持久化快照与状态。
// ctx 可取消；只做 SELECT，不扫描 activity、不调用模型、不写任何行。
// 保留此签名供计划 6 使用；需要「同时校验精确 owner」请用
// TaskRuntimeAuditAuthorized。
func (d *DB) TaskRuntimeAudit(ctx context.Context, taskID int64) ([]TaskRuntimeAuditEntry, TaskRuntimeAuditState, error) {
	return taskRuntimeAuditRead(ctx, d, taskID)
}

// TaskRuntimeAuditAuthorized 在一个只读一致性事务里同时完成「当前活跃任务 + 精确
// owner（含历史回退 owner=1）+ state/budget/ledger」的读取，避免 GetTask 与审计
// 读取分属两代快照，或删除/换主后读到另一状态。found=false 表示任务不存在、
// 已删除或不属于 viewer（调用方回 404）。
func (d *DB) TaskRuntimeAuditAuthorized(ctx context.Context, taskID, viewerID int64) ([]TaskRuntimeAuditEntry, TaskRuntimeAuditState, bool, error) {
	return d.taskRuntimeAuditAuthorized(ctx, taskID, viewerID, nil)
}

// taskRuntimeAuditAuthorized 是内部实现。afterOwnerCheck 仅作为测试缝：在通过
// owner/活跃校验之后、读取 state/ledger 之前调用，供测试确定性地插入并发提交；
// 生产路径始终传 nil。它不改变事务隔离与读取顺序。
func (d *DB) taskRuntimeAuditAuthorized(ctx context.Context, taskID, viewerID int64, afterOwnerCheck func()) ([]TaskRuntimeAuditEntry, TaskRuntimeAuditState, bool, error) {
	state := TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageUnknown}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, state, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var owner sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT owner_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, state, false, nil
	}
	if err != nil {
		return nil, state, false, err
	}
	// 与项目历史一致：未设归属的历史任务按 id=1 的 owner 处理。
	effective := int64(1)
	if owner.Valid && owner.Int64 > 0 {
		effective = owner.Int64
	}
	if effective != viewerID {
		return nil, state, false, nil
	}
	if afterOwnerCheck != nil {
		afterOwnerCheck()
	}
	entries, readState, err := taskRuntimeAuditRead(ctx, tx, taskID)
	if err != nil {
		return nil, state, false, err
	}
	return entries, readState, true, nil
}

func taskRuntimeAuditRead(ctx context.Context, q taskAuditReader, taskID int64) ([]TaskRuntimeAuditEntry, TaskRuntimeAuditState, error) {
	state := TaskRuntimeAuditState{TaskID: taskID, Coverage: TaskAuditCoverageUnknown}
	var lastProcessed sql.NullTime
	err := q.QueryRowContext(ctx, `
SELECT task_id, last_processed_at, scanned_max_id, covered_from_id,
       activity_total, coverage, COALESCE(last_model_status,''),
       window_min_id, window_max_id, window_size, COALESCE(window_digest,''),
       COALESCE(task_status,''), task_paused, COALESCE(rule_version,''), generation
FROM task_runtime_audit_state
WHERE task_id = $1`, taskID).Scan(
		&state.TaskID, &lastProcessed, &state.ScannedMaxID, &state.CoveredFromID,
		&state.ActivityTotal, &state.Coverage, &state.ModelStatus,
		&state.WindowMinID, &state.WindowMaxID, &state.WindowSize, &state.WindowDigest,
		&state.TaskStatus, &state.TaskPaused, &state.RuleVersion, &state.Generation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, state, err
	}
	if lastProcessed.Valid {
		t := lastProcessed.Time
		state.LastProcessedAt = &t
	}
	// 预算行可能比 state 先存在（例如只做了预留），单独读，避免被 join 吞掉。
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(model_calls_used,0) FROM task_runtime_audit_budget WHERE task_id=$1`,
		taskID).Scan(&state.ModelCallsUsed); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, state, err
	}

	rows, err := q.QueryContext(ctx, `
SELECT id, task_id, evidence_id, rule_version, rule_id, reason, count, coverage,
       source_event_id, window_min_id, window_max_id, window_size, window_digest,
       model_rank, model_selected, first_seen_at, last_seen_at
FROM task_runtime_audit
WHERE task_id = $1
ORDER BY rule_id, id`, taskID)
	if err != nil {
		return nil, state, err
	}
	defer rows.Close()
	out := []TaskRuntimeAuditEntry{}
	for rows.Next() {
		var e TaskRuntimeAuditEntry
		if err := rows.Scan(&e.ID, &e.TaskID, &e.EvidenceID, &e.RuleVersion, &e.RuleID,
			&e.Reason, &e.Count, &e.Coverage, &e.SourceEventID,
			&e.WindowMinID, &e.WindowMaxID, &e.WindowSize, &e.WindowDigest,
			&e.ModelRank, &e.ModelSelected, &e.FirstSeenAt, &e.LastSeenAt); err != nil {
			return nil, state, err
		}
		out = append(out, e)
	}
	return out, state, rows.Err()
}

// TaskAuditScanWindow 用单条语句读取最近 window+1 行 activity 来判定覆盖，
// 从不做全历史 count（避免昂贵且误导的精确总数）。返回的 Rows 最多 window 行，
// Total 是观察到的下界（截断时恰为 window+1）。
func (d *DB) TaskAuditScanWindow(ctx context.Context, explorationID int64, window int) (TaskAuditWindow, error) {
	if window <= 0 {
		window = 200
	}
	rows, err := d.QueryContext(ctx, `
SELECT id, COALESCE(kind,'') AS kind, is_error, LEFT(COALESCE(summary,''), $3) AS summary
FROM activity
WHERE exploration_id = $1
ORDER BY id DESC
LIMIT $2`, explorationID, window+1, taskAuditSummaryMaxRunes)
	if err != nil {
		return TaskAuditWindow{Size: window, Digest: auditWindowDigest(nil)}, err
	}
	defer rows.Close()
	// 按 id 降序读入，随后截断到 window 并反转为升序。
	desc := make([]TaskAuditScanRow, 0, window+1)
	for rows.Next() {
		var r TaskAuditScanRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.IsError, &r.Summary); err != nil {
			return TaskAuditWindow{Size: window}, err
		}
		desc = append(desc, r)
	}
	if err := rows.Err(); err != nil {
		return TaskAuditWindow{Size: window}, err
	}
	out := TaskAuditWindow{Rows: make([]TaskAuditScanRow, 0, window), Size: window}
	out.Truncated = len(desc) > window
	// 只保留最近 window 行（desc 的前 window 个），再反转成升序。
	keep := desc
	if out.Truncated {
		keep = desc[:window]
	}
	for i := len(keep) - 1; i >= 0; i-- {
		out.Rows = append(out.Rows, keep[i])
	}
	ids := make([]int64, len(out.Rows))
	for i, r := range out.Rows {
		ids[i] = r.ID
		if out.MinID == 0 || r.ID < out.MinID {
			out.MinID = r.ID
		}
		if r.ID > out.MaxID {
			out.MaxID = r.ID
		}
	}
	out.Digest = auditWindowDigest(ids)
	// 观察下界：截断时是 window+1，否则就是实际行数（此时全部可见，精确）。
	if out.Truncated {
		out.Total = window + 1
	} else {
		out.Total = len(out.Rows)
	}
	return out, nil
}

// auditWindowDigest 用 md5 仅作「窗口成员是否变化」的非安全摘要，
// 与 ListTaskAuditCandidates 中 SQL 的 md5(string_agg(...)) 对齐。
func auditWindowDigest(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	sum := md5.Sum([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(sum[:])
}

// TaskAuditClaim 为某任务取得一次处理权并返回 fencing generation。
// 冷却期内返回 ok=false；状态行不存在时插入 generation=1。
func (d *DB) TaskAuditClaim(ctx context.Context, taskID int64, cooldown time.Duration) (int64, bool, error) {
	secs := int64(cooldown / time.Second)
	if secs < 0 {
		secs = 0
	}
	var gen int64
	err := d.QueryRowContext(ctx, `
INSERT INTO task_runtime_audit_state(task_id, last_processed_at, generation)
VALUES($1, now(), 1)
ON CONFLICT (task_id) DO UPDATE
SET last_processed_at=now(),
    generation=task_runtime_audit_state.generation + 1,
    updated_at=now()
WHERE task_runtime_audit_state.last_processed_at IS NULL
   OR task_runtime_audit_state.last_processed_at < now() - ($2 * interval '1 second')
RETURNING generation`, taskID, secs).Scan(&gen)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return gen, true, nil
}

// TaskAuditTaskState 是处理前的轻量资格检查：只读任务存活/状态/暂停，
// 不带 context 无关的任务详情，也不做 hydrate。alive=false 表示不存在或已删除。
func (d *DB) TaskAuditTaskState(ctx context.Context, taskID int64) (alive bool, status string, paused bool, err error) {
	err = d.QueryRowContext(ctx,
		`SELECT status, paused FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&status, &paused)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", false, nil
	}
	if err != nil {
		return false, "", false, err
	}
	return true, status, paused, nil
}

// TaskAuditReserveModelCall 原子预留一次模型调用；达到 max 后返回 ok=false。
func (d *DB) TaskAuditReserveModelCall(ctx context.Context, taskID int64, max int) (int, bool, error) {
	var used int
	err := d.QueryRowContext(ctx, `
INSERT INTO task_runtime_audit_budget(task_id, model_calls_used, updated_at)
VALUES($1, 1, now())
ON CONFLICT (task_id) DO UPDATE
SET model_calls_used = task_runtime_audit_budget.model_calls_used + 1, updated_at=now()
WHERE task_runtime_audit_budget.model_calls_used < $2
RETURNING model_calls_used`, taskID, max).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return max, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return used, true, nil
}

// TaskAuditCommitSnapshot 在一个事务里把 ledger 与 state 覆盖为本次快照，并核对
// generation 与任务存活。entries 为本次快照的全部候选；未出现的规则行会被删除，
// 使 ledger 始终代表最近一次快照而不是跨窗口累加。
func (d *DB) TaskAuditCommitSnapshot(ctx context.Context, taskID, generation int64, entries []TaskRuntimeAuditEntry, st TaskRuntimeAuditState) (TaskAuditCommitResult, error) {
	var res TaskAuditCommitResult
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	// 锁序固定为「任务行 → 审计 state」：与归档/删除任务的行锁串行，避免任务
	// 被删除后又提交审计。FOR SHARE 允许并发读，但会与 UPDATE/DELETE 互斥。
	var aliveStatus string
	var alivePaused bool
	if err := tx.QueryRowContext(ctx,
		`SELECT status, paused FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR SHARE`,
		taskID).Scan(&aliveStatus, &alivePaused); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return res, ErrTaskAuditTaskGone
		}
		return res, err
	}
	var gen int64
	if err := tx.QueryRowContext(ctx,
		`SELECT generation, coverage FROM task_runtime_audit_state WHERE task_id=$1 FOR UPDATE`,
		taskID).Scan(&gen, &res.PrevCoverage); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return res, ErrTaskAuditTaskGone
		}
		return res, err
	}
	if gen != generation {
		return res, ErrTaskAuditFenced
	}

	keep := make([]string, 0, len(entries))
	for _, e := range entries {
		keep = append(keep, e.EvidenceID)
		var id int64
		err := tx.QueryRowContext(ctx, `
INSERT INTO task_runtime_audit
    (task_id, evidence_id, rule_version, rule_id, reason, count, coverage,
     source_event_id, window_min_id, window_max_id, window_size, window_digest)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (task_id, evidence_id) DO UPDATE SET
    rule_version    = EXCLUDED.rule_version,
    rule_id         = EXCLUDED.rule_id,
    reason          = EXCLUDED.reason,
    count           = EXCLUDED.count,
    coverage        = EXCLUDED.coverage,
    source_event_id = EXCLUDED.source_event_id,
    window_min_id   = EXCLUDED.window_min_id,
    window_max_id   = EXCLUDED.window_max_id,
    window_size     = EXCLUDED.window_size,
    window_digest   = EXCLUDED.window_digest,
    model_selected  = false,
    model_rank      = 0,
    last_seen_at    = now()
WHERE task_runtime_audit.count IS DISTINCT FROM EXCLUDED.count
   OR task_runtime_audit.coverage IS DISTINCT FROM EXCLUDED.coverage
   OR task_runtime_audit.source_event_id IS DISTINCT FROM EXCLUDED.source_event_id
   OR task_runtime_audit.window_digest IS DISTINCT FROM EXCLUDED.window_digest
   OR task_runtime_audit.window_min_id IS DISTINCT FROM EXCLUDED.window_min_id
   OR task_runtime_audit.window_max_id IS DISTINCT FROM EXCLUDED.window_max_id
RETURNING id`,
			taskID, e.EvidenceID, e.RuleVersion, e.RuleID, e.Reason, e.Count, e.Coverage,
			e.SourceEventID, e.WindowMinID, e.WindowMaxID, e.WindowSize, e.WindowDigest).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return res, err
		}
		res.Changed = true
	}
	if len(keep) == 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM task_runtime_audit WHERE task_id=$1`, taskID); err != nil {
			return res, err
		}
	} else {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM task_runtime_audit WHERE task_id=$1 AND NOT (evidence_id = ANY($2))`,
			taskID, keep); err != nil {
			return res, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE task_runtime_audit_state SET
    scanned_max_id = $3,
    covered_from_id = $4,
    activity_total = $5,
    coverage = $6,
    window_min_id = $7,
    window_max_id = $8,
    window_size = $9,
    window_digest = $10,
    task_status = $11,
    task_paused = $12,
    rule_version = $13,
    updated_at = now()
WHERE task_id = $1 AND generation = $2`,
		taskID, generation, st.ScannedMaxID, st.CoveredFromID, st.ActivityTotal, st.Coverage,
		st.WindowMinID, st.WindowMaxID, st.WindowSize, st.WindowDigest,
		aliveStatus, alivePaused, TaskAuditRuleVersion); err != nil {
		return res, err
	}
	return res, tx.Commit()
}

// TaskAuditSetModelStatus 在快照提交后写入模型整理结果；generation 不匹配即拒绝。
func (d *DB) TaskAuditSetModelStatus(ctx context.Context, taskID, generation int64, status string) error {
	res, err := d.ExecContext(ctx, `
UPDATE task_runtime_audit_state
SET last_model_status=$3, updated_at=now()
WHERE task_id=$1 AND generation=$2
  AND EXISTS (SELECT 1 FROM tasks WHERE id=$1 AND deleted_at IS NULL)`,
		taskID, generation, status)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrTaskAuditFenced
	}
	return nil
}

// TaskAuditApplyModelSelection 把模型选择结果写成排序标记。严格校验 generation、
// 任务存活与每个 evidence id 的更新命中数；任何一项不符整体回滚。
func (d *DB) TaskAuditApplyModelSelection(ctx context.Context, taskID, generation int64, orderedEvidenceIDs []string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// 与 TaskAuditCommitSnapshot 相同的锁序：任务行 → 审计 state。
	var alive int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, taskID).Scan(&alive); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTaskAuditTaskGone
		}
		return err
	}
	var gen int64
	if err := tx.QueryRowContext(ctx,
		`SELECT generation FROM task_runtime_audit_state WHERE task_id=$1 FOR UPDATE`,
		taskID).Scan(&gen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTaskAuditTaskGone
		}
		return err
	}
	if gen != generation {
		return ErrTaskAuditFenced
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE task_runtime_audit SET model_selected=false, model_rank=0 WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	for i, ev := range orderedEvidenceIDs {
		res, err := tx.ExecContext(ctx, `
UPDATE task_runtime_audit SET model_selected=true, model_rank=$2
WHERE task_id=$1 AND evidence_id=$3`, taskID, i+1, ev)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("evidence %q 不在已持久化快照中", ev)
		}
	}
	return tx.Commit()
}

// ListTaskAuditCandidates 返回冷却已过、且确实有活动可看的存活任务。
// 排序优先从未扫描（last_processed_at IS NULL）再按最久未扫（公平性 + LIMIT 预算）。
// 窗口用最近 window 行做 digest，并用 window+1 探测截断；已完成任务只有在
// 窗口成员、覆盖、任务状态/暂停或规则版本发生变化时才重新纳入，避免无变化空转。
func (d *DB) ListTaskAuditCandidates(ctx context.Context, cooldown time.Duration, window, limit int) ([]TaskAuditCandidateTask, error) {
	if limit <= 0 {
		limit = 100
	}
	if window <= 0 {
		window = 200
	}
	secs := int64(cooldown / time.Second)
	if secs < 0 {
		secs = 0
	}
	rows, err := d.QueryContext(ctx, `
WITH cand AS (
    SELECT t.id, t.exploration_id, t.status, t.paused,
           s.last_processed_at, s.window_digest, s.coverage,
           s.task_status, s.task_paused, s.rule_version,
           (SELECT md5(COALESCE(string_agg(id::text, ',' ORDER BY id), ''))
              FROM (SELECT id FROM activity
                    WHERE exploration_id = t.exploration_id
                    ORDER BY id DESC LIMIT $2) w) AS cur_digest,
           EXISTS (SELECT 1 FROM activity a
                   WHERE a.exploration_id = t.exploration_id
                   ORDER BY a.id DESC OFFSET $2 LIMIT 1) AS cur_truncated
    FROM tasks t
    LEFT JOIN task_runtime_audit_state s ON s.task_id = t.id
    WHERE t.deleted_at IS NULL
      AND EXISTS (SELECT 1 FROM activity a WHERE a.exploration_id = t.exploration_id)
      AND (s.last_processed_at IS NULL
           OR s.last_processed_at < now() - ($1 * interval '1 second'))
)
SELECT id, exploration_id
FROM cand
WHERE status NOT IN ('done','failed','timeout')
   OR window_digest IS DISTINCT FROM cur_digest
   OR coverage IS DISTINCT FROM (CASE WHEN cur_truncated THEN 'partial' ELSE 'complete' END)
   OR task_status IS DISTINCT FROM status
   OR task_paused IS DISTINCT FROM paused
   OR rule_version IS DISTINCT FROM $4
ORDER BY last_processed_at ASC NULLS FIRST, id ASC
LIMIT $3`, secs, window, limit, TaskAuditRuleVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskAuditCandidateTask{}
	for rows.Next() {
		var c TaskAuditCandidateTask
		if err := rows.Scan(&c.TaskID, &c.ExplorationID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
