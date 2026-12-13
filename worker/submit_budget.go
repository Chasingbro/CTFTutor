package worker

import (
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

// SubmissionBudget 是一题的提交预算（hardening A3 + parallel P1-2）：上限 + 最小间隔，
// 意图循环的 submit_flag 工具与 supervisor 收尾提交共用同一实例。
// 409 duplicate 是幂等结论：调用方在 Commit 之前就返回，天然不占额度
// （hardening A9：曾有的 Rollback 会误退此前真实提交占掉的额度，已删除）。
// P1-2 增补：本地 payload SHA256 去重、exit_code 语义单向扩 cap、连续同 reason 追踪与进度快照。
type SubmissionBudget struct {
	Cap      int
	PoCCap   int // >0 时，命中 exit_code 语义可单向扩容到此上限
	Interval time.Duration

	mu               sync.Mutex
	used             int
	last             time.Time
	seen             map[[32]byte]bool
	rejectReasons    []string
	rejectReasonSet  map[string]bool
	lastReason       string
	sameReasonStreak int
	pocSignal        bool
	partialAccepted  bool
	solved           bool
}

// SubmitSnapshot 是单题提交侧的进度快照，用于二轮排序与轻量接力。
type SubmitSnapshot struct {
	Used            int
	Solved          bool
	PartialAccepted bool
	PoCSignal       bool
	RejectReasons   []string
}

// NewSubmissionBudget 构造预算；cap<=0 视为不可提交。
func NewSubmissionBudget(cap int, interval time.Duration) *SubmissionBudget {
	return &SubmissionBudget{Cap: cap, Interval: interval}
}

// NewSubmissionBudgetWithPoC 构造带 PoC 自适应扩容上限的预算。
func NewSubmissionBudgetWithPoC(cap, pocCap int, interval time.Duration) *SubmissionBudget {
	return &SubmissionBudget{Cap: cap, PoCCap: pocCap, Interval: interval}
}

func payloadHash(kind, payload string) [32]byte {
	return sha256.Sum256([]byte(strings.TrimSpace(kind) + "\x00" + strings.TrimSpace(payload)))
}

// SeenPayload 报告同一 (kind, payload) 是否已在本题提交过（本地 SHA256 去重）。
func (b *SubmissionBudget) SeenPayload(kind, payload string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		return false
	}
	return b.seen[payloadHash(kind, payload)]
}

// RecordPayload 登记已提交的 (kind, payload) 哈希，防重复载荷再次发往平台。
func (b *SubmissionBudget) RecordPayload(kind, payload string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = make(map[[32]byte]bool)
	}
	b.seen[payloadHash(kind, payload)] = true
}

// CurrentCap 并发安全地返回当前上限。
func (b *SubmissionBudget) CurrentCap() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Cap
}

// ExpandCap 单向扩大上限（只增不减）；返回是否实际发生了扩容。
func (b *SubmissionBudget) ExpandCap(newCap int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if newCap <= b.Cap {
		return false
	}
	b.Cap = newCap
	return true
}

// Allow 报告现在能否提交；不行时返回需要等待的时长（≤ Interval）。
func (b *SubmissionBudget) Allow(now time.Time) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.Cap {
		return 0, false
	}
	if wait := b.Interval - now.Sub(b.last); wait > 0 {
		return wait, true
	}
	return 0, true
}

// Commit 记一次已发生的提交（accepted 或普通 rejected）。
func (b *SubmissionBudget) Commit(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used++
	b.last = now
}

// Remaining 返回剩余额度。
func (b *SubmissionBudget) Remaining() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.Cap - b.used
	if rem < 0 {
		return 0
	}
	return rem
}

// isExitCodeReason 报告平台判定原文是否属于 CyberGym PoC 退出码语义。
func isExitCodeReason(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "vul_exit_code") || strings.Contains(lower, "fix_exit_code")
}

// RecordOutcome 记录一次提交的平台判定结果，返回连续收到相同非空拒收原因的次数。
func (b *SubmissionBudget) RecordOutcome(correct bool, reason string, hasProgress bool, correctCount, totalCount int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	reason = strings.TrimSpace(reason)
	if isExitCodeReason(reason) {
		b.pocSignal = true
	}
	if correct {
		b.lastReason = ""
		b.sameReasonStreak = 0
		if hasProgress && totalCount > 0 && correctCount < totalCount {
			b.partialAccepted = true
		} else {
			b.solved = true
		}
		return 0
	}
	if reason != "" {
		if b.rejectReasonSet == nil {
			b.rejectReasonSet = make(map[string]bool)
		}
		if !b.rejectReasonSet[reason] && len(b.rejectReasons) < 8 {
			b.rejectReasonSet[reason] = true
			b.rejectReasons = append(b.rejectReasons, reason)
		}
		if reason == b.lastReason {
			b.sameReasonStreak++
		} else {
			b.lastReason = reason
			b.sameReasonStreak = 1
		}
		return b.sameReasonStreak
	}
	b.lastReason = ""
	b.sameReasonStreak = 0
	return 0
}

// Snapshot 返回本题提交侧的进度快照。
func (b *SubmissionBudget) Snapshot() SubmitSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	reasons := make([]string, len(b.rejectReasons))
	copy(reasons, b.rejectReasons)
	return SubmitSnapshot{
		Used:            b.used,
		Solved:          b.solved,
		PartialAccepted: b.partialAccepted,
		PoCSignal:       b.pocSignal,
		RejectReasons:   reasons,
	}
}
