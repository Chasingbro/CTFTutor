package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// 逐 attempt 模型预算账本（计划 2026-11-23 U4 / R9 / Model Relay Contract 预算与 key）。
//
// run_model_calls 一行 = 一次 attempt：调用前在同一事务里按「上下文估算上界 + 每请求
// max output」预留，可信 usage 到达后结算；余额不足直接拒绝，不发上游请求。
// 消费按 session 汇总（跨 epoch），重启不清账；死 epoch 的孤儿预留由启动扫描释放。
// 账本只记 token 计数与脱敏错误，不存 key 或提示正文。

const (
	// PlannerWorkerSlot 是 planner 调用的 worker_slot 取值（与 schema 默认一致）。
	PlannerWorkerSlot = -1

	// ModelCallReserved / Settled / UnsettledReleased 是账本关心的状态取值，
	// 与 schema CHECK 一致；failed/canceled 由中继按调用结果写入。
	ModelCallReserved          = "reserved"
	ModelCallSettled           = "settled"
	ModelCallUnsettledReleased = "unsettled_released"

	modelRolePlanner = "planner"
	modelRoleWorker  = "worker"

	// maxModelErrorBytes / maxModelStopReasonBytes 限制脱敏诊断的长度。
	maxModelErrorBytes      = 512
	maxModelStopReasonBytes = 128
)

var (
	// ErrModelBudgetExhausted 表示准入声明的请求数或 token 已用尽。
	ErrModelBudgetExhausted = errors.New("model budget exhausted")
	// ErrModelBudgetInvalid 表示预留参数或预算声明不足（缺上下文上界/每请求 max output）。
	ErrModelBudgetInvalid = errors.New("model budget invalid")
	// ErrModelCallNotFound 表示该 attempt 在账本中不存在。
	ErrModelCallNotFound = errors.New("model call attempt not found")

	modelCallIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	// 先抹掉凭据值本身，再抹掉「头名: 值」形状，避免只吃掉 bearer 关键词而漏掉后面的 key。
	modelSecretValuePattern  = regexp.MustCompile(`(?i)(sk-[A-Za-z0-9_-]{8,}|(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,})`)
	modelSecretHeaderPattern = regexp.MustCompile(`(?i)(api[_-]?key|authorization|access[_-]?token|password|secret|token)["']?\s*[:=]\s*(?:(?:bearer|basic)\s+)?\S+`)
)

// RunBudget 是 collaborative_runs.budget 里账本消费的声明字段。
// 0 表示该维度未声明上限；准入层仍要求 planner_worker 至少声明一份预算。
type RunBudget struct {
	MaxRequests     int64 `json:"max_requests"`
	MaxTokens       int64 `json:"max_tokens"`
	MaxOutputTokens int64 `json:"max_output_tokens"`
}

// CallObservation records lengths only. Diagnostics never contribute to billing.
type CallObservation struct {
	LatencyMS  int64             `json:"latency_ms"`
	System     int64             `json:"system_bytes"`
	History    int64             `json:"history_bytes"`
	Skills     int64             `json:"skill_bytes"`
	Tools      int64             `json:"tool_bytes"`
	Other      int64             `json:"other_bytes"`
	Compaction *CompactionSample `json:"compaction,omitempty"`
}

type CompactionSample struct {
	Count  int `json:"count"`
	Before int `json:"before_estimate"`
	After  int `json:"after_estimate"`
}

// ModelCallUsage 是可信 usage 计数。CacheRead/CacheWrite 只记审计，不计入总量，
// 避免与 input_tokens 重复计费。
type ModelCallUsage struct {
	Observation      *CallObservation `json:"observation,omitempty"`
	InputTokens      int64            `json:"input_tokens"`
	OutputTokens     int64            `json:"output_tokens"`
	CacheReadTokens  int64            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64            `json:"cache_write_tokens,omitempty"`
}

// TotalTokens 是计入预算的用量。
func (u ModelCallUsage) TotalTokens() int64 { return u.InputTokens + u.OutputTokens }

// RunModelCall 镜像 run_model_calls 一行。
type RunModelCall struct {
	ID             int64
	SessionID      int64
	Epoch          int64
	Role           string
	WorkerSlot     int
	IntentID       int64
	ProfileID      int64
	CallID         string
	AttemptNo      int
	Status         string
	ReservedTokens int64
	Usage          ModelCallUsage
	StopReason     string
	ErrorRedacted  string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ModelCallRef 与表唯一键 (session, epoch, worker_slot, call_id, attempt_no) 对齐。
// slot 显式传入：中继按能力固定 slot，跨 slot 的同名 call_id 不得互相结算。
type ModelCallRef struct {
	SessionID  int64
	Epoch      int64
	WorkerSlot int
	CallID     string
	AttemptNo  int
}

// Ref 返回该行的账本键，供结算/释放复用。
func (r RunModelCall) Ref() ModelCallRef {
	return ModelCallRef{SessionID: r.SessionID, Epoch: r.Epoch, WorkerSlot: r.WorkerSlot,
		CallID: r.CallID, AttemptNo: r.AttemptNo}
}

// ReserveModelCallReq 是一次预留输入。ContextTokens 为 0 时用账本的上下文上界；
// MaxOutputTokens 为 0 时用预算声明的每请求 max output。
type ReserveModelCallReq struct {
	ModelCallRef
	Role            string
	IntentID        int64
	ProfileID       int64
	ContextTokens   int64
	MaxOutputTokens int64
}

// BudgetLedger 是某个运行的角色 runtime 预算装饰器对端（planner 与 guest 中继共用一套账）。
type BudgetLedger struct {
	db                *DB
	contextUpperBound int64
}

// NewBudgetLedger 绑定账本。contextUpperBoundTokens 是单次请求上下文 token 上界
// （profile 配置的 context window），用于 guest 无法给出估算时的保守预留。
func NewBudgetLedger(d *DB, contextUpperBoundTokens int64) *BudgetLedger {
	return &BudgetLedger{db: d, contextUpperBound: contextUpperBoundTokens}
}

// Reserve 事务内校验准入余额并写入 reserved 行。同 (session,epoch,slot,call_id,attempt)
// 重复调用返回既有行，不重复消费；余额不足返回 ErrModelBudgetExhausted 且不落行。
func (l *BudgetLedger) Reserve(req ReserveModelCallReq) (*RunModelCall, error) {
	if l == nil || l.db == nil {
		return nil, ErrModelBudgetInvalid
	}
	if err := validateReserveModelCall(req); err != nil {
		return nil, err
	}
	tx, err := l.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	budget, err := l.lockRun(tx, req.SessionID, req.Epoch, true)
	if err != nil {
		return nil, err
	}

	// 幂等：重连重放同一 attempt 直接返回既有行，不再消费额度。
	existing, err := getModelCallTx(tx, req.ModelCallRef)
	if err == nil {
		return existing, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	reserved := req.ContextTokens
	if reserved <= 0 {
		reserved = l.contextUpperBound
	}
	if reserved <= 0 {
		return nil, fmt.Errorf("%w: 缺上下文上界", ErrModelBudgetInvalid)
	}
	out := req.MaxOutputTokens
	if out <= 0 {
		out = budget.MaxOutputTokens
	}
	if out <= 0 {
		return nil, fmt.Errorf("%w: 缺每请求 max output", ErrModelBudgetInvalid)
	}
	reserved += out

	usedTokens, usedCalls, err := modelCallConsumption(tx, req.SessionID)
	if err != nil {
		return nil, err
	}
	if budget.MaxRequests > 0 && usedCalls >= budget.MaxRequests {
		return nil, ErrModelBudgetExhausted
	}
	if budget.MaxTokens > 0 && usedTokens+reserved > budget.MaxTokens {
		return nil, ErrModelBudgetExhausted
	}

	row := &RunModelCall{
		SessionID: req.SessionID, Epoch: req.Epoch, Role: req.Role, WorkerSlot: req.WorkerSlot,
		IntentID: req.IntentID, ProfileID: req.ProfileID, CallID: req.CallID, AttemptNo: req.AttemptNo,
		Status: ModelCallReserved, ReservedTokens: reserved,
	}
	err = tx.QueryRow(`INSERT INTO run_model_calls
		(session_id, epoch, role, worker_slot, intent_id, profile_id, call_id, attempt_no, status, reserved_tokens)
		VALUES ($1,$2,$3,$4,NULLIF($5,0),NULLIF($6,0),$7,$8,'reserved',$9)
		RETURNING id, created_at, updated_at`,
		row.SessionID, row.Epoch, row.Role, row.WorkerSlot, row.IntentID, row.ProfileID,
		row.CallID, row.AttemptNo, row.ReservedTokens).
		Scan(&row.ID, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return row, tx.Commit()
}

// Settle 以可信 usage 结算一次 attempt（reserved→settled）。已终态的 attempt 幂等返回
// 既有行：不重复消费，也不给已释放的预留追补 usage（否则释放后双计）。
// 实际 usage 可能超出预留——已经发出的请求无法回收，只能按实际用量记账。
func (l *BudgetLedger) Settle(ref ModelCallRef, usage ModelCallUsage, stopReason string) (*RunModelCall, error) {
	if l == nil || l.db == nil {
		return nil, ErrModelBudgetInvalid
	}
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.CacheReadTokens < 0 || usage.CacheWriteTokens < 0 {
		return nil, fmt.Errorf("%w: usage 不能为负", ErrModelBudgetInvalid)
	}
	tx, err := l.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := l.lockRun(tx, ref.SessionID, ref.Epoch, false); err != nil {
		return nil, err
	}
	row, err := getModelCallTx(tx, ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrModelCallNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Status != ModelCallReserved {
		return row, nil
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return nil, err
	}
	err = tx.QueryRow(`UPDATE run_model_calls
		SET status='settled', usage=$2, stop_reason=$3
		WHERE id=$1 AND status='reserved'
		RETURNING updated_at`, row.ID, raw, clipModelText(stopReason, maxModelStopReasonBytes)).
		Scan(&row.UpdatedAt)
	if err != nil {
		return nil, err
	}
	row.Status = ModelCallSettled
	row.Usage = usage
	row.StopReason = clipModelText(stopReason, maxModelStopReasonBytes)
	return row, tx.Commit()
}

// Release 把终态且无 usage 的尝试按 unsettled_released 释放并留审计。宽限窗口（如
// 2×调用超时）由中继计时，账本只保证释放幂等；在途尝试不要调用它。
func (l *BudgetLedger) Release(ref ModelCallRef, reason string) (*RunModelCall, error) {
	if l == nil || l.db == nil {
		return nil, ErrModelBudgetInvalid
	}
	tx, err := l.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := l.lockRun(tx, ref.SessionID, ref.Epoch, false); err != nil {
		return nil, err
	}
	row, err := getModelCallTx(tx, ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrModelCallNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.Status != ModelCallReserved {
		return row, nil
	}
	redacted := redactModelError(reason)
	err = tx.QueryRow(`UPDATE run_model_calls
		SET status='unsettled_released', error_redacted=$2
		WHERE id=$1 AND status='reserved'
		RETURNING updated_at`, row.ID, redacted).Scan(&row.UpdatedAt)
	if err != nil {
		return nil, err
	}
	row.Status = ModelCallUnsettledReleased
	row.ErrorRedacted = redacted
	return row, tx.Commit()
}

// ReleaseStaleReserved 宽限回收：释放超过 grace 仍未结算的 reserved 预留（断流/取消/
// 无 usage 的终态尝试）。在途断流先保留预留（供应商可能已计费），经此有界宽限后才释放，
// 避免流处理函数立即释放造成预算超发。由回收任务周期调用，不在流路径内立即释放。
func (l *BudgetLedger) ReleaseStaleReserved(sessionID int64, grace time.Duration) (int64, error) {
	if l == nil || l.db == nil || grace <= 0 {
		return 0, ErrModelBudgetInvalid
	}
	res, err := l.db.Exec(`UPDATE run_model_calls
		SET status='unsettled_released', error_redacted='grace_expired'
		WHERE session_id=$1 AND status='reserved' AND updated_at < now()-make_interval(secs => $2)`,
		sessionID, int(grace.Seconds()))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RecoverOrphanReservations 平台启动扫描孤儿预留（U7）：释放会话已终态、或超过宽限
// 仍 reserved 的预留。进程重启后活跃 epoch 的孤儿若不再起 planner 也能回收。返回释放条数。
func (l *BudgetLedger) RecoverOrphanReservations(grace time.Duration) (int64, error) {
	if l == nil || l.db == nil || grace <= 0 {
		return 0, ErrModelBudgetInvalid
	}
	res, err := l.db.Exec(`UPDATE run_model_calls
		SET status='unsettled_released', error_redacted='startup_orphan'
		WHERE status='reserved' AND (
		  updated_at < now()-make_interval(secs => $1)
		  OR session_id IN (SELECT id FROM agent_sessions WHERE status NOT IN ('open','awaiting_reply'))
		)`, int(grace.Seconds()))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RecoverDeadEpoch 释放死 epoch 的孤儿 reserved 预留：session 已不在活跃态或 lease_epoch
// 已前进时才释放，活 epoch 的在途预留原样保留。返回释放条数。
func (l *BudgetLedger) RecoverDeadEpoch(sessionID, epoch int64) (int64, error) {
	if l == nil || l.db == nil {
		return 0, ErrModelBudgetInvalid
	}
	res, err := l.db.Exec(`UPDATE run_model_calls c
		SET status='unsettled_released', error_redacted='dead_epoch_recovered'
		WHERE c.session_id=$1 AND c.epoch=$2 AND c.status='reserved'
		  AND NOT EXISTS (SELECT 1 FROM agent_sessions s
		                  WHERE s.id=c.session_id AND s.lease_epoch=c.epoch
		                    AND s.status IN ('open','awaiting_reply'))`, sessionID, epoch)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// lockRun 锁住运行账本行以串行化并发预留/结算（两 slot 抢最后预算时不越过准入）。
// requireActive 时校验 session 活跃且 lease_epoch 匹配；结算/释放只做串行化。
func (l *BudgetLedger) lockRun(tx *sql.Tx, sessionID, epoch int64, requireActive bool) (RunBudget, error) {
	var budgetRaw []byte
	var status string
	var leaseEpoch int64
	err := tx.QueryRow(`SELECT cr.budget, s.status, s.lease_epoch
		FROM collaborative_runs cr JOIN agent_sessions s ON s.id=cr.session_id
		WHERE cr.session_id=$1 FOR UPDATE OF cr`, sessionID).Scan(&budgetRaw, &status, &leaseEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return RunBudget{}, ErrRunStopped
	}
	if err != nil {
		return RunBudget{}, err
	}
	if requireActive {
		if status != "open" && status != "awaiting_reply" {
			return RunBudget{}, ErrRunStopped
		}
		if leaseEpoch != epoch {
			return RunBudget{}, ErrStaleAssignment
		}
	}
	var budget RunBudget
	if len(budgetRaw) > 0 {
		// 预算 JSON 允许后续版本追加字段（并发/时限），这里只取账本消费的三个维度。
		if err := json.Unmarshal(budgetRaw, &budget); err != nil {
			return RunBudget{}, fmt.Errorf("%w: budget JSON", ErrModelBudgetInvalid)
		}
	}
	return budget, nil
}

// modelCallConsumption 汇总本 session（跨 epoch）已占用额度：reserved 记预留值，
// settled 记可信 usage，其余终态不占额度。
func modelCallConsumption(tx *sql.Tx, sessionID int64) (tokens, calls int64, err error) {
	rows, err := tx.Query(`SELECT status, reserved_tokens, usage FROM run_model_calls WHERE session_id=$1`, sessionID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var reserved int64
		var raw []byte
		if err := rows.Scan(&status, &reserved, &raw); err != nil {
			return 0, 0, err
		}
		switch status {
		case ModelCallReserved:
			tokens += reserved
			calls++
		case ModelCallSettled:
			var usage ModelCallUsage
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &usage); err != nil {
					return 0, 0, err
				}
			}
			tokens += usage.TotalTokens()
			calls++
		}
	}
	return tokens, calls, rows.Err()
}

func getModelCallTx(tx *sql.Tx, ref ModelCallRef) (*RunModelCall, error) {
	var (
		row     RunModelCall
		intent  sql.NullInt64
		profile sql.NullInt64
		raw     []byte
	)
	err := tx.QueryRow(`SELECT id, session_id, epoch, role, worker_slot, intent_id, profile_id,
		call_id, attempt_no, status, reserved_tokens, usage, stop_reason, error_redacted,
		created_at, updated_at
		FROM run_model_calls
		WHERE session_id=$1 AND epoch=$2 AND worker_slot=$3 AND call_id=$4 AND attempt_no=$5
		FOR UPDATE`,
		ref.SessionID, ref.Epoch, ref.WorkerSlot, ref.CallID, ref.AttemptNo).
		Scan(&row.ID, &row.SessionID, &row.Epoch, &row.Role, &row.WorkerSlot, &intent, &profile,
			&row.CallID, &row.AttemptNo, &row.Status, &row.ReservedTokens, &raw,
			&row.StopReason, &row.ErrorRedacted, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return nil, err
	}
	row.IntentID = intent.Int64
	row.ProfileID = profile.Int64
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &row.Usage); err != nil {
			return nil, err
		}
	}
	return &row, nil
}

func validateReserveModelCall(req ReserveModelCallReq) error {
	if req.SessionID <= 0 || req.Epoch <= 0 {
		return fmt.Errorf("%w: 缺 session/epoch", ErrModelBudgetInvalid)
	}
	if !modelCallIDPattern.MatchString(req.CallID) {
		return fmt.Errorf("%w: call_id %q", ErrModelBudgetInvalid, req.CallID)
	}
	if req.AttemptNo <= 0 {
		return fmt.Errorf("%w: attempt_no 必须为正", ErrModelBudgetInvalid)
	}
	switch req.Role {
	case modelRolePlanner:
		if req.WorkerSlot != PlannerWorkerSlot {
			return fmt.Errorf("%w: planner 的 worker_slot 必须是 %d", ErrModelBudgetInvalid, PlannerWorkerSlot)
		}
	case modelRoleWorker:
		if req.WorkerSlot < 0 {
			return fmt.Errorf("%w: worker 的 worker_slot 必须非负", ErrModelBudgetInvalid)
		}
	default:
		return fmt.Errorf("%w: 角色 %q", ErrModelBudgetInvalid, req.Role)
	}
	return nil
}

// redactModelError 脱敏诊断文本：去掉疑似凭据，压平换行并截断。
func redactModelError(msg string) string {
	s := strings.TrimSpace(msg)
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	s = modelSecretValuePattern.ReplaceAllString(s, "[redacted]")
	s = modelSecretHeaderPattern.ReplaceAllString(s, "[redacted]")
	return clipModelText(s, maxModelErrorBytes)
}

// clipModelText 按 rune 边界截断，避免切出半个 UTF-8 字符。
func clipModelText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}
