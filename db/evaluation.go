package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// 固定评测集：批次冻结题项快照，每次尝试独立建任务与会话。
// 设计约束见 docs/plans/2026-11-19-solve-run-dual-mode.md（KTD7/KTD10）。

const DefaultEvaluationLeaseTTL = 2 * time.Minute

// RuntimeKindArena 标记绑定平台 attempt 的评测批次（计划 §3.6）。这批批次的
// 题项由 arena 调度推进（环境经 attempt environment 入口起停），不走本机 CLI。
const RuntimeKindArena = "arena"

var (
	ErrBatchNotRunnable  = errors.New("批次当前不可调度")
	ErrAttemptNotRunning = errors.New("尝试已不在运行中")
)

type EvaluationBatch struct {
	ID                    int64      `json:"id"`
	OwnerID               *int64     `json:"owner_id"`
	Title                 string     `json:"title"`
	Status                string     `json:"status"`
	ConnectionID          *int64     `json:"connection_id"`
	RuntimeKind           string     `json:"runtime_kind"`
	MaxConcurrency        int        `json:"max_concurrency"`
	MaxAttempts           int        `json:"max_attempts"`
	AttemptTimeoutSeconds int        `json:"attempt_timeout_seconds"`
	BatchDeadlineAt       *time.Time `json:"batch_deadline_at"`
	SchedulerOwner        string     `json:"-"`
	LeaseExpiresAt        *time.Time `json:"lease_expires_at"`
	BlockReason           string     `json:"block_reason"`
	StartedAt             *time.Time `json:"started_at"`
	EndedAt               *time.Time `json:"ended_at"`
	CreatedAt             time.Time  `json:"created_at"`
	Strategy              string     `json:"strategy"`
	WorkerLimit           int        `json:"worker_limit"`
	RoleSnapshot          []byte     `json:"-"`
	Budget                []byte     `json:"-"`
	// ArenaAttemptID 只在 runtime_kind='arena' 的批次上有值（计划 §3.6）：
	// 批次生命周期绑定这条平台 attempt，结束即走 Task 4 的 close 路径收回范围。
	ArenaAttemptID *int64 `json:"arena_attempt_id"`
}

type EvaluationItem struct {
	ID             int64  `json:"id"`
	BatchID        int64  `json:"batch_id"`
	Ordinal        int    `json:"ordinal"`
	SourceTaskID   *int64 `json:"source_task_id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	Snapshot       []byte `json:"-"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	AttemptCount   int    `json:"attempt_count"`
}

type EvaluationAttempt struct {
	ID         int64      `json:"id"`
	BatchID    int64      `json:"batch_id"`
	ItemID     int64      `json:"item_id"`
	AttemptNo  int        `json:"attempt_no"`
	TaskID     *int64     `json:"task_id"`
	SessionID  *int64     `json:"session_id"`
	Status     string     `json:"status"`
	Reason     string     `json:"terminal_reason"`
	DeadlineAt *time.Time `json:"deadline_at"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
}

type EvaluationItemSnapshot struct {
	SourceTaskID   int64             `json:"source_task_id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Goal           string            `json:"goal"`
	Mode           string            `json:"mode"`
	VerifyMode     string            `json:"verify_mode"`
	Category       string            `json:"category"`
	Difficulty     string            `json:"difficulty"`
	ConnectionInfo string            `json:"connection_info"`
	Checkpoints    []Checkpoint      `json:"checkpoints"`
	Attachments    []string          `json:"attachments"`
	Scope          []EvaluationScope `json:"scope"`
	SnapshotSHA256 string            `json:"snapshot_sha256"`
	// Arena 是 arena 批次的题项来源段：环境启动与交卷都按这条引用还原
	// (attempt, challenge)，其余批次为 nil。
	Arena *EvaluationArenaRef `json:"arena,omitempty"`
}

// EvaluationArenaRef 冻结 arena 题项对 attempt/challenge 的引用（不含凭据）。
type EvaluationArenaRef struct {
	AttemptDBID int64  `json:"attempt_db_id"`
	ChallengeID string `json:"challenge_id"`
	UniqueCode  string `json:"unique_code,omitempty"`
}

// EvaluationScope 是任务授权范围的冻结副本（只存可重建 allowlist 的字段）。
type EvaluationScope struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

type CreateEvaluationBatchReq struct {
	OwnerID               int64
	Title                 string
	ConnectionID          int64
	RuntimeKind           string
	MaxConcurrency        int
	MaxAttempts           int
	AttemptTimeoutSeconds int
	BatchSeconds          int
	RequestID             string
	Strategy              string
	WorkerLimit           int
	RoleSnapshot          json.RawMessage
	Budget                json.RawMessage
	Items                 []EvaluationItemSnapshot
	// ArenaAttemptID > 0 表示这是绑定平台 attempt 的 arena 批次：创建时校验
	// attempt 仍 active 且窗口装得下一次尝试，否则批次直接落 blocked。
	ArenaAttemptID int64
}

// arenaBatchWindowTx 判定 arena 批次能否在 attempt 窗口内跑完一次尝试，返回批次
// 初始状态与阻断原因。expires_at 缺失视为窗口不可验证而不是无限期（与
// parseArenaTime 的约定一致）；剩余窗口按数据库时钟计算，避免宿主时钟偏移。
func arenaBatchWindowTx(tx *sql.Tx, attemptID int64, attemptTimeoutSeconds int) (string, string, error) {
	var (
		status    string
		expires   sql.NullTime
		remaining sql.NullFloat64
	)
	err := tx.QueryRow(`SELECT status, expires_at, EXTRACT(EPOCH FROM (expires_at - now()))
		FROM arena_attempts WHERE id=$1 FOR UPDATE`, attemptID).
		Scan(&status, &expires, &remaining)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("arena 评测批次：attempt #%d 不存在", attemptID)
	}
	if err != nil {
		return "", "", err
	}
	if status != ArenaAttemptActive {
		return "", "", fmt.Errorf("%w: attempt #%d", ErrArenaAttemptClosed, attemptID)
	}
	if !expires.Valid || !remaining.Valid {
		return "blocked", fmt.Sprintf("arena attempt #%d 未声明 expires_at，无法校验评测窗口", attemptID), nil
	}
	left := int64(remaining.Float64)
	if left < int64(attemptTimeoutSeconds) {
		return "blocked", fmt.Sprintf("arena attempt #%d 剩余窗口 %d 秒，小于单次尝试时限 %d 秒，批次已阻断",
			attemptID, left, attemptTimeoutSeconds), nil
	}
	return "pending", "", nil
}

// CreateEvaluationBatch 在同一事务里写批次与冻结题项；请求幂等键命中时返回原批次。
func (d *DB) CreateEvaluationBatch(req CreateEvaluationBatchReq) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if req.RequestID != "" {
		var existing int64
		err := tx.QueryRow(`SELECT id FROM evaluation_batches WHERE owner_id=$1 AND request_id=$2`,
			req.OwnerID, req.RequestID).Scan(&existing)
		if err == nil {
			return existing, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	var batchID int64
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = "direct_cli"
	}
	roleSnapshot := req.RoleSnapshot
	if len(roleSnapshot) == 0 {
		roleSnapshot = json.RawMessage(`{}`)
	}
	budget := req.Budget
	if len(budget) == 0 {
		budget = json.RawMessage(`{}`)
	}
	status, blockReason := "pending", ""
	if req.ArenaAttemptID > 0 {
		var werr error
		status, blockReason, werr = arenaBatchWindowTx(tx, req.ArenaAttemptID, req.AttemptTimeoutSeconds)
		if werr != nil {
			return 0, werr
		}
	}
	err = tx.QueryRow(`INSERT INTO evaluation_batches(owner_id,title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,batch_deadline_at,request_id,
			strategy,worker_limit,role_snapshot,budget,arena_attempt_id,block_reason)
		VALUES ($1,$2,$3,NULLIF($4,0),$5,$6,$7,$8,
			CASE WHEN $9 > 0 THEN now()+make_interval(secs => $9) ELSE NULL END,$10,
			$11,$12,$13,$14,NULLIF($15,0),$16) RETURNING id`,
		req.OwnerID, req.Title, status, req.ConnectionID, req.RuntimeKind, req.MaxConcurrency, req.MaxAttempts,
		req.AttemptTimeoutSeconds, req.BatchSeconds, req.RequestID,
		strategy, req.WorkerLimit, roleSnapshot, budget, req.ArenaAttemptID, blockReason).Scan(&batchID)
	if err != nil {
		return 0, err
	}
	for i, item := range req.Items {
		raw, err := jsonMarshal(item)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO evaluation_items(batch_id,ordinal,source_task_id,name,snapshot,snapshot_sha256)
			VALUES ($1,$2,NULLIF($3,0),$4,$5,$6)`,
			batchID, i+1, item.SourceTaskID, item.Name, raw, item.SnapshotSHA256); err != nil {
			return 0, err
		}
	}
	return batchID, tx.Commit()
}

// ClaimEvaluationAttempt 原子取一个待运行题项并建一次尝试（跨实例安全）。
// 返回尝试与题项快照；批次不可调度（非 pending/running、已过截止、并发已满、
// 没有待运行题项）返回 ErrBatchNotRunnable。
func (d *DB) ClaimEvaluationAttempt(batchID int64) (EvaluationAttempt, EvaluationItem, error) {
	return d.claimEvaluationAttempt(batchID, "")
}

// ClaimEvaluationAttemptArena 是 arena 批次的题项认领接缝：在同一个批次行锁事务里
// 复核持久化的待清理意图（cleanupPrefix 为 marker 前缀），命中即拒绝。旧调度者手里
// 只有「意图登记之前」的批次快照，光靠内存检查拦不住它；把判定放进认领事务后，取消
// 意图一旦落库就再也领不到新题。普通批次仍走 ClaimEvaluationAttempt，SQL 语义不变。
func (d *DB) ClaimEvaluationAttemptArena(batchID int64, cleanupPrefix string) (EvaluationAttempt, EvaluationItem, error) {
	if cleanupPrefix == "" {
		return EvaluationAttempt{}, EvaluationItem{}, fmt.Errorf("arena 认领缺少待清理意图前缀")
	}
	return d.claimEvaluationAttempt(batchID, cleanupPrefix)
}

func (d *DB) claimEvaluationAttempt(batchID int64, cleanupPrefix string) (EvaluationAttempt, EvaluationItem, error) {
	tx, err := d.Begin()
	if err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// 先锁批次行：状态、截止与并发上限在同一事务里判定，多个调度者因此串行化，
	// 不会越过 max_concurrency，也抢不到已截止或已终止的批次。
	var (
		batchStatus string
		maxConc     int
		open        bool
	)
	if cleanupPrefix == "" {
		err = tx.QueryRow(`SELECT status, max_concurrency,
			(batch_deadline_at IS NULL OR batch_deadline_at > now())
		FROM evaluation_batches WHERE id=$1 FOR UPDATE`, batchID).
			Scan(&batchStatus, &maxConc, &open)
	} else {
		var (
			runtimeKind    string
			cleanupPending bool
		)
		err = tx.QueryRow(`SELECT status, max_concurrency,
			(batch_deadline_at IS NULL OR batch_deadline_at > now()),
			runtime_kind, starts_with(block_reason, $2)
		FROM evaluation_batches WHERE id=$1 FOR UPDATE`, batchID, cleanupPrefix+"|").
			Scan(&batchStatus, &maxConc, &open, &runtimeKind, &cleanupPending)
		if err == nil {
			if runtimeKind != RuntimeKindArena || cleanupPending {
				return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
	}
	if err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}
	if batchStatus != "pending" && batchStatus != "running" {
		return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
	}
	if !open {
		return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
	}
	if maxConc <= 0 {
		maxConc = 1
	}
	var running int
	if err := tx.QueryRow(`SELECT count(*) FROM evaluation_attempts
		WHERE batch_id=$1 AND status='running'`, batchID).Scan(&running); err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}
	if running >= maxConc {
		return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
	}

	var itemID int64
	err = tx.QueryRow(`SELECT id FROM evaluation_items
		WHERE batch_id=$1 AND status='pending'
		ORDER BY ordinal LIMIT 1 FOR UPDATE SKIP LOCKED`, batchID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return EvaluationAttempt{}, EvaluationItem{}, ErrBatchNotRunnable
	}
	if err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}

	var item EvaluationItem
	if err := tx.QueryRow(`SELECT id,batch_id,ordinal,source_task_id,name,status,snapshot,snapshot_sha256,attempt_count
		FROM evaluation_items WHERE id=$1`, itemID).
		Scan(&item.ID, &item.BatchID, &item.Ordinal, &item.SourceTaskID, &item.Name, &item.Status,
			&item.Snapshot, &item.SnapshotSHA256, &item.AttemptCount); err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}

	var attempt EvaluationAttempt
	err = tx.QueryRow(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,status,deadline_at)
		SELECT $1,$2,$3,'running', now()+make_interval(secs => b.attempt_timeout_seconds)
		FROM evaluation_batches b WHERE b.id=$1 RETURNING id,batch_id,item_id,attempt_no,status,deadline_at,started_at`,
		batchID, itemID, item.AttemptCount+1).
		Scan(&attempt.ID, &attempt.BatchID, &attempt.ItemID, &attempt.AttemptNo, &attempt.Status, &attempt.DeadlineAt, &attempt.StartedAt)
	if err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}
	if _, err := tx.Exec(`UPDATE evaluation_items SET status='running', attempt_count=attempt_count+1, updated_at=now()
		WHERE id=$1`, itemID); err != nil {
		return EvaluationAttempt{}, EvaluationItem{}, err
	}
	item.AttemptCount++
	return attempt, item, tx.Commit()
}

// AttachAttemptTask 把独立建好的任务与会话挂到尝试上（守卫只允许 running）。
// 零行更新说明尝试已被取消/结算，返回 ErrAttemptNotRunning，调用方不得再启动进程。
func (d *DB) AttachAttemptTask(attemptID, taskID, sessionID int64) error {
	res, err := d.Exec(`UPDATE evaluation_attempts SET task_id=$2, session_id=$3
		WHERE id=$1 AND status='running'`, attemptID, taskID, sessionID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAttemptNotRunning
	}
	return nil
}

// FinishEvaluationAttempt 落尝试终态，返回是否由本次写入（终态只写一次）。
func (d *DB) FinishEvaluationAttempt(attemptID int64, status, reason string) (bool, error) {
	res, err := d.Exec(`UPDATE evaluation_attempts
		SET status=$2, terminal_reason=$3, ended_at=now()
		WHERE id=$1 AND status='running'`, attemptID, status, reason)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FinishEvaluationItem 落题项终态。
func (d *DB) FinishEvaluationItem(itemID int64, status string) error {
	_, err := d.Exec(`UPDATE evaluation_items SET status=$2, updated_at=now() WHERE id=$1 AND status='running'`,
		itemID, status)
	return err
}

// ListBatchAttempts 列出批次全部尝试（调度对账与汇总使用）。
func (d *DB) ListBatchAttempts(batchID int64) ([]EvaluationAttempt, error) {
	rows, err := d.Query(`SELECT id,batch_id,item_id,attempt_no,task_id,session_id,status,terminal_reason,
		deadline_at,started_at,ended_at FROM evaluation_attempts WHERE batch_id=$1 ORDER BY id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationAttempt{}
	for rows.Next() {
		var a EvaluationAttempt
		if err := rows.Scan(&a.ID, &a.BatchID, &a.ItemID, &a.AttemptNo, &a.TaskID, &a.SessionID,
			&a.Status, &a.Reason, &a.DeadlineAt, &a.StartedAt, &a.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// EvaluationAttemptByID 读取单次尝试（启动前的二次检查用）。
func (d *DB) EvaluationAttemptByID(id int64) (EvaluationAttempt, error) {
	var a EvaluationAttempt
	err := d.QueryRow(`SELECT id,batch_id,item_id,attempt_no,task_id,session_id,status,terminal_reason,
		deadline_at,started_at,ended_at FROM evaluation_attempts WHERE id=$1`, id).
		Scan(&a.ID, &a.BatchID, &a.ItemID, &a.AttemptNo, &a.TaskID, &a.SessionID,
			&a.Status, &a.Reason, &a.DeadlineAt, &a.StartedAt, &a.EndedAt)
	return a, err
}

// EvaluationBatchByID 读取批次。
func (d *DB) EvaluationBatchByID(id int64) (EvaluationBatch, error) {
	var b EvaluationBatch
	err := d.QueryRow(`SELECT id,owner_id,title,status,connection_id,runtime_kind,max_concurrency,max_attempts,
		attempt_timeout_seconds,batch_deadline_at,scheduler_owner,lease_expires_at,block_reason,
		started_at,ended_at,created_at,strategy,worker_limit,role_snapshot,budget,arena_attempt_id
		FROM evaluation_batches WHERE id=$1`, id).
		Scan(&b.ID, &b.OwnerID, &b.Title, &b.Status, &b.ConnectionID, &b.RuntimeKind, &b.MaxConcurrency,
			&b.MaxAttempts, &b.AttemptTimeoutSeconds, &b.BatchDeadlineAt, &b.SchedulerOwner, &b.LeaseExpiresAt,
			&b.BlockReason, &b.StartedAt, &b.EndedAt, &b.CreatedAt, &b.Strategy, &b.WorkerLimit,
			&b.RoleSnapshot, &b.Budget, &b.ArenaAttemptID)
	return b, err
}

// ListEvaluationBatches 按 owner 可见范围列出批次（ownerIDs 为空返回空）。
func (d *DB) ListEvaluationBatches(ownerIDs []int64) ([]EvaluationBatch, error) {
	if len(ownerIDs) == 0 {
		return nil, nil
	}
	rows, err := d.Query(`SELECT id,owner_id,title,status,connection_id,runtime_kind,max_concurrency,max_attempts,
		attempt_timeout_seconds,batch_deadline_at,scheduler_owner,lease_expires_at,block_reason,
		started_at,ended_at,created_at,strategy,worker_limit,role_snapshot,budget,arena_attempt_id FROM evaluation_batches
		WHERE owner_id = ANY($1) ORDER BY id DESC LIMIT 100`, ownerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationBatch{}
	for rows.Next() {
		var b EvaluationBatch
		if err := rows.Scan(&b.ID, &b.OwnerID, &b.Title, &b.Status, &b.ConnectionID, &b.RuntimeKind,
			&b.MaxConcurrency, &b.MaxAttempts, &b.AttemptTimeoutSeconds, &b.BatchDeadlineAt,
			&b.SchedulerOwner, &b.LeaseExpiresAt, &b.BlockReason, &b.StartedAt, &b.EndedAt, &b.CreatedAt,
			&b.Strategy, &b.WorkerLimit, &b.RoleSnapshot, &b.Budget, &b.ArenaAttemptID); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListBatchItems 列出题项（不含快照正文）。
func (d *DB) ListBatchItems(batchID int64) ([]EvaluationItem, error) {
	rows, err := d.Query(`SELECT id,batch_id,ordinal,source_task_id,name,status,snapshot_sha256,attempt_count
		FROM evaluation_items WHERE batch_id=$1 ORDER BY ordinal`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationItem{}
	for rows.Next() {
		var it EvaluationItem
		if err := rows.Scan(&it.ID, &it.BatchID, &it.Ordinal, &it.SourceTaskID, &it.Name, &it.Status,
			&it.SnapshotSHA256, &it.AttemptCount); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ClaimEvaluationBatch 取得批次调度权（租约）；running 批次被其它未过期实例持有时拒绝。
func (d *DB) ClaimEvaluationBatch(batchID int64, owner string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		ttl = DefaultEvaluationLeaseTTL
	}
	res, err := d.Exec(`UPDATE evaluation_batches
		SET scheduler_owner=$2, lease_expires_at=now()+make_interval(secs => $3),
		    status=CASE WHEN status='pending' THEN 'running' ELSE status END,
		    started_at=COALESCE(started_at, now())
		WHERE id=$1 AND status IN ('pending','running')
		  AND (lease_expires_at IS NULL OR lease_expires_at < now() OR scheduler_owner=$2)`,
		batchID, owner, int(ttl.Seconds()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetEvaluationBatchStatus 落批次终态/阻塞态；terminal 时释放调度租约。
func (d *DB) SetEvaluationBatchStatus(batchID int64, status, reason string) error {
	_, err := d.Exec(`UPDATE evaluation_batches
		SET status=$2, block_reason=$3,
		    ended_at=CASE WHEN $2 IN ('completed','canceled','interrupted') THEN now() ELSE ended_at END,
		    lease_expires_at=NULL
		WHERE id=$1`, batchID, status, reason)
	return err
}

// SetEvaluationBatchStatusWithMarker 是 arena 收口的意图版本条件写：只有 block_reason
// 仍精确等于本次认领到的 marker 时才落状态。返回 false 表示期间有更晚登记的意图，
// 调用方必须重新读取并交给该意图的路径收口，不能拿旧快照覆盖。
func (d *DB) SetEvaluationBatchStatusWithMarker(batchID int64, status, reason, marker string) (bool, error) {
	res, err := d.Exec(`UPDATE evaluation_batches
		SET status=$2, block_reason=$3,
		    ended_at=CASE WHEN $2 IN ('completed','canceled','interrupted') THEN now() ELSE ended_at END,
		    lease_expires_at=NULL
		WHERE id=$1 AND block_reason=$4`, batchID, status, reason, marker)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetEvaluationBatchStatusIfNoCleanup 在批次没有待清理意图、且仍处于可收口状态时落状态：
// 陈旧调度者的终态/阻断写入不得覆盖意图（cleanupPrefix 为 marker 前缀，不含分隔符）。
//
// 只判 marker 不够：新意图收口后会清掉 marker，此时「没有 marker」只说明意图已被消费，
// 不能反推「没有更新的意图」。因此写入还要求批次仍处于可收口状态（pending/running/
// blocked/interrupted），已落定的 completed/canceled 不会被旧快照改回其它终态；同状态
// 重写保留幂等（重复取消、重复阻断不报冲突）。普通批次的 SetEvaluationBatchStatus 不受影响。
func (d *DB) SetEvaluationBatchStatusIfNoCleanup(batchID int64, status, reason, cleanupPrefix string) (bool, error) {
	res, err := d.Exec(`UPDATE evaluation_batches
		SET status=$2, block_reason=$3,
		    ended_at=CASE WHEN $2 IN ('completed','canceled','interrupted') THEN now() ELSE ended_at END,
		    lease_expires_at=NULL
		WHERE id=$1 AND NOT starts_with(block_reason, $4)
		  AND (status=$2 OR status IN ('pending','running','blocked','interrupted'))`,
		batchID, status, reason, cleanupPrefix+"|")
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetEvaluationArenaReport 保存 arena 批次归一后的平台 report（计划 §3.6）。
// 归一在 server 层完成（字段映射集中一处），这里只落 JSON：report 字段名未经
// 真实平台确认（P1 待校准），换映射不需要改表。
func (d *DB) SetEvaluationArenaReport(batchID int64, report []byte) error {
	if len(report) == 0 {
		report = []byte(`{}`)
	}
	_, err := d.Exec(`UPDATE evaluation_batches SET arena_report=$2::jsonb WHERE id=$1`, batchID, string(report))
	return err
}

// MarkEvaluationBatchCleanupPending 记录「本地撤权未完成」的待清理意图。原定终态
// 与原因编码进 block_reason，不新增列。
//
// 意图是批次自身的属性，不依赖执行者的租约或实例存亡：没有有效租约时顺带接管调度
// （status='running'、无租约），下一 tick 只重试本地收回；租约在其它实例手里时
// 只写意图、保留有效 owner 与其状态，由对方或启动清扫接手。返回值表示意图是否
// 落库——批次已终结或不存在时返回 false，调用方不得宣称已登记。
//
// expectedMarker 是调用方观察到的意图版本：非空表示重试该既有意图，block_reason 必须
// 仍精确等于它；为空表示这是一次新的意图登记，要求当前仍没有待清理意图
// （cleanupPrefix 为 marker 前缀，不含分隔符）。版本不符返回 false——期间有更晚登记的
// 意图或批次已落定终态，旧快照不得把旧意图写回。
func (d *DB) MarkEvaluationBatchCleanupPending(batchID int64, owner, marker, expectedMarker, cleanupPrefix string) (bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE evaluation_batches
		SET status='running', scheduler_owner=$2, lease_expires_at=NULL, block_reason=$3
		WHERE id=$1 AND status IN ('pending','running','interrupted','blocked')
		  AND (scheduler_owner IS NULL OR scheduler_owner='' OR scheduler_owner=$2
		       OR lease_expires_at IS NULL OR lease_expires_at < now())
		  AND (($4 <> '' AND block_reason=$4)
		       OR ($4='' AND NOT starts_with(block_reason, $5)))`,
		batchID, owner, marker, expectedMarker, cleanupPrefix+"|")
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		res, err = tx.Exec(`UPDATE evaluation_batches SET block_reason=$2
			WHERE id=$1 AND status IN ('pending','running','interrupted','blocked')
			  AND (($3 <> '' AND block_reason=$3)
			       OR ($3='' AND NOT starts_with(block_reason, $4)))`,
			batchID, marker, expectedMarker, cleanupPrefix+"|")
		if err != nil {
			return false, err
		}
		if n, err = res.RowsAffected(); err != nil {
			return false, err
		}
		if n == 0 {
			return false, nil
		}
	}
	return true, tx.Commit()
}

// ClaimEvaluationBatchCleanup 认领一条待清理意图：接管调度权但不派题，只用于重试
// 本地撤权。marker 必须与批次当前 block_reason 精确相等——这是意图的版本条件，
// 发现时读到的旧意图（例如 completed）不能认领已被用户改成 canceled 的行。返回
// 认领到的 marker（即当前意图），调用方用它落终态，不再使用过期快照。
func (d *DB) ClaimEvaluationBatchCleanup(batchID int64, owner, marker string) (string, bool, error) {
	var claimed string
	err := d.QueryRow(`UPDATE evaluation_batches
		SET status='running', scheduler_owner=$2, lease_expires_at=NULL
		WHERE id=$1 AND runtime_kind=$3 AND block_reason=$4
		  AND status IN ('pending','running','interrupted','blocked')
		RETURNING block_reason`,
		batchID, owner, RuntimeKindArena, marker).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return claimed, true, nil
}

// ListArenaCleanupPendingBatches 列出带待清理意图的 arena 批次：不看调度 owner 与
// 状态——意图一旦落库就必须被某个实例接手，重启或多实例部署都不能让它丢。
func (d *DB) ListArenaCleanupPendingBatches(prefix string) ([]EvaluationBatch, error) {
	rows, err := d.Query(`SELECT id,owner_id,title,status,connection_id,runtime_kind,max_concurrency,max_attempts,
		attempt_timeout_seconds,batch_deadline_at,scheduler_owner,lease_expires_at,block_reason,
		started_at,ended_at,created_at,strategy,worker_limit,role_snapshot,budget,arena_attempt_id FROM evaluation_batches
		WHERE runtime_kind=$1 AND starts_with(block_reason, $2) ORDER BY id LIMIT 100`, RuntimeKindArena, prefix+"|")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationBatch{}
	for rows.Next() {
		var b EvaluationBatch
		if err := rows.Scan(&b.ID, &b.OwnerID, &b.Title, &b.Status, &b.ConnectionID, &b.RuntimeKind,
			&b.MaxConcurrency, &b.MaxAttempts, &b.AttemptTimeoutSeconds, &b.BatchDeadlineAt,
			&b.SchedulerOwner, &b.LeaseExpiresAt, &b.BlockReason, &b.StartedAt, &b.EndedAt, &b.CreatedAt,
			&b.Strategy, &b.WorkerLimit, &b.RoleSnapshot, &b.Budget, &b.ArenaAttemptID); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// InterruptExpiredEvaluationBatches 回收调度租约过期的批次：不自动续跑，
// 等待用户显式继续；已开始的尝试保持原状态由人工核对。
func (d *DB) InterruptExpiredEvaluationBatches() ([]int64, error) {
	rows, err := d.Query(`UPDATE evaluation_batches
		SET status='interrupted', lease_expires_at=NULL,
		    block_reason=CASE WHEN block_reason='' THEN 'scheduler_lost' ELSE block_reason END
		WHERE status='running' AND lease_expires_at IS NOT NULL AND lease_expires_at < now()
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

// InterruptForeignEvaluationBatches 在服务启动时把由其它实例调度且租约尚未过期的
// running 批次置为 interrupted：旧实例的进程已不在，无论租约是否到期都不能静默
// 续跑。已过期的那部分留给 InterruptExpiredEvaluationBatches，两者在启动时都跑。
// 返回被处置的批次 id。
func (d *DB) InterruptForeignEvaluationBatches(self string) ([]int64, error) {
	rows, err := d.Query(`UPDATE evaluation_batches
		SET status='interrupted', lease_expires_at=NULL, ended_at=now(),
		    block_reason=CASE WHEN block_reason='' THEN 'scheduler_lost' ELSE block_reason END
		WHERE status='running' AND scheduler_owner <> '' AND scheduler_owner <> $1
		  AND (lease_expires_at IS NULL OR lease_expires_at >= now())
		RETURNING id`, self)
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

// RunningAttemptsForBatch 返回仍在运行的尝试（含会话与截止时间）。
func (d *DB) RunningAttemptsForBatch(batchID int64) ([]EvaluationAttempt, error) {
	rows, err := d.Query(`SELECT id,batch_id,item_id,attempt_no,task_id,session_id,status,terminal_reason,
		deadline_at,started_at,ended_at FROM evaluation_attempts
		WHERE batch_id=$1 AND status='running' ORDER BY id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationAttempt{}
	for rows.Next() {
		var a EvaluationAttempt
		if err := rows.Scan(&a.ID, &a.BatchID, &a.ItemID, &a.AttemptNo, &a.TaskID, &a.SessionID,
			&a.Status, &a.Reason, &a.DeadlineAt, &a.StartedAt, &a.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListOwnedRunningBatches 返回由指定实例持有调度租约的进行中批次。
func (d *DB) ListOwnedRunningBatches(owner string) ([]EvaluationBatch, error) {
	rows, err := d.Query(`SELECT id,owner_id,title,status,connection_id,runtime_kind,max_concurrency,max_attempts,
		attempt_timeout_seconds,batch_deadline_at,scheduler_owner,lease_expires_at,block_reason,
		started_at,ended_at,created_at,strategy,worker_limit,role_snapshot,budget,arena_attempt_id FROM evaluation_batches
		WHERE status='running' AND scheduler_owner=$1 ORDER BY id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationBatch{}
	for rows.Next() {
		var b EvaluationBatch
		if err := rows.Scan(&b.ID, &b.OwnerID, &b.Title, &b.Status, &b.ConnectionID, &b.RuntimeKind,
			&b.MaxConcurrency, &b.MaxAttempts, &b.AttemptTimeoutSeconds, &b.BatchDeadlineAt,
			&b.SchedulerOwner, &b.LeaseExpiresAt, &b.BlockReason, &b.StartedAt, &b.EndedAt, &b.CreatedAt,
			&b.Strategy, &b.WorkerLimit, &b.RoleSnapshot, &b.Budget, &b.ArenaAttemptID); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
