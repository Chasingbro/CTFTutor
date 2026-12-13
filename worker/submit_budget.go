package worker

import (
	"sync"
	"time"
)

// SubmissionBudget 是一题的提交预算（hardening A3）：上限 + 最小间隔，
// 意图循环的 submit_flag 工具与 supervisor 收尾提交共用同一实例。
// 409 duplicate 是幂等结论，不占额度（调用方 Rollback）。
type SubmissionBudget struct {
	Cap      int
	Interval time.Duration

	mu   sync.Mutex
	used int
	last time.Time
}

// NewSubmissionBudget 构造预算；cap<=0 视为不可提交。
func NewSubmissionBudget(cap int, interval time.Duration) *SubmissionBudget {
	return &SubmissionBudget{Cap: cap, Interval: interval}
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

// Commit 记一次已发生的提交（ accepted 或普通 rejected）。
func (b *SubmissionBudget) Commit(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used++
	b.last = now
}

// Rollback 撤销一次不占额度的提交（409 duplicate）。
func (b *SubmissionBudget) Rollback() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used > 0 {
		b.used--
	}
}

// Remaining 返回剩余额度。
func (b *SubmissionBudget) Remaining() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Cap - b.used
}
