package server

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// 协作 planner-only 引擎块（计划 2026-11-23 U7 / KTD2 / KTD3）。
//
// 协作运行（collaborative_runs.strategy=planner_worker）只启动平台 planner：宿主
// worker 池数为 0，意图由隔离 guest 经 MCP 领取。planner 的 kill/steer 落到远程
// work control，去抖/触发/完成守卫沿用 engine.plannerLoop。规划权由独立租约保证
// 唯一；续租心跳与规划轮次解耦——长 LLM 轮次不会把自己的租约放过期。

const (
	planningLeaseTTL     = 30 * time.Second
	planningLeaseRenewal = 5 * time.Second
)

// collabRunRef 是本题协作运行在平台侧的身份：agent_sessions 行 + 运行租约代次。
type collabRunRef struct {
	SessionID int64
	Epoch     int64
}

// plannerWorkerRun 查询本题当前活跃的协作运行（Task.ID 为字符串，越界/非法一律普通模式）。
func (s *Server) plannerWorkerRun(taskID int64) *collabRunRef {
	if s == nil || s.m == nil || s.m.pg == nil || taskID <= 0 {
		return nil
	}
	ref, err := activePlannerWorkerRun(s.m.pg, taskID)
	if err != nil {
		log.Printf("[collab] task %d 协作运行查询失败: %v", taskID, err)
		return nil
	}
	return ref
}

// activePlannerWorkerRun 读活跃协作运行：会话 open/awaiting_reply 且租约未过期。
// 只有 planner_worker 返回 ref；direct_cli/无协作行/无活跃会话返回 nil（普通模式不变）。
func activePlannerWorkerRun(pg *db.DB, taskID int64) (*collabRunRef, error) {
	var ref collabRunRef
	var strategy string
	err := pg.QueryRow(`SELECT cr.session_id, sess.lease_epoch, cr.strategy
		FROM collaborative_runs cr
		JOIN agent_sessions sess ON sess.id = cr.session_id
		WHERE sess.task_id = $1 AND sess.kind = 'cli'
		  AND sess.status IN ('open','awaiting_reply')
		  AND (sess.lease_expires_at IS NULL OR sess.lease_expires_at > now())
		ORDER BY sess.id DESC
		LIMIT 1`, taskID).Scan(&ref.SessionID, &ref.Epoch, &strategy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strategy != db.StrategyPlannerWorker {
		return nil, nil
	}
	return &ref, nil
}

// SetPlannerWorkerRunLookup wires the collaborative-run lookup (wired by the server).
// Called once at startup before any task loop runs; nil = 普通模式.
func (e *Engine) SetPlannerWorkerRunLookup(fn func(taskID int64) *collabRunRef) {
	e.plannerWorkerRun = fn
}

// SetPlanningOwner overrides the planning-lease owner identity (default per process).
func (e *Engine) SetPlanningOwner(owner string) {
	if owner != "" {
		e.planningOwner = owner
	}
}

// SetCollaborativeRunPrepare installs the pre-start hook for a collaborative run
// (wired by the server). It runs once, right before the planner-only entry starts,
// so a bundle cached from an earlier host run cannot keep host work control or the
// background cold compactor on this run.
func (e *Engine) SetCollaborativeRunPrepare(fn func(t *Task)) {
	e.collabPrepare = fn
}

// collaborativeRun returns this task's active collaborative run; nil = 普通模式.
func (e *Engine) collaborativeRun(t *Task) *collabRunRef {
	if e == nil || e.plannerWorkerRun == nil || t == nil {
		return nil
	}
	return e.plannerWorkerRun(mustParseInt64(t.ID))
}

// SetCollaborativePlannerResolver 注入按不可变协作运行身份解析私有 Planner 的钩子；
// 未注入时（如手工注入 SetAuthoritativeAgentResolver 的单测）回退 snapshotFor(t)。
func (e *Engine) SetCollaborativePlannerResolver(fn func(t *Task, ref *collabRunRef, owner string) *agent.Planner) {
	e.collabPlannerResolve = fn
}

// plannerForCollaborativeRun 返回绑定该协作运行身份的 Planner。
func (e *Engine) plannerForCollaborativeRun(t *Task, ref *collabRunRef, owner string) *agent.Planner {
	if e.collabPlannerResolve != nil {
		return e.collabPlannerResolve(t, ref, owner)
	}
	pl, _ := e.snapshotFor(t)
	return pl
}

// collaborativePlannerScope 聚合单次协作运行派生的不可变规划句柄与解析器，供 plannerLoop
// 与 deadlineCoordinator 终局轮使用，绝不就地修改共享 Task.Store。
type collaborativePlannerScope struct {
	store   *db.ExplorationStore
	ref     *collabRunRef
	owner   string
	resolve func(*Task) *agent.Planner
}

func (e *Engine) newCollaborativePlannerScope(t *Task, ref *collabRunRef) *collaborativePlannerScope {
	owner := e.planningOwner
	boundRef := &collabRunRef{SessionID: ref.SessionID, Epoch: ref.Epoch}
	planStore := t.Store.WithPlanningGuard(db.PlanningGuardFor(boundRef.SessionID, owner, boundRef.Epoch))
	var cachedPlanner *agent.Planner
	return &collaborativePlannerScope{
		store: planStore,
		ref:   boundRef,
		owner: owner,
		resolve: func(task *Task) *agent.Planner {
			if cachedPlanner != nil {
				return cachedPlanner
			}
			cachedPlanner = e.plannerForCollaborativeRun(task, boundRef, owner)
			return cachedPlanner
		},
	}
}

// resolveEffectiveCollabScope 解析终局收尾等共享入口应使用的协作规划作用域：
//  1. 调用方已持有绑定 scope → 直接采用（不可变）；
//  2. 当前活跃 runtime 挂载了 collabScope → 采用该 runtime 的不可变 scope；
//  3. 库里存在活跃 planner_worker 运行（如建题时早于派题先拉起了 coordinator）→ 按该 ref
//     构造受守卫 scope（若本进程未持有规划租约，VerifyPlanningGuard 会拒绝无租约裸跑）。
func (e *Engine) resolveEffectiveCollabScope(t *Task, explicit *collaborativePlannerScope) *collaborativePlannerScope {
	if explicit != nil {
		return explicit
	}
	if e == nil || t == nil {
		return nil
	}
	e.runtimeMu.Lock()
	rt := e.runtimes[t.ID]
	var rtScope *collaborativePlannerScope
	if rt != nil && !rt.stopping && rt.collabScope != nil {
		rtScope = rt.collabScope
	}
	e.runtimeMu.Unlock()
	if rtScope != nil {
		return rtScope
	}
	if ref := e.collaborativeRun(t); ref != nil {
		return e.newCollaborativePlannerScope(t, ref)
	}
	return nil
}

// startCollaborativePlanner 启动 planner-only 入口（KTD3，沿 runFinalPlannerRound 先例）：
// 先派生固定绑定本次 (sessionID, planningOwner, epoch) 的私有 ExplorationStore 句柄，
// 由租约心跳取得本题唯一规划租约后再跑 plannerLoopWithScope。宿主 worker 池数为 0。
func (e *Engine) startCollaborativePlanner(rt *taskRuntime, t *Task, ref *collabRunRef) *collaborativePlannerScope {
	scope := e.newCollaborativePlannerScope(t, ref)
	planCtx, cancelPlanning := context.WithCancel(rt.ctx)
	leaseReady := make(chan struct{})
	runTaskRoutine(rt, func(context.Context) {
		e.planningLeaseLoop(rt.ctx, t.ID, scope.ref, leaseReady, cancelPlanning)
	})
	runTaskRoutine(rt, func(context.Context) {
		select {
		case <-planCtx.Done():
			return
		case <-leaseReady:
		}
		e.plannerLoopWithScope(planCtx, t, scope)
	})
	return scope
}

// planningLeaseLoop 取租约 → 周期续租（KTD2）。取得前不启动规划轮；续租失败说明
// 租约已被接管或过期，自我围栏并停止规划（重选由 admission 负责，避免与合法
// planner 抢写）。取消/停止时退出。持有租约期间按同一心跳节拍回收本轮运行的
// 预算预留（C3）；退出时再回收一次本运行孤儿预留。
func (e *Engine) planningLeaseLoop(ctx context.Context, taskID string, ref *collabRunRef, leaseReady chan struct{}, cancelPlanning context.CancelFunc) {
	defer cancelPlanning()
	defer e.recoverRunBudget(ref)
	ttl, renewal := e.planningLeaseTiming()
	timer := time.NewTimer(0)
	defer timer.Stop()
	acquired, contendedLogged := false, false
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if !acquired {
			ok, err := e.m.pg.AcquirePlanningLease(ref.SessionID, e.planningOwner, ref.Epoch, ttl)
			switch {
			case err != nil:
				log.Printf("[collab] 运行 %d 取得规划租约失败: %v", ref.SessionID, err)
			case ok:
				acquired = true
				close(leaseReady)
				log.Printf("[collab] 运行 %d 取得规划租约(owner=%s epoch=%d)", ref.SessionID, e.planningOwner, ref.Epoch)
				e.reclaimRunBudget(ref, e.budgetGrace())
			case !contendedLogged:
				contendedLogged = true
				log.Printf("[collab] 运行 %d 已有 planner 持有规划租约，等待其过期", ref.SessionID)
			}
			timer.Reset(renewal)
			continue
		}
		ok, err := e.m.pg.RenewPlanningLease(ref.SessionID, e.planningOwner, ref.Epoch, ttl)
		switch {
		case err != nil:
			log.Printf("[collab] 运行 %d 续租规划租约失败: %v", ref.SessionID, err)
		case !ok:
			log.Printf("[collab] 运行 %d 规划租约已失效(被接管或过期)，停止规划", ref.SessionID)
			// 交回入口让 admission 重选后能重新拉起规划。退役须在 collabMu 屏障内 cancel
			// runtime + 删 started，使新 Run 新建 runtime（不复用 canceled ctx），与 Stop 一致。
			e.retireCollaborativeRuntime(taskID, ref.SessionID, ref.Epoch)
			return
		default:
			// 只在持有租约时回收：同一运行同时只有一个 planner 在释放预留。
			e.reclaimRunBudget(ref, e.budgetGrace())
		}
		timer.Reset(renewal)
	}
}

// planningLeaseTiming 返回租约 TTL 与续租间隔（测试可注入更短的周期）。
func (e *Engine) planningLeaseTiming() (ttl, renewal time.Duration) {
	ttl = e.planningLeaseTTLValue
	if ttl <= 0 {
		ttl = planningLeaseTTL
	}
	renewal = e.planningLeaseRenewalValue
	if renewal <= 0 {
		renewal = planningLeaseRenewal
	}
	if renewal >= ttl {
		// 续租必须明显早于到期，否则到期瞬间才续会自围栏。
		renewal = ttl / 2
	}
	return ttl, renewal
}

// plannerWorkControl 返回本题 planner 的 kill_work/steer_work 回调（KTD3）。协作运行的
// 意图在隔离 guest 里跑：planner 的 kill/steer 写远程 work control，由 guest 续租时
// 收到并在下一工具边界执行，不操作宿主 worker 池。remote=false 表示沿用引擎本地控制。
func (s *Server) plannerWorkControl(t *Task) (kill func(int64) error, steer func(int64, string) error, remote bool) {
	if s == nil || s.engine == nil || s.m == nil || s.m.pg == nil {
		return nil, nil, false
	}
	ref := s.engine.collaborativeRun(t)
	if ref == nil {
		return nil, nil, false
	}
	// 生产协作 planner 经 collaborativePlannerFor 使用 NewGuardedRemoteWorkControl 强制
	// 规划租约事务级守卫；此处保留按活跃 (session, epoch) 路由的基础远程控制供辅助入口与路由测试使用。
	rwc := NewRemoteWorkControl(s.m.pg, s.CollabService(), ref.SessionID, ref.Epoch)
	return rwc.Kill, rwc.Steer, true
}

// plannerColdCompactionEnabled 报告本题 planner 是否挂后台 cold compactor。协作运行
// 不启（迁移与生命周期：cold compactor 用 WithoutCancel 脱离取消且写图无 fencing），
// 只保留 SDK Session compaction。
func (s *Server) plannerColdCompactionEnabled(t *Task) bool {
	if s == nil || s.engine == nil {
		return true
	}
	return s.engine.collaborativeRun(t) == nil
}
