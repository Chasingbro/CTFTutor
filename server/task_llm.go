package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/llmrec"
)

type taskAgentBundle struct {
	runtime        *taskLLMRuntime // goal decomposition runtime
	plannerRuntime *taskLLMRuntime
	workerRuntime  *taskLLMRuntime
	mainRuntime    *taskLLMRuntime
	pl             *agent.Planner
	wk             *agent.Worker
	main           *agent.MainAgent
}

type llmAuditProfile struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
	Model  string `json:"model"`
}

type llmTransitionAudit struct {
	Mode     string           `json:"mode"` // automatic | manual | exhausted
	Reason   string           `json:"reason"`
	Previous *llmAuditProfile `json:"previous,omitempty"`
	Next     *llmAuditProfile `json:"next,omitempty"`
}

type llmActivityMetadata struct {
	LLMTransition llmTransitionAudit `json:"llm_transition"`
}

type taskLLMRuntime struct {
	s             *Server
	taskID        string
	agentKey      string
	collabRef     *collabRunRef // 协作 planner 私有句柄绑定的不可变运行身份（nil = 普通按 task 解析）
	planningOwner string        // 非空时额外核对该会话当前规划租约仍由本 owner 持有
}

type taskLLMError struct {
	taskID         string
	chainExhausted bool
	cause          error
}

func (e *taskLLMError) Error() string {
	if e.chainExhausted {
		return fmt.Sprintf("task %s LLM profile chain exhausted: %v", e.taskID, e.cause)
	}
	return e.cause.Error()
}

func (e *taskLLMError) Unwrap() error { return e.cause }

func isTaskLLMRuntimeError(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target)
}

func isTaskLLMChainExhausted(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target) && target.chainExhausted
}

// isQuotaExhaustedError is intentionally strict. A generic 429, auth error,
// network failure, or 5xx does not rotate providers; the response must explicitly
// identify quota, credits, billing balance, or payment exhaustion.
func isQuotaExhaustedError(err error) bool {
	return err != nil && agent.IsQuotaExhaustedMessage(err.Error())
}

type taskLLMSelection struct {
	task      *Task
	profileID int64
	revision  int64
	provider  llm.Provider
	// retry 是这次选中的配置解析出来的重试参数(profile 覆盖 → 全局策略 → 内置默认)。
	// 同 provider 安全窗口重试按它走,所以换了 profile 就换一套重试节奏。
	retry agent.RetryConfig
}

type taskLLMStreamHooks struct {
	current    func() (taskLLMSelection, error)
	exhaust    func(taskLLMSelection, error) (db.TaskLLMTransition, error)
	transition func(taskLLMSelection, db.TaskLLMTransition, error)
	// provider 按角色给选中的 provider 再包一层（协作运行的预算 decorator）。
	// nil = 原样使用选中的 provider。
	provider func(taskLLMSelection) (llm.Provider, error)
}

// roleProvider 解析本次调用实际要用的 provider；包装失败必须是硬错误，
// 不能退回未记账的 provider。
func (h taskLLMStreamHooks) roleProvider(sel taskLLMSelection) (llm.Provider, error) {
	if h.provider == nil {
		return sel.provider, nil
	}
	return h.provider(sel)
}

// current resolves the provider this role runs on, by precedence:
// Agent 绑定 → 任务 LLM 配置链 → 全局/环境配置。
// 绑定优先于任务链：某个角色被显式指定了模型，就一直跑在那个模型上；绑定不存在或
// 构建失败时才降级到任务链，任务链为空时再降级到全局配置。
// 返回的 profile id 只有走任务链时才非零 —— streamTaskLLM 以此判断额度错误是否
// 应该推进任务的故障转移状态（绑定/全局路径不改任务链状态，沿用既有语义）。
func (r *taskLLMRuntime) current() (taskLLMSelection, error) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return taskLLMSelection{}, err
	}
	pt, err := r.s.m.pg.GetTask(taskNum)
	if err != nil {
		return taskLLMSelection{}, err
	}
	if pt == nil {
		return taskLLMSelection{}, fmt.Errorf("task %s not found", r.taskID)
	}
	r.s.syncTaskLLMState(pt)
	t, _ := r.s.m.Task(r.taskID)
	sel := taskLLMSelection{task: t, revision: pt.LLMChainRevision}
	// 协作 planner/goals 优先用运行绑定的协作 profile（绕过 binding/pool/global），
	// 解析失败 fail-closed 报错，不静默降级宿主。若 runtime 已固定绑定 collabRef，
	// 则直接按该不可变运行身份校验并解析，绝不读取同题后续新运行的 profile。
	var (
		cprov llm.Provider
		ccfg  agent.Config
		cok   bool
		cerr  error
	)
	if r.collabRef != nil {
		cprov, ccfg, cok, cerr = r.s.collabRoleProviderForRef(r.collabRef, r.planningOwner, r.agentKey)
	} else {
		cprov, ccfg, cok, cerr = r.s.collabRoleProvider(r.taskID, r.agentKey)
	}
	if cerr != nil {
		return sel, cerr
	} else if cok {
		sel.provider, sel.retry = cprov, ccfg.Retry
		return sel, nil
	}
	if prov, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		sel.provider, sel.retry = prov, cfg.Retry
		return sel, nil
	}
	if len(pt.LLMProfileIDs) > 0 {
		if pt.ActiveLLMProfileID == nil {
			return sel, &taskLLMError{taskID: r.taskID, chainExhausted: true, cause: errors.New("all selected profiles are quota exhausted")}
		}
		sel.profileID = *pt.ActiveLLMProfileID
		prov, cfg, ok := r.s.providerForProfile(sel.profileID)
		if !ok {
			return sel, fmt.Errorf("LLM profile #%d is missing or invalid", sel.profileID)
		}
		sel.provider, sel.retry = prov, cfg.Retry
		return sel, nil
	}
	prov, cfg, ok := r.s.globalProvider()
	if !ok {
		return sel, fmt.Errorf("task %s has no available fallback LLM provider", r.taskID)
	}
	sel.provider, sel.retry = prov, cfg.Retry
	return sel, nil
}

// activeCfg resolves the task's currently-active LLM config, mirroring current()'s
// source precedence (agent binding → active chain profile → global). Read-only and
// best-effort: ok=false when nothing resolves, leaving the per-setting fallback to
// the caller. If failover switches profiles, the change takes effect on the next
// agent run (a fresh Session is built per run in captureRun).
func (r *taskLLMRuntime) activeCfg() (agent.Config, bool) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return agent.Config{}, false
	}
	pt, err := r.s.m.pg.GetTask(taskNum)
	if err != nil || pt == nil {
		return agent.Config{}, false
	}
	var (
		ccfg agent.Config
		cok  bool
		cerr error
	)
	if r.collabRef != nil {
		_, ccfg, cok, cerr = r.s.collabRoleProviderForRef(r.collabRef, r.planningOwner, r.agentKey)
	} else {
		_, ccfg, cok, cerr = r.s.collabRoleProvider(r.taskID, r.agentKey)
	}
	if cerr != nil {
		return agent.Config{}, false
	} else if cok {
		return ccfg, true
	}
	if _, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return cfg, true
	}
	if len(pt.LLMProfileIDs) > 0 && pt.ActiveLLMProfileID != nil {
		if _, cfg, ok := r.s.providerForProfile(*pt.ActiveLLMProfileID); ok {
			return cfg, true
		}
	}
	if _, cfg, ok := r.s.globalProvider(); ok {
		return cfg, true
	}
	return agent.Config{}, false
}

// nonStreaming reports whether the task's currently-active LLM source is set to
// non-streaming. Unresolvable → streaming (false), the safe default.
func (r *taskLLMRuntime) nonStreaming() bool {
	cfg, ok := r.activeCfg()
	return ok && !cfg.Stream
}

// maxTokens returns the currently-active source's per-reply output cap.
// Unresolvable → 0, i.e. send no cap, matching the pre-setting behaviour.
func (r *taskLLMRuntime) maxTokens() int {
	cfg, _ := r.activeCfg() // 未解析出配置时是零值 0
	return cfg.MaxTokens
}

func parseTaskID(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid task id %q", id)
	}
	return n, nil
}

// streamHooks builds the failover/exhaustion callbacks shared by Stream and
// Complete: how to read the current profile selection, how to mark it quota
// exhausted, and how to emit a failover transition.
func (r *taskLLMRuntime) streamHooks() taskLLMStreamHooks {
	return taskLLMStreamHooks{
		current:  r.current,
		provider: r.budgetProvider,
		exhaust: func(selection taskLLMSelection, cause error) (db.TaskLLMTransition, error) {
			taskNum, _ := parseTaskID(r.taskID)
			transition, err := r.s.m.pg.MarkTaskLLMProfileQuotaExhaustedAtRevision(taskNum, selection.profileID, selection.revision, cause.Error())
			if err != nil {
				return transition, err
			}
			if pt, getErr := r.s.m.pg.GetTask(taskNum); getErr == nil && pt != nil {
				r.s.syncTaskLLMState(pt)
			}
			return transition, nil
		},
		transition: func(selection taskLLMSelection, transition db.TaskLLMTransition, cause error) {
			r.s.emitTaskLLMTransition(selection.task, transition, cause)
		},
	}
}

func (r *taskLLMRuntime) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	return streamTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

// Complete is the non-streaming counterpart of Stream. A non-streaming call is
// atomic — it never delivers partial output — so every failure is safe to retry
// on the same provider or fail over to the next profile without risking
// duplicated model output or tool execution (the "committed" bookkeeping the
// streaming path needs is unnecessary here).
func (r *taskLLMRuntime) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	return completeTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

func completeTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) (llm.Message, string, llm.Usage, error) {
	for {
		selection, err := hooks.current()
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		provider, err := hooks.roleProvider(selection)
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		var (
			msg     llm.Message
			sr      string
			usage   llm.Usage
			callErr error
		)
		// 同 provider 安全窗口重试:非流式调用要么整体成功、要么整体失败,没有
		// 中途已交付输出的问题,所以任何瞬时失败都可原样重试。
		retries, backoffOf := sameProviderRetryPolicy(selection.retry)
		for attempt := 0; ; attempt++ {
			msg, sr, usage, callErr = provider.Complete(ctx, req)
			if callErr != nil && ctx.Err() == nil &&
				attempt < retries && isRetryableStreamError(callErr) {
				backoff := backoffOf(attempt)
				log.Printf("[task-llm] task %s 非流式调用失败,%v 后同 provider 重试 (%d/%d): %v",
					taskID, backoff, attempt+1, retries, callErr)
				if sleepCtx(ctx, backoff) {
					break // 退避期间 ctx 取消 → 停止重试
				}
				continue
			}
			break
		}
		if callErr == nil {
			return msg, sr, usage, nil
		}
		// profileID=0: 显式链已被清空;非额度错误:透传。二者都不改任务 failover 状态。
		if selection.profileID == 0 || !isQuotaExhaustedError(callErr) {
			return llm.Message{}, "", llm.Usage{}, callErr
		}
		transition, markErr := hooks.exhaust(selection, callErr)
		if markErr != nil {
			return llm.Message{}, "", llm.Usage{}, fmt.Errorf("mark profile quota exhausted after %v: %w", callErr, markErr)
		}
		if transition.Advanced && !transition.Stale && hooks.transition != nil {
			hooks.transition(selection, transition, callErr)
		}
		if !transition.Stale && transition.NextProfileID == nil {
			return llm.Message{}, "", llm.Usage{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: callErr}
		}
		// 没有任何输出交付给调用方,换下一个 profile 重放同一逻辑请求是安全的。
	}
}

func streamTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for {
			selection, err := hooks.current()
			if err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			provider, err := hooks.roleProvider(selection)
			if err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			committed := false
			var pending []llm.StreamEvent
			var streamErr error
			retries, backoffOf := sameProviderRetryPolicy(selection.retry)
			// 同 provider 安全窗口重试:committed 之前(还没向调用方交付任何输出)
			// 的瞬时失败可以原样重放,不会重复模型输出或工具执行。committed 之后、
			// ctx 取消、或确定性/额度错误则跳出,交给下方原有的透传/故障转移逻辑。
			for attempt := 0; ; attempt++ {
				committed = false
				pending = nil
				streamErr = nil
				for event, err := range provider.Stream(ctx, req) {
					if err != nil {
						streamErr = err
						break
					}
					if !committed && !streamEventCommitsOutput(event) {
						pending = append(pending, event)
						continue
					}
					if !committed {
						for _, buffered := range pending {
							if !yield(buffered, nil) {
								return
							}
						}
						pending = nil
						committed = true
					}
					if !yield(event, nil) {
						return
					}
				}
				if streamErr != nil && !committed && ctx.Err() == nil &&
					attempt < retries && isRetryableStreamError(streamErr) {
					backoff := backoffOf(attempt)
					log.Printf("[task-llm] task %s 提交前流失败,%v 后同 provider 重试 (%d/%d): %v",
						taskID, backoff, attempt+1, retries, streamErr)
					if sleepCtx(ctx, backoff) {
						break // 退避期间 ctx 取消 → 停止重试
					}
					continue
				}
				break
			}
			if streamErr == nil {
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				return
			}
			// profileID=0 means the explicit chain was cleared while this stable task
			// bundle was still in use. Agent/global fallback errors follow the legacy
			// behavior and never mutate task failover state.
			if selection.profileID == 0 || !isQuotaExhaustedError(streamErr) {
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				yield(llm.StreamEvent{}, streamErr)
				return
			}
			transition, markErr := hooks.exhaust(selection, streamErr)
			if markErr != nil {
				cause := fmt.Errorf("mark profile quota exhausted after %v: %w", streamErr, markErr)
				if committed {
					// Output may already have driven tool execution. Report the persistence
					// failure, but classify it as router-handled so the worker does not
					// replay the entire intent and duplicate those side effects.
					yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, cause: cause})
				} else {
					yield(llm.StreamEvent{}, cause)
				}
				return
			}
			if transition.Advanced && !transition.Stale && hooks.transition != nil {
				hooks.transition(selection, transition, streamErr)
			}
			if committed || (!transition.Stale && transition.NextProfileID == nil) {
				yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: streamErr})
				return
			}
			// No event reached the caller, so replaying the same logical request on
			// the next profile cannot duplicate model output or tool execution.
		}
	}
}

func streamEventCommitsOutput(event llm.StreamEvent) bool {
	switch event.Type {
	case llm.SETextDelta, llm.SEThinkingDelta, llm.SEToolInputJSON:
		return event.Text != ""
	case llm.SEToolUseStart, llm.SEMessageDelta, llm.SEMessageStop:
		return true
	default:
		return false
	}
}

// 提交前安全窗口内、对同一 provider 的【默认】重试次数。SDK 的 doStream 只重试建连
// 阶段(拿到 200 之前);流一旦开始,中途断流 / overloaded / 流内 429 等瞬时故障会直接
// 冒泡成 model_error,零重试。只要一个 token 都还没交给调用方(!committed),重放
// 完全相同的请求就不会重复模型输出或工具副作用,因此这里补一层同 provider 退避重试,
// 把这类抖动挡在意图整体重跑之前。可被 LLM 配置的重试覆盖/全局重试策略改写。
const sameProviderStreamRetries = 2

// sameProviderRetryBackoff 是第 attempt 次重试前的【默认】退避(0.5s、1s…,上限 4s),
// 与 SDK 的指数梯度同风格但封顶更小,避免拖住 worker 的收尾/取消响应。
// 以变量形式暴露,便于测试将退避置零。
var sameProviderRetryBackoff = func(attempt int) time.Duration {
	return min(500*time.Millisecond*(1<<attempt), 4*time.Second)
}

// sameProviderRetryPolicy 解析这次调用用哪套同 provider 重试参数:配置里设了次数就
// 用配置的(负数 = 关掉这层重试),设了间隔就把指数退避换成固定间隔,两者都没设时
// 与改可配之前逐字节一致。
func sameProviderRetryPolicy(r agent.RetryConfig) (retries int, backoff func(int) time.Duration) {
	retries, backoff = sameProviderStreamRetries, sameProviderRetryBackoff
	if r.StreamAttempts != 0 {
		retries = max(r.StreamAttempts, 0)
	}
	if r.StreamInterval > 0 {
		d := r.StreamInterval
		backoff = func(int) time.Duration { return d }
	}
	return retries, backoff
}

// isRetryableStreamError 判断「提交前的流失败」是否值得在同一 provider 上重放。
// 瞬时的传输中断 / 供应商过载 / 限流会自行恢复,可安全重试;而以下三类不重试:
//   - 额度耗尽:交给 profile 故障转移处理,别在这里白烧重试
//   - 上下文过长:相同请求重放也没用,交给 harness 的 reactive 压缩兜底
//   - 4xx 确定性拒绝(400/401/403/404/422):到哪个 provider 都一样会失败
func isRetryableStreamError(err error) bool {
	if err == nil {
		return false
	}
	if isQuotaExhaustedError(err) {
		return false
	}
	// 预算耗尽/运行停止/profile 轮换是确定性拒绝，重试无益且浪费退避（C3）。
	if errors.Is(err, db.ErrModelBudgetExhausted) || errors.Is(err, db.ErrRunStopped) || errors.Is(err, ErrProfileRotated) {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "too long") || strings.Contains(s, "context length") ||
		strings.Contains(s, "context_length") || strings.Contains(s, "maximum context") ||
		strings.Contains(s, "status 413") {
		return false
	}
	for _, code := range []string{"status 400", "status 401", "status 403", "status 404", "status 422"} {
		if strings.Contains(s, code) {
			return false
		}
	}
	// 其余(传输 reset/EOF/timeout、408/429/5xx、流内 error 事件如 anthropic
	// overloaded_error 等)一律视为瞬时,允许重试。
	return true
}

// CompactionWindow mirrors current()'s precedence so the context window always
// matches the provider the role will actually stream on.
func (r *taskLLMRuntime) CompactionWindow() int {
	if r.collabRef != nil {
		if _, cfg, ok, err := r.s.collabRoleProviderForRef(r.collabRef, r.planningOwner, r.agentKey); err == nil && ok {
			return cfg.CompactionWindow()
		}
	}
	if _, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return cfg.CompactionWindow()
	}
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return (agent.Config{}).CompactionWindow()
	}
	chain, err := r.s.m.pg.TaskLLMProfiles(taskNum)
	if err != nil {
		return (agent.Config{}).CompactionWindow()
	}
	if len(chain) == 0 {
		if _, cfg, ok := r.s.globalProvider(); ok {
			return cfg.CompactionWindow()
		}
		return (agent.Config{}).CompactionWindow()
	}
	minimum := 0
	for _, entry := range chain {
		if cfg, ok := r.s.loadProfileConfig(entry.ProfileID); ok {
			window := cfg.CompactionWindow()
			if minimum == 0 || window < minimum {
				minimum = window
			}
		}
	}
	if minimum == 0 {
		return (agent.Config{}).CompactionWindow()
	}
	return minimum
}

// agentBindingProvider resolves the profile a role is explicitly bound to
// (agents.llm_profile_id) — the highest-precedence level for task agents. ok=false
// when the role has no binding or the bound profile no longer builds, so callers
// fall through to the task chain. A bound profile stays exclusive unless
// llm_pool_bind_fallback is on, which is what poolForBinding encodes.
func (s *Server) agentBindingProvider(agentKey string) (llm.Provider, agent.Config, bool) {
	id := s.effectiveProfileForAgent(agentKey, nil)
	if id == nil {
		return nil, agent.Config{}, false
	}
	prov, cfg, ok := s.providerForProfile(*id)
	if !ok {
		return nil, agent.Config{}, false
	}
	return s.poolForBinding(*id, prov, cfg), cfg, true
}

// collabProviderForProfile 为协作模型中继构造 provider（计划 2026-11-23 U4/KTD5）：
// 三层重试全置负数关闭——SDK 建连（ConnectAttempts→MaxRetries）、SDK 空响应
// （EmptyAttempts→EmptyResponseRetries）、本仓提交前重放（StreamAttempts）。
// 重试与记账由受管预算层逐 attempt 负责，防止隐藏费用。不改宿主 provider 缓存路径，
// 普通模式不变；协作模式也不走绑定静默降级与 pool fallback。
func (s *Server) collabProviderForProfile(id int64) (llm.Provider, agent.Config, bool) {
	if s.collabProviderOverride != nil {
		return s.collabProviderOverride(id)
	}
	cfg, ok := s.loadProfileConfig(id)
	if !ok {
		return nil, agent.Config{}, false
	}
	cfg.Retry = agent.RetryConfig{ConnectAttempts: -1, EmptyAttempts: -1, StreamAttempts: -1}
	prov, err := cfg.NewProvider()
	if err != nil {
		return nil, agent.Config{}, false
	}
	return prov, cfg, true
}

// verifyBoundCollabRef 核对固定绑定的协作运行身份仍活跃（会话 open/awaiting_reply、代次匹配且
// 会话租约未过期）；若指定了 planningOwner，还须仍持有未过期的规划租约。失配统一返回 ErrRunStopped。
func (s *Server) verifyBoundCollabRef(ref *collabRunRef, owner string) error {
	if s == nil || s.m == nil || s.m.pg == nil || ref == nil || ref.SessionID <= 0 || ref.Epoch <= 0 {
		return db.ErrRunStopped
	}
	if owner != "" {
		tx, err := s.m.pg.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := db.CheckPlanningLeaseTx(tx, ref.SessionID, owner, ref.Epoch); err != nil {
			return err
		}
		return tx.Commit()
	}
	var valid bool
	err := s.m.pg.QueryRow(`SELECT s.status IN ('open','awaiting_reply')
			AND s.lease_epoch=$2
			AND (s.lease_expires_at IS NULL OR s.lease_expires_at > now())
			AND cr.strategy=$3
		FROM collaborative_runs cr
		JOIN agent_sessions s ON s.id=cr.session_id
		WHERE cr.session_id=$1`, ref.SessionID, ref.Epoch, db.StrategyPlannerWorker).Scan(&valid)
	if err != nil || !valid {
		return db.ErrRunStopped
	}
	return nil
}

// collabRoleProviderForRef 按固定绑定的不可变协作身份解析 planner/goals 的协作 provider。
// 运行已结束、代次变更或规划租约已失守时 fail-closed 返回 ErrRunStopped，绝不回退或串读新运行。
func (s *Server) collabRoleProviderForRef(ref *collabRunRef, owner, agentKey string) (llm.Provider, agent.Config, bool, error) {
	if agentKey != "planner" && agentKey != "goals" {
		return nil, agent.Config{}, false, nil
	}
	if err := s.verifyBoundCollabRef(ref, owner); err != nil {
		return nil, agent.Config{}, false, err
	}
	return s.resolveCollabProviderBySession(ref.SessionID)
}

func (s *Server) resolveCollabProviderBySession(sessionID int64) (llm.Provider, agent.Config, bool, error) {
	run, err := s.m.pg.CollaborativeRunBySession(sessionID)
	if err != nil {
		return nil, agent.Config{}, false, err
	}
	if run.PlannerProfileID <= 0 {
		return nil, agent.Config{}, false, db.ErrRunStopped
	}
	prov, cfg, ok := s.collabProviderForProfile(run.PlannerProfileID)
	if !ok {
		return nil, agent.Config{}, false, fmt.Errorf("collaborative planner profile #%d unavailable", run.PlannerProfileID)
	}
	return prov, cfg, true, nil
}

// collabRoleProvider 为协作运行的平台 planner/goals 角色解析 planner profile provider。
// 三态区分（fail-closed，不静默降级宿主）：
//   - 非 planner/goals 角色，或无活跃协作运行：ok=false, err=nil → 调用方走普通选择链；
//   - 有活跃协作运行且 profile 可构造：ok=true → 用协作 profile（绕过 binding/pool/global）；
//   - 有活跃协作运行但解析失败（查询错误/缺 profile/provider 构造失败）：err!=nil → 调用方
//     必须报错，禁止回退 task/global，避免账本登记协作 profile 却实际调用宿主 provider。
func (s *Server) collabRoleProvider(taskID, agentKey string) (llm.Provider, agent.Config, bool, error) {
	if agentKey != "planner" && agentKey != "goals" {
		return nil, agent.Config{}, false, nil
	}
	num, err := parseTaskID(taskID)
	if err != nil {
		return nil, agent.Config{}, false, nil
	}
	ref, err := activePlannerWorkerRun(s.m.pg, num)
	if err != nil {
		return nil, agent.Config{}, false, err
	}
	if ref == nil {
		return nil, agent.Config{}, false, nil
	}
	return s.resolveCollabProviderBySession(ref.SessionID)
}

// globalProvider returns the process-wide provider (persisted active profile or
// environment config) — the last resort once a role has neither a binding nor a
// task chain.
func (s *Server) globalProvider() (llm.Provider, agent.Config, bool) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if !s.llmOn || s.llmProv == nil {
		return nil, agent.Config{}, false
	}
	return s.llmProv, s.llmCfg, true
}

// taskRuntimeAvailable reports whether every listed role can resolve a provider
// under the runtime precedence in current(): the role's own binding first, then
// the task chain, then global. An exhausted chain is a hard stop for unbound
// roles rather than a silent fall through to global — same as current().
func (s *Server) taskRuntimeAvailable(t *Task, agentKeys ...string) bool {
	if t == nil || len(agentKeys) == 0 {
		return false
	}
	state := t.llmStateSnapshot()
	unboundReady := false
	if len(state.ProfileIDs) > 0 {
		if state.ActiveID != nil {
			_, _, unboundReady = s.providerForProfile(*state.ActiveID)
		}
	} else {
		_, _, unboundReady = s.globalProvider()
	}
	for _, key := range agentKeys {
		if _, _, ok, cerr := s.collabRoleProvider(t.ID, key); cerr != nil {
			return false
		} else if ok {
			continue
		}
		if _, _, ok := s.agentBindingProvider(key); ok {
			continue
		}
		if !unboundReady {
			return false
		}
	}
	return true
}

func (s *Server) invalidateTaskAgents() {
	s.taskAgentMu.Lock()
	s.taskAgents = map[string]*taskAgentBundle{}
	s.taskAgentMu.Unlock()
}

// dropTaskAgents 丢弃单个任务的 agent bundle。协作运行开跑前用它重建 planner，
// 避免把上一轮宿主运行的 work control 与冷压缩器带进新运行。
func (s *Server) dropTaskAgents(taskID string) {
	s.taskAgentMu.Lock()
	delete(s.taskAgents, taskID)
	s.taskAgentMu.Unlock()
}

func (s *Server) agentsForTask(t *Task) *taskAgentBundle {
	s.taskAgentMu.Lock()
	defer s.taskAgentMu.Unlock()
	if bundle := s.taskAgents[t.ID]; bundle != nil {
		return bundle
	}
	goalRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "goals"}
	plannerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "planner"}
	workerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "worker"}
	mainRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "mainagent"}
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	window := workerRuntime.CompactionWindow()
	// 自动验证（verify_mode=auto）的题给 worker 注入 submit_flag；其余模式
	// 没有这个工具。验证方式变更时 setChallengeCard 会清空 bundle 缓存。
	var extra []actool.CoreTool
	if s.shouldSubmitFlagTool(t) {
		extra = append(extra, s.submitFlagTool(t))
	}
	// 平台题：worker 只有 propose 工具（只落 intent，提交必须人工确认）。
	if s.shouldProposePlatformTool(t) {
		extra = append(extra, s.proposePlatformSubmitTool(t))
	}
	// CTF 任务的 worker 直接拿到进程内探针工具：不必再伪造 token 调 HTTP API。
	if s.shouldRunProbeTool(t) {
		extra = append(extra, s.runProbeTool(t))
	}
	// 所有 Worker 挂载离线本地知识库与历史题解检索工具（远程禁网时作为主力兜底）。
	extra = append(extra, s.searchLocalKBTool(t))
	wk := agent.NewWorker(workerRuntime, "task-router", s.m.dir, tx, window, s.agentMaxTurns("worker"), extra...)
	wk.SetCompactionWindowResolver(workerRuntime.CompactionWindow)
	wk.SetNonStreaming(workerRuntime.nonStreaming) // 按任务当前激活 profile 的流式开关(每轮读)
	wk.SetMaxTokens(workerRuntime.maxTokens)       // 同上,输出上限也跟随当前激活 profile
	wk.SetNoaEnabled(s.m.NoaCompactionEnabled)     // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	wk.SetRunTimeout(time.Duration(s.agentRunSeconds("worker")) * time.Second)
	wk.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	wk.SetWebSearch(s.webSearchFor("worker"))
	wk.SetConstraintInject(s.constraintInjectWorker) // 操作约束注入 worker(可配置,默认开)
	// 指导模式（mode='coach'）下执行类工具转为模拟（计划书 §12.1）。判定函数每次
	// run 都重新查库：任务模式可能在运行中被切换，缓存 bundle 不能固化旧值。
	rawTaskID := t.ID
	wk.SetDryRun(func() bool { return s.taskIsCoachMode(mustParseInt64(rawTaskID)) })
	wk.SetCTFMode(func() bool { return s.taskIsCTFMode(mustParseInt64(rawTaskID)) })
	wk.SetPlatformVerifiedFlag(func() bool { return hasTaskPlatformFlagVerified(mustParseInt64(rawTaskID)) })
	wk.SetOfflineMode(func() bool {
		cfg, isBench := s.getTaskStrategyConfig(mustParseInt64(rawTaskID))
		return cfg.EffectiveOffline(isBench)
	})
	wk.SetExtraEnv(func() []string { return s.benchmarkTaskEnv(mustParseInt64(rawTaskID)) })
	wk.SetDockerBash(func() agent.DockerBashConfig { return s.benchmarkDockerBashConfig(mustParseInt64(rawTaskID)) })
	// 本地 skills 检索注入 critic 证伪提醒（实例级，绑定本 Server 的 skills 目录）。
	wk.SetSkillSearch(criticSkillSearch(s.skillDir))
	pl := agent.NewPlanner(plannerRuntime, "task-router", s.m.dir, tx, plannerRuntime.CompactionWindow(), s.agentMaxTurns("planner"))
	pl.SetExtraTools(s.dispatchScoutTool(t), s.launchRaceGroupTool(t), s.searchLocalKBTool(t))
	pl.SetOfflineMode(func() bool {
		cfg, isBench := s.getTaskStrategyConfig(mustParseInt64(rawTaskID))
		return cfg.EffectiveOffline(isBench)
	})
	pl.SetStrategyContext(func() string { return s.buildLiveStrategyContext(mustParseInt64(rawTaskID)) })
	pl.SetCompactionWindowResolver(plannerRuntime.CompactionWindow)
	pl.SetNonStreaming(plannerRuntime.nonStreaming)
	pl.SetMaxTokens(plannerRuntime.maxTokens)
	pl.SetNoaEnabled(s.m.NoaCompactionEnabled) // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	pl.SetKillWork(s.engine.KillWork)
	pl.SetSteerWork(s.engine.SteerWork)
	pl.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	pl.SetWebSearch(s.webSearchFor("planner"))
	pl.SetConstraintInject(s.constraintInjectPlanner) // 操作约束注入 planner(可配置,默认开)
	pl.SetExtraEnv(func() []string { return s.benchmarkTaskEnv(mustParseInt64(rawTaskID)) })
	pl.SetDockerBash(func() agent.DockerBashConfig { return s.benchmarkDockerBashConfig(mustParseInt64(rawTaskID)) })
	// cold-digest §7: 冷节点后台压缩。引擎经权威解析器实际驱动的就是这套 per-task planner
	// (agentsForTask),Compactor 必须接在这里。走任务路由的 planner provider(§4:与 agent
	// 同模型,随任务 LLM 链解析),压缩用 Complete 一次性生成 body。
	if s.plannerColdCompactionEnabled(t) {
		pl.SetCompactor(agent.NewCompactor(plannerRuntime, "task-router"))
	} else {
		// 协作运行不启后台 cold compactor（WithoutCancel 且写图无 fencing），
		// 只保留 SDK Session compaction。
		pl.SetCompactor(nil)
	}
	// 协作运行的意图在隔离 guest 里跑：kill_work/steer_work 落远程 work control，
	// 不操作宿主 worker 池（KTD3）。
	if kill, steer, remote := s.plannerWorkControl(t); remote {
		pl.SetKillWork(kill)
		pl.SetSteerWork(steer)
		pl.SetRestrictHostTools(true) // KTD8/R6：协作 planner 只用领域工具，禁宿主执行/MCP 扩展
	}
	main := agent.NewMainAgent(mainRuntime, "task-router", s.m.dir, tx, mainRuntime.CompactionWindow(), s.agentMaxTurns("mainagent"))
	main.SetCompactionWindowResolver(mainRuntime.CompactionWindow)
	main.SetNonStreaming(mainRuntime.nonStreaming)
	main.SetMaxTokens(mainRuntime.maxTokens)
	main.SetNoaEnabled(s.m.NoaCompactionEnabled) // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	main.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	main.SetWebSearch(s.webSearchFor("mainagent"))
	main.SetSteerWork(s.engine.SteerWork) // steer_work：人对运行中 work 实时纠偏
	main.SetExtraTools(
		s.forkRaceBranchTool(t),
		s.controlTaskTool(t),
		s.updateStrategyConfigTool(t),
		s.searchLocalKBTool(t),
	)
	main.SetOfflineMode(func() bool {
		cfg, isBench := s.getTaskStrategyConfig(mustParseInt64(rawTaskID))
		return cfg.EffectiveOffline(isBench)
	})
	main.SetStrategyContext(func() string { return s.buildLiveStrategyContext(mustParseInt64(rawTaskID)) })
	bundle := &taskAgentBundle{
		runtime: goalRuntime, plannerRuntime: plannerRuntime, workerRuntime: workerRuntime,
		mainRuntime: mainRuntime, pl: pl, wk: wk, main: main,
	}
	s.taskAgents[t.ID] = bundle
	return bundle
}

// collaborativePlannerFor 构造固定绑定不可变运行身份 ref 与规划租约 owner 的私有 Planner。
// 不写入 s.taskAgents 共享缓存：每次协作运行独享自己的 taskLLMRuntime（只对本 session/epoch
// 解析 profile 并记账）与 NewGuardedRemoteWorkControl（事务级校验本运行规划租约），退役中的
// 旧 planner 恢复后绝不会串读或借用新运行的 profile、预算或控制能力。
func (s *Server) collaborativePlannerFor(t *Task, ref *collabRunRef, owner string) *agent.Planner {
	if s == nil || t == nil || ref == nil {
		return nil
	}
	if _, _, ok, err := s.collabRoleProviderForRef(ref, owner, "planner"); err != nil || !ok {
		return nil
	}
	boundRef := &collabRunRef{SessionID: ref.SessionID, Epoch: ref.Epoch}
	plannerRuntime := &taskLLMRuntime{
		s: s, taskID: t.ID, agentKey: "planner",
		collabRef: boundRef, planningOwner: owner,
	}
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	pl := agent.NewPlanner(plannerRuntime, "task-router", s.m.dir, tx, plannerRuntime.CompactionWindow(), s.agentMaxTurns("planner"))
	pl.SetCompactionWindowResolver(plannerRuntime.CompactionWindow)
	pl.SetNonStreaming(plannerRuntime.nonStreaming)
	pl.SetMaxTokens(plannerRuntime.maxTokens)
	pl.SetNoaEnabled(s.m.NoaCompactionEnabled)
	pl.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	pl.SetWebSearch(s.webSearchFor("planner"))
	pl.SetConstraintInject(s.constraintInjectPlanner)
	pl.SetCompactor(nil) // 协作运行不启后台 cold compactor
	pl.SetRestrictHostTools(true)
	guard := db.PlanningGuardFor(boundRef.SessionID, owner, boundRef.Epoch)
	rwc := NewGuardedRemoteWorkControl(s.m.pg, s.CollabService(), boundRef.SessionID, boundRef.Epoch, guard)
	pl.SetKillWork(rwc.Kill)
	pl.SetSteerWork(rwc.Steer)
	return pl
}

func (s *Server) syncTaskLLMState(pt *db.Task) {
	if pt == nil {
		return
	}
	id := fmt.Sprintf("%d", pt.ID)
	s.m.mu.Lock()
	if task := s.m.tasks[id]; task != nil {
		task.setLLMState(pt.LLMProfileID, pt.ActiveLLMProfileID, pt.LLMProfileIDs, pt.LLMChainRevision, pt.LLMFailoverState, pt.LLMFailoverReason)
	}
	s.m.mu.Unlock()
}

func (s *Server) emitTaskLLMTransition(t *Task, transition db.TaskLLMTransition, cause error) {
	if t == nil {
		return
	}
	previous := s.llmAuditProfile(transition.PreviousProfileID)
	var next *llmAuditProfile
	if transition.NextProfileID != nil {
		next = s.llmAuditProfile(*transition.NextProfileID)
	}
	mode := "automatic"
	kind := "llm_switch"
	summary := fmt.Sprintf("%s 额度不足", llmAuditProfileLabel(previous))
	if transition.NextProfileID != nil {
		summary += fmt.Sprintf("，后续调用切换到 %s", llmAuditProfileLabel(next))
	} else {
		mode = "exhausted"
		kind = "llm_failover"
		summary += "，配置链已耗尽"
	}
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: mode, Reason: cause.Error(), Previous: previous, Next: next,
	}})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: kind, IsError: transition.ChainExhausted, Summary: summary, Detail: cause.Error(), Metadata: metadata})
	log.Printf("[llm-failover] task %s: %s", t.ID, summary)
}

func (s *Server) llmAuditProfile(id int64) *llmAuditProfile {
	if id <= 0 || s.m == nil || s.m.pg == nil {
		return nil
	}
	p, err := s.m.pg.ProfileByID(id)
	if err != nil || p == nil {
		return &llmAuditProfile{ID: id, Name: fmt.Sprintf("配置 #%d", id)}
	}
	return &llmAuditProfile{ID: p.ID, Name: p.Name, Format: p.Format, Model: p.Model}
}

func llmAuditProfileLabel(profile *llmAuditProfile) string {
	if profile == nil {
		return "默认配置"
	}
	name := profile.Name
	if name == "" {
		name = fmt.Sprintf("配置 #%d", profile.ID)
	}
	detail := []string{}
	if profile.Format != "" {
		detail = append(detail, profile.Format)
	}
	if profile.Model != "" {
		detail = append(detail, profile.Model)
	}
	if len(detail) == 0 {
		return name
	}
	return fmt.Sprintf("%s（%s）", name, strings.Join(detail, " / "))
}

func sameOptionalID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Server) emitManualTaskLLMSwitch(t *Task, previousID, nextID *int64) db.Activity {
	previous := (*llmAuditProfile)(nil)
	next := (*llmAuditProfile)(nil)
	if previousID != nil {
		previous = s.llmAuditProfile(*previousID)
	}
	if nextID != nil {
		next = s.llmAuditProfile(*nextID)
	}
	summary := fmt.Sprintf("用户手动将任务 LLM 从 %s 切换到 %s", llmAuditProfileLabel(previous), llmAuditProfileLabel(next))
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: "manual", Reason: "用户手动切换任务 LLM", Previous: previous, Next: next,
	}})
	return s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "llm_switch", Summary: summary, Detail: summary, Metadata: metadata})
}
