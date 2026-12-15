package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/intercept"
	"github.com/jackc/pgx/v5/pgconn"
)

// isFKViolation reports whether err is a Postgres foreign-key violation (SQLSTATE
// 23503) — e.g. an activity insert whose exploration_id has no parent row.
func isFKViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// dropReason classifies why an activity write was dropped, so the log can be
// grouped/analysed by cause rather than by raw error text.
func dropReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23503":
			return "fk_violation(23503,父exploration不存在)"
		case "23505":
			return "unique_violation(23505)"
		default:
			return "pg_error(" + pgErr.Code + ")"
		}
	}
	return "write_error"
}

// bumpDrop increments and returns the running count of dropped (unpersistable)
// activity records for a task. Concurrent planner + worker emits race here, so the
// counter is an atomic behind sync.Map. The count in the log shows loss scale at a
// glance instead of forcing a grep-and-count.
func (e *Engine) bumpDrop(taskID string) int64 {
	v, _ := e.dropCnt.LoadOrStore(taskID, new(int64))
	return atomic.AddInt64(v.(*int64), 1)
}

// preview collapses newlines and trims s to a short rune-safe snippet for one-line
// log output (avoids dumping a multi-KB summary/detail into the log).
func preview(s string, n int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// model_error（provider/API 故障：LLM 层瞬时重试耗尽，或流已开始后中途断流）
// 收场的 work 不是「试过没做完」也不是真失败，而是外部抖动。默认把它当永久
// blocked 会白丢一条意图，所以这里对该终态额外重跑几次，每次之间退避一下，给
// provider 恢复的时间；重试期间若被暂停/终止/取消则立即让位给对应分支处理。
const (
	modelErrorRetries      = 2               // model_error 收场后额外重试的次数
	modelErrorRetryBackoff = 3 * time.Second // 每次重试前的退避
	workControlWaitTimeout = 30 * time.Second
)

var errWorkControlConflict = errors.New("work control conflict")

// retryableWorkerModelError excludes errors already handled by the task router.
// In particular, a quota error after partial streaming advances the task cursor
// for the next LLM call but must not replay this whole intent on the backup.
func retryableWorkerModelError(reason harness.TerminalReason, err error) bool {
	return reason == harness.ReasonModelError && !isTaskLLMRuntimeError(err)
}

// Engine drives the event-driven exploration loop with real LLM agents
// (docs §4.3/§4.4): on asset/exploration-graph change (debounced) it wakes the
// planner, which reads the route, queries assets, judges goals and emits intents;
// N concurrent work agents claim intents and execute them. There is no
// simulation mode — an LLM provider is required. The planner/worker can be
// (re)installed at runtime (LLM configured from the UI); the loops always run
// but idle until an LLM is set.
type Engine struct {
	m        *Manager
	debounce time.Duration

	bc *Broadcaster // live activity pub/sub (SSE)

	// prepareWorkerRun 允许上层（如无人评测调度器）在 Worker 执行意图前注入
	// 单题硬熔断预算与确定性容器租约，并在退出时 defer 释放容器。
	prepareWorkerRun func(ctx context.Context, t *Task, intent *db.Node) (context.Context, func())
	// pushPlaybooks 在 Worker 启动前按任务描述/意图文本做 L1 指纹确定性推卡；
	// 由 Server 接线（server/kb_fingerprint_push.go），nil 时不注入。
	pushPlaybooks func(ctx context.Context, taskID int64, contextText string, maxCards int) (string, []string)
	// resolveBranchProvider resolves an optional branch-level LLM profile override.
	resolveBranchProvider func(profileID int64) (llm.Provider, string)
	// onIntentFinish notifies RaceCoordinator when a worker finishes an intent.
	onIntentFinish func(t *Task, intent *db.Node, state string, wrote agent.WriteCounts)
	// onCandidateFlag notifies RaceCoordinator when a tool output or finding carries a flag.
	onCandidateFlag func(t *Task, intent *db.Node, flag string, verified bool, detail string)

	started  sync.Map // taskID -> bool, so Run is idempotent per task
	lastAct  sync.Map // taskID -> int64 unix, last planner/worker activity (heartbeat)
	llmCalls sync.Map // taskID -> *int64, actual planner/worker/main-agent LLM calls
	paused   sync.Map // taskID -> bool, user-paused (planner + workers idle but loops alive)
	deleting sync.Map // taskID -> bool, delete barrier (no new task-owned writes)
	dropCnt  sync.Map // taskID -> *int64, running count of dropped (unpersistable) activity records

	// deleteMu makes installing the delete barrier atomic with registering a new
	// task operation. Once BeginDelete returns, every admitted writer is reflected
	// in inflight and every later writer is rejected.
	deleteMu sync.RWMutex

	// Every long-lived task goroutine (planner, workers and deadline coordinator)
	// runs under one task-scoped context. Successful deletion cancels that context,
	// waits for all goroutines, then releases every task-level Engine reference.
	runtimeMu sync.Mutex
	runtimes  map[string]*taskRuntime

	// collabMu 串行化协作 planner 的启动/停止生命周期：started 标记、runtime 注册与
	// 协作身份发布须原子可见，Stop 的身份校验与 started/runtime 清理须在同一屏障内，
	// 封闭「Run 已置 started 未发布 runtime → Stop 见 nil 漏停」与双 Stop 误清新运行窗口。
	// wg.Wait 不在本锁内（routine 退出可能需要 runtimeMu）。
	collabMu sync.Mutex

	// per-task execution context: each planner.Plan / worker.Execute runs under it,
	// so pausing can CANCEL an in-flight run (not just skip the next one). Recreated
	// on resume since cancelling is one-shot. Every cancellation carries a named
	// cause so the activity trace can identify the initiating control path.
	execMu     sync.Mutex
	execCancel map[string]context.CancelCauseFunc
	execCtx    map[string]context.Context

	// flagScan 在活动记录落库与广播之前识别并抹掉明确产出的候选 flag，返回
	// 安全记录与非空候选；flagRegister 在安全记录落库之后登记候选（带真实
	// activity id），保证普通活动、SSE 与 MCP 永不出现候选明文。
	// 两者只由服务端接线；未接线时捕获整体关闭。
	flagScan     func(t *Task, r db.Activity) (db.Activity, string)
	flagRegister func(t *Task, activityID int64, cand string)

	// Per-work control lets the planner kill a worker and lets the UI pause/cancel
	// one intent without pausing the whole task. The done channel closes only after
	// runWorkerStep has stopped writing and committed its final state.
	workMu sync.Mutex
	work   map[int64]*workExecution

	// steerBox queues planner course-corrections for a running work (keyed by intent
	// id). The worker's PreToolUse hook drains it before its next tool call and hands
	// the message to the model (blocking that call) so it re-plans — no kill needed.
	steerMu  sync.Mutex
	steerBox map[int64][]string

	plannerRound     sync.Map // taskID -> int, planner round counter (for UI round separators)
	orphanRetry      sync.Map // taskID -> time.Time, last delayed retry wake for 0-worker unfinished challenges
	orphanNoOpStreak sync.Map // taskID -> int, consecutive planner rounds leaving unfinished challenges at 0 workers

	// 任务级超时(见 docs/任务级超时与收尾设计.md):
	settling     sync.Map // taskID -> bool, 任务已进入收尾时序(停止派/领新意图)
	deadline     sync.Map // taskID -> int64 unix, 绝对截止时刻(首次运行时盖章;0/缺省=不限)
	stamped      sync.Map // taskID -> bool, first_run_at 是否已盖章(本进程内只盖一次)
	inflight     sync.Map // taskID -> *int64, 在跑的 planner.Plan + worker.Execute 计数(用于 drain)
	coordStarted sync.Map // taskID -> bool, deadline 协调器是否已启动(Run/reload 去重)

	// resolve returns a task's dedicated planner/worker (wired by the server as the
	// authoritative task-router). nil,nil means this task is deliberately unavailable
	// (for example an exhausted failover chain) — there is no global-pair fallback.
	resolve              func(t *Task) (*agent.Planner, *agent.Worker)
	resolveAuthoritative bool
	// readiness reports whether a global LLM provider is configured — the signal behind
	// Ready()/the llm_configured indicator. Wired once at startup; nil → not ready.
	readiness func() bool

	// Collaborative planner-only entry (KTD2/KTD3, server/collaborative_engine.go).
	// plannerWorkerRun returns the task's active planner_worker run; nil = 普通模式.
	plannerWorkerRun func(taskID int64) *collabRunRef
	// planningOwner identifies this process on the planning lease; epoch comes from
	// the run's session lease_epoch.
	planningOwner             string
	planningLeaseTTLValue     time.Duration
	planningLeaseRenewalValue time.Duration
	// budgetGraceValue overrides the stale-reservation grace (2×single-call timeout)
	// for tests; 0 = production default.
	budgetGraceValue time.Duration
	// collabPrepare runs once before the planner-only entry starts (server hook:
	// drop a cached host-mode agent bundle so this run rebuilds collaborative).
	collabPrepare        func(t *Task)
	collabPlannerResolve func(t *Task, ref *collabRunRef, owner string) *agent.Planner
}

type taskRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// collabSession/collabEpoch 记录本 runtime 当前承载的协作运行身份（0=非协作）。
	// StopCollaborativePlanner 据此 fencing：迟到的旧 session 取消不得停掉新 session。
	collabSession int64
	collabEpoch   int64
	// stopping 标记本 runtime 正在停止（cancel 已发、wg.Wait 进行中）。RunCollaborative
	// 的 loaded 分支见此标志须等停止完成再重试，不得仅 Notify 返回成功（否则启动请求丢失）。
	stopping    bool
	collabScope *collaborativePlannerScope
}

type workExecution struct {
	cancel context.CancelCauseFunc
	done   chan error
	action string // user action: pause | cancel
}

// nextPlannerRound returns the next planner round number for a task (1-based).
func (e *Engine) nextPlannerRound(taskID string) int {
	v, _ := e.plannerRound.LoadOrStore(taskID, 0)
	n := v.(int) + 1
	e.plannerRound.Store(taskID, n)
	return n
}

// Pause stops a task: marks it paused AND cancels any in-flight planner/worker run
// for it (a long worker.Execute would otherwise keep going until it finishes).
func (e *Engine) Pause(taskID string, cause error) {
	e.paused.Store(taskID, true)
	e.cancelExec(taskID, cause)
}

// BeginDelete installs an execution barrier before task data/files are removed.
// The temporary pause is not a user pause. The server serializes this transition
// with lifecycle admission and tells AbortDelete whether the persisted task is
// paused/queued if cleanup fails.
func (e *Engine) BeginDelete(taskID string) bool {
	e.deleteMu.Lock()
	if _, loaded := e.deleting.LoadOrStore(taskID, true); loaded {
		e.deleteMu.Unlock()
		return false
	}
	e.paused.Store(taskID, true)
	e.deleteMu.Unlock()
	e.cancelExec(taskID, agent.AbortTaskDeleted)
	return true
}

func (e *Engine) AbortDelete(taskID string, keepPaused bool) {
	e.deleteMu.Lock()
	if !e.IsDeleting(taskID) {
		e.deleteMu.Unlock()
		return
	}
	e.deleting.Delete(taskID)
	if !keepPaused {
		e.paused.Delete(taskID)
	}
	e.deleteMu.Unlock()
	if !keepPaused && e.m != nil {
		if t, ok := e.m.Task(taskID); ok {
			t.Notify()
		}
	}
}

func (e *Engine) IsDeleting(taskID string) bool {
	_, ok := e.deleting.Load(taskID)
	return ok
}

// registerTaskRoutines reserves count goroutines in the task runtime. Callers
// hold deleteMu for reading so StopTask cannot race WaitGroup.Add with Wait.
func (e *Engine) registerTaskRoutines(parent context.Context, taskID string, count int) *taskRuntime {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	rt := e.runtimes[taskID]
	// 已取消的 runtime 不得复用：Stop cancel 后、清理前，或续租失败删 started 后，新 Run
	// 若复用旧 canceled ctx 会启动即退出（丢失启动）。遇取消即新建，旧 runtime 由其 Stop
	// 指针比较独立清理，不影响新 runtime。
	if rt == nil || rt.ctx.Err() != nil {
		ctx, cancel := context.WithCancel(parent)
		rt = &taskRuntime{ctx: ctx, cancel: cancel}
		e.runtimes[taskID] = rt
	}
	rt.wg.Add(count)
	return rt
}

func runTaskRoutine(rt *taskRuntime, fn func(context.Context)) {
	go func() {
		defer rt.wg.Done()
		fn(rt.ctx)
	}()
}

// StopTask permanently stops every long-lived goroutine and removes all Engine
// state for a successfully deleted task. The delete barrier remains installed
// until cleanup finishes, so no new task operation can race the teardown.
func (e *Engine) StopTask(taskID string) {
	e.deleteMu.Lock()
	e.deleting.Store(taskID, true)
	e.deleteMu.Unlock()

	e.cancelExec(taskID, agent.AbortTaskDeleted)
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt != nil {
		rt.cancel()
	}
	e.runtimeMu.Unlock()
	if rt != nil {
		rt.wg.Wait()
	}

	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(agent.AbortTaskDeleted)
	}
	delete(e.execCancel, taskID)
	delete(e.execCtx, taskID)
	e.execMu.Unlock()

	e.runtimeMu.Lock()
	if e.runtimes[taskID] == rt {
		delete(e.runtimes, taskID)
	}
	e.runtimeMu.Unlock()

	e.started.Delete(taskID)
	e.lastAct.Delete(taskID)
	e.llmCalls.Delete(taskID)
	e.paused.Delete(taskID)
	e.dropCnt.Delete(taskID)
	e.plannerRound.Delete(taskID)
	e.orphanRetry.Delete(taskID)
	e.orphanNoOpStreak.Delete(taskID)
	e.settling.Delete(taskID)
	e.deadline.Delete(taskID)
	e.stamped.Delete(taskID)
	e.inflight.Delete(taskID)
	e.coordStarted.Delete(taskID)
	e.deleteMu.Lock()
	e.deleting.Delete(taskID)
	e.deleteMu.Unlock()
}

// cancelExec cancels a task's current per-task exec context (any in-flight
// planner.Plan / worker.Execute), if present. Shared by Pause and the settle
// sequence's hard-drain backstop.
func (e *Engine) cancelExec(taskID string, cause error) {
	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(cause)
	}
	e.execMu.Unlock()
}

// Resume un-pauses a task and nudges a fresh planning round. The next exec under
// it gets a fresh (uncancelled) context.
func (e *Engine) Resume(t *Task) {
	// BeginDelete owns the pause barrier once deletion starts. A concurrent
	// resume must never clear it and let a planner/worker re-enter while cleanup
	// is waiting for task operations to drain.
	if t == nil {
		return
	}
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(t.ID) {
		return
	}
	e.paused.Delete(t.ID)
	t.Notify()
}

// execContextFor returns a live per-task context derived from parent, recreating
// it if a prior pause cancelled it.
func (e *Engine) execContextFor(parent context.Context, taskID string) context.Context {
	e.execMu.Lock()
	defer e.execMu.Unlock()
	// parent 已取消（旧 planner 退役/停止后残留轮次）不得借用任务级缓存的活 context
	// （可能属于新 runtime），否则旧 planner 借新 execCtx 继续 Plan。返回随 parent 取消的 ctx。
	if parent.Err() != nil {
		c, cancel := context.WithCancelCause(parent)
		cancel(context.Canceled)
		return c
	}
	if e.IsPaused(taskID) {
		// never hand out a live context while paused (guards the claim→Execute race)
		c, cancel := context.WithCancelCause(parent)
		cancel(agent.AbortPausedRaceGuard)
		return c
	}
	if c := e.execCtx[taskID]; c != nil && c.Err() == nil {
		return c
	}
	c, cancel := context.WithCancelCause(parent)
	e.execCtx[taskID] = c
	e.execCancel[taskID] = cancel
	return c
}

// IsPaused reports whether a task is user-paused.
func (e *Engine) IsPaused(taskID string) bool {
	v, ok := e.paused.Load(taskID)
	return ok && v.(bool)
}

// Started reports whether the engine loops are running for a task.
func (e *Engine) Started(taskID string) bool {
	_, ok := e.started.Load(taskID)
	return ok
}

// LastActivity returns the unix time of the last planner/worker activity for a
// task (0 if none yet).
func (e *Engine) LastActivity(taskID string) int64 {
	if v, ok := e.lastAct.Load(taskID); ok {
		return v.(int64)
	}
	return 0
}

// BeginLLMCall/EndLLMCall track actual provider calls separately from the
// scheduler's task-operation counter. A task can have live loops while all of
// them are waiting for a trigger; that state must remain idle in the UI.
func (e *Engine) BeginLLMCall(taskID string) {
	v, _ := e.llmCalls.LoadOrStore(taskID, new(int64))
	atomic.AddInt64(v.(*int64), 1)
}

func (e *Engine) EndLLMCall(taskID string) {
	if v, ok := e.llmCalls.Load(taskID); ok {
		p := v.(*int64)
		if atomic.AddInt64(p, -1) <= 0 {
			atomic.StoreInt64(p, 0)
		}
	}
}

func (e *Engine) ActiveLLMCalls(taskID string) int64 {
	if v, ok := e.llmCalls.Load(taskID); ok {
		return atomic.LoadInt64(v.(*int64))
	}
	return 0
}

func (e *Engine) touch(taskID string) { e.lastAct.Store(taskID, time.Now().Unix()) }

func NewEngine(m *Manager) *Engine {
	return &Engine{m: m, debounce: 800 * time.Millisecond, bc: NewBroadcaster(),
		execCancel: map[string]context.CancelCauseFunc{}, execCtx: map[string]context.Context{},
		work: map[int64]*workExecution{}, steerBox: map[int64][]string{},
		runtimes:              map[string]*taskRuntime{},
		planningOwner:         "planner-" + newInstanceID(),
		planningLeaseTTLValue: planningLeaseTTL, planningLeaseRenewalValue: planningLeaseRenewal}
}

// registerWork records the cancel for the work currently running intentID.
func (e *Engine) registerWork(intentID int64, cancel context.CancelCauseFunc) {
	e.workMu.Lock()
	e.work[intentID] = &workExecution{cancel: cancel, done: make(chan error, 1)}
	e.workMu.Unlock()
}

// detachWork removes the live control handle once Execute has returned. complete
// must be called after the final intent state write so a waiting cancel handler can
// safely delete the worker's blackboard output without racing a late write.
func (e *Engine) detachWork(intentID int64) (action string, complete func(error)) {
	e.workMu.Lock()
	run := e.work[intentID]
	if run != nil {
		delete(e.work, intentID)
		action = run.action
		run.cancel(agent.AbortWorkFinished) // release resources (no-op if already cancelled)
	}
	e.workMu.Unlock()
	e.steerMu.Lock()
	delete(e.steerBox, intentID) // drop any undelivered steering for a finished work
	e.steerMu.Unlock()
	if run == nil {
		return action, func(error) {}
	}
	return action, func(err error) { run.done <- err }
}

// ControlWork requests a user-visible pause or cancellation and waits until the
// worker has fully stopped writing. Cancellation cleanup is performed by the API
// handler after this returns; pause state is committed by runWorkerStep itself.
func (e *Engine) ControlWork(ctx context.Context, intentID int64, action string) error {
	if action != "pause" && action != "cancel" {
		return fmt.Errorf("unsupported work action %q", action)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil {
		e.workMu.Unlock()
		return fmt.Errorf("%w: 意图 %d 当前没有运行中的 work（可能已结束或未被领取）", errWorkControlConflict, intentID)
	}
	if run.action != "" {
		e.workMu.Unlock()
		return fmt.Errorf("%w: 意图 %d 正在执行 %s 操作", errWorkControlConflict, intentID, run.action)
	}
	run.action = action
	done := run.done
	cause := error(agent.AbortWorkPausedByUser)
	if action == "cancel" {
		cause = agent.AbortWorkCancelledByUser
	}
	run.cancel(cause)
	e.workMu.Unlock()

	timer := time.NewTimer(workControlWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, ctx.Err())
	case <-timer.C:
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, context.DeadlineExceeded)
	}
}

// releaseWorkControl drops only this caller's reservation after its wait is
// cancelled. The work context stays cancelled; runWorkerStep recognizes the
// named cancellation cause and settles the intent into the recoverable paused
// state even if the HTTP caller has gone away.
func (e *Engine) releaseWorkControl(intentID int64, run *workExecution, action string) {
	e.workMu.Lock()
	if current := e.work[intentID]; current == run && current.action == action {
		current.action = ""
	}
	e.workMu.Unlock()
}

func transitionIntentState(store *db.ExplorationStore, intentID int64, expected, state string) error {
	changed, err := store.CompareAndSetIntentState(intentID, expected, state)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: 意图 %d 不再是 %s 状态", db.ErrIntentStateConflict, intentID, expected)
	}
	return nil
}

// SteerWork queues a mid-run course-correction for the work running intentID (the
// planner's steer_work tool). The worker delivers it before its next tool call and
// re-plans — no kill. Errors if no work is currently running that intent.
func (e *Engine) SteerWork(intentID int64, msg string) error {
	if strings.TrimSpace(msg) == "" {
		return fmt.Errorf("纠偏消息不能为空")
	}
	e.workMu.Lock()
	running := e.work[intentID] != nil
	e.workMu.Unlock()
	if !running {
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	e.steerMu.Lock()
	e.steerBox[intentID] = append(e.steerBox[intentID], msg)
	e.steerMu.Unlock()
	return nil
}

// drainSteer pops the oldest queued steering message for intentID (FIFO), if any.
func (e *Engine) drainSteer(intentID int64) (string, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	q := e.steerBox[intentID]
	if len(q) == 0 {
		return "", false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(e.steerBox, intentID)
	} else {
		e.steerBox[intentID] = q[1:]
	}
	return msg, true
}

// steerHooks wraps the guard's hook runner so the planner can steer a running work:
// before each tool call it drains a queued course-correction (if any) and blocks the
// call, handing the message back to the model — which re-plans its next step instead
// of running the tool. No queued message → the guard behaves exactly as before.
// 它同时负责「空转回合」的续跑，见 Stop。
type steerHooks struct {
	inner harness.HookRunner
	drain func() (string, bool)
	// nudges 是本条意图已注入的空转续跑次数，上限 limit。指针:harness 持有的是
	// steerHooks 的值拷贝，计数必须共享同一份。
	nudges *atomic.Int64
	// limit 是空转续跑的次数上限，由 Engine.emptyTurnNudgeLimit() 从「空响应重试
	// 次数」解析而来。<=0 = 不介入(用户显式关掉了这层)。
	limit int
	// label 形如 "worker-1 · #42"，只用于日志。
	label string
	// onToolDone tracks turn_used, latest_action, stall-reflection and candidate flags.
	onToolDone func(name string, input, result []byte, isErr bool)
}

// 空转回合(只有思考、既无正文也无工具调用)续跑次数的默认值，与 SDK 空响应重试的
// 内置默认(norma/llm/openai.go 的 emptyResponseRetries)保持一致——两层共用同一个
// 旋钮，不配置时的行为也该对齐。解析见 Engine.emptyTurnNudgeLimit。
//
// 注意这个数是「一条意图的总量」，不是「连续几次」:harness 自身的 stopHookActive
// 已经限死了连续空转只推一次——推完那一轮若还是空转，Stop 钩子不会再被调到，run 直接
// 收场;只有真正发生过一次工具回合，配额才刷新(norma/harness/query.go:534)。所以这个
// 闸挡的是「工具 → 空转 → 推 → 工具 → 空转」这种病态循环，别让它把意图预算耗光。
const defaultEmptyTurnNudges = 2

// emptyTurnNudge 是空转回合注入的续跑指令。
//
// 这种回合在 harness 眼里是一次自然结束(stop_reason=end_turn 且无 tool_use)，五层
// LLM 重试一层都不适用——它不是错误，是模型「想完了但没动手」。SDK 的空响应重试也
// 够不着:它以「有没有 yield 过事件」判空，而思考增量本身就是事件(norma/llm/openai.go
// 的 SEThinkingDelta)，所以 thinking-only 不算空。何况那层是原样重发整个 prompt，
// 对这种由上下文形状决定的空转，重发只会让模型再想一遍。这里换成追加一条指令，让它
// 带着已经产出的思考继续，输入变了才有理由给出不同的行为。
const emptyTurnNudge = "【空转提醒】你上一轮只输出了思考过程，既没有给出正文回复，也没有调用任何工具，" +
	"这一轮等于没有产出。请直接执行你刚才想好的下一步：要么调用工具，要么给出结论文字。不要重复思考。"

// isThinkingOnlyTurn reports whether the latest assistant turn produced neither
// text nor a tool call — i.e. the model spent the whole round thinking.
func isThinkingOnlyTurn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != llm.RoleAssistant {
			continue
		}
		return strings.TrimSpace(m.Text()) == "" && len(m.ToolUses()) == 0
	}
	return false
}

func (h steerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if msg, ok := h.drain(); ok {
		if strings.HasPrefix(strings.TrimSpace(msg), "【") {
			return true, msg + "\n（本次工具调用未执行，请立即据此调整下一步。）", nil
		}
		return true, "【规划者实时纠偏】" + msg +
			"\n（这是规划者对本意图的即时指令；本次工具调用未执行，请据此调整下一步。若与你当前打算冲突，以此为准。）", nil
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.onToolDone != nil {
		h.onToolDone(name, input, result, isErr)
	}
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
}

// Stop 在 guard 原有语义之上补一层「空转回合」续跑:模型只输出了思考、既没给正文
// 也没调工具时，harness 会把它当成自然结束并以空 summary 收场(query.go 的
// ReasonCompleted + asst.Text())，一条本来还没做完的意图就这样断在半路。此时注入
// 一条续跑指令，让模型带着已有思考接着走。
func (h steerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	var (
		prevent  bool
		blocking []string
		msg      string
	)
	if h.inner != nil {
		prevent, blocking, msg = h.inner.Stop(ctx, messages)
	}
	// inner 已经决定硬停、或已经要注入自己的续跑消息 → 尊重它，不再叠加。
	// limit<=0 = 用户把「空响应重试次数」配成了 -1，即显式关掉这层。
	if prevent || len(blocking) > 0 || h.nudges == nil || h.limit <= 0 || !isThinkingOnlyTurn(messages) {
		return prevent, blocking, msg
	}
	n := h.nudges.Add(1)
	if n > int64(h.limit) {
		log.Printf("[work %s] 空转回合(仅思考、无正文无工具)已达续跑上限 %d，放行收场", h.label, h.limit)
		return prevent, blocking, msg
	}
	log.Printf("[work %s] 空转回合(仅思考、无正文无工具)，注入续跑指令 (%d/%d)", h.label, n, h.limit)
	return false, []string{emptyTurnNudge}, ""
}

// KillWork cancels the in-flight work running intentID (planner's kill_work tool).
// The work's agent-core session honors ctx cancellation and aborts promptly.
func (e *Engine) KillWork(intentID int64) error {
	e.workMu.Lock()
	run := e.work[intentID]
	e.workMu.Unlock()
	if run == nil {
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	run.cancel(agent.AbortKilledByPlanner)
	return nil
}

// Broadcaster exposes the engine's live activity pub/sub (used by the SSE handler).
func (e *Engine) Broadcaster() *Broadcaster { return e.bc }

// emitActivity sanitizes, persists and fans out one captured step, so storage
// and the live stream never diverge and neither ever sees a captured candidate.
func (e *Engine) emitActivity(t *Task, r db.Activity) db.Activity {
	cand := ""
	if e.flagScan != nil {
		r, cand = e.flagScan(t, r)
	}
	r = e.persistActivity(t, r)
	// Registration runs only after the sanitized row is durable: the human-review
	// ledger anchors on a real activity id, and pausing automation cannot lose the
	// produced output.
	if cand != "" && r.ID > 0 && e.flagRegister != nil {
		e.flagRegister(t, r.ID, cand)
	}
	return r
}

// emitSystemActivity persists a system note without candidate scanning. The
// note announcing a registration must never be re-scanned/re-registered (that
// would recurse), and system note text never carries a candidate.
func (e *Engine) emitSystemActivity(t *Task, r db.Activity) db.Activity {
	return e.persistActivity(t, r)
}

// persistActivity writes one already-sanitized activity row and broadcasts it.
func (e *Engine) persistActivity(t *Task, r db.Activity) db.Activity {
	id, err := e.appendActivity(t, r)
	if err != nil {
		// NO LONGER SILENT: dropping a record breaks command↔result pairing in the
		// trace — a tool_use whose tool_result was lost shows as "执行中" forever, and
		// a lost 'result'/'round' record leaves the session with no summary ("无总结").
		// Everything needed to分析根因 goes into ONE error-level line: reason class,
		// summary preview, running drop count for this task, and — on the FK case — a
		// live probe of WHY the parent exploration is unreachable.
		n := e.bumpDrop(t.ID)
		diag := ""
		// On the FK-parent failure (23503) probe the live DB so the log records WHY the
		// exploration is unreachable (row gone / wrong expID) instead of just that it is.
		if isFKViolation(err) {
			storeID := t.Store.ID()
			if exists, refs, maxID, dErr := e.m.pg.ExplorationDiag(storeID); dErr != nil {
				diag = fmt.Sprintf(" | FK诊断查询失败(store.expID=%d task.ExpID=%d): %v", storeID, t.ExpID, dErr)
			} else {
				diag = fmt.Sprintf(" | FK诊断: store.expID=%d task.ExpID=%d exploration存在=%v 引用它的task数=%d MAX(exploration.id)=%d",
					storeID, t.ExpID, exists, refs, maxID)
			}
		}
		log.Printf("[activity] task %s 丢弃活动记录(该任务累计第 %d 条) worker=%s kind=%s tool=%s tuid=%s reason=%s summary=%q: %v%s",
			t.ID, n, r.Worker, r.Kind, r.Tool, r.ToolUseID, dropReason(err), preview(r.Summary, 80), err, diag)
		e.touch(t.ID)
		return r
	}
	r.ID = id
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	e.bc.Publish(t.ID, r)
	e.touch(t.ID)
	return r
}

// appendActivity persists one activity row, retrying briefly on write failure.
// Concurrent planner + worker inserts into the same exploration's activity log
// occasionally fail; a couple of quick retries recover most. Crucially, every
// failure is now LOGGED (it used to be swallowed by an `if err == nil`), so the
// underlying DB error is finally visible for diagnosis.
func (e *Engine) appendActivity(t *Task, r db.Activity) (int64, error) {
	var id int64
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if id, err = t.Store.AppendActivity(r); err == nil {
			if attempt > 1 {
				log.Printf("[activity] task %s 写入第 %d 次重试成功 (worker=%s kind=%s tool=%s)",
					t.ID, attempt, r.Worker, r.Kind, r.Tool)
			}
			return id, nil
		}
		log.Printf("[activity] task %s 写入失败 (第 %d/3 次, worker=%s kind=%s tool=%s expID=%d): %v",
			t.ID, attempt, r.Worker, r.Kind, r.Tool, t.Store.ID(), err)
		time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
	}
	return 0, err
}

// SetReadiness wires the global "an LLM provider is configured" predicate (read by
// Ready() / the llm_configured indicator). Called once at startup.
func (e *Engine) SetReadiness(fn func() bool) { e.readiness = fn }

// SetFlagCapture installs the pre-persist candidate scan/sanitizer and the
// post-persist candidate sink. Wired by the server together with the flag-review
// routes; nil disables capture.
func (e *Engine) SetFlagCapture(scan func(t *Task, r db.Activity) (db.Activity, string), register func(t *Task, activityID int64, cand string)) {
	e.flagScan = scan
	e.flagRegister = register
}

// flagReviewHeld reports whether the task is waiting for a human platform
// verdict. Only a pending review holds work: a rejected verdict is a planner-
// visible fact that allows re-solving (but still blocks done). Unreadable DB is
// treated as "not held" so a transient query failure cannot brick every task;
// completion and terminal writes still fail closed in SQL.
func (e *Engine) flagReviewHeld(taskID string) bool {
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || id <= 0 || e.m == nil || e.m.pg == nil {
		return false
	}
	row, err := e.m.pg.PendingTaskFlagReview(id)
	if err != nil {
		return false
	}
	return row != nil
}

// SetAgentResolver installs a per-task planner/worker resolver (wired by the server).
// Called once at startup before any task loop runs, so no lock is needed on reads.
func (e *Engine) SetAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = false
	e.collabPlannerResolve = nil
}

// SetAuthoritativeAgentResolver installs a resolver whose nil result must not
// fall through to the global provider. Task-level failover chains use this so a
// fully exhausted chain cannot silently bypass its configured boundary.
func (e *Engine) SetAuthoritativeAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = true
	e.collabPlannerResolve = nil
}

// snapshotFor returns the planner/worker a task should run on, from the task-router
// resolver. nil,nil means the task is deliberately unavailable (e.g. an exhausted
// failover chain); there is no global-pair fallback.
func (e *Engine) snapshotFor(t *Task) (*agent.Planner, *agent.Worker) {
	if e.resolve != nil {
		p, w := e.resolve(t)
		if (p != nil && w != nil) || e.resolveAuthoritative {
			return p, w
		}
	}
	return nil, nil
}

// Ready reports whether a global LLM provider is configured (via the readiness
// predicate wired at startup).
func (e *Engine) Ready() bool {
	return e.readiness != nil && e.readiness()
}

// ReadyFor reports whether a specific task can resolve a planner/worker pair.
// An explicit task profile chain can be runnable even when no global default
// provider is configured, so task status must not rely on Ready alone.
func (e *Engine) ReadyFor(t *Task) bool {
	p, w := e.snapshotFor(t)
	return p != nil && w != nil
}

// Run starts the planner loop + N worker loops for a task. The loops always run
// but no-op until an LLM is configured (so a task created while idle picks up
// automatically once LLM is set from the UI).
//
// Collaborative runs (collaborative_runs.strategy=planner_worker) take the
// planner-only entry: the platform planner runs under a single planning lease and
// the host worker pool is zero — intents are claimed by the isolated guest (KTD3).
func (e *Engine) Run(ctx context.Context, t *Task) {
	// DB 是重启后的真源：pending 候选存在时不得拉起任何自动解题。
	if e.flagReviewHeld(t.ID) {
		e.Pause(t.ID, flagReviewPendingCause)
		log.Printf("[flag-review] task %s 等待人工平台验证，自动解题不启动", t.ID)
		return
	}
	ref := e.collaborativeRun(t)
	if ref != nil {
		// 协作运行统一走 RunCollaborative 生命周期屏障（collabMu 身份发布/stopping 重试/
		// coordinator 入屏障），消除旁路：goals.go/restore 等经 Run 的协作入口与派题入口
		// 遵守同一屏障，Stop/retire 的身份 fencing 才能匹配。
		if err := e.RunCollaborative(ctx, t, ref); err != nil {
			log.Printf("[collab] task %s 协作启动失败: %v", t.ID, err)
		}
		return
	}
	workers := effectiveWorkersForTask(t, t.Store, e.m.Workers())
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	if _, loaded := e.started.LoadOrStore(t.ID, true); loaded {
		e.deleteMu.RUnlock()
		t.Notify() // already running — just nudge a planning round
		return
	}
	rt := e.registerTaskRoutines(ctx, t.ID, 1+workers)
	e.deleteMu.RUnlock()
	e.touch(t.ID)
	runTaskRoutine(rt, func(loopCtx context.Context) { e.plannerLoop(loopCtx, t) })
	for i := 0; i < workers; i++ {
		name := fmt.Sprintf("work#%d", i+1)
		runTaskRoutine(rt, func(loopCtx context.Context) { e.workerLoop(loopCtx, t, name) })
	}
	e.startDeadlineCoordinator(ctx, t) // 任务级超时定时器(仅 timeout>0;去重)
	// 仅在「完全没有活动意图(open+running)」时才 kick 首轮规划。带种子意图的任务:种子已
	// 是 open,或已被上面刚起的 worker 抢先 claim 成 running——两种都算「有活干」,一律跳过
	// 首轮 planner,worker 直接领种子意图开跑,跑完由 NotifyDone/心跳唤醒 planner。
	// ⚠️ 不能用 Frontier(只数 open):worker 领取(open→running)与本检查存在竞态,会误 kick。
	// 重启自动恢复时也可能只剩 running 意图,同样应跳过。
	if has, _ := t.Store.HasActiveIntent(); !has {
		t.Notify() // kick the first planning round (acted on once LLM is ready)
	}
}

// RunCollaborative 以调用方已确认的协作 ref fail-closed 启动 planner-only 引擎。
// ref 为空即报错，绝不回退宿主 worker 池——消除 Run 内部重新查询 ref 的检查—使用
// 窗口（查询失败/租约失效在 Run 里会落回普通模式起宿主 worker）。派题入口与重启恢复
// 在确认活跃协作运行后显式调用本方法。started 按 task 幂等：已启动仅 Notify。
func (e *Engine) RunCollaborative(ctx context.Context, t *Task, ref *collabRunRef) error {
	if ref == nil {
		return errors.New("collaborative run ref required")
	}
	// 与宿主引擎同一道门：pending 候选期间协作 planner 也不得启动。
	if e.flagReviewHeld(t.ID) {
		e.Pause(t.ID, flagReviewPendingCause)
		return errors.New("task is waiting for a human flag verdict")
	}
	if e.m == nil || e.m.pg == nil {
		return errors.New("collaborative run requires database")
	}
	for {
		e.collabMu.Lock()
		e.deleteMu.RLock()
		if e.IsDeleting(t.ID) {
			e.deleteMu.RUnlock()
			e.collabMu.Unlock()
			return errors.New("task is being deleted")
		}
		if _, loaded := e.started.LoadOrStore(t.ID, true); loaded {
			e.runtimeMu.Lock()
			rt := e.runtimes[t.ID]
			stopping := rt != nil && rt.stopping
			e.runtimeMu.Unlock()
			e.deleteMu.RUnlock()
			e.collabMu.Unlock()
			if stopping {
				// 旧 runtime 正在停止（Stop 已 cancel、wg.Wait 中）：不能仅 Notify 返回成功
				// （Stop 随后清 started 会丢失本次启动）。等停止完成后重试。
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Millisecond):
				}
				continue
			}
			t.Notify()
			return nil
		}
		rt := e.registerTaskRoutines(ctx, t.ID, 2) // lease heartbeat + planner
		e.runtimeMu.Lock()
		rt.collabSession = ref.SessionID
		rt.collabEpoch = ref.Epoch
		rt.stopping = false
		e.runtimeMu.Unlock()
		e.deleteMu.RUnlock()
		e.touch(t.ID)
		if e.collabPrepare != nil {
			e.collabPrepare(t)
		}
		scope := e.startCollaborativePlanner(rt, t, ref)
		e.runtimeMu.Lock()
		rt.collabScope = scope
		e.runtimeMu.Unlock()
		// coordinator 注册（可能 registerTaskRoutines）须在 collabMu 屏障内，否则 Stop
		// 清除旧 runtime 后原 Run 才注册 coordinator 会凭空产生无协作身份的新 runtime。
		e.startDeadlineCoordinatorWithScope(ctx, t, scope)
		e.collabMu.Unlock()
		if has, _ := t.Store.HasActiveIntent(); !has {
			t.Notify()
		}
		return nil
	}
}

// StopCollaborativePlanner 停止协作 planner-only 引擎（会话取消/运行停止）。与 StopTask
// 区别：不设删除标志、不清 task 级状态（暂停/deadline 等保留），仅停协作 planner。
// 身份 fencing：runtime 承载的 session/epoch 须匹配，迟到的旧 session 取消不得停掉新
// session 或宿主 runtime。wg.Wait 在 runtimeMu 外（不阻塞 routine 退出）；旧循环确认退出
// 后移除 runtime + started 并释放规划租约，使同题重派可立即重新 RunCollaborative。
func (e *Engine) StopCollaborativePlanner(taskID string, sessionID, epoch int64) {
	e.collabMu.Lock()
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt == nil || rt.collabSession != sessionID || rt.collabEpoch != epoch {
		e.runtimeMu.Unlock()
		e.collabMu.Unlock()
		return
	}
	rt.stopping = true // RunCollaborative loaded 分支见此须等停止完成重试，不丢启动
	rt.cancel()
	e.runtimeMu.Unlock()
	e.collabMu.Unlock()
	rt.wg.Wait() // 锁外等待，不阻塞 routine 退出
	// 清理须再持 collabMu 并指针比较：双 Stop 或停止后重派时，runtime 已换则不得误删
	// 新运行的 started/coordStarted，也不得释放新租约。租约释放与清理同在 collabMu 内
	// 原子完成（仅本次确认停止的旧 runtime 才释放），封闭「迟到旧 Stop 释放同 session
	// 重启后新租约」窗口——Run 重派须待本锁释放后才能 acquire。
	e.collabMu.Lock()
	e.runtimeMu.Lock()
	if e.runtimes[taskID] == rt {
		delete(e.runtimes, taskID)
		e.started.Delete(taskID)
		e.coordStarted.Delete(taskID)
		if e.m != nil && e.m.pg != nil {
			if _, err := e.m.pg.ReleasePlanningLease(sessionID, e.planningOwner, epoch); err != nil {
				log.Printf("[collab] 运行 %d 释放规划租约失败: %v", sessionID, err)
			}
		}
	}
	e.runtimeMu.Unlock()
	e.collabMu.Unlock()
}

// retireCollaborativeRuntime 由续租失败的 heartbeat goroutine 调用（自身属于 rt.wg，
// 不能 Wait 自己）：在 collabMu 屏障内 cancel runtime + 指针匹配移除 + 删 started，使新
// Run 新建 runtime 而非复用 canceled ctx。其余 goroutine 随 ctx 取消自然退出。身份 fencing
// 防迟到退役误清新 session。不释放租约（租约已被接管/过期，新 holder 持有）。
func (e *Engine) retireCollaborativeRuntime(taskID string, sessionID, epoch int64) {
	e.collabMu.Lock()
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt != nil && rt.collabSession == sessionID && rt.collabEpoch == epoch {
		rt.stopping = true
		rt.cancel()
		delete(e.runtimes, taskID)
		e.started.Delete(taskID)
		e.coordStarted.Delete(taskID)
	}
	e.runtimeMu.Unlock()
	e.collabMu.Unlock()
}

// plannerHeartbeatInterval 解析任务的 planner 心跳间隔。db.CreateTask 已归一
// (低于 600 一律抬到 600);这里再兜一次底,防内存态异常值。
func plannerHeartbeatInterval(t *Task) time.Duration {
	sec := t.PlanHeartbeatSeconds
	if sec < db.MinPlanHeartbeatSeconds { // 下限=默认=600(10min)
		sec = db.MinPlanHeartbeatSeconds
	}
	return time.Duration(sec) * time.Second
}

// resetPlannerTimer 安全重臂一个可能已触发的 Timer(标准 Stop→drain→Reset 模式)。
func resetPlannerTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}

func (e *Engine) plannerLoop(ctx context.Context, t *Task) {
	e.plannerLoopWithScope(ctx, t, nil)
}

func (e *Engine) plannerLoopWithScope(ctx context.Context, t *Task, collab *collaborativePlannerScope) {
	store := t.Store
	if collab != nil && collab.store != nil {
		store = collab.store
	}
	interval := plannerHeartbeatInterval(t)
	// 心跳定时器在 loop 入口臂 = 从任务 start 计时:即使是跳过首轮 planner 的 seed 任务
	// (Run 里 frontier 非空不 kick 首轮)、这里一直阻塞,心跳也会在「任务 start + interval」
	// 触发第一轮规划。之后每次唤醒(边沿/心跳)都重臂 = 距上次任意规划触发的时长。
	heartbeat := time.NewTimer(interval)
	defer heartbeat.Stop()

	// runRound 跑一轮规划(含 debounce 合并 + 各 guard)。src 仅用于日志区分触发来源。
	runRound := func(src string) {
		// debounce: coalesce a burst of changes into one planning round
		timer := time.NewTimer(e.debounce)
	drain:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return // 退役/停止：debounce 期间 ctx 取消即退出，不借新 runtime 继续 Plan
			case <-t.notify:
			case <-timer.C:
				break drain
			}
		}
		if ctx.Err() != nil {
			return
		}
		var planner *agent.Planner
		if collab != nil && collab.resolve != nil {
			planner = collab.resolve(t)
		} else {
			planner, _ = e.snapshotFor(t)
		}
		if planner == nil {
			return // idle until LLM configured
		}
		if e.IsPaused(t.ID) {
			return // user-paused: don't plan
		}
		if e.IsDeleting(t.ID) {
			return
		}
		// terminal task (goals all met → done, or failed): the run is over. A
		// resume/nudge — e.g. auto-resume of the active task on restart — must NOT
		// re-plan (it would burn an LLM round and re-confirm a settled result).
		if isTerminalStatus(t.lifecycleSnapshot().Status) {
			return
		}
		// 任务级超时收尾中:丢弃普通唤醒——worker 收尾写回、Resume 的 Notify 都不再
		// 触发常规规划轮;终局那一轮由协调器(settleTask)直接驱动,不走这里。
		if e.isSettling(t.ID) {
			return
		}
		if err := store.VerifyPlanningGuard(); err != nil {
			return
		}
		// goalless（人工直投）分支：任务已无 open 目标时 planner 不跑——跑了会重判
		// met→cancelExec 杀掉用户经主 agent 直投的意图。是否结束改由 frontier 决定：
		// 还有 open/running 意图 → 保持 running、静默等待；意图已全部跑干 → 落 done。
		// 整段纯 Go、不触发任何 LLM 调用，也不打规划轮 marker。
		if open, err := store.HasOpenGoal(); err == nil && !open {
			if err := store.VerifyPlanningGuard(); err != nil {
				return
			}
			t.drainTriggers() // 丢弃累积的 done/finding 触发，避免 goalless 长会话里无界增长
			if active, err := store.HasActiveIntent(); err == nil && !active {
				// 从未启动过的 created 任务（典型：建题后还没派发就遇到后端重启、
				// 启动自恢复把 plannerLoop 拉起来）此时没有 goal 是正常的——goal 由
				// 派发时的 bootstrap 拆解创建。这里绝不能判 done，否则任务再也无法
				// 派发（startTask 会以「任务已结束」409）。
				if goallessFinalizeAllowed(t.lifecycleSnapshot()) {
					if err := store.VerifyPlanningGuard(); err != nil {
						return
					}
					// frontier 抽干且无在跑意图 → 收尾。用 Guarded 版做 CAS，避免踩到并发的
					// pause/delete/超时收尾的状态转换。
					if ok, why := e.ctfCompletionAllowed(t.ID); !ok {
						e.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: why})
					} else if won, err := e.m.SetTaskStatusGuarded(t.ID, "done"); err != nil {
						log.Printf("[goalless] task %s 收尾落 done 失败: %v", t.ID, err)
					} else if won {
						e.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
							Summary: "目标已全部达成，直投意图已执行完毕，任务结束"})
					}
				}
			}
			return // goalless 分支永不进入 planner.Plan
		}
		if !e.beginTaskOperation(t.ID) {
			return
		}
		defer e.decInflight(t.ID)
		e.stampFirstRun(t) // 首次真正规划 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
		e.touch(t.ID)
		emit := func(r db.Activity) { e.emitActivity(t, r) }
		ectx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false) // cancellable by Pause; 带任务 deadline
		if ectx.Err() != nil || e.IsDeleting(t.ID) {
			return
		}
		log.Printf("[planner] task %s 规划中…(%s 触发)", t.ID, src)
		// round marker: each Plan() is one planner round; emit a boundary so the
		// UI can separate rounds in the transcript (kind='round').
		e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
			Summary: fmt.Sprintf("第 %d 轮规划", e.nextPlannerRound(t.ID))})
		// what fired this round (worker done / finding; may be several — debounce
		// coalesces a burst; empty for time/heartbeat wakes).
		triggers := t.drainTriggers()
		taskIDInt, _ := strconv.ParseInt(strings.TrimSpace(t.ID), 10, 64)
		// Planner 首屏确定性实时题单板：汇总挑战状态与在跑/排队意图，替换零散的满载单行提示，
		// 让规划模型首轮直接掌握全局槽位与队列，无需每轮重复调工具对账。
		if e.m != nil && store != nil {
			if base := e.m.Workers(); base > 0 {
				effectiveWorkers := effectiveWorkersForTask(t, store, base)
				if board := buildPlannerLiveBoard(store, taskIDInt, effectiveWorkers); board != "" {
					triggers = append(triggers, agent.TriggerEvent{Kind: "system", Detail: board})
				} else if runningCnt := countRunningIntents(store); runningCnt >= effectiveWorkers {
					triggers = append(triggers, agent.TriggerEvent{
						Kind:   "system",
						Detail: fmt.Sprintf("[物理 Worker 槽位满载] 当前运行中意图 %d / 全局并发上限 %d（空闲 0）；新派发的意图将排队等待，如需让 Easy 题立即开跑请避免对单题开过多赛马路数，或在系统设置调高并发 Worker 数。", runningCnt, effectiveWorkers),
					})
				}
			}
		}
		// 观测本轮 Planner 是否有显式决策动作或文字说明，用于严格区分「真异常/静默早退」与「按策略主动不派发」。
		var sawActionTool, sawDecisionText bool
		observedEmit := func(rec db.Activity) {
			switch rec.Kind {
			case "tool_use":
				switch rec.Tool {
				case "add_intent", "prove_goal", "goal_met", "steer_work", "kill_work", "dispatch_scout", "launch_race_group":
					sawActionTool = true
				}
			case "text":
				if strings.TrimSpace(rec.Summary) != "" || strings.TrimSpace(rec.Detail) != "" {
					sawDecisionText = true
				}
			}
			emit(rec)
		}
		// 自愈①：Planner 单轮硬超时保护（180s），防止长思考模型或上游 API 挂起锁死规划协程。
		roundCtx, roundCancel := context.WithTimeout(ectx, plannerRoundTimeout)
		e.BeginLLMCall(t.ID)
		met, reason, err := planner.Plan(roundCtx, taskIDInt, e.m.assets, store, t.Goal, triggers, observedEmit)
		e.EndLLMCall(t.ID)
		roundCancel()

		// 自愈②：若撞上下文长度上限，立即切换极简态势模式（CompactSituational）在同轮重试一次。
		if err != nil && ectx.Err() == nil && isContextLengthError(err) {
			log.Printf("[planner-heal] task %s 触发上下文超限，切换极简态势模式自动重试: %v", t.ID, err)
			e.emitActivity(t, db.Activity{
				Worker:  "planner",
				Kind:    "text",
				Summary: "检测到规划上下文超限，已自动切换极简态势模式重试本轮。",
			})
			sawActionTool, sawDecisionText = false, false
			retryCtx, retryCancel := context.WithTimeout(agent.WithCompactSituational(ectx), plannerRoundTimeout)
			e.BeginLLMCall(t.ID)
			met, reason, err = planner.Plan(retryCtx, taskIDInt, e.m.assets, store, t.Goal, triggers, observedEmit)
			e.EndLLMCall(t.ID)
			retryCancel()
		}

		roundTimedOut := err != nil && ectx.Err() == nil && errors.Is(err, context.DeadlineExceeded)
		switch {
		case roundTimedOut:
			log.Printf("[planner-heal] task %s 本轮规划超 %s 自动中止，触发自愈巡检", t.ID, plannerRoundTimeout)
			e.emitActivity(t, db.Activity{
				Worker:  "planner",
				Kind:    "text",
				Summary: fmt.Sprintf("规划单轮耗时超过 %s 已自动熔断中止，避免阻塞任务调度。", plannerRoundTimeout),
			})
		case err != nil && ectx.Err() == nil:
			log.Printf("[planner] task %s 规划出错: %v", t.ID, err)
		case met:
			if ectx.Err() != nil {
				return
			}
			if err := store.VerifyPlanningGuard(); err != nil {
				log.Printf("[planner] task %s 规划轮已失租，丢弃迟到目标达成判定: %v", t.ID, err)
				return
			}
			if ok, why := e.ctfCompletionAllowed(t.ID); !ok {
				log.Printf("[planner] task %s 判定达成但缺少验证证据: %s", t.ID, why)
				e.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", Summary: why})
				break
			}
			log.Printf("[planner] task %s 判定目标达成: %s", t.ID, reason)
			// 所有目标达成 → 持久化任务状态为 done（前端 DTO 会优先展示该终态）。
			if err := e.m.SetTaskStatus(t.ID, "done"); err != nil {
				log.Printf("[planner] task %s 标记完成落库失败: %v", t.ID, err)
			}
			// 任务已判完成 → 立刻取消在跑的 worker：它们手头的意图跑出来也没意义了。
			// 下一轮 worker 循环撞终态门就不再领新意图;被取消的这批走下方"任务已完成"分支
			// 归为 stopped(而非 blocked)。
			e.cancelExec(t.ID, agent.AbortGoalMet)
		default:
			log.Printf("[planner] task %s 规划完成", t.ID)
		}

		// 自愈③：断链孤儿题二级兜底（5 条硬护栏，绝不推翻 Planner 正常策略裁决或绕过目标核对）：
		//   1) 仅在本轮发生真异常（超时 / 报错 / 无动作且无文字的静默早退）时介入；正常输出决策说明则尊重 Planner；
		//   2) 任务已进入 settling 收尾期绝不补派；
		//   3) 仅挽救最新意图为 exhausted 的被迫断链题，绝不复活 stopped(主动止损) 或 done 题；
		//   4) 当前活跃题数已达 MaxActiveChallenges 上限时绝不强塞；
		//   5) 用户启用自定义派题意图（custom_directive）时仅补唤醒 Planner 重判，绝不越权代派。
		plannerMalfunction := roundTimedOut || (err != nil && ectx.Err() == nil) || (!sawActionTool && !sawDecisionText)
		if !met && taskIDInt > 0 && store != nil && store.DB() != nil && !e.IsPaused(t.ID) && !e.IsDeleting(t.ID) && !e.isSettling(t.ID) {
			orphaned, activeChallengeCnt := findOrphanedChallenges(store, taskIDInt)
			if len(orphaned) == 0 || !plannerMalfunction {
				e.orphanNoOpStreak.Delete(t.ID)
			} else {
				maxActive := 3
				hasCustomDirective := false
				if card, _, _, cerr := store.DB().TaskChallengeMeta(taskIDInt); cerr == nil {
					if card.Benchmark != nil && card.Benchmark.MaxActiveChallenges > 0 {
						maxActive = card.Benchmark.MaxActiveChallenges
					}
					if card.Strategy != nil && card.Strategy.AttitudeStrategy == "custom" && strings.TrimSpace(card.Strategy.CustomDirective) != "" {
						hasCustomDirective = true
					}
				}
				if activeChallengeCnt >= maxActive {
					// 活跃槽位已满，按策略本就应排队等待，不触发兜底。
					e.orphanNoOpStreak.Delete(t.ID)
				} else {
					streak := 1
					if prev, ok := e.orphanNoOpStreak.Load(t.ID); ok {
						if n, ok2 := prev.(int); ok2 {
							streak = n + 1
						}
					}
					e.orphanNoOpStreak.Store(t.ID, streak)
					now := time.Now()
					allowAction := true
					if prev, ok := e.orphanRetry.Load(t.ID); ok {
						if ts, ok2 := prev.(time.Time); ok2 && now.Sub(ts) < 45*time.Second {
							allowAction = false
						}
					}
					if allowAction {
						e.orphanRetry.Store(t.ID, now)
						if streak >= 2 && !hasCustomDirective {
							availSlots := maxActive - activeChallengeCnt
							if availSlots < len(orphaned) {
								orphaned = orphaned[:availSlots]
							}
							spawned := spawnDeterministicOrphanFallback(t, store, taskIDInt, orphaned)
							e.orphanNoOpStreak.Store(t.ID, 0)
							if len(spawned) > 0 {
								log.Printf("[planner-heal] task %s Planner 连续 %d 轮异常/静默空转，引擎在空闲槽位内兜底派发 exhausted 断链题 %v -> %v", t.ID, streak, orphaned, spawned)
								e.emitActivity(t, db.Activity{
									Worker:  "planner",
									Kind:    "text",
									Summary: fmt.Sprintf("Planner 连续 %d 轮异常/静默早退，引擎已为被迫断链题（%s）兜底派发恢复意图，防止热容器冷却。", streak, strings.Join(orphaned, "、")),
								})
							}
						} else {
							log.Printf("[planner-heal] task %s 检测到 Planner 异常/静默空转且存在 exhausted 断链题 %v（streak=%d, custom=%v），15s 后补发唤醒由 Planner 重新裁决", t.ID, orphaned, streak, hasCustomDirective)
							taskRef := t
							time.AfterFunc(15*time.Second, func() {
								if !e.IsPaused(taskRef.ID) && !e.IsDeleting(taskRef.ID) && !e.isSettling(taskRef.ID) {
									taskRef.Notify()
								}
							})
						}
					}
				}
			}
		}
		e.touch(t.ID)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.notify:
			runRound("edge") // worker 结束 / finding / kill / resume / seed 首轮
		case <-heartbeat.C:
			// 周期兜底:死锁兜底 + 唤醒去监督飞行中的 worker(steer/kill) + 周期复查。
			runRound("heartbeat")
		}
		// 每次唤醒(边沿或心跳)后重臂心跳:任意规划触发都重算这段静置计时。
		resetPlannerTimer(heartbeat, interval)
	}
}

func (e *Engine) workerLoop(ctx context.Context, t *Task, name string) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		_, worker := e.snapshotFor(t)
		if worker == nil {
			if sleepCtx(ctx, 1500*time.Millisecond) {
				return
			}
			continue
		}
		if e.IsPaused(t.ID) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // user-paused: don't claim/execute intents
		}
		if e.IsDeleting(t.ID) {
			return
		}
		if e.isSettling(t.ID) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // 任务超时收尾中:不再领新意图(在跑的自行收尾,协调器等其 drain)
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // 任务已终态(done/failed/timeout):停止领取遗留意图,别在完成后空跑 frontier
		}
		if !e.beginTaskOperation(t.ID) {
			return
		}
		claimed := e.runWorkerStep(ctx, t, name, worker)
		e.decInflight(t.ID)
		if !claimed && sleepCtx(ctx, 800*time.Millisecond) {
			return
		}
	}
}

// runWorkerStep claims one intent from the frontier and fully settles it via
// runIntent. Returns false when nothing was claimable. The pool worker loop is its
// only caller.
func (e *Engine) runWorkerStep(ctx context.Context, t *Task, name string, worker *agent.Worker) bool {
	intent := e.claimNext(t, name)
	if intent == nil {
		return false
	}
	log.Printf("[worker %s] task %s 领取意图 #%d", name, t.ID, intent.ID)
	return e.runIntent(ctx, t, name, worker, intent, "", "")
}

// runIntent executes and fully settles one already-claimed (state=running) intent.
// Both the pool worker loop (via runWorkerStep) and the human-message handler (via
// runDetachedIntent, a dedicated goroutine outside the worker pool) call it, so the
// execute/retry/state-write logic lives in exactly one place. A non-empty message
// is injected as this turn's input through ExecuteWithMessage; requestID keys the
// transcript marker that dedups re-injection across model_error retries. The caller
// must already hold one task-operation admission for the whole sequence so a delete
// cannot observe quiescence between the LLM return and the final DB writes.
func (e *Engine) runIntent(ctx context.Context, t *Task, name string, worker *agent.Worker, intent *db.Node, requestID, message string) bool {
	hasChatMessage := message != ""
	e.stampFirstRun(t) // 首次真正执行 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
	e.touch(t.ID)
	emit := func(r db.Activity) { e.emitActivity(t, r) }
	ectx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false) // cancellable by Pause; 带任务 deadline
	if ectx.Err() != nil || e.IsDeleting(t.ID) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 领取后回退失败: %v", name, t.ID, intent.ID, err)
		}
		return true
	}
	// per-work child context so the planner's kill_work can stop just this work.
	workCtx, workCancel := context.WithCancelCause(ectx)
	e.registerWork(intent.ID, workCancel)
	// wrap the guard hooks so steer_work can inject a mid-run course-correction
	// for THIS intent (drained before the worker's next tool call).
	iid := intent.ID
	taskEmit := func(a db.Activity) {
		nid := iid
		a.NodeID, a.Worker = &nid, name
		emit(a)
	}
	label := fmt.Sprintf("%s · #%d", name, iid)
	workCtx = intercept.WithTaskContext(workCtx, t.ID, label, taskEmit)
	// nudges 有意建在 model_error 重跑循环之外:空转续跑的上限是「这条意图」的总量，
	// 重跑一轮不该把额度清零重来。
	var turnUsed, stallTurns, repeatStreak, reflectionCount atomic.Int64
	var lastActionMu sync.Mutex
	lastActionSig := ""
	if initMeta := intent.RaceMeta(); initMeta.TurnUsed > 0 {
		turnUsed.Store(int64(initMeta.TurnUsed))
	}
	if initMeta := intent.RaceMeta(); initMeta.ReflectionCount > 0 {
		reflectionCount.Store(int64(initMeta.ReflectionCount))
	}
	hooks := steerHooks{
		inner:  t.Guard.Hooks(),
		drain:  func() (string, bool) { return e.drainSteer(iid) },
		nudges: &atomic.Int64{},
		limit:  e.emptyTurnNudgeLimit(),
		label:  label,
		onToolDone: func(toolName string, input, result []byte, isErr bool) {
			tu := turnUsed.Add(1)
			action := toolName
			if len(input) > 0 {
				var m map[string]any
				if json.Unmarshal(input, &m) == nil {
					for _, k := range []string{"command", "summary", "path", "url", "q"} {
						if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
							action = toolName + ": " + preview(strings.TrimSpace(v), 64)
							break
						}
					}
				}
			}
			// 精准停滞检测（避免误伤正常侦察）：仅在「连续重复相似动作 ≥ 4 次」或「连续 ≥ 12 轮无新进展」时注入 1 次反思。
			isProgress := !isErr && (toolName == "record_fact" || toolName == "report_finding" || toolName == "run_probe" || toolName == "submit_flag" || toolName == "insert_assets")
			actionSig := strings.ToLower(preview(action, 36))
			lastActionMu.Lock()
			if actionSig != "" && actionSig == lastActionSig {
				repeatStreak.Add(1)
			} else {
				lastActionSig = actionSig
				repeatStreak.Store(1)
			}
			lastActionMu.Unlock()

			if isProgress {
				stallTurns.Store(0)
				repeatStreak.Store(0)
			} else if (repeatStreak.Load() >= 4 || stallTurns.Add(1) >= 12) && reflectionCount.Load() < 1 {
				stallTurns.Store(0)
				repeatStreak.Store(0)
				rc := reflectionCount.Add(1)
				_ = e.SteerWork(iid, "【停滞自反思】检测到你在原地重复相似操作或连续多轮未产出新线索。请用 2 句话复盘卡点并立刻切换攻击面，或用 record_fact 写回已证伪的死路。")
				_ = t.Store.UpdateIntentProgress(iid, map[string]any{
					"turn_used":        tu,
					"reflection_count": rc,
					"latest_action":    action,
				})
			} else {
				_ = t.Store.UpdateIntentProgress(iid, map[string]any{
					"turn_used":     tu,
					"latest_action": action,
				})
			}
			// 捕获工具输出中的非占位候选 Flag / 平台 submit 成功信号，通知 RaceCoordinator。
			if e.onCandidateFlag != nil && len(result) > 0 {
				resText := string(result)
				verified := strings.Contains(resText, `"correct":true`) || strings.Contains(resText, `"correct": true`)
				if matches := fusedFlagCandidateRe.FindAllString(resText, 3); len(matches) > 0 {
					for _, cand := range matches {
						if !isFusedPlaceholderFlag(cand) {
							e.onCandidateFlag(t, intent, cand, verified, preview(action, 96))
						}
					}
				} else if verified && toolName == "Bash" {
					// submit 返回 correct=true 但输出里没回显 flag 时，从输入命令中提取 flag
					if inMatches := fusedFlagCandidateRe.FindAllString(string(input), 2); len(inMatches) > 0 {
						for _, cand := range inMatches {
							if !isFusedPlaceholderFlag(cand) {
								e.onCandidateFlag(t, intent, cand, true, preview(action, 96))
							}
						}
					}
				}
			}
		},
	}
	wTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	if meta := intent.RaceMeta(); meta.LLMProfileID > 0 && e.resolveBranchProvider != nil {
		if bProv, bModel := e.resolveBranchProvider(meta.LLMProfileID); bProv != nil {
			workCtx = agent.WithProviderOverride(workCtx, agent.ProviderOverride{Provider: bProv, Model: bModel})
		}
	}
	if e.prepareWorkerRun != nil {
		var releaseBenchmark func()
		workCtx, releaseBenchmark = e.prepareWorkerRun(workCtx, t, intent)
		defer releaseBenchmark()
	}
	// K3：L1 指纹前置推卡。按任务描述 + 本次意图 payload 做确定性匹配，命中时把
	// 紧凑实战卡块合并进意图副本的 payload（worker 启动上下文会渲染它）；不写回库。
	// D4：接力意图的隧道探活块先并入同一意图副本，再由 K3 推卡叠加。
	execIntent := intent
	if probeBlock := tunnelProbeBlockFrom(workCtx); strings.TrimSpace(probeBlock) != "" {
		execIntent = intentWithTunnelProbeBlock(execIntent, probeBlock)
	}
	if e.pushPlaybooks != nil {
		contextText := strings.TrimSpace(t.Name + "\n" + t.Description + "\n" + t.Goal + "\n" + string(intent.Payload))
		if block, _ := e.pushPlaybooks(workCtx, wTaskID, contextText, kbFingerprintPushMaxCards); strings.TrimSpace(block) != "" {
			execIntent = intentWithKBPlaybookBlock(execIntent, block)
		}
	}
	e.BeginLLMCall(t.ID)
	var reason harness.TerminalReason
	var wrote agent.WriteCounts
	var err error
	if hasChatMessage {
		reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, execIntent, hooks, emit, t.NotifyFinding, requestID, message)
	} else {
		reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, execIntent, hooks, emit, t.NotifyFinding)
	}
	e.EndLLMCall(t.ID)
	// model_error 收场 → 额外重跑几次（退避后再试）。仅在意图仍属本 work、任务
	// 未暂停/未终止/未取消【且未进入收尾】时重试；否则让位给对应分支处理(收尾期不
	// 再重试,避免退避挤占其他 worker 的优雅收尾窗口)。
	maxRetries, retryBackoff := e.modelErrorRetryPolicy()
	for attempt := 1; attempt <= maxRetries &&
		retryableWorkerModelError(reason, err) &&
		workCtx.Err() == nil && ectx.Err() == nil && !e.IsPaused(t.ID) && !e.isSettling(t.ID); attempt++ {
		log.Printf("[worker %s] task %s 意图 #%d model_error 收场，%v 后重试 (%d/%d)",
			name, t.ID, intent.ID, retryBackoff, attempt, maxRetries)
		if sleepCtx(workCtx, retryBackoff) {
			break // 退避期间被取消（终止/暂停）→ 交给下方分支处理
		}
		e.BeginLLMCall(t.ID)
		if hasChatMessage {
			reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, execIntent, hooks, emit, t.NotifyFinding, requestID, message)
		} else {
			reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, execIntent, hooks, emit, t.NotifyFinding)
		}
		e.EndLLMCall(t.ID)
	}
	// Capture kill state before detachWork cancels workCtx. kill = this work's
	// ctx was cancelled (planner kill_work) while the TASK ctx kept running; a
	// pause cancels the task ctx (ectx) instead. Checking workCtx.Err() AFTER
	// unregister would always be true (unregister cancels it) → every completed
	// work would be wrongly marked stopped.
	workCause := context.Cause(workCtx)
	killed := workCtx.Err() != nil && ectx.Err() == nil
	action, completeWork := e.detachWork(intent.ID)
	// A caller may stop waiting and release its in-memory reservation before the
	// agent honors cancellation. The named context cause remains authoritative and
	// still settles the stopped run into a recoverable state.
	if action == "" {
		switch {
		case errors.Is(workCause, agent.AbortWorkPausedByUser):
			action = "pause"
		case errors.Is(workCause, agent.AbortWorkCancelledByUser):
			action = "cancel"
		}
	}
	var controlErr error
	defer func() { completeWork(controlErr) }()
	if action == "pause" {
		controlErr = transitionIntentState(t.Store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 暂停状态落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已暂停", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	if action == "cancel" {
		// Park the stopped run in paused before handing cleanup to the API. If the
		// request disconnects after cancellation, the intent remains recoverable and
		// a later cancel can finish cleanup instead of leaving a phantom running row.
		controlErr = transitionIntentState(t.Store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 取消栅栏落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已停止，等待取消清理", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	// if a pause cancelled this run mid-flight, return the intent to the frontier
	// so it is re-claimed on resume — the worker will resume the prior LLM
	// conversation from its transcript instead of restarting from scratch.
	if ectx.Err() != nil && taskExecutionPaused(context.Cause(ectx)) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 任务暂停回退失败: %v", name, t.ID, intent.ID, err)
		}
		return true
	}
	// 任务超时收尾的硬兜底 cancel(非 pause、非 kill)取消了本 run → 归为 exhausted(已收尾),
	// 不要误标 blocked。此时 worker 通常已在 settlement 阶段把结果写回。
	if ectx.Err() != nil && e.isSettling(t.ID) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "exhausted"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 超时收尾状态落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务超时收尾结束(exhausted)，写回 %s", name, t.ID, intent.ID, wrote)
		e.touch(t.ID)
		return true
	}
	// 任务已判完成(done via 常规路径)→ 上面 cancelExec 取消了本 run。意图结果已无意义,
	// 标 stopped(不是 blocked),别污染已完成任务的意图状态。
	if ectx.Err() != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 终态停止落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务已完成而取消(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	// killed by the planner: mark stopped (don't write back results, don't auto-reclaim).
	if killed {
		if err := transitionIntentState(t.Store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d planner 停止落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 被终止(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		t.Notify()
		return true
	}
	if err != nil {
		log.Printf("[worker %s] intent %d: %v", name, intent.ID, err)
	}
	// terminal分流：撞步数上限 ≠ 完成。max_turns→exhausted（规划者据此知道这个方向
	// 试过但没真正做完、需换角度，而非当成已覆盖永久跳过）；出错→blocked；正常→done。
	state := "done"
	switch {
	case err != nil:
		state = "blocked"
	case reason == harness.ReasonMaxTurns:
		state = "exhausted"
		log.Printf("[worker %s] intent %d 撞步数上限(exhausted)，本次写回 %s", name, intent.ID, wrote)
	case reason == harness.ReasonTimeout:
		state = "exhausted"
		log.Printf("[worker %s] intent %d 运行超时(exhausted)，收尾后写回 %s", name, intent.ID, wrote)
	}
	if state == "blocked" && isTaskLLMChainExhausted(err) {
		_ = t.Store.SetIntentBlockedReason(intent.ID, db.IntentBlockedLLMQuota)
	} else {
		if stateErr := transitionIntentState(t.Store, intent.ID, "running", state); stateErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 终态 %s 落库失败: %v", name, t.ID, intent.ID, state, stateErr)
		}
	}
	log.Printf("[worker %s] task %s 意图 #%d 结束: %s (写回 %s)", name, t.ID, intent.ID, state, wrote)
	if e.onIntentFinish != nil {
		e.onIntentFinish(t, intent, state, wrote)
	}
	// 执行面确定性自动续命（含双重熔断）：exhausted 且有进展且未达最大接力深度时，
	// 在释放容器租约前由引擎直接落盘下一条接力意图（带 continues 边），不再唤醒 Planner 占上下文；
	// 触发零进展熔断或达最大深度时才唤醒 Planner 执行战略补救。
	autoContinued := false
	if state == "exhausted" && ctx.Err() == nil && !t.Paused {
		if nextID, cbReason := maybeSpawnContinuationIntent(t, intent, wrote); nextID > 0 {
			autoContinued = true
			log.Printf("[worker %s] task %s 意图 #%d 撞限自动续命 → #%d (写回 %s)", name, t.ID, intent.ID, nextID, wrote)
		} else if cbReason != "" {
			log.Printf("[worker %s] task %s 意图 #%d 触发续命熔断(%s)，交回 Planner 裁决", name, t.ID, intent.ID, cbReason)
		}
	}
	e.touch(t.ID)
	if !autoContinued {
		t.NotifyDone(intent.ID) // 异常/熔断/正常完成才唤醒 planner；正常自动续命不占 planner 上下文
	}
	return true
}

const (
	maxWorkerContinuationDepth = 4                 // 默认最多自动续命 4 次（S1-2 升级，可经 TaskStrategyConfig 盘中调整）
	plannerRoundTimeout        = 180 * time.Second // Planner 单轮硬超时，防止长思考模型或 API 挂起锁死调度
)

// isContextLengthError 判断错误是否属于上游 LLM 上下文窗口超限，用于触发极简态势模式自愈重试。
func isContextLengthError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, kw := range []string{
		"context_length_exceeded",
		"maximum context length",
		"prompt is too long",
		"too many tokens",
		"context window",
		"token limit",
		"exceeds the maximum",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// spawnDeterministicOrphanFallback 在 Planner 连续 2 轮未为断链未通关题派发任务时，
// 由引擎确定性派发一条换思路深挖意图，确保热容器不被空等冷却、任务永不静默停摆。
func spawnDeterministicOrphanFallback(t *Task, store *db.ExplorationStore, taskID int64, orphaned []string) []int64 {
	if t == nil || store == nil || len(orphaned) == 0 {
		return nil
	}
	var ids []int64
	for _, ck := range orphaned {
		if hasOpen, err := store.HasOpenIntentForChallenge(ck); err == nil && hasOpen {
			continue
		}
		code := strings.TrimPrefix(ck, "chal:")
		summary := fmt.Sprintf("[自愈兜底 · 换思路深挖] 恢复 %s 推进：直接复用活态战果账本/foothold.sh，优先用 hydra 爆破已枚举用户、追查已发现密钥/备份与本机敏感文件以攻克剩余 Flag", code)
		payload := map[string]any{
			"summary":            summary,
			"challenge_key":      ck,
			"continuation_depth": 0,
		}
		if id, err := store.AddIntentWithLineage(payload, 7, nil, nil, "worker"); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

// findOrphanedChallenges 返回本任务下「未通关（phase!=completed）、最新意图为 exhausted 被迫断链、
// 且当前 0 open/running 意图」的题目列表，以及当前活跃题目数。
const (
	maxBenchmarkEffectiveWorkers = 10
	maxPlannerBoardBytes         = 900
	maxPlannerBoardItems         = 8
)

// effectiveBenchmarkWorkers 按任务策略计算无人评测任务所需的物理并发槽位：
// 普通任务沿用配置值；无人评测任务按 simultaneously active 题数与分难度并发路数求和，
// 至少留出 active+1 的补位槽位，并受 maxBenchmarkEffectiveWorkers 硬天花板约束。
func effectiveBenchmarkWorkers(card db.ChallengeCard, configuredWorkers int) int {
	if configuredWorkers < 1 {
		configuredWorkers = 1
	}
	if card.Benchmark == nil || !card.Benchmark.Enabled {
		return configuredWorkers
	}
	strat := db.NormalizeStrategyConfig(card.Strategy, true)
	maxActive := card.Benchmark.MaxActiveChallenges
	if maxActive <= 0 {
		maxActive = 3
	}
	needed := maxActive + max(1, strat.HardConcurrency-1) + strat.ScoutSlots
	if needed < maxActive+1 {
		needed = maxActive + 1
	}
	if needed > maxBenchmarkEffectiveWorkers {
		needed = maxBenchmarkEffectiveWorkers
	}
	return min(max(configuredWorkers, needed), maxBenchmarkEffectiveWorkers)
}

// effectiveWorkersForTask 读取任务题卡后折算有效并发槽位；DB 不可用或读取失败时回退配置值。
func effectiveWorkersForTask(t *Task, store *db.ExplorationStore, base int) int {
	if base < 1 {
		base = 1
	}
	if t == nil || store == nil || store.DB() == nil {
		return base
	}
	taskID, err := strconv.ParseInt(strings.TrimSpace(t.ID), 10, 64)
	if err != nil || taskID <= 0 {
		return base
	}
	card, _, _, cerr := store.DB().TaskChallengeMeta(taskID)
	if cerr != nil {
		return base
	}
	return effectiveBenchmarkWorkers(card, base)
}

func compactBoardList(parts []string, empty string) string {
	if len(parts) == 0 {
		return empty
	}
	if len(parts) <= maxPlannerBoardItems {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts[:maxPlannerBoardItems], ", ") + fmt.Sprintf(" 等%d项", len(parts))
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// buildPlannerLiveBoard 确定性汇总挑战状态与意图队列，生成 Planner 首屏实时题单板（≤900 字节）。
// 无挑战状态且无运行中意图时返回空串。
func buildPlannerLiveBoard(store *db.ExplorationStore, taskID int64, effectiveWorkers int) string {
	if store == nil || store.DB() == nil {
		return ""
	}
	if effectiveWorkers < 1 {
		effectiveWorkers = 1
	}
	states, _ := store.DB().ListTaskChallengeStates(taskID)
	nodes, nerr := store.Nodes(300)
	if nerr != nil && len(states) == 0 {
		return ""
	}
	runningCounts := map[string]int{}
	var runningOrder []string
	var openParts []string
	runningTotal := 0
	for _, n := range nodes {
		if n == nil || n.Kind != db.KindIntent {
			continue
		}
		var p struct {
			ChallengeKey string `json:"challenge_key"`
			Summary      string `json:"summary"`
		}
		_ = json.Unmarshal(n.Payload, &p)
		ck := db.NormalizeChallengeKey(p.ChallengeKey, p.Summary)
		if ck == "" {
			ck = "未分组"
		}
		switch n.State {
		case "running":
			if runningCounts[ck] == 0 {
				runningOrder = append(runningOrder, ck)
			}
			runningCounts[ck]++
			runningTotal++
		case "open":
			openParts = append(openParts, fmt.Sprintf("%s(#%d)", ck, n.ID))
		}
	}
	if len(states) == 0 && runningTotal == 0 {
		return ""
	}
	var completed []string
	completedSeen := map[string]bool{}
	for _, st := range states {
		if st == nil {
			continue
		}
		ck := strings.TrimSpace(st.ChallengeKey)
		if ck == "" {
			continue
		}
		if st.Phase == db.ChallengePhaseCompleted || (st.FlagsTotal > 0 && st.FlagsSolved >= st.FlagsTotal) {
			if !completedSeen[ck] {
				completedSeen[ck] = true
				completed = append(completed, ck)
			}
		}
	}
	idle := max(effectiveWorkers-runningTotal, 0)
	var runningParts []string
	for _, ck := range runningOrder {
		runningParts = append(runningParts, fmt.Sprintf("%s(%d路)", ck, runningCounts[ck]))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "物理并发槽位：运行中 %d / 有效上限 %d（空闲 %d）\n", runningTotal, effectiveWorkers, idle)
	b.WriteString("在跑题目（含路数）：" + compactBoardList(runningParts, "无") + "\n")
	b.WriteString("排队中(open)：" + compactBoardList(openParts, "无") + "\n")
	if len(completed) == 0 {
		b.WriteString("已完成：0 题")
	} else {
		fmt.Fprintf(&b, "已完成：%d 题（%s）", len(completed), compactBoardList(completed, "无"))
	}
	return truncateUTF8Bytes(b.String(), maxPlannerBoardBytes)
}

// countRunningIntents 统计当前探索图谱中 state=='running' 的意图数，供物理 Worker 槽位感知使用。
func countRunningIntents(store *db.ExplorationStore) int {
	if store == nil {
		return 0
	}
	nodes, err := store.Nodes(300)
	if err != nil {
		return 0
	}
	n := 0
	for _, node := range nodes {
		if node.Kind == db.KindIntent && node.State == "running" {
			n++
		}
	}
	return n
}

// 绝不把 Planner 主动 kill_work(stopped) 或已正常 done 的题目误判为断链孤儿题。
func findOrphanedChallenges(store *db.ExplorationStore, taskID int64) ([]string, int) {
	if store == nil || store.DB() == nil || taskID <= 0 {
		return nil, 0
	}
	states, err := store.DB().ListTaskChallengeStates(taskID)
	if err != nil || len(states) == 0 {
		return nil, 0
	}
	active := map[string]bool{}
	type latestInfo struct {
		id    int64
		state string
	}
	latest := map[string]latestInfo{}
	if nodes, nerr := store.Nodes(300); nerr == nil {
		for _, n := range nodes {
			if n.Kind != db.KindIntent {
				continue
			}
			var p struct {
				ChallengeKey string `json:"challenge_key"`
				Summary      string `json:"summary"`
			}
			_ = json.Unmarshal(n.Payload, &p)
			ck := db.NormalizeChallengeKey(p.ChallengeKey, p.Summary)
			if ck == "" {
				continue
			}
			if n.State == "running" || n.State == "open" {
				active[ck] = true
			}
			if cur, ok := latest[ck]; !ok || n.ID > cur.id {
				latest[ck] = latestInfo{id: n.ID, state: n.State}
			}
		}
	}
	var out []string
	for _, st := range states {
		if !strings.HasPrefix(st.ChallengeKey, "chal:") {
			continue
		}
		if st.Phase == db.ChallengePhaseCompleted {
			continue
		}
		if st.FlagsTotal > 0 && st.FlagsSolved >= st.FlagsTotal {
			continue
		}
		if active[st.ChallengeKey] {
			continue
		}
		// 仅挽救因 exhausted 被迫断链的题目；stopped（主动止损）或 done 尊重 Planner 裁决。
		if li, ok := latest[st.ChallengeKey]; ok && li.state == "exhausted" {
			out = append(out, st.ChallengeKey)
		}
	}
	return out, len(active)
}

// stripContinuationPrefix 循环剥离嵌套的旧接力前缀（[接力 #... · 第N轮...] 与 【收敛优先：...】），
// 保留最核心的原始题目/目标摘要，避免多轮接力后 160 字截断把原始题号挤掉。
func stripContinuationPrefix(s string) string {
	s = strings.TrimSpace(s)
	for {
		changed := false
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "【收敛优先：") {
			if idx := strings.Index(s, "】"); idx >= 0 {
				s = strings.TrimSpace(s[idx+len("】"):])
				changed = true
				continue
			}
		}
		if strings.HasPrefix(s, "[接力 #") {
			if end := strings.Index(s, "]"); end >= 0 {
				rest := strings.TrimLeft(s[end+1:], " \t\r\n")
				if strings.HasPrefix(rest, "【收敛优先：") {
					if idx := strings.Index(rest, "】"); idx >= 0 {
						rest = strings.TrimLeft(rest[idx+len("】"):], " \t\r\n")
					}
				}
				if idx := strings.Index(rest, "继续推进："); idx >= 0 {
					s = strings.TrimSpace(rest[idx+len("继续推进："):])
				} else {
					s = strings.TrimSpace(rest)
				}
				changed = true
				continue
			}
		}
		if !changed {
			return s
		}
	}
}

// maybeSpawnContinuationIntent 在 Worker 撞步数/时长上限（exhausted）时执行确定性自动续命（S1-2）：
// 双重熔断：① continuation_depth >= maxDepth（默认 4，可盘中调整；若本轮达成里程碑则触发 Milestone Bonus 重置深度）；
// ② 本轮零进展（Facts==0 && Findings==0），即使有 Milestone Bonus 也不绕过零进展熔断；
// 满足条件则写入带 continues 边的新 open 意图并返回 (newID, "")。
func maybeSpawnContinuationIntent(t *Task, intent *db.Node, wrote agent.WriteCounts) (int64, string) {
	if t == nil || t.Store == nil || intent == nil {
		return 0, ""
	}
	var p map[string]any
	if err := json.Unmarshal(intent.Payload, &p); err != nil || p == nil {
		p = map[string]any{}
	}
	ck, _ := p["challenge_key"].(string)
	origSumRaw, _ := p["summary"].(string)
	if norm := db.NormalizeChallengeKey(ck, origSumRaw); norm != "" {
		ck = norm
	} else {
		ck = strings.TrimSpace(ck)
	}
	// 血缘继承：当前意图漏写 challenge_key 时沿 continues_from 向上追溯祖先题号，
	// 避免接力多轮后掉入「未分组」。
	if ck == "" && t.Store.DB() != nil {
		cur := intent
		for hop := 0; hop < 16 && cur != nil; hop++ {
			var cp map[string]any
			if err := json.Unmarshal(cur.Payload, &cp); err != nil || cp == nil {
				break
			}
			rawCK, _ := cp["challenge_key"].(string)
			sumCK, _ := cp["summary"].(string)
			if norm := db.NormalizeChallengeKey(rawCK, sumCK); norm != "" {
				ck = norm
				break
			}
			prevVal, ok := cp["continues_from"].(float64)
			if !ok || prevVal <= 0 {
				break
			}
			prev, gerr := t.Store.GetNode(int64(prevVal))
			if gerr != nil || prev == nil {
				break
			}
			cur = prev
		}
	}
	metricKey := ck
	if metricKey == "" {
		metricKey = "default"
	}
	taskID, _ := strconv.ParseInt(strings.TrimSpace(t.ID), 10, 64)
	pg := t.Store.DB()

	recordCB := func(reason string) (int64, string) {
		if pg != nil && taskID > 0 {
			_ = pg.RecordChallengeMetric(taskID, metricKey, db.ChallengeMetrics{CircuitBreaks: 1}, nil, nil, nil)
		}
		return 0, reason
	}

	// 双重熔断②：零进展熔断——本轮未产生任何新事实/漏洞，说明方向停滞，交回 Planner 换策略或放弃。
	if wrote.Facts == 0 && wrote.Findings == 0 {
		return recordCB("no_progress")
	}

	// 读取任务级多阶段策略配置（弹性接力深度 + Milestone Bonus 开关）。
	stratCfg := db.NormalizeStrategyConfig(nil, false)
	if pg != nil && taskID > 0 {
		if card, _, _, cerr := pg.TaskChallengeMeta(taskID); cerr == nil {
			isBench := card.Benchmark != nil && card.Benchmark.Enabled
			stratCfg = db.NormalizeStrategyConfig(card.Strategy, isBench)
		}
	}
	maxDepth := stratCfg.MaxContinuationDepth
	if maxDepth <= 0 {
		maxDepth = maxWorkerContinuationDepth
	}

	depth := 0
	if v, ok := p["continuation_depth"].(float64); ok {
		depth = int(v)
	}

	// S1-2 Milestone Bonus：若本轮新拿到 Flag 或首次突破至 Phase 2（intranet_lateral），
	// 重置本轮深度消耗（nextDepth = 0），让真正推进到内网横向的长链不被硬深度掐断。
	milestoneHit := false
	curFlagsSolved := 0
	curPhase := db.ChallengePhaseReconEntry
	if pg != nil && taskID > 0 {
		if st, serr := pg.GetTaskChallengeState(taskID, metricKey); serr == nil && st != nil {
			// rc-7 硬收敛：该题全部目标 Flag 已提交完成时，禁止再自动续跑空耗预算。
			if st.FlagsTotal > 0 && st.FlagsSolved >= st.FlagsTotal {
				return 0, "already_solved"
			}
			curFlagsSolved = st.FlagsSolved
			curPhase = st.Phase
			if stratCfg.EffectiveMilestoneBonus() {
				prevFlags := 0
				if v, ok := p["prev_flags_solved"].(float64); ok {
					prevFlags = int(v)
				}
				prevPhase, _ := p["prev_phase"].(string)
				if prevPhase == "" {
					prevPhase = db.ChallengePhaseReconEntry
				}
				if curFlagsSolved > prevFlags || (prevPhase == db.ChallengePhaseReconEntry && curPhase == db.ChallengePhaseIntranetLateral) {
					milestoneHit = true
				}
			}
		}
	}

	// 双重熔断①：达到最大自动续命深度上限（且本轮未达成里程碑），交回 Planner 裁决。
	if depth >= maxDepth && !milestoneHit {
		return recordCB("max_depth")
	}

	// 若同题已存在其他 open 待接力意图，不重复派发。
	if ck != "" {
		if hasOpen, err := t.Store.HasOpenIntentForChallenge(ck); err == nil && hasOpen {
			return 0, ""
		}
	}

	// 收集本轮产出的最新事实/漏洞作为 derived_from 锚点（最多 4 条），强化图谱血缘。
	var parents []int64
	hasFinding := wrote.Findings > 0
	if yielded, err := t.Store.IntentYieldedNodes(intent.ID, 4); err == nil {
		for _, yn := range yielded {
			parents = append(parents, yn.ID)
			if yn.Kind == db.KindFinding {
				hasFinding = true
			}
		}
	}

	var anchors []int64
	if rawAnchors, ok := p["asset_ids"].([]any); ok {
		for _, a := range rawAnchors {
			if f, ok := a.(float64); ok && int64(f) > 0 {
				anchors = append(anchors, int64(f))
			}
		}
	}

	nextDepth := depth + 1
	bonusTag := ""
	if milestoneHit {
		nextDepth = 0
		bonusTag = " · 里程碑重置"
	}

	origSummary, _ := p["summary"].(string)
	origSummary = strings.TrimSpace(stripContinuationPrefix(origSummary))
	if origSummary == "" {
		origSummary = strings.TrimSpace(origSumRaw)
	}
	if len([]rune(origSummary)) > 160 {
		origSummary = string([]rune(origSummary)[:160]) + "…"
	}
	convergeHint := ""
	if hasFinding {
		convergeHint = "【收敛优先：已有确认发现，首步直接取证并 submit_flag 收口，禁止从零重做】"
	}
	nextSummary := fmt.Sprintf("[接力 #%d · 第%d轮%s] %s承接前序进展（已写回 %s）继续推进：%s",
		intent.ID, nextDepth+1, bonusTag, convergeHint, wrote, origSummary)

	nextPayload := map[string]any{
		"summary":            nextSummary,
		"continues_from":     intent.ID,
		"continuation_depth": nextDepth,
		"prev_work_dir":      fmt.Sprintf("/work/i%d", intent.ID),
		"prev_flags_solved":  curFlagsSolved,
		"prev_phase":         curPhase,
	}
	if ck != "" {
		nextPayload["challenge_key"] = ck
	}
	if len(anchors) > 0 {
		nextPayload["asset_ids"] = anchors
	}
	if strat, ok := p["strategy"].(string); ok && strings.TrimSpace(strat) != "" {
		nextPayload["strategy"] = strat
	}
	if rg, ok := p["race_group_id"].(string); ok && strings.TrimSpace(rg) != "" {
		nextPayload["race_group_id"] = rg
	}
	if br, ok := p["branch_id"].(string); ok && strings.TrimSpace(br) != "" {
		nextPayload["branch_id"] = br
	}

	prio := intent.Priority
	if prio <= 0 {
		prio = 6
	}
	id, err := t.Store.AddIntentWithLineage(nextPayload, prio, anchors, parents, "worker")
	if err != nil {
		log.Printf("[worker-continue] task %s 写入接力意图失败(prev=#%d): %v", t.ID, intent.ID, err)
		return 0, "spawn_failed"
	}
	if pg != nil && taskID > 0 {
		delta := db.ChallengeMetrics{AutoContinuations: 1}
		if milestoneHit {
			delta.MilestoneBonuses = 1
		}
		_ = pg.RecordChallengeMetric(taskID, metricKey, delta, nil, nil, nil)
	}
	return id, ""
}

// runDetachedIntent runs one paused intent OUTSIDE the worker pool in its own
// goroutine — the human-message path. It transitions the intent paused->running
// itself (never through 'open'), so the pool, which only claims 'open', can never
// race it; the "at most one run per intent" invariant still holds because winning
// the CAS is the sole entry and work[intentID] was cleared when the pause settled.
// Because it does not compete for a frontier slot, a user message continues the
// worker immediately even when all pool slots are busy (mirroring how the
// main-agent chat handler starts its run directly). The spawned goroutine owns one
// task-operation admission for the whole run and roots its context at ctx (pass the
// server root, never the HTTP request, so a disconnect cannot strand the run while
// task pause/delete/shutdown still stops it). Returns an error if the run could not
// be started; the intent is left untouched in that case.
func (e *Engine) runDetachedIntent(ctx context.Context, t *Task, intentID int64, requestID, message, agentMessage string) error {
	if !e.beginTaskOperation(t.ID) {
		return fmt.Errorf("task is being deleted")
	}
	release := true
	defer func() {
		if release {
			e.decInflight(t.ID)
		}
	}()
	_, worker := e.snapshotFor(t)
	if worker == nil {
		return fmt.Errorf("worker 尚未就绪")
	}
	node, err := t.Store.GetNode(intentID)
	if err != nil {
		return err
	}
	if node == nil || node.Kind != db.KindIntent {
		return fmt.Errorf("intent not found")
	}
	changed, err := t.Store.CompareAndSetIntentState(intentID, "paused", "running")
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: 意图不再是 paused 状态", db.ErrIntentStateConflict)
	}
	node.State, node.Owner = "running", "chat"
	// Record the human turn as a visible activity BEFORE the run starts, so it is
	// ordered ahead of any worker step and never appears without the run happening.
	// Keep the UI copy concise; ExecuteWithMessage writes the server-resolved
	// reference snapshot into the intent transcript as the LLM input.
	uid := intentID
	e.emitActivity(t, db.Activity{NodeID: &uid, Worker: "user", Kind: "user", Summary: message, Detail: message})
	release = false // ownership of the admission passes to the goroutine
	go func() {
		defer e.decInflight(t.ID)
		e.runIntent(ctx, t, "chat", worker, node, requestID, agentMessage)
	}()
	return nil
}

func taskExecutionPaused(cause error) bool {
	var abort *agent.AbortCause
	if !errors.As(cause, &abort) {
		return false
	}
	switch abort.Code {
	case "paused_by_user", "paused_by_orchestrator", "paused_on_reload", "paused_race_guard",
		"queued_for_admission", "llm_unavailable_queued", "task_deleted",
		"flag_review_pending", "flag_review_accepted":
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) (done bool) {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}

// intentRaceGroup 解析意图所属赛马组 ID（非赛马意图返回空串）。
func intentRaceGroup(n *db.Node) string {
	if n == nil || n.Kind != db.KindIntent {
		return ""
	}
	var p struct {
		RaceGroupID string `json:"race_group_id"`
	}
	if err := json.Unmarshal(n.Payload, &p); err != nil {
		return ""
	}
	return strings.TrimSpace(p.RaceGroupID)
}

// reorderFrontierAntiStarvation 在多路赛马已占 ≥2 个运行槽位时，把同优先级（不高于前置赛马分支）
// 的单路/Easy 补位意图提前，避免其被多分支 Hard 赛马在 open 队列里长期饿死。
func reorderFrontierAntiStarvation(frontier, all []*db.Node) []*db.Node {
	if len(frontier) <= 1 {
		return frontier
	}
	raceMembers := map[string]int{}
	for _, n := range all {
		if rg := intentRaceGroup(n); rg != "" {
			raceMembers[rg]++
		}
	}
	isMultiLane := func(n *db.Node) bool {
		rg := intentRaceGroup(n)
		return rg != "" && raceMembers[rg] >= 2
	}
	activeMultiLane := 0
	for _, n := range all {
		if n != nil && n.Kind == db.KindIntent && n.State == "running" && isMultiLane(n) {
			activeMultiLane++
		}
	}
	if activeMultiLane < 2 {
		return frontier
	}
	promoteIdx := -1
	for i, n := range frontier {
		if n != nil && !isMultiLane(n) {
			promoteIdx = i
			break
		}
	}
	if promoteIdx <= 0 {
		return frontier
	}
	easy := frontier[promoteIdx]
	out := make([]*db.Node, 0, len(frontier))
	inserted := false
	for i, n := range frontier {
		if i == promoteIdx {
			continue
		}
		if !inserted && isMultiLane(n) && easy.Priority >= n.Priority {
			out = append(out, easy)
			inserted = true
		}
		out = append(out, n)
	}
	if !inserted {
		return frontier
	}
	return out
}

func (e *Engine) claimNext(t *Task, name string) *db.Node {
	// 等待人工平台验证期间不领新意图：DB 是唯一判据，重启后同样生效。
	if e.flagReviewHeld(t.ID) {
		return nil
	}
	fr, _ := t.Store.Frontier(20)
	if len(fr) > 1 {
		if all, err := t.Store.Nodes(300); err == nil {
			fr = reorderFrontierAntiStarvation(fr, all)
		}
	}
	for _, in := range fr {
		if ok, _ := t.Store.ClaimIntent(in.ID, name); ok {
			return in
		}
	}
	return nil
}

// goallessFinalizeAllowed 判定「无 open 目标且无活跃意图」时是否可以落 done。
// 从未启动过的 created 任务必须排除：它的 goal 要等显式派发时由 bootstrap 拆解创建，
// 启动自恢复触发的 plannerLoop 不能把这种任务误判为已完成。
func goallessFinalizeAllowed(lc taskLifecycleState) bool {
	if lc.Status == "created" && lc.FirstRunAt == 0 {
		return false
	}
	return true
}
