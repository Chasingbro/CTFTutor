package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub/cli"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/Chasingbro/ctftutor/probe"
)

// 固定评测集：批次只冻结题项快照；每次尝试另建任务与会话，通过同一启动闸门。
// 首版只接受本地/隔离题与支持确定性探针的模板，平台在线题与远程目标留给后续。

const evaluationTickInterval = 5 * time.Second

// 启动屏障的插入点：仅测试注入，生产路径不设钩子。
const (
	evalBarrierAfterClaim   = "after_claim"
	evalBarrierBeforeAttach = "before_attach"
	evalBarrierBeforeSpawn  = "before_spawn"
)

// errEvaluationWindowsConnector 是第三处拒绝（attempt 启动前）的判定信号。
var errEvaluationWindowsConnector = errors.New("固定评测拒绝 Windows 本机连接")

// evalAttemptBarrier 让测试在启动流程的关键点插入取消/故障（生产为 nil）。
// 它只接收插入点与 id，不参与任何决策。
var evalAttemptBarrier func(stage string, batchID, attemptID int64)

func evalBarrierHook(stage string, batchID, attemptID int64) {
	if evalAttemptBarrier != nil {
		evalAttemptBarrier(stage, batchID, attemptID)
	}
}

type evaluationCreateReq struct {
	Title                 string       `json:"title"`
	ConnectionID          int64        `json:"connection_id"`
	TaskIDs               []int64      `json:"task_ids"`
	MaxConcurrency        int          `json:"max_concurrency"`
	MaxAttempts           int          `json:"max_attempts"`
	AttemptTimeoutSeconds int          `json:"attempt_timeout_seconds"`
	BatchSeconds          int          `json:"batch_seconds"`
	RequestID             string       `json:"request_id"`
	Strategy              string       `json:"strategy"`
	PlannerProfileID      int64        `json:"planner_profile_id"`
	WorkerProfileID       int64        `json:"worker_profile_id"`
	WorkerLimit           int          `json:"worker_limit"`
	Budget                db.RunBudget `json:"budget"`
}

// buildEvaluationSnapshot 把模板题冻结成不可变题项；不合格模板返回原因。
func (s *Server) buildEvaluationSnapshot(taskID int64) (db.EvaluationItemSnapshot, error) {
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		return db.EvaluationItemSnapshot{}, errors.New("模板题不存在")
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	if mode != challengeModeSolve {
		return db.EvaluationItemSnapshot{}, errors.New("模板题必须是 solve 模式")
	}
	if card.VerifyMode != verifyModeAuto {
		return db.EvaluationItemSnapshot{}, errors.New("模板题需使用自动验证，人工验证无法在无人值守下判定")
	}
	if _, ok, err := s.m.pg.PlatformChallengeByTask(taskID); err == nil && ok {
		return db.EvaluationItemSnapshot{}, errors.New("平台在线题暂不支持评测（账本按单题绑定，需独立设计）")
	}
	if host, loopback, err := connectionTarget(card.ConnectionInfo); err != nil {
		return db.EvaluationItemSnapshot{}, errors.New("模板题地址无法解析")
	} else if host != "" && !loopback {
		return db.EvaluationItemSnapshot{}, errors.New("首版评测只支持本地/隔离题，远程目标走人工派题")
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	if len(cps) == 0 {
		return db.EvaluationItemSnapshot{}, errors.New("模板题没有可判定的 checkpoint")
	}
	for _, cp := range cps {
		switch checkpointProbeType(cp) {
		case probe.TypeFlagMatch:
		default:
			return db.EvaluationItemSnapshot{}, fmt.Errorf("checkpoint %s 的首版评测不支持该探针类型", cp.ID)
		}
	}
	snap := db.EvaluationItemSnapshot{
		SourceTaskID: taskID, Name: task.Name, Description: task.Description, Goal: task.Goal,
		Mode: mode, VerifyMode: card.VerifyMode, Category: card.Category, Difficulty: card.Difficulty,
		ConnectionInfo: card.ConnectionInfo, Checkpoints: cps, Attachments: card.Attachments,
	}
	rows, err := s.m.pg.ListTaskScopes(taskID)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	for _, sc := range rows {
		snap.Scope = append(snap.Scope, db.EvaluationScope{Kind: sc.Kind, Value: evaluationScopeValue(sc), Reason: sc.Reason})
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return db.EvaluationItemSnapshot{}, err
	}
	sum := sha256.Sum256(raw)
	snap.SnapshotSHA256 = hex.EncodeToString(sum[:])
	return snap, nil
}

// POST /api/ctf/evaluations — 创建固定评测批次（不启动执行）。
func (s *Server) createEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req evaluationCreateReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if len(req.TaskIDs) == 0 || len(req.TaskIDs) > 100 {
		writeErr(w, 400, "task_ids 必须为 1–100 道题")
		return
	}
	if req.MaxConcurrency <= 0 {
		req.MaxConcurrency = 1
	}
	if req.MaxConcurrency > 3 {
		writeErr(w, 400, "max_concurrency 上限 3")
		return
	}
	if req.MaxAttempts <= 0 {
		req.MaxAttempts = 1
	}
	if req.MaxAttempts > 2 {
		writeErr(w, 400, "max_attempts 上限 2")
		return
	}
	if req.AttemptTimeoutSeconds <= 0 || req.AttemptTimeoutSeconds > 86400 {
		writeErr(w, 400, "attempt_timeout_seconds 必须是 1–86400")
		return
	}
	if req.BatchSeconds <= 0 || req.BatchSeconds > 604800 {
		writeErr(w, 400, "batch_seconds 必须是 1–604800")
		return
	}
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = executor.StrategyDirectCLI
	}
	if !executor.ValidStrategy(strategy) {
		writeJSON(w, 400, map[string]any{
			"error": "策略必须是 planner_worker 或 direct_cli", "code": "strategy_invalid",
		})
		return
	}
	var (
		runtimeKind  string
		workerLimit  int
		roleSnapshot []byte
		budgetJSON   []byte
		planner      db.RoleProfileSnapshot
		worker       db.RoleProfileSnapshot
	)
	if strategy == executor.StrategyPlannerWorker {
		// 协作前置与 solveRunDispatch 同源：显式角色、worker 上限与预算缺一不可，
		// 拒绝路径在建批次前返回，不留半冻结的批次行。
		if req.WorkerLimit <= 0 || req.WorkerLimit > maxCollaborativeWorkerLimit {
			writeJSON(w, 400, map[string]any{
				"error": fmt.Sprintf("worker 数必须在 1..%d 之间", maxCollaborativeWorkerLimit),
				"code":  "worker_limit_invalid",
			})
			return
		}
		if req.Budget.MaxRequests < 0 || req.Budget.MaxTokens < 0 || req.Budget.MaxOutputTokens < 0 {
			writeJSON(w, 400, map[string]any{"error": "预算不能为负", "code": "budget_invalid"})
			return
		}
		if req.Budget.MaxRequests <= 0 && req.Budget.MaxTokens <= 0 {
			writeJSON(w, 400, map[string]any{
				"error": "协作评测必须声明调用次数或 token 上限", "code": "budget_missing",
			})
			return
		}
		if req.PlannerProfileID <= 0 || req.WorkerProfileID <= 0 {
			writeJSON(w, 400, map[string]any{
				"error": "planner 与 worker 都必须显式选择模型 profile", "code": "profile_missing",
			})
			return
		}
		p, err := s.solveRoleSnapshot(req.PlannerProfileID)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": "planner profile 不可用", "code": "profile_unavailable"})
			return
		}
		planner = p
		wk, err := s.solveRoleSnapshot(req.WorkerProfileID)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": "worker profile 不可用", "code": "profile_unavailable"})
			return
		}
		worker = wk
		roleSnapshot, err = json.Marshal(map[string]db.RoleProfileSnapshot{"planner": planner, "worker": worker})
		if err != nil {
			writeErr(w, 500, "角色快照无法序列化")
			return
		}
		budgetJSON, err = json.Marshal(req.Budget)
		if err != nil {
			writeErr(w, 400, "预算声明无法序列化")
			return
		}
		workerLimit = req.WorkerLimit
		runtimeKind = executor.KindBuiltinWorker
	}
	conn, err := s.m.pg.AgentConnectionByID(req.ConnectionID)
	if err != nil || conn.Status == "disabled" {
		writeErr(w, 400, "连接不可用")
		return
	}
	v, _ := viewerFrom(r)
	if strategy == executor.StrategyPlannerWorker {
		// 隔离连接闸门与 solveRunDispatch 一致：越权/未授权/执行器失联/后端未登记
		// 都在建批前拒绝，不让批次带着不可兑现的协作声明落库。
		if !db.IsIsolatedExecutionLocation(conn.ExecutionLocation) {
			writeJSON(w, 400, map[string]any{
				"error": "协作评测要求隔离执行连接（container / linux_vm）", "code": "connection_not_isolated",
			})
			return
		}
		if status, code, msg := IsolatedDispatchGate(conn, v.ID); status != 0 {
			writeJSON(w, status, map[string]any{"error": msg, "code": code})
			return
		}
		if conn.ConnectorID == nil {
			writeJSON(w, 409, map[string]any{
				"error": "隔离执行连接未绑定执行器", "code": "connector_unbound",
			})
			return
		}
		dev, err := s.m.pg.AgentConnectorByID(*conn.ConnectorID)
		if err != nil || dev == nil || dev.Status != "active" {
			writeJSON(w, 400, map[string]any{
				"error": "执行器已撤销或不存在，请重新配对", "code": "connector_revoked",
			})
			return
		}
		if _, ready := s.isolatedProfile(conn.ExecutionLocation); !ready {
			writeJSON(w, 503, map[string]any{
				"error": "该隔离后端未登记或未就绪，不能派发", "code": "isolated_backend_unavailable",
				"execution_location": conn.ExecutionLocation,
			})
			return
		}
	} else {
		// 固定评测拒绝 Windows 本机连接：无人值守批次不覆盖宿主执行风险（R14）。
		if windowsConnectorConn(conn) {
			writeErr(w, 400, "固定评测不支持 Windows 本机连接，请改用人工派题")
			return
		}
		runtimeKind = cli.RuntimeKindFor(conn.AdapterKind)
		if !cli.EvaluableRuntime(runtimeKind) {
			writeErr(w, 400, "无人值守只接受已适配协议的客户端（claude-cli / pi-cli）")
			return
		}
	}
	snaps := make([]db.EvaluationItemSnapshot, 0, len(req.TaskIDs))
	for _, id := range req.TaskIDs {
		if !s.canAccessTask(r, id) {
			writeErr(w, 404, "模板题不存在")
			return
		}
		snap, err := s.buildEvaluationSnapshot(id)
		if err != nil {
			writeErr(w, 422, fmt.Sprintf("题目 %d 不能入批：%v", id, err))
			return
		}
		snaps = append(snaps, snap)
	}
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: v.ID, Title: strings.TrimSpace(req.Title), ConnectionID: conn.ID, RuntimeKind: runtimeKind,
		MaxConcurrency: req.MaxConcurrency, MaxAttempts: req.MaxAttempts,
		AttemptTimeoutSeconds: req.AttemptTimeoutSeconds, BatchSeconds: req.BatchSeconds,
		RequestID: strings.TrimSpace(req.RequestID), Strategy: strategy, WorkerLimit: workerLimit,
		RoleSnapshot: json.RawMessage(roleSnapshot), Budget: json.RawMessage(budgetJSON), Items: snaps,
	})
	if err != nil {
		writeErr(w, 500, "创建批次失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"batch_id": batchID, "status": "pending"})
}

// GET /api/ctf/evaluations — 当前用户可见的批次列表。
func (s *Server) listEvaluations(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	v, _ := viewerFrom(r)
	batches, err := s.m.pg.ListEvaluationBatches([]int64{v.ID})
	if err != nil {
		writeErr(w, 500, "读取批次失败: "+err.Error())
		return
	}
	views := make([]evaluationBatchView, 0, len(batches))
	for _, b := range batches {
		views = append(views, evaluationBatchForAPI(b))
	}
	writeJSON(w, 200, map[string]any{"items": views})
}

// GET /api/ctf/evaluations/{id} — 批次详情：题项、尝试与汇总。
func (s *Server) getEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	v, _ := viewerFrom(r)
	if batch.OwnerID != nil && *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return
	}
	items, err := s.m.pg.ListBatchItems(id)
	if err != nil {
		writeErr(w, 500, "读取题项失败: "+err.Error())
		return
	}
	attempts, err := s.m.pg.ListBatchAttempts(id)
	if err != nil {
		writeErr(w, 500, "读取尝试失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"batch": evaluationBatchForAPI(batch), "items": items, "attempts": attempts,
		"summary": evaluationSummary(items, attempts),
	})
}

// POST /api/ctf/evaluations/{id}/cancel — 取消批次：不再派发新尝试，在途运行取消。
func (s *Server) cancelEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	v, _ := viewerFrom(r)
	if batch.OwnerID != nil && *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return
	}
	if batch.ArenaAttemptID != nil {
		// arena 批次取消即收口：先结算在途尝试，再收口 attempt。本地撤权失败时
		// 批次留在调度集合里重试（sealArenaBatch 持久化待清理意图），接口如实
		// 返回失败，不因为先写了 canceled 就丢掉自动收回的机会。
		s.cancelRunningAttempts(id)
		if cerr := s.sealArenaBatch(batch, "canceled", "user_canceled"); cerr != nil {
			log.Printf("[evaluation] 批次 %d 取消后收回 arena attempt 失败: %s", id, redactSelfCheckError(cerr.Error()))
			var recorded *arenaCleanupRecordedError
			if errors.As(cerr, &recorded) {
				writeErr(w, 500, "取消已登记，本地撤权未完成将自动重试: "+cerr.Error())
				return
			}
			if errors.Is(cerr, errArenaIntentSuperseded) {
				// 期间有别处登记了更晚的意图，或批次已落定：以既有结果为准，本次取消不覆盖。
				writeErr(w, 409, "批次已落定或被更晚的收口意图接管，本次取消未落定: "+cerr.Error())
				return
			}
			writeErr(w, 500, "取消失败，待清理意图未登记: "+cerr.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if err := s.m.pg.SetEvaluationBatchStatus(id, "canceled", "user_canceled"); err != nil {
		writeErr(w, 500, "取消失败: "+err.Error())
		return
	}
	s.cancelRunningAttempts(id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/ctf/evaluations/{id}/continue — 用户显式继续中断批次：只调度未开始题项。
func (s *Server) continueEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	v, _ := viewerFrom(r)
	if batch.OwnerID != nil && *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return
	}
	if _, _, cleanup := parseArenaCleanupIntent(batch.BlockReason); cleanup {
		// 待清理批次的原定终态已确定（如取消），继续会清掉意图并恢复派题——
		// 撤权重试由调度自动进行，不接受用户继续。
		writeErr(w, 409, "批次正在重试本地撤权，不能继续")
		return
	}
	if batch.Status != "interrupted" {
		writeErr(w, 409, "只有 interrupted 批次可以显式继续")
		return
	}
	if err := s.m.pg.SetEvaluationBatchStatus(id, "pending", ""); err != nil {
		writeErr(w, 500, "继续失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// evaluationBatchView 是批次的 API 展示形态：内部 cleanup 标记（
// cleanup_pending|<status>|<reason>）不外泄，block_reason 换成可读文案，并单列
// cleanup_pending 表示「仍在重试本地撤权」。持久化格式不变。
type evaluationBatchView struct {
	db.EvaluationBatch
	BlockReason    string `json:"block_reason"`
	CleanupPending bool   `json:"cleanup_pending"`
}

func evaluationBatchForAPI(batch db.EvaluationBatch) evaluationBatchView {
	// 外层同名字段会遮蔽嵌入结构体的 block_reason，必须显式复制：普通原因
	// （scheduler_lost、窗口不足等）原样透出，只有 cleanup 意图换成可读文案。
	view := evaluationBatchView{EvaluationBatch: batch, BlockReason: batch.BlockReason}
	if status, _, ok := parseArenaCleanupIntent(batch.BlockReason); ok {
		view.CleanupPending = true
		view.BlockReason = "撤权待重试（待落终态：" + status + "）"
	}
	return view
}

// evaluationSummary 汇总分母按冻结题数；已解题按题项去重，尝试数单列。
func evaluationSummary(items []db.EvaluationItem, attempts []db.EvaluationAttempt) map[string]any {
	counts := map[string]int{}
	passed := 0
	for _, item := range items {
		counts[item.Status]++
		if item.Status == "passed" {
			passed++
		}
	}
	return map[string]any{
		"total_items": len(items), "passed_items": passed,
		"item_counts": counts, "attempts": len(attempts),
	}
}

// cancelRunningAttempts 取消批次在途尝试：会话按租约守卫取消并停进程树。
// 与 startEvaluationAttempt 共用批次锁：取消先提交则启动流程看不到 running
// 尝试，取消后提交则会停掉刚启动的进程。
func (s *Server) cancelRunningAttempts(batchID int64) {
	unlock := s.evalSpawnLocks.lock(batchID)
	defer unlock()
	attempts, err := s.m.pg.RunningAttemptsForBatch(batchID)
	if err != nil {
		log.Printf("[evaluation] 读取在途尝试失败: %s", redactSelfCheckError(err.Error()))
		return
	}
	for _, a := range attempts {
		if a.SessionID != nil {
			if sess, err := s.m.pg.AgentSessionByID(*a.SessionID); err == nil && sess.ExecutionOwner != "" {
				if isExecutorRunSession(sess) {
					// 隔离运行：登记停止意图交执行器停 guest 并等清理（U7）。
					_, _, _ = s.requestExecutorRunStop(sess, "canceled", "batch_canceled")
				} else {
					_, _ = s.m.pg.CloseAgentRun(sess.ID, sess.ExecutionOwner, sess.LeaseEpoch, "canceled", "batch_canceled")
					s.cliSup().Cancel(sess.ID)
				}
			}
		}
		if won, _ := s.m.pg.FinishEvaluationAttempt(a.ID, "canceled", "batch_canceled"); won {
			_ = s.m.pg.FinishEvaluationItem(a.ItemID, "canceled")
		}
	}
}

// evaluationLoop 周期性推进本实例持有租约的批次。
func (s *Server) evaluationLoop() {
	s.selfCheck.Register(selfCheckSpec{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: evaluationTickInterval})
	if s.m == nil || s.m.pg == nil {
		s.selfCheck.Disable("evaluation", "数据库未连接")
		return
	}
	ticker := time.NewTicker(evaluationTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if err := s.tickEvaluations(); err != nil {
				s.selfCheck.Fail("evaluation", err)
				// 自检面板只留最近一次失败；日志留时间序列，便于回溯。错误原文可能带 DSN 或
				// 凭据，写日志前与写 registry 走同一套脱敏。
				log.Printf("[self-check] evaluation tick failed: %s", redactSelfCheckError(err.Error()))
			} else {
				s.selfCheck.Beat("evaluation")
			}
		}
	}
}

func (s *Server) tickEvaluations() error {
	// 待清理意图优先处理：它们与调度租约和实例存亡无关（重启后的新实例、跨实例
	// 取消遗留的意图都在这里），必须在选择常规调度集合之前认领并重试。
	cleaned := s.retryArenaCleanupPending()
	batches, err := s.m.pg.ListOwnedRunningBatches(s.instanceID)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		if cleaned[batch.ID] {
			continue
		}
		// arena 批次的题项环境在平台侧起停，推进逻辑在 benchmark 调度一侧
		// （advanceArenaEvaluation，计划 §3.6）；CLI 批次仍走本机 spawn 路径。
		if batch.RuntimeKind == db.RuntimeKindArena {
			s.advanceArenaEvaluation(batch)
			continue
		}
		s.advanceEvaluation(batch)
	}
	return nil
}

// advanceEvaluation 推进一个批次：续租 → 对账在途 → 按并发补派 → 收敛终态。
func (s *Server) advanceEvaluation(batch db.EvaluationBatch) {
	if batch.BatchDeadlineAt != nil && time.Now().After(*batch.BatchDeadlineAt) {
		s.cancelRunningAttempts(batch.ID)
		_ = s.m.pg.SetEvaluationBatchStatus(batch.ID, "completed", "batch_deadline")
		return
	}
	if ok, err := s.m.pg.ClaimEvaluationBatch(batch.ID, s.instanceID, db.DefaultEvaluationLeaseTTL); err != nil || !ok {
		return
	}
	running, err := s.m.pg.RunningAttemptsForBatch(batch.ID)
	if err != nil {
		return
	}
	for _, attempt := range running {
		s.reconcileAttempt(attempt)
	}
	running, err = s.m.pg.RunningAttemptsForBatch(batch.ID)
	if err != nil {
		return
	}
	items, err := s.m.pg.ListBatchItems(batch.ID)
	if err != nil {
		return
	}
	pending := 0
	for _, item := range items {
		if item.Status == "pending" {
			pending++
		}
	}
	for len(running) < batch.MaxConcurrency && pending > 0 {
		started, err := s.startEvaluationAttempt(batch)
		if err != nil {
			log.Printf("[evaluation] 批次 %d 启动尝试失败: %s", batch.ID, redactSelfCheckError(err.Error()))
			return
		}
		if !started {
			return
		}
		pending--
		running, err = s.m.pg.RunningAttemptsForBatch(batch.ID)
		if err != nil {
			return
		}
	}
	if pending == 0 && len(running) == 0 {
		_ = s.m.pg.SetEvaluationBatchStatus(batch.ID, "completed", "")
	}
}

// reconcileAttempt 从会话/任务终态映射尝试结果；到硬时限则取消在途运行。
func (s *Server) reconcileAttempt(attempt db.EvaluationAttempt) {
	if attempt.SessionID == nil {
		// 建题或 spawn 前失败会立刻结算，这里只兜底超时。
		if time.Since(attempt.StartedAt) > time.Minute {
			if won, _ := s.m.pg.FinishEvaluationAttempt(attempt.ID, "error", "attempt_not_started"); won {
				_ = s.m.pg.FinishEvaluationItem(attempt.ItemID, "error")
			}
		}
		return
	}
	sess, err := s.m.pg.AgentSessionByID(*attempt.SessionID)
	if err != nil {
		return
	}
	activeSession := sess.Status == "open" || sess.Status == "awaiting_reply"
	if activeSession && attempt.DeadlineAt != nil && time.Now().After(*attempt.DeadlineAt) {
		if sess.ExecutionOwner != "" {
			if isExecutorRunSession(sess) {
				// 隔离运行：登记停止意图交执行器停 guest 并等清理（U7）。
				_, _, _ = s.requestExecutorRunStop(sess, "failed", "attempt_timeout")
			} else {
				_, _ = s.m.pg.CloseAgentRun(sess.ID, sess.ExecutionOwner, sess.LeaseEpoch, "failed", "attempt_timeout")
				s.cliSup().Cancel(sess.ID)
			}
		}
		if won, _ := s.m.pg.FinishEvaluationAttempt(attempt.ID, "timeout", "attempt_timeout"); won {
			_ = s.m.pg.FinishEvaluationItem(attempt.ItemID, "timeout")
		}
		return
	}
	if activeSession {
		return
	}
	status := "failed"
	reason := sess.TerminalReason
	switch sess.Status {
	case "canceled":
		status = "canceled"
	case "interrupted":
		status = "interrupted"
	case "done":
		// 只有当前尝试自己的任务终态为 done 才算通过（KTD10）。
		if attempt.TaskID != nil {
			if task, err := s.m.pg.GetTask(*attempt.TaskID); err == nil && task != nil && task.Status == "done" {
				status = "passed"
			} else {
				status = "failed"
				reason = "task_not_settled"
			}
		}
	case "failed":
		status = "failed"
		if reason == "" {
			reason = "run_failed"
		}
	}
	if won, _ := s.m.pg.FinishEvaluationAttempt(attempt.ID, status, reason); won {
		_ = s.m.pg.FinishEvaluationItem(attempt.ItemID, status)
	}
}

// startEvaluationAttempt 取一个待运行题项，建独立任务与会话，先挂接再启动 CLI。
//
// 顺序是 KTD6 的关键：claim → 建任务 → AdmitCLIRun → AttachAttemptTask（零行即
// 失败）→ 二次检查 → spawn。进程出现之前尝试已经指向本任务/会话，任何一步失败
// 都按取消/错误完整结算，不留无法定位的活跃运行。
func (s *Server) startEvaluationAttempt(batch db.EvaluationBatch) (bool, error) {
	// 派发第一道闸：不在白名单的策略绝不进入 claim，更不会走到宿主 CLI 或
	// 执行器启动路径。建批接口已拒绝非法策略，这里防的是库内被改写的批次。
	if !evaluationStrategySupported(batch.Strategy) {
		log.Printf("[evaluation] 批次 %d 策略 %q 不受支持，已阻断", batch.ID, batch.Strategy)
		s.blockBatch(batch.ID, "strategy_unsupported")
		return false, nil
	}
	attempt, item, err := s.m.pg.ClaimEvaluationAttempt(batch.ID)
	if err != nil {
		if errors.Is(err, db.ErrBatchNotRunnable) {
			return false, nil
		}
		return false, err
	}
	evalBarrierHook(evalBarrierAfterClaim, batch.ID, attempt.ID)
	var snap db.EvaluationItemSnapshot
	if err := json.Unmarshal(item.Snapshot, &snap); err != nil {
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "snapshot_corrupt")
		return true, nil
	}
	conn, err := s.m.pg.AgentConnectionByID(*batch.ConnectionID)
	if err != nil || conn.Status == "disabled" {
		s.blockBatch(batch.ID, "connection_unavailable")
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "connection_unavailable")
		return false, nil
	}
	// claim 阶段再拒一次：批次创建后连接被改成 Windows 本机执行的，也不得派发。
	if windowsConnectorConn(conn) {
		s.blockBatch(batch.ID, "windows_connector_unsupported")
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "windows_connector_unsupported")
		return false, nil
	}
	taskID, err := s.createAttemptTask(snap, batch.OwnerID, conn.LLMProfileID)
	if err != nil {
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "task_create_failed")
		return true, nil
	}
	// 协作批次在此分流：planner_worker 走隔离执行器 + 平台 planner，绝不 spawn 宿主 CLI。
	if batch.Strategy == executor.StrategyPlannerWorker {
		return s.startEvaluationPlannerAttempt(batch, conn, attempt, item, snap, taskID)
	}
	res, err := s.AdmitSolveRun(AdmitSolveRunRequest{
		ConnID: conn.ID, TaskID: taskID, Kind: "cli", RuntimeKind: batch.RuntimeKind,
		Title: "eval-" + strconv.FormatInt(batch.ID, 10) + "-" + item.Name,
		Owner: s.instanceID, RequestID: fmt.Sprintf("eval-%d", attempt.ID),
		Strategy: executor.StrategyDirectCLI,
	})
	if err != nil {
		s.settleEvaluationRun(taskID, 0, attempt.ID, item.ID, cliRun{}, "", "error", "admission_failed")
		return true, nil
	}
	sessID := res.SessionID
	run := cliRun{SessionID: sessID, Owner: s.instanceID, Epoch: 1}
	evalBarrierHook(evalBarrierBeforeAttach, batch.ID, attempt.ID)
	if err := s.m.pg.AttachAttemptTask(attempt.ID, taskID, sessID); err != nil {
		log.Printf("[evaluation] 尝试 %d 挂接任务/会话失败: %s", attempt.ID, redactSelfCheckError(err.Error()))
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "attach_failed")
		return true, nil
	}
	evalBarrierHook(evalBarrierBeforeSpawn, batch.ID, attempt.ID)
	promptTask := &db.Task{ID: taskID, Name: snap.Name, Description: snap.Description, Goal: snap.Goal}
	card := db.ChallengeCard{Category: snap.Category, Difficulty: snap.Difficulty, ConnectionInfo: snap.ConnectionInfo, VerifyMode: snap.VerifyMode}
	prompt := buildCLIDispatchPrompt(promptTask, card, snap.Checkpoints)

	// 二次检查与 spawn 在同一把批次锁里：取消提交在锁之前则这里看到终态不启动；
	// 取消提交在锁之后则它要等 spawn 完成，再由取消清单停掉已启动的进程。
	unlock := s.evalSpawnLocks.lock(batch.ID)
	checkErr := s.evaluationAttemptRunnable(batch.ID, attempt.ID)
	if checkErr == nil {
		// 第三处拒绝：claim 之后连接若被改成 Windows 本机执行，也不得 spawn。
		if cur, cerr := s.m.pg.AgentConnectionByID(conn.ID); cerr != nil {
			checkErr = cerr
		} else if windowsConnectorConn(cur) {
			checkErr = errEvaluationWindowsConnector
		}
	}
	var spawnErr error
	if checkErr == nil {
		spawnErr = s.startCLIProcess(sessID, conn, prompt, run)
	}
	unlock()
	if checkErr != nil {
		if errors.Is(checkErr, db.ErrBatchNotRunnable) || errors.Is(checkErr, db.ErrAttemptNotRunning) {
			s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "canceled", "canceled", "canceled_before_spawn")
			return true, nil
		}
		if errors.Is(checkErr, errEvaluationWindowsConnector) {
			s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "windows_connector_unsupported")
			return true, nil
		}
		log.Printf("[evaluation] 尝试 %d 启动前检查失败: %s", attempt.ID, redactSelfCheckError(checkErr.Error()))
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "precheck_failed")
		return true, nil
	}
	if spawnErr != nil {
		s.settleEvaluationRun(taskID, sessID, attempt.ID, item.ID, run, "failed", "error", "spawn_error")
		return true, nil
	}
	go s.watchAgentLease(run)
	return true, nil
}

// evaluationAttemptRunnable 是启动前的二次检查：批次仍可调度且未过截止，
// 尝试仍处于 running。返回 ErrBatchNotRunnable / ErrAttemptNotRunning 表示
// 取消或截止已经生效，调用方不得启动进程。
func (s *Server) evaluationAttemptRunnable(batchID, attemptID int64) error {
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		return err
	}
	if batch.Status != "running" && batch.Status != "pending" {
		return db.ErrBatchNotRunnable
	}
	if batch.BatchDeadlineAt != nil && time.Now().After(*batch.BatchDeadlineAt) {
		return db.ErrBatchNotRunnable
	}
	attempt, err := s.m.pg.EvaluationAttemptByID(attemptID)
	if err != nil {
		return err
	}
	if attempt.Status != "running" {
		return db.ErrAttemptNotRunning
	}
	return nil
}

// settleEvaluationRun 完整结算一次未启动或启动失败的尝试：任务、会话、尝试、
// 题项都落终态。id 为 0 的环节表示尚未创建，跳过即可。
func (s *Server) settleEvaluationRun(taskID, sessID, attemptID, itemID int64, run cliRun, runStatus, attemptStatus, reason string) {
	if sessID > 0 {
		if _, err := s.m.pg.CloseAgentRun(sessID, run.Owner, run.Epoch, runStatus, reason); err != nil {
			log.Printf("[evaluation] 会话 %d 结算失败: %s", sessID, redactSelfCheckError(err.Error()))
		}
	}
	if taskID > 0 {
		if err := s.m.SetTaskStatus(strconv.FormatInt(taskID, 10), "failed"); err != nil {
			log.Printf("[evaluation] 任务 %d 结算失败: %s", taskID, redactSelfCheckError(err.Error()))
		}
	}
	if _, err := s.m.pg.FinishEvaluationAttempt(attemptID, attemptStatus, reason); err != nil {
		log.Printf("[evaluation] 尝试 %d 结算失败: %s", attemptID, redactSelfCheckError(err.Error()))
	}
	_ = s.m.pg.FinishEvaluationItem(itemID, attemptStatus)
}

func (s *Server) blockBatch(batchID int64, reason string) {
	_ = s.m.pg.SetEvaluationBatchStatus(batchID, "blocked", reason)
}

// createAttemptTask 用冻结快照建独立任务：新题面/checkpoint/scope，
// 不复制探索图、probe 结果、flag、平台账本或旧会话。
// solverProfileID 记录这次尝试用哪个 LLM profile 解题（可空）：retro 的独立性门禁
// 靠它判断 reviewer 是否与解题方同源，缺了就永远无法证明独立。
func (s *Server) createAttemptTask(snap db.EvaluationItemSnapshot, ownerID, solverProfileID *int64) (int64, error) {
	tx, err := s.m.pg.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	task, err := s.m.pg.CreateTaskTx(tx, snap.Description, snap.Goal, db.TaskCreateOptions{Name: snap.Name})
	if err != nil {
		return 0, err
	}
	card := db.ChallengeCard{
		Category: snap.Category, Difficulty: snap.Difficulty, ConnectionInfo: snap.ConnectionInfo,
		VerifyMode: snap.VerifyMode, HintBudget: 5, Origin: "evaluation", CheckpointTotal: len(snap.Checkpoints),
		Attachments: snap.Attachments,
	}
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return 0, err
	}
	owner := int64(0)
	if ownerID != nil {
		owner = *ownerID
	}
	if _, err := tx.Exec(`UPDATE tasks SET challenge_card=$2::jsonb, mode=$3, owner_id=NULLIF($4,0),
		llm_profile_id=COALESCE($5, llm_profile_id),
		active_llm_profile_id=COALESCE($5, active_llm_profile_id)
		WHERE id=$1`, task.ID, cardJSON, snap.Mode, owner, solverProfileID); err != nil {
		return 0, err
	}
	for i, cp := range snap.Checkpoints {
		probeJSON, err := json.Marshal(cp.Probe)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO task_checkpoints(task_id,checkpoint_id,title,weight,concept,probe,ord)
			VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`,
			task.ID, cp.ID, cp.Title, 1, "", probeJSON, i); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	// 与草稿建题一致：新任务必须登记到运行中的 Manager，否则详情/派发接口
	// 只查内存表会把它当成不存在（实测 404）。
	s.m.RegisterCreatedTask(task)
	// scope 用既有登记路径补齐；失败即判尝试失败，避免带着不完整授权去 spawn。
	for _, sc := range snap.Scope {
		if _, err := s.m.Assets().AddAgentScope(task.ID, sc.Kind, sc.Value, sc.Reason, "manual"); err != nil {
			return 0, err
		}
	}
	return task.ID, nil
}

func evaluationScopeValue(sc db.TaskScope) string {
	switch sc.Kind {
	case "root_domain", "subdomain":
		return sc.Domain
	case "ip", "cidr":
		return sc.Net
	}
	return ""
}

// registerEvaluationRoutes 挂在 /api 鉴权 mux 上。
func (s *Server) registerEvaluationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ctf/evaluations", s.listEvaluations)
	mux.HandleFunc("POST /api/ctf/evaluations", s.createEvaluation)
	mux.HandleFunc("GET /api/ctf/evaluations/{id}", s.getEvaluation)
	mux.HandleFunc("POST /api/ctf/evaluations/{id}/start", s.startEvaluation)
	mux.HandleFunc("POST /api/ctf/evaluations/{id}/cancel", s.cancelEvaluation)
	mux.HandleFunc("POST /api/ctf/evaluations/{id}/continue", s.continueEvaluation)
	mux.HandleFunc("POST /api/ctf/evaluations/preflight", s.preflightEvaluation)
	mux.HandleFunc("GET /api/ctf/evaluations/{id}/metrics", s.evaluationMetrics)
	mux.HandleFunc("GET /api/ctf/evaluations/compare", s.compareEvaluations)
	mux.HandleFunc("POST /api/ctf/evaluations/{id}/retro", s.retroEvaluation)
}

// POST /api/ctf/evaluations/{id}/start — 用户显式启动：取得调度租约后才派发。
func (s *Server) startEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	v, _ := viewerFrom(r)
	if batch.OwnerID != nil && *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return
	}
	if batch.Status != "pending" {
		writeErr(w, 409, "只有 pending 批次可以启动")
		return
	}
	if batch.RuntimeKind == db.RuntimeKindArena && batch.ArenaAttemptID != nil {
		// 建批时的窗口校验只代表当时：pending 期间 attempt 可能已经过期或剩余
		// 窗口缩到装不下一次尝试。启动前按数据库时钟复核，别把 worker 派到已经
		// 没有窗口的靶场。
		expired, dispatchable, werr := s.arenaAttemptWindow(*batch.ArenaAttemptID, batch.AttemptTimeoutSeconds)
		if werr != nil {
			writeErr(w, 500, "校验 attempt 窗口失败: "+werr.Error())
			return
		}
		if expired {
			s.cancelRunningAttempts(id)
			_ = s.finishArenaBatch(batch, "blocked", "arena_attempt_expired")
			writeErr(w, 409, "arena attempt 窗口已过期，批次已阻断")
			return
		}
		if !dispatchable {
			s.blockArenaBatch(id, "arena_attempt_window_insufficient")
			writeErr(w, 409, "剩余窗口不足以容纳一次尝试，批次已阻断")
			return
		}
	}
	if ok, err := s.m.pg.ClaimEvaluationBatch(id, s.instanceID, db.DefaultEvaluationLeaseTTL); err != nil || !ok {
		writeErr(w, 409, "批次已被其它实例调度")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "status": "running"})
}
