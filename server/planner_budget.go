package server

import (
	"encoding/json"
	"log"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// 协作运行预算的生产接线（计划 2026-11-23 U7 / Model Relay Contract「预算与 key」；
// 闭合 GPT 隔离审查 C3）。
//
// 两件事：
//  1. planner 角色 runtime（planner 与其 goals/压缩摘要等辅助调用）的每次 provider
//     调用经 WrapPlannerBudget 计入本轮 run_model_calls（role=planner, slot=-1）；
//     coach/kb-extract/mainagent 的角色 runtime 不计入、也不被本轮限额阻断（R9）。
//  2. 规划租约心跳周期回收本运行的陈旧预留与死 epoch 孤儿预留；规划生命周期退出时
//     再回收一次本运行预留。

const (
	// plannerModelCallTimeout 是单次 planner 模型调用（含流式读取）的墙钟上界。
	// provider 层没有逐调用超时配置，这里取一个明显大于正常规划轮的保守值：
	// 预算宽限 = 2×该值（计划「经有界宽限（2×调用超时）」）。
	plannerModelCallTimeout = 10 * time.Minute
)

// plannerBudgetScope 把一轮协作运行的预算声明固定下来，供 decorator 消费。
// profileID 取 collaborative_runs.planner_profile_id；contextUpperBound 取该 profile
// 配置里的上下文窗口（运行快照只存格式/模型等摘要，不含窗口）；maxOutput 取
// budget.max_output_tokens，缺省时退回 profile 的每请求输出上限。三者都不从任务
// LLM 链推断——planner 自己的 provider 解析保持不变。
type plannerBudgetScope struct {
	pg                *db.DB
	sessionID         int64
	epoch             int64
	profileID         int64
	contextUpperBound int64
	maxOutput         int64
}

func (sc *plannerBudgetScope) wrap(inner llm.Provider) llm.Provider {
	return WrapPlannerBudget(inner, sc.pg, sc.sessionID, sc.epoch, sc.profileID,
		sc.contextUpperBound, sc.maxOutput)
}

// plannerBudgetRole 报告该角色是否计入本轮协作运行预算。planner 与其辅助调用
// （goals 拆解、SDK/compaction 摘要都经 planner provider）共用一本账；
// coach/kb-extract/mainagent 复用同一个 taskLLMRuntime 入口但**不**在名单内。
func plannerBudgetRole(agentKey string) bool {
	switch agentKey {
	case "planner", "goals":
		return true
	default:
		return false
	}
}

// plannerBudgetForRef 解析指定不可变协作运行身份 ref 的预算作用域；校验该会话与代次仍活跃，
// 防止退役中的旧运行借用同题目新运行的预算账本或使用已失效运行发送不受管请求。
func (s *Server) plannerBudgetForRef(ref *collabRunRef, owner string) (*plannerBudgetScope, error) {
	if s == nil || s.m == nil || s.m.pg == nil || ref == nil {
		return nil, nil
	}
	if err := s.verifyBoundCollabRef(ref, owner); err != nil {
		return nil, err
	}
	return s.buildPlannerBudgetScope(ref)
}

func (s *Server) buildPlannerBudgetScope(ref *collabRunRef) (*plannerBudgetScope, error) {
	run, err := s.m.pg.CollaborativeRunBySession(ref.SessionID)
	if err != nil {
		return nil, err
	}
	if run.PlannerProfileID <= 0 {
		return nil, db.ErrRunStopped
	}
	cfg, ok := s.loadProfileConfig(run.PlannerProfileID)
	if !ok {
		return nil, db.ErrRunStopped
	}
	var budget db.RunBudget
	if len(run.Budget) > 0 {
		if err := json.Unmarshal(run.Budget, &budget); err != nil {
			return nil, db.ErrModelBudgetInvalid
		}
	}
	maxOutput := budget.MaxOutputTokens
	if maxOutput <= 0 {
		// 预算没声明每请求输出上限时退回 profile 配置：账本仍能保守预留，不因
		// 缺一个字段把整轮规划打成不可用。
		maxOutput = int64(cfg.MaxTokens)
	}
	return &plannerBudgetScope{
		pg: s.m.pg, sessionID: ref.SessionID, epoch: ref.Epoch, profileID: run.PlannerProfileID,
		contextUpperBound: int64(cfg.CompactionWindow()), maxOutput: maxOutput,
	}, nil
}

// plannerBudgetFor 解析本任务当前活跃协作运行的预算作用域。没有活跃运行（普通模式、
// 运行已结束）时返回 nil：调用原样透传，既不计入也不被限额阻断。运行仍活跃但快照/
// 配置不可用时返回错误——宁可让本轮规划报错，也不发送不受管的请求。
func (s *Server) plannerBudgetFor(taskID string) (*plannerBudgetScope, error) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return nil, nil
	}
	num, err := parseTaskID(taskID)
	if err != nil {
		return nil, nil
	}
	ref, err := activePlannerWorkerRun(s.m.pg, num)
	if err != nil {
		return nil, err
	}
	if ref == nil {
		return nil, nil
	}
	return s.buildPlannerBudgetScope(ref)
}

// budgetProvider 是 provider 钩子：角色计入本轮预算且任务处于活跃协作运行时，把选中
// 的 provider 包进 WrapPlannerBudget。固定绑定 collabRef 的私有协作 planner 只对自身
// (session, epoch) 记账；普通任务级 runtime 则每次调用动态解析活跃运行。
func (r *taskLLMRuntime) budgetProvider(sel taskLLMSelection) (llm.Provider, error) {
	if sel.provider == nil || r.s == nil || !plannerBudgetRole(r.agentKey) {
		return sel.provider, nil
	}
	var (
		scope *plannerBudgetScope
		err   error
	)
	if r.collabRef != nil {
		scope, err = r.s.plannerBudgetForRef(r.collabRef, r.planningOwner)
	} else {
		scope, err = r.s.plannerBudgetFor(r.taskID)
	}
	if err != nil {
		return nil, err
	}
	if scope == nil {
		return sel.provider, nil
	}
	return scope.wrap(sel.provider), nil
}

// budgetGrace 是陈旧预留的宽限（2×单次调用超时）；测试可注入更短的值。
func (e *Engine) budgetGrace() time.Duration {
	if e.budgetGraceValue > 0 {
		return e.budgetGraceValue
	}
	return 2 * plannerModelCallTimeout
}

// reclaimRunBudget 周期回收本轮运行的预算：释放超出宽限仍无 usage 的 reserved 预留，
// 并释放死 epoch 的孤儿预留。账本按 session 记账，planner 与 guest 中继的预留同属一本，
// 因此回收范围是本运行的全部预留。在途调用由宽限保护；账本没有逐调用终态列，这里用
// reserved 的 updated_at 年龄近似「已终态且无 usage」（局限见 db.ReleaseStaleReserved），
// 宽限取 2×调用超时确保正常在途调用先完成。由规划租约心跳调用：单一租约持有者独占
// 回收，不和其它 planner 重复释放。
func (e *Engine) reclaimRunBudget(ref *collabRunRef, grace time.Duration) (released int64) {
	if e == nil || e.m == nil || e.m.pg == nil || ref == nil || grace <= 0 {
		return 0
	}
	ledger := db.NewBudgetLedger(e.m.pg, 0)
	if n, err := ledger.ReleaseStaleReserved(ref.SessionID, grace); err != nil {
		log.Printf("[budget] 运行 %d 宽限回收失败: %v", ref.SessionID, err)
	} else if n > 0 {
		log.Printf("[budget] 运行 %d 释放 %d 条超宽限无 usage 预留", ref.SessionID, n)
		released += n
	}
	if n, err := ledger.RecoverDeadEpoch(ref.SessionID, ref.Epoch); err != nil {
		log.Printf("[budget] 运行 %d 死 epoch 回收失败: %v", ref.SessionID, err)
	} else if n > 0 {
		log.Printf("[budget] 运行 %d 释放 %d 条死 epoch 孤儿预留", ref.SessionID, n)
		released += n
	}
	return released
}

// recoverRunBudget 在规划生命周期退出（运行结束/取消/租约交出）时回收本运行预留：
// 只释放已终态（session 已关闭或 lease_epoch 已前进）的孤儿预留，仍在活跃运行里的
// 在途预留原样保留。
func (e *Engine) recoverRunBudget(ref *collabRunRef) int64 {
	if e == nil || e.m == nil || e.m.pg == nil || ref == nil {
		return 0
	}
	n, err := db.NewBudgetLedger(e.m.pg, 0).RecoverDeadEpoch(ref.SessionID, ref.Epoch)
	if err != nil {
		log.Printf("[budget] 运行 %d 结束回收失败: %v", ref.SessionID, err)
		return 0
	}
	if n > 0 {
		log.Printf("[budget] 运行 %d 结束后释放 %d 条孤儿预留", ref.SessionID, n)
	}
	return n
}
