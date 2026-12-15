package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"iter"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// planner 预算 decorator（计划 2026-11-23 U4 / Model Relay Contract 预算与 key）。
//
// 包装本轮运行的 planner provider：goals/critic/压缩摘要等辅助调用与主规划共用
// 一本账（db.BudgetLedger），逐调用预留/结算。coach/kb-extract/mainagent 的 runtime
// **不包装**本 decorator，因此不计入本轮预算、也不被其限额阻断（R9 分别记账）。
// U7 planner-only 引擎把角色 runtime 的 provider 经 WrapPlannerBudget 接入。

// ErrBudgetOutcomeUnknown 表示幂等命中已结算调用，无法重放历史响应。
var ErrBudgetOutcomeUnknown = errors.New("budget outcome_unknown")

func budgetCallID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return "pc-" + hex.EncodeToString(buf)
}

// budgetProvider 是带预算记账的 llm.Provider 包装。slot 固定 -1（planner）。
type budgetProvider struct {
	inner     llm.Provider
	ledger    *db.BudgetLedger
	sessionID int64
	epoch     int64
	profileID int64
	maxOutput int64
}

// WrapPlannerBudget 把 planner provider 接入运行预算账本。contextUpperBoundTokens
// 取 profile context window；maxOutputTokens 是每请求输出上限（预算声明）。
func WrapPlannerBudget(inner llm.Provider, pg *db.DB, sessionID, epoch, profileID, contextUpperBoundTokens, maxOutputTokens int64) llm.Provider {
	return &budgetProvider{
		inner: inner, ledger: db.NewBudgetLedger(pg, contextUpperBoundTokens),
		sessionID: sessionID, epoch: epoch, profileID: profileID, maxOutput: maxOutputTokens,
	}
}

func (p *budgetProvider) reserve() (db.ModelCallRef, error) {
	ref := db.ModelCallRef{SessionID: p.sessionID, Epoch: p.epoch, WorkerSlot: -1, CallID: budgetCallID(), AttemptNo: 1}
	call, err := p.ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: ref, Role: "planner", ProfileID: p.profileID, MaxOutputTokens: p.maxOutput,
	})
	if err != nil {
		return db.ModelCallRef{}, err
	}
	if call.Status == "settled" || call.Status == "unsettled_released" {
		return db.ModelCallRef{}, ErrBudgetOutcomeUnknown
	}
	return ref, nil
}

func (p *budgetProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	ref, err := p.reserve()
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	started := time.Now()
	msg, stop, usage, callErr := p.inner.Complete(ctx, req)
	if callErr != nil {
		// 上游失败：保留预留交宽限回收（可能已计费），不立即释放。
		return llm.Message{}, "", llm.Usage{}, callErr
	}
	// 仅在可信 usage 到达时结算；无 usage 保留预留交宽限回收，不零结算解除预留。
	if usage.InputTokens > 0 || usage.OutputTokens > 0 {
		_, _ = p.ledger.Settle(ref, observedUsage(req, usage, time.Since(started)), stop)
	}
	return msg, stop, usage, nil
}

func (p *budgetProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		ref, err := p.reserve()
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		var lastUsage llm.Usage
		var stop string
		started := time.Now()
		for ev, e := range p.inner.Stream(ctx, req) {
			if e != nil {
				// 在途断流：保留预留（供应商可能已计费），交宽限回收，不立即释放。
				yield(llm.StreamEvent{}, e)
				return
			}
			if ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 {
				lastUsage = ev.Usage
			}
			if ev.StopReason != "" {
				stop = ev.StopReason
			}
			if !yield(ev, nil) {
				// 消费方取消：在途保留预留交宽限回收。
				return
			}
		}
		if lastUsage.InputTokens > 0 || lastUsage.OutputTokens > 0 {
			_, _ = p.ledger.Settle(ref, observedUsage(req, lastUsage, time.Since(started)), stop)
		}
		// 无 usage：保留预留交宽限回收（ReleaseStaleReserved），不按零用量立即释放。
	}
}

// observedUsage only counts public text and tool payload sizes. Unlabelled user
// messages cannot reliably distinguish a task statement from retrieved text.
func observedUsage(req llm.CompletionRequest, usage llm.Usage, elapsed time.Duration) db.ModelCallUsage {
	o := &db.CallObservation{LatencyMS: elapsed.Milliseconds()}
	if c := req.Compaction; c != nil {
		o.Compaction = &db.CompactionSample{Count: c.Count, Before: c.Before, After: c.After}
	}
	for _, s := range req.System {
		o.System += int64(len(s))
	}
	for _, m := range req.Messages {
		_, skill := llm.SkillInvocationName(m)
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolResult:
				for _, child := range b.Content {
					if child.Type == llm.BlockText {
						o.Tools += int64(len(child.Text))
					}
				}
			case llm.BlockToolUse:
				o.Tools += int64(len(b.Name) + len(b.Input))
			case llm.BlockText:
				n := int64(len(b.Text))
				switch {
				case skill:
					o.Skills += n
				case m.Role == llm.RoleAssistant:
					o.History += n
				default:
					o.Other += n
				}
			}
		}
	}
	return db.ModelCallUsage{InputTokens: int64(usage.InputTokens), OutputTokens: int64(usage.OutputTokens),
		CacheReadTokens: int64(usage.CacheReadTokens), CacheWriteTokens: int64(usage.CacheWriteTokens), Observation: o}
}
