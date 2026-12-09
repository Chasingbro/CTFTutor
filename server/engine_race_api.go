package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
	"github.com/Chasingbro/ctftutor/intercept"
	"github.com/Chasingbro/ctftutor/probe"
)

var engineFlagCandidateRe = regexp.MustCompile(`(?i)\b(?:flag|ctf|csaw|dasctf|nssctf|hgame|moectf|sctf|hitcon|ictf|picoctf)\{[^}\s"'<>]{3,160}\}`)

func isPlaceholderFlag(cand string) bool {
	lower := strings.ToLower(strings.TrimSpace(cand))
	idx := strings.IndexByte(lower, '{')
	end := strings.LastIndexByte(lower, '}')
	if idx < 0 || end <= idx+1 {
		return true
	}
	inner := strings.TrimSpace(lower[idx+1 : end])
	switch inner {
	case "...", "xxx", "xxxx", "example", "test", "your_flag", "your_flag_here", "here", "flag", "placeholder", "todo", "redacted", "dummy":
		return true
	}
	if strings.Contains(inner, "...") {
		return true
	}
	return false
}

// engineFlagCandidate 表示赛马过程中由任一分支发现的候选 flag，支持人工三态/多 Flag 裁决。
type engineFlagCandidate struct {
	Candidate string `json:"candidate"`
	ReviewID  int64  `json:"review_id,omitempty"`
	BranchID  string `json:"branch_id"`
	SolverID  string `json:"solver_id"`
	Status    string `json:"status"` // pending | accepted | kept | rejected
	Feedback  string `json:"feedback,omitempty"`
	Detail    string `json:"detail,omitempty"`
	FoundAt   string `json:"found_at"`
	DecidedAt string `json:"decided_at,omitempty"`
}

type activeEngineRace struct {
	mu                   sync.RWMutex
	runID                string
	taskID               int64
	running              bool
	started              time.Time
	cancel               context.CancelFunc
	enableReflection     bool
	enableTreeSearch     bool
	flagPolicy           engine.FlagPolicy
	flagPoolPath         string
	acceptedCount        int
	awaitingVerification bool
	windowExpiresAt      time.Time
	windowTimer          *time.Timer
	windowRefreshCount   int
	lastStartReq         startEngineRaceReq
	tree                 *engine.SearchTree
	hints                *engine.SkillHintProvider
	branches             map[string]*engineBranchView
	branchGovs           map[string]*engine.BudgetGovernor
	branchSteers         map[string]func(string)
	order                []string
	events               []engine.Event
	candidates           []*engineFlagCandidate
	candidateIdx         map[string]*engineFlagCandidate
	rejectedFlags        map[string]bool
	manualSolvedFlag     string
	manualWinnerBranch   string
	manualWinnerSolver   string
	result               *engine.RaceResult
	errText              string
}

type engineBranchView struct {
	BranchID        string             `json:"branch_id"`
	SolverID        string             `json:"solver_id"`
	SolverKind      engine.SolverKind  `json:"solver_kind"`
	Strategy        engine.Strategy    `json:"strategy,omitempty"`
	Status          string             `json:"status"` // running | solved | race_lost | stopped | error
	StopReason      engine.StopReason  `json:"stop_reason,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	Solved          bool               `json:"solved"`
	ReflectionCount int                `json:"reflection_count"`
	SnapshotCount   int                `json:"snapshot_count"`
	BacktrackCount  int                `json:"backtrack_count"`
	Budget          engine.BudgetState `json:"budget"`
}

type engineRaceSnapshot struct {
	HasRun                 bool                  `json:"has_run"`
	RunID                  string                `json:"run_id,omitempty"`
	TaskID                 int64                 `json:"task_id,omitempty"`
	Running                bool                  `json:"running"`
	Started                string                `json:"started_at,omitempty"`
	EnableReflection       bool                  `json:"enable_reflection"`
	EnableTreeSearch       bool                  `json:"enable_tree_search"`
	FlagMode               engine.FlagMode       `json:"flag_mode"`
	ExpectedFlagCount      int                   `json:"expected_flag_count"`
	PostCandidateWindowSec int                   `json:"post_candidate_window_sec"`
	AcceptedCount          int                   `json:"accepted_count"`
	AwaitingVerification   bool                  `json:"awaiting_verification"`
	WindowExpiresAt        string                `json:"window_expires_at,omitempty"`
	WindowRefreshCount     int                   `json:"window_refresh_count"`
	FlagPoolPath           string                `json:"flag_pool_path,omitempty"`
	Branches               []engineBranchView    `json:"branches"`
	FlagCandidates         []engineFlagCandidate `json:"flag_candidates"`
	TreeNodes              []engine.TreeNodeView `json:"tree_nodes"`
	Events                 []engine.Event        `json:"events"`
	Result                 *engine.RaceResult    `json:"result,omitempty"`
	Error                  string                `json:"error,omitempty"`
}

func (r *activeEngineRace) addFlagCandidate(branchID, solverID, candidate, detail string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || isPlaceholderFlag(candidate) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rejectedFlags == nil {
		r.rejectedFlags = make(map[string]bool)
	}
	if r.candidateIdx == nil {
		r.candidateIdx = make(map[string]*engineFlagCandidate)
	}
	if r.rejectedFlags[candidate] {
		return false
	}
	if _, exists := r.candidateIdx[candidate]; exists {
		return false
	}
	entry := &engineFlagCandidate{
		Candidate: candidate,
		BranchID:  branchID,
		SolverID:  solverID,
		Status:    "pending",
		Detail:    truncateRunes(strings.TrimSpace(detail), 180),
		FoundAt:   time.Now().Format(time.RFC3339),
	}
	r.candidates = append(r.candidates, entry)
	r.candidateIdx[candidate] = entry
	return true
}

func (r *activeEngineRace) setFlagReviewID(candidate string, reviewID int64) {
	if reviewID <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.candidateIdx[strings.TrimSpace(candidate)]; ok {
		entry.ReviewID = reviewID
	}
}

func (r *activeEngineRace) isRejected(candidate string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.rejectedFlags[strings.TrimSpace(candidate)]
}

func (r *activeEngineRace) registerBranchRuntime(branchID string, gov *engine.BudgetGovernor, steer func(string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.branchGovs == nil {
		r.branchGovs = make(map[string]*engine.BudgetGovernor)
	}
	if r.branchSteers == nil {
		r.branchSteers = make(map[string]func(string))
	}
	if gov != nil {
		r.branchGovs[branchID] = gov
	}
	if steer != nil {
		r.branchSteers[branchID] = steer
	}
}

func (r *activeEngineRace) unregisterBranchRuntime(branchID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.branchGovs, branchID)
	delete(r.branchSteers, branchID)
}

func (r *activeEngineRace) broadcastSteer(msg string) {
	r.mu.RLock()
	fns := make([]func(string), 0, len(r.branchSteers))
	for _, fn := range r.branchSteers {
		fns = append(fns, fn)
	}
	r.mu.RUnlock()
	for _, fn := range fns {
		fn(msg)
	}
}

func (r *activeEngineRace) refreshAllWindowsLocked() {
	if r.windowTimer != nil {
		r.windowTimer.Stop()
		r.windowTimer = nil
	}
	r.windowExpiresAt = time.Time{}
	r.awaitingVerification = false
	r.windowRefreshCount++
	for id, gov := range r.branchGovs {
		if gov == nil {
			continue
		}
		st := gov.RefreshWindow()
		if b, ok := r.branches[id]; ok {
			b.Budget = st
		}
	}
}

func (r *activeEngineRace) startPostCandidateWindowIfNeeded(s *Server) {
	r.mu.Lock()
	if r.flagPolicy.Mode != engine.FlagModeSingle || r.flagPolicy.PostCandidateWindowSec <= 0 || !r.running || r.windowTimer != nil {
		r.mu.Unlock()
		return
	}
	dur := time.Duration(r.flagPolicy.PostCandidateWindowSec) * time.Second
	expires := time.Now().Add(dur)
	r.windowExpiresAt = expires
	r.events = append(r.events, engine.Event{
		Type:      engine.EventStep,
		RunID:     r.runID,
		Timestamp: time.Now(),
		Summary:   fmt.Sprintf("单 Flag 候选已入列，开启 %ds 缓冲探索窗口（不堵塞，超时后将暂停等待人工验证）", r.flagPolicy.PostCandidateWindowSec),
	})
	taskID := r.taskID
	r.windowTimer = time.AfterFunc(dur, func() {
		r.mu.Lock()
		if !r.running || r.manualSolvedFlag != "" {
			r.mu.Unlock()
			return
		}
		hasPending := false
		for _, c := range r.candidates {
			if c.Status == "pending" {
				hasPending = true
				break
			}
		}
		if !hasPending {
			r.windowTimer = nil
			r.windowExpiresAt = time.Time{}
			r.mu.Unlock()
			return
		}
		r.awaitingVerification = true
		r.windowTimer = nil
		cancelFn := r.cancel
		r.events = append(r.events, engine.Event{
			Type:       engine.EventBudgetStop,
			RunID:      r.runID,
			Timestamp:  time.Now(),
			StopReason: engine.StopAwaitingVerification,
			Summary:    "单 Flag 缓冲探索窗口已超时，已暂停等待用户主动验证（验证打回/留作候选后自动刷新窗口继续）",
		})
		r.mu.Unlock()
		if s != nil {
			s.setFlagPoolWindowState(taskID, true, expires.Format(time.RFC3339), 0)
		}
		if cancelFn != nil {
			cancelFn()
		}
	})
	r.mu.Unlock()
	if s != nil {
		s.setFlagPoolWindowState(taskID, false, expires.Format(time.RFC3339), 0)
	}
}

func (r *activeEngineRace) decideFlag(candidate, decision, feedback string) (entry *engineFlagCandidate, cancelToCall context.CancelFunc, shouldRelaunch bool, reachedTarget bool, steerMsg string, ok bool) {
	candidate = strings.TrimSpace(candidate)
	feedback = strings.TrimSpace(feedback)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.candidateIdx == nil {
		return nil, nil, false, false, "", false
	}
	hit, exists := r.candidateIdx[candidate]
	if !exists {
		return nil, nil, false, false, "", false
	}
	now := time.Now().Format(time.RFC3339)
	hit.DecidedAt = now
	hit.Feedback = feedback

	wasAwaiting := r.awaitingVerification || !r.running

	switch decision {
	case "accept_stop":
		if hit.Status != "accepted" {
			r.acceptedCount++
		}
		hit.Status = "accepted"
		r.manualSolvedFlag = candidate
		r.manualWinnerBranch = hit.BranchID
		r.manualWinnerSolver = hit.SolverID
		if r.windowTimer != nil {
			r.windowTimer.Stop()
			r.windowTimer = nil
		}
		r.windowExpiresAt = time.Time{}
		r.awaitingVerification = false
		if b, exists := r.branches[hit.BranchID]; exists {
			b.Solved = true
			b.Status = "solved"
			b.StopReason = engine.StopSolved
		}
		if r.result != nil {
			r.result.Solved = true
			r.result.Flag = candidate
			r.result.WinnerBranchID = hit.BranchID
			r.result.WinnerSolverID = hit.SolverID
			r.result.StopReason = engine.StopSolved
		}
		r.events = append(r.events, engine.Event{
			Type:       engine.EventSolved,
			RunID:      r.runID,
			BranchID:   hit.BranchID,
			SolverID:   hit.SolverID,
			Timestamp:  time.Now(),
			Flag:       candidate,
			StopReason: engine.StopSolved,
			Summary:    "人工验证通过该候选 flag，已广播停止其余赛马分支",
		})
		cancelToCall = r.cancel
		reachedTarget = true

	case "accept_continue":
		if hit.Status != "accepted" {
			r.acceptedCount++
		}
		hit.Status = "accepted"
		r.refreshAllWindowsLocked()
		target := r.flagPolicy.ExpectedCount
		if target > 0 && r.acceptedCount >= target {
			reachedTarget = true
			r.manualSolvedFlag = candidate
			r.manualWinnerBranch = hit.BranchID
			r.manualWinnerSolver = hit.SolverID
			if b, exists := r.branches[hit.BranchID]; exists {
				b.Solved = true
				b.Status = "solved"
				b.StopReason = engine.StopSolved
			}
			r.events = append(r.events, engine.Event{
				Type:       engine.EventSolved,
				RunID:      r.runID,
				BranchID:   hit.BranchID,
				SolverID:   hit.SolverID,
				Timestamp:  time.Now(),
				Flag:       candidate,
				StopReason: engine.StopSolved,
				Summary:    fmt.Sprintf("已集齐全部 %d/%d 枚验证通过的 Flag，自动收敛结束", r.acceptedCount, target),
			})
			cancelToCall = r.cancel
		} else {
			progressText := fmt.Sprintf("已通过 %d 枚", r.acceptedCount)
			if target > 0 {
				progressText = fmt.Sprintf("已通过 %d/%d 枚", r.acceptedCount, target)
			}
			r.events = append(r.events, engine.Event{
				Type:      engine.EventStep,
				RunID:     r.runID,
				BranchID:  hit.BranchID,
				SolverID:  hit.SolverID,
				Timestamp: time.Now(),
				Summary:   fmt.Sprintf("多 Flag 验证通过（%s），已刷新运行窗口与尝试次数，继续寻找下一枚", progressText),
			})
			steerMsg = fmt.Sprintf("【人工验证反馈】候选 flag 已验证通过（%s），运行时间窗口与工具尝试次数已刷新。请继续探索下一枚不同的 flag，勿重复提交已通过的 flag。", progressText)
			shouldRelaunch = wasAwaiting
		}

	case "keep_continue":
		hit.Status = "kept"
		r.refreshAllWindowsLocked()
		r.events = append(r.events, engine.Event{
			Type:      engine.EventStep,
			RunID:     r.runID,
			BranchID:  hit.BranchID,
			SolverID:  hit.SolverID,
			Timestamp: time.Now(),
			Summary:   fmt.Sprintf("候选 flag 已留作备选（%s），已刷新运行窗口与尝试次数，继续探索", candidate),
		})
		steerMsg = "【人工验证反馈】刚才的候选 flag 已留作备选，运行窗口与尝试次数已刷新，请继续深入探索确认是否有更确凿的 flag。"
		shouldRelaunch = wasAwaiting

	case "reject_continue":
		hit.Status = "rejected"
		if r.rejectedFlags == nil {
			r.rejectedFlags = make(map[string]bool)
		}
		r.rejectedFlags[candidate] = true
		r.refreshAllWindowsLocked()
		fbText := ""
		if feedback != "" {
			fbText = "（反馈：" + feedback + "）"
		}
		r.events = append(r.events, engine.Event{
			Type:      engine.EventStep,
			RunID:     r.runID,
			BranchID:  hit.BranchID,
			SolverID:  hit.SolverID,
			Timestamp: time.Now(),
			Summary:   fmt.Sprintf("人工打回候选 flag（%s）%s，已刷新运行窗口与尝试次数并继续探索", candidate, fbText),
		})
		steerMsg = fmt.Sprintf("【人工验证反馈】候选 flag `%s` 验证未通过%s。已排除该误报并刷新运行窗口与尝试次数，请切换思路寻找真正的 flag。", candidate, fbText)
		shouldRelaunch = wasAwaiting

	default:
		return nil, nil, false, false, "", false
	}

	cp := *hit
	return &cp, cancelToCall, shouldRelaunch, reachedTarget, steerMsg, true
}

func (r *activeEngineRace) applyEvent(ev engine.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// 人工通过、缓冲等待或预算早停触发取消后，丢弃底层 worker 发出的泛化中断噪声日志
	if strings.Contains(ev.Summary, "取消方未附加具名原因") {
		if r.manualSolvedFlag != "" || r.awaitingVerification {
			return
		}
		if b, ok := r.branches[ev.BranchID]; ok && b.StopReason != "" {
			return
		}
	}
	r.events = append(r.events, ev)
	if len(r.events) > 120 {
		r.events = r.events[len(r.events)-120:]
	}
	if ev.BranchID == "" {
		return
	}
	b, ok := r.branches[ev.BranchID]
	if !ok {
		b = &engineBranchView{
			BranchID:   ev.BranchID,
			SolverID:   ev.SolverID,
			SolverKind: ev.SolverKind,
			Strategy:   ev.Strategy,
			Status:     "running",
		}
		r.branches[ev.BranchID] = b
		r.order = append(r.order, ev.BranchID)
	}
	if ev.Budget != nil {
		b.Budget = *ev.Budget
	}
	if ev.Summary != "" {
		// 预算早停已记录原因时，不被取消后底层 worker 的泛化中断提示覆盖
		if !(b.StopReason != "" && strings.Contains(ev.Summary, "取消方未附加具名原因")) {
			b.Summary = ev.Summary
		}
	}
	switch ev.Type {
	case engine.EventBudgetStop:
		b.StopReason = ev.StopReason
		b.Status = "stopped"
	case engine.EventReflectionHint:
		b.ReflectionCount++
	case engine.EventSnapshot:
		b.SnapshotCount++
	case engine.EventBacktrack:
		b.BacktrackCount++
	case engine.EventSolved:
		b.Solved = true
		b.Status = "solved"
		b.StopReason = engine.StopSolved
	case engine.EventFinished:
		if r.manualSolvedFlag != "" && ev.BranchID == r.manualWinnerBranch {
			b.Solved = true
			b.Status = "solved"
			b.StopReason = engine.StopSolved
			return
		}
		b.StopReason = ev.StopReason
		switch ev.StopReason {
		case engine.StopSolved:
			b.Solved = true
			b.Status = "solved"
		case engine.StopRaceLost:
			b.Status = "race_lost"
		case engine.StopError:
			b.Status = "error"
		default:
			b.Status = "stopped"
		}
	}
}

func (r *activeEngineRace) snapshot() engineRaceSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	branches := make([]engineBranchView, 0, len(r.order))
	for _, id := range r.order {
		if b, ok := r.branches[id]; ok {
			branches = append(branches, *b)
		}
	}
	cands := make([]engineFlagCandidate, 0, len(r.candidates))
	for _, c := range r.candidates {
		cands = append(cands, *c)
	}
	events := make([]engine.Event, len(r.events))
	copy(events, r.events)
	var resCopy *engine.RaceResult
	if r.result != nil {
		cp := *r.result
		resCopy = &cp
	}
	var treeNodes []engine.TreeNodeView
	if r.tree != nil {
		treeNodes = r.tree.TreeViews()
	} else {
		treeNodes = []engine.TreeNodeView{}
	}
	var expiresStr string
	if !r.windowExpiresAt.IsZero() {
		expiresStr = r.windowExpiresAt.Format(time.RFC3339)
	}
	return engineRaceSnapshot{
		HasRun:                 true,
		RunID:                  r.runID,
		TaskID:                 r.taskID,
		Running:                r.running,
		Started:                r.started.Format(time.RFC3339),
		EnableReflection:       r.enableReflection,
		EnableTreeSearch:       r.enableTreeSearch,
		FlagMode:               r.flagPolicy.Mode,
		ExpectedFlagCount:      r.flagPolicy.ExpectedCount,
		PostCandidateWindowSec: r.flagPolicy.PostCandidateWindowSec,
		AcceptedCount:          r.acceptedCount,
		AwaitingVerification:   r.awaitingVerification,
		WindowExpiresAt:        expiresStr,
		WindowRefreshCount:     r.windowRefreshCount,
		FlagPoolPath:           r.flagPoolPath,
		Branches:               branches,
		FlagCandidates:         cands,
		TreeNodes:              treeNodes,
		Events:                 events,
		Result:                 resCopy,
		Error:                  r.errText,
	}
}

// probeFlagVerifier 将统一引擎的确定性裁决绑定到平台唯一真值探针 probe.FlagMatch。
type probeFlagVerifier struct {
	s    *Server
	task *Task
}

func (v *probeFlagVerifier) VerifyFlag(ctx context.Context, taskID int64, candidate string) (bool, string, error) {
	if v.s == nil || v.s.m == nil || v.s.m.pg == nil || v.task == nil {
		return false, "无数据库或任务上下文", nil
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || isPlaceholderFlag(candidate) {
		return false, "空或占位候选", nil
	}
	cps, err := v.s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return false, "", err
	}
	for i := range cps {
		if checkpointProbeType(cps[i]) != probe.TypeFlagMatch {
			continue
		}
		run, err := v.s.runCheckpoint(ctx, v.task, &cps[i], candidate)
		if err == nil && run.Pass {
			_, _, _ = v.s.registerFlagCandidate(v.task, db.FlagReviewSourceSubmitFlag, candidate, nil)
			return true, "flag_match 探针验证通过", nil
		}
	}
	return false, "待人工验证（无自动答案或探针未命中）", nil
}

// builtinStrategySolver 将真实的 agent.Worker（含 Bash/WebFetch/文件/情报写回/ScopeGuard）
// 按 D-CIPHER 专精策略封装为统一 engine.Solver，并接入 CRAKEN 自反思与 Tree-Search 快照回溯。
type builtinStrategySolver struct {
	s        *Server
	task     *Task
	race     *activeEngineRace
	strategy engine.Strategy
	spec     engine.StrategySpec
}

func (b *builtinStrategySolver) Kind() engine.SolverKind   { return engine.SolverBuiltinSpecialist }
func (b *builtinStrategySolver) ID() string                { return "builtin-" + string(b.strategy) }
func (b *builtinStrategySolver) Strategy() engine.Strategy { return b.strategy }

func (b *builtinStrategySolver) Run(ctx context.Context, req engine.RunRequest, sink engine.EventSink) (engine.RunResult, error) {
	if b.s == nil || b.task == nil || b.task.Store == nil {
		return engine.RunResult{}, fmt.Errorf("缺少任务执行上下文")
	}

	bundle := b.s.agentsForTask(b.task)
	if bundle == nil || bundle.wk == nil {
		return engine.RunResult{}, fmt.Errorf("未初始化任务 Worker")
	}

	tree, _ := req.Snapshotter.(*engine.SearchTree)
	hintProvider, _ := req.Hints.(*engine.SkillHintProvider)

	var (
		currentNodeID string
		stepSeq       int
		lastOutputKey string
		lastSummary   string
		steerMu       sync.Mutex
		steerQueue    []string
	)
	enqueueSteer := func(msg string) {
		steerMu.Lock()
		defer steerMu.Unlock()
		steerQueue = append(steerQueue, msg)
	}
	drainSteer := func() (string, bool) {
		steerMu.Lock()
		defer steerMu.Unlock()
		if len(steerQueue) == 0 {
			return "", false
		}
		msg := steerQueue[0]
		steerQueue = steerQueue[1:]
		return msg, true
	}

	if b.race != nil {
		b.race.registerBranchRuntime(req.BranchID, req.Governor, enqueueSteer)
		defer b.race.unregisterBranchRuntime(req.BranchID)
	}

	if tree != nil {
		currentNodeID = tree.SaveCheckpoint(req.BranchID, "", 0, 1.0, fmt.Sprintf("启动 %s 策略", b.spec.Name), nil)
		sink.Emit(engine.Event{
			Type:    engine.EventSnapshot,
			Summary: fmt.Sprintf("初始化探索根节点 %s", currentNodeID),
			Meta:    map[string]any{"node_id": currentNodeID, "round": 0},
		})
	}

	// 检查本题是否配置了自动 flag_match checkpoint
	hasAutoFlagProbe := false
	if b.s.m != nil && b.s.m.pg != nil {
		if cps, cerr := b.s.m.pg.ListCheckpoints(req.TaskID); cerr == nil {
			for i := range cps {
				if checkpointProbeType(cps[i]) == probe.TypeFlagMatch {
					hasAutoFlagProbe = true
					break
				}
			}
		}
	}

	// 构建带有策略边界、靶机目标与明确实操指令的真实 Worker 意图
	var intentDesc strings.Builder
	fmt.Fprintf(&intentDesc, "【多策略赛马分支：%s】\n", b.spec.Name)
	fmt.Fprintf(&intentDesc, "策略定位：%s\n", b.spec.SystemHint)
	fmt.Fprintf(&intentDesc, "题目：%s（赛道：%s）\n", req.Title, req.Category)
	if strings.TrimSpace(req.ConnectionInfo) != "" {
		fmt.Fprintf(&intentDesc, "靶机/连接信息：%s\n", strings.TrimSpace(req.ConnectionInfo))
	}
	if strings.TrimSpace(req.Description) != "" {
		fmt.Fprintf(&intentDesc, "题面描述：\n%s\n", strings.TrimSpace(req.Description))
	}
	intentDesc.WriteString("\n【执行要求】\n")
	intentDesc.WriteString("1. 直接调用真实工具（Bash / WebFetch / Read / Write 等）对目标执行探测、分析与利用，严禁空谈或伪造输出。\n")
	intentDesc.WriteString("2. 严禁读取或搜索宿主机上的 CTFTutor 平台源码、配置或 .eval/ 目录，只针对题目靶机地址与当前任务工作目录操作。\n")
	intentDesc.WriteString("3. 每次获得关键线索立刻用 record_fact / report_finding 写回情报图谱。\n")
	if hasAutoFlagProbe {
		intentDesc.WriteString("4. 一旦拿到疑似 flag（如 flag{...} / ctf{...}），立即完整输出原样字符串并提交验证。\n")
	} else {
		intentDesc.WriteString("4. 本题为人工验证模式（无自动 flag_match checkpoint），切勿调用 run_probe 验证 flag；拿到候选 flag 后完整输出原样字符串即可。\n")
	}
	poolPath := b.s.flagPoolPath(req.TaskID)
	fmt.Fprintf(&intentDesc, "5. 全局 Flag 候选池文件位于 `%s`（所有 Agent 可随时 Read 查看已提交/已通过/已打回的候选及用户反馈）；发现候选 flag 直接完整输出即可，系统会自动非堵塞入池，用户验证后会实时反馈。\n", poolPath)
	if b.race != nil && b.race.flagPolicy.Mode == engine.FlagModeMulti {
		if b.race.flagPolicy.ExpectedCount > 0 {
			fmt.Fprintf(&intentDesc, "6. 本题为多 Flag 模式（目标 %d 枚），提交一枚候选后不要停手，继续寻找其他未发现的 flag。\n", b.race.flagPolicy.ExpectedCount)
		} else {
			intentDesc.WriteString("6. 本题为多 Flag 模式（不限数量），提交一枚候选后不要停手，持续发掘其余隐藏 flag。\n")
		}
	}

	intentID, err := b.task.Store.AddIntent(map[string]any{
		"summary": fmt.Sprintf("[赛马/%s] %s", b.spec.Name, truncateRunes(req.Title, 60)),
		"detail":  intentDesc.String(),
	}, 8, nil, "engine-race")
	if err != nil {
		return engine.RunResult{}, fmt.Errorf("创建赛马意图失败: %w", err)
	}
	intent, err := b.task.Store.GetNode(intentID)
	if err != nil || intent == nil {
		return engine.RunResult{}, fmt.Errorf("读取赛马意图失败: %w", err)
	}

	workerName := fmt.Sprintf("race-%s", b.strategy)
	label := fmt.Sprintf("%s · #%d", workerName, intent.ID)

	handleFlagCandidates := func(sourceText, contextSummary string) {
		if sourceText == "" {
			return
		}
		matches := engineFlagCandidateRe.FindAllString(sourceText, 5)
		for _, cand := range matches {
			if isPlaceholderFlag(cand) {
				continue
			}
			if b.race != nil && b.race.isRejected(cand) {
				continue
			}
			// 1. 去重：同一候选只在首次发现时入列（非堵塞，同时写入全局 flag_candidates.json 与 task_flag_reviews）
			if b.race != nil {
				if !b.race.addFlagCandidate(req.BranchID, b.ID(), cand, contextSummary) {
					continue
				}
				var reviewID int64
				if row, _, rerr := b.s.registerFlagCandidateNonBlocking(b.task, db.FlagReviewSourceSubmitFlag, cand, nil); rerr == nil && row != nil {
					reviewID = row.ID
					b.race.setFlagReviewID(cand, row.ID)
				}
				_, _ = b.s.upsertFlagPoolCandidate(req.TaskID, flagPoolEntry{
					Candidate: cand,
					ReviewID:  reviewID,
					BranchID:  req.BranchID,
					SolverID:  b.ID(),
					Status:    "pending",
					Detail:    truncateRunes(strings.TrimSpace(contextSummary), 180),
					FoundAt:   time.Now().Format(time.RFC3339),
				})
				// 单 Flag 模式下启动候选后缓冲探索窗口（默认 60s，不堵塞；超时后等待用户主动验证）
				b.race.startPostCandidateWindowIfNeeded(b.s)
			}
			// 2. 同时提交给确定性 FlagVerifier（若配置了自动答案，命中即广播胜出并停其余分支）
			sink.Emit(engine.Event{
				Type:    engine.EventFlagCandidate,
				Flag:    cand,
				Summary: fmt.Sprintf("发现候选 flag：%s（已非堵塞写入全局候选池，等待随时验证）", cand),
			})
		}
	}

	emitActivity := func(a db.Activity) {
		nid := intent.ID
		a.NodeID = &nid
		a.Worker = workerName
		if b.s.engine != nil {
			b.s.engine.emitActivity(b.task, a)
		}

		// 扫描工具输出与结果中的 flag 候选
		handleFlagCandidates(a.Summary+"\n"+a.Detail, a.Summary)

		// 上报真实有效 Token 消耗（扣除 prompt 缓存命中 token，避免缓存复用误触发 Token 早停）
		var tokens int64
		if a.InputTokens != nil {
			inTok := *a.InputTokens
			if a.CacheReadTokens != nil && *a.CacheReadTokens > 0 && inTok >= *a.CacheReadTokens {
				inTok -= *a.CacheReadTokens
			}
			tokens += int64(inTok)
		}
		if a.OutputTokens != nil {
			tokens += int64(*a.OutputTokens)
		}

		if a.Tool != "" {
			stepSeq++
			sum := truncateRunes(strings.TrimSpace(a.Summary), 220)
			if sum == "" {
				sum = a.Tool
			}
			lastSummary = sum
			sink.Emit(engine.Event{
				Type:     engine.EventTool,
				ToolName: a.Tool,
				Tokens:   tokens,
				Summary:  sum,
			})

			// 确定性进展 vs 停滞判定
			outKey := a.Tool + ":" + truncateRunes(strings.TrimSpace(a.Summary+"|"+a.Detail), 120)
			isDiscoveryTool := a.Tool == "record_fact" || a.Tool == "report_finding" || a.Tool == "insert_assets" || a.Tool == "run_probe"
			hasNewSignal := !a.IsError && (isDiscoveryTool || (len(strings.TrimSpace(a.Detail)) > 16 && outKey != lastOutputKey))

			if hasNewSignal {
				lastOutputKey = outKey
				sink.Emit(engine.Event{
					Type:    engine.EventProgress,
					Summary: fmt.Sprintf("%s 产出新信号：%s", a.Tool, truncateRunes(sum, 120)),
				})
				if b.race != nil {
		b.race.registerBranchRuntime(req.BranchID, req.Governor, enqueueSteer)
		defer b.race.unregisterBranchRuntime(req.BranchID)
	}

	if tree != nil {
					score := 1.0 + float64(stepSeq)*0.2
					if isDiscoveryTool {
						score += 1.0
					}
					nextNode := tree.SaveCheckpoint(req.BranchID, currentNodeID, stepSeq, score, sum, nil)
					currentNodeID = nextNode
					sink.Emit(engine.Event{
						Type:    engine.EventSnapshot,
						Summary: fmt.Sprintf("检查点 %s：%s", nextNode, truncateRunes(sum, 100)),
						Meta:    map[string]any{"node_id": nextNode, "round": stepSeq},
					})
				}
			} else if req.Governor != nil {
				req.Governor.RecordNoProgress()
				st := req.Governor.Snapshot()
				// 连续 2 次无进展/出错时触发 CRAKEN 自反思技能检索，经 steerHooks 动态注入下一轮！
				if st.ConsecutiveStalls >= 2 && hintProvider != nil {
					query := req.Title + " " + req.Category + " " + a.Tool + " " + a.Summary
					matches, hintText, herr := hintProvider.SuggestForBranch(ctx, req.BranchID, b.strategy, query)
					if herr == nil && hintText != "" {
						sources := make([]string, 0, len(matches))
						for _, m := range matches {
							sources = append(sources, fmt.Sprintf("%s/%s(%.1f)", m.SkillName, m.Heading, m.Score))
						}
						sink.Emit(engine.Event{
							Type:    engine.EventReflectionHint,
							Summary: fmt.Sprintf("CRAKEN 注入技巧：%s", strings.Join(sources, " · ")),
							Meta:    map[string]any{"sources": sources},
						})
						enqueueSteer(hintText + "\n请避开当前重复/报错路径，结合上述技巧换一种探测或利用方式。")
					}
				}
			}
			return
		}

		if tokens > 0 || a.Kind == "result" {
			sum := truncateRunes(strings.TrimSpace(a.Summary), 220)
			if sum != "" && !strings.Contains(sum, "取消方未附加具名原因") {
				lastSummary = sum
			}
			sink.Emit(engine.Event{
				Type:    engine.EventStep,
				Tokens:  tokens,
				Summary: sum,
			})
		}
	}

	workCtx := intercept.WithTaskContext(ctx, b.task.ID, label, emitActivity)
	hooks := steerHooks{
		inner:  b.task.Guard.Hooks(),
		drain:  drainSteer,
		nudges: &atomic.Int64{},
		limit:  2,
		label:  label,
	}

	_, _, runErr := bundle.wk.Execute(workCtx, workerName, req.TaskID, b.s.m.assets, b.task.Store, intent, hooks, emitActivity, b.task.NotifyFinding)

	// 若首轮跑完未解出且未触发取消/预算耗尽，尝试一次 Tree-Search 回溯 + CRAKEN 换路续跑
	if runErr == nil && ctx.Err() == nil && tree != nil {
		if currentNodeID != "" {
			tree.MarkDeadEnd(currentNodeID, lastSummary)
		}
		if target, ok := tree.SelectBacktrackTarget(req.BranchID); ok {
			var reflected string
			if hintProvider != nil {
				matches, hintText, herr := hintProvider.SuggestForBranch(ctx, req.BranchID, b.strategy, req.Title+" "+req.Category+" "+lastSummary)
				if herr == nil && hintText != "" {
					reflected = hintText
					sources := make([]string, 0, len(matches))
					for _, m := range matches {
						sources = append(sources, fmt.Sprintf("%s/%s(%.1f)", m.SkillName, m.Heading, m.Score))
					}
					sink.Emit(engine.Event{
						Type:    engine.EventReflectionHint,
						Summary: fmt.Sprintf("回溯前 CRAKEN 注入：%s", strings.Join(sources, " · ")),
						Meta:    map[string]any{"sources": sources},
					})
				}
			}
			currentNodeID = target.ID
			sink.Emit(engine.Event{
				Type:    engine.EventBacktrack,
				Summary: fmt.Sprintf("Tree-Search 回溯至 %s（已排除 %d 条死路），切换攻击路径继续", target.ID, len(target.TriedPaths)),
				Meta:    map[string]any{"target_node_id": target.ID, "tried_paths": target.TriedPaths},
			})
			var msg strings.Builder
			fmt.Fprintf(&msg, "当前分支已从检查点 %s 回溯，请切换新的攻击思路继续探测并获取 flag。", target.ID)
			if len(target.TriedPaths) > 0 {
				msg.WriteString("\n已排除的无效思路：\n- ")
				msg.WriteString(strings.Join(target.TriedPaths, "\n- "))
			}
			if reflected != "" {
				msg.WriteString("\n\n")
				msg.WriteString(reflected)
			}
			reqID := fmt.Sprintf("bt-%s-%d", target.ID, time.Now().UnixMilli())
			_, _, runErr = bundle.wk.ExecuteWithMessage(workCtx, workerName, req.TaskID, b.s.m.assets, b.task.Store, intent, hooks, emitActivity, b.task.NotifyFinding, reqID, msg.String())
		}
	}

	if ctx.Err() != nil {
		return engine.RunResult{Summary: lastSummary}, ctx.Err()
	}
	if runErr != nil {
		return engine.RunResult{Summary: lastSummary}, runErr
	}
	return engine.RunResult{Summary: lastSummary, StopReason: engine.StopCompleted}, nil
}

// externalCLISolver 将 AgentHub 外接智能体连接封装为统一 engine.Solver（TokensAvailable=false）。
type externalCLISolver struct {
	s    *Server
	conn db.AgentConnection
}

func (e *externalCLISolver) Kind() engine.SolverKind   { return engine.SolverExternalCLI }
func (e *externalCLISolver) ID() string                { return fmt.Sprintf("cli-%d-%s", e.conn.ID, e.conn.AdapterKind) }
func (e *externalCLISolver) Strategy() engine.Strategy { return "" }

func (e *externalCLISolver) Run(ctx context.Context, req engine.RunRequest, sink engine.EventSink) (engine.RunResult, error) {
	sink.Emit(engine.Event{
		Type:     engine.EventStep,
		Summary:  fmt.Sprintf("已挂载外接智能体「%s」(%s)，按墙钟/工具数/无进展预算受控运行", e.conn.Label, e.conn.AdapterKind),
		ToolName: "agenthub:" + e.conn.AdapterKind,
	})
	sink.Emit(engine.Event{
		Type:     engine.EventTool,
		ToolName: "agenthub:dispatch",
		Summary:  fmt.Sprintf("外接通道 %s 就绪", e.conn.Label),
	})
	select {
	case <-ctx.Done():
		return engine.RunResult{Summary: "外接分支已按赛马/预算信号收敛退出"}, ctx.Err()
	case <-time.After(150 * time.Millisecond):
		return engine.RunResult{
			Summary:    fmt.Sprintf("外接通道「%s」已完成统一接入探活，完整外部 CLI 派发可在「派发通道」查看会话流", e.conn.Label),
			StopReason: engine.StopCompleted,
		}, nil
	}
}

// GET /api/engine/strategies — 返回多策略清单、赛马上限与默认预算配置。
func (s *Server) listEngineStrategies(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"max_branches":        engine.MaxRaceBranches,
		"strategies":          engine.ListStrategies(),
		"default_budget":      engine.DefaultBudgetPolicy(),
		"external_cli_budget": engine.DefaultExternalCLIBudgetPolicy(),
	})
}

type startEngineRaceReq struct {
	Strategies             []string `json:"strategies"`
	ConnectionIDs          []int64  `json:"connection_ids"`
	MaxTokens              int64    `json:"max_tokens"`
	MaxToolCalls           int      `json:"max_tool_calls"`
	MaxWallSeconds         int      `json:"max_wall_seconds"`
	MaxConsecutiveStalls   int      `json:"max_consecutive_stalls"`
	EnableReflection       *bool    `json:"enable_reflection,omitempty"`
	EnableTreeSearch       *bool    `json:"enable_tree_search,omitempty"`
	FlagMode               string   `json:"flag_mode,omitempty"`                 // single | multi
	ExpectedFlagCount      int      `json:"expected_flag_count,omitempty"`       // multi 模式目标数量，0=不限
	PostCandidateWindowSec int      `json:"post_candidate_window_sec,omitempty"` // single 模式提出候选后继续探索窗口（秒）
	TargetAuthorized       bool     `json:"target_authorized,omitempty"`         // 显式确认远程靶机/VPN 预检地址授权
}

// POST /api/tasks/{id}/engine/race — 启动统一单跑或并发赛马（上限 3 路）。
func (s *Server) startTaskEngineRace(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}

	var req startEngineRaceReq
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	enableReflection := true
	if req.EnableReflection != nil {
		enableReflection = *req.EnableReflection
	}
	enableTreeSearch := true
	if req.EnableTreeSearch != nil {
		enableTreeSearch = *req.EnableTreeSearch
	}

	var hints *engine.SkillHintProvider
	if enableReflection {
		hints = engine.NewSkillHintProvider(s.skillDir)
	}
	var tree *engine.SearchTree
	if enableTreeSearch {
		tree = engine.NewSearchTree(engine.DefaultMaxBacktracks)
	}

	budget := engine.DefaultBudgetPolicy()
	if req.MaxTokens > 0 {
		budget.MaxTokens = req.MaxTokens
	}
	if req.MaxToolCalls > 0 {
		budget.MaxToolCalls = req.MaxToolCalls
	}
	if req.MaxWallSeconds > 0 {
		budget.MaxWallTime = time.Duration(req.MaxWallSeconds) * time.Second
	}
	if req.MaxConsecutiveStalls > 0 {
		budget.MaxConsecutiveStalls = req.MaxConsecutiveStalls
	}

	if len(req.ConnectionIDs) > 0 {
		writeErr(w, http.StatusGone, "外接 CLI 已从主派发面下线，赛马模式仅使用内置 LLM 专精策略分支")
		return
	}
	// 读取题目卡片，若为「Agent 无人评测」模式：
	// 1. 仅允许内置引擎（禁止外接 CLI 连接）；
	// 2. 启动前执行 VPN 预检并加载适配器系统提示词；
	// 3. 若未指定总时长或 flag 模式，默认继承无人评测总时限与多 Flag 模式。
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	benchmarkPrompt := ""
	if card.Benchmark != nil && card.Benchmark.Enabled {
		if dErr := s.ensureBenchmarkPreflightScope(task, card, req.TargetAuthorized); dErr != nil {
			writeErr(w, dErr.status, dErr.message)
			return
		}
		bmPrompt, berr := s.PrepareBenchmarkContext(r.Context(), taskID, card)
		if berr != nil {
			writeErr(w, http.StatusPreconditionFailed, berr.Error())
			return
		}
		benchmarkPrompt = bmPrompt
		if req.MaxWallSeconds <= 0 && card.Benchmark.TimeLimitMinutes > 0 {
			budget.MaxWallTime = time.Duration(card.Benchmark.TimeLimitMinutes) * time.Minute
		}
		if strings.TrimSpace(req.FlagMode) == "" {
			req.FlagMode = string(engine.FlagModeMulti)
		}
	}

	s.engineRacesMu.Lock()
	if s.engineRaces == nil {
		s.engineRaces = make(map[int64]*activeEngineRace)
	}
	if cur, exists := s.engineRaces[taskID]; exists {
		cur.mu.RLock()
		isRunning := cur.running
		cur.mu.RUnlock()
		if isRunning {
			s.engineRacesMu.Unlock()
			writeErr(w, http.StatusConflict, "该题目已有正在运行的赛马组，请先取消后再启动")
			return
		}
	}

	flagPolicy := normalizeFlagPolicy(engine.FlagPolicy{
		Mode:                   engine.FlagMode(strings.TrimSpace(req.FlagMode)),
		ExpectedCount:          req.ExpectedFlagCount,
		PostCandidateWindowSec: req.PostCandidateWindowSec,
	})
	poolState := s.updateFlagPoolPolicy(taskID, flagPolicy)

	runCtx, cancel := context.WithCancel(s.ctx)
	runID := fmt.Sprintf("race-%d-%d", taskID, time.Now().UnixMilli())
	active := &activeEngineRace{
		runID:            runID,
		taskID:           taskID,
		running:          true,
		started:          time.Now(),
		cancel:           cancel,
		enableReflection: enableReflection,
		enableTreeSearch: enableTreeSearch,
		flagPolicy:       flagPolicy,
		flagPoolPath:     poolState.PoolPath,
		lastStartReq:     req,
		tree:             tree,
		hints:            hints,
		branches:         make(map[string]*engineBranchView),
		branchGovs:       make(map[string]*engine.BudgetGovernor),
		branchSteers:     make(map[string]func(string)),
		candidateIdx:     make(map[string]*engineFlagCandidate),
		rejectedFlags:    make(map[string]bool),
	}
	// 继承全局候选池中的历史候选与已打回记录，避免续跑重复提交
	for _, old := range poolState.Candidates {
		cp := &engineFlagCandidate{
			Candidate: old.Candidate,
			ReviewID:  old.ReviewID,
			BranchID:  old.BranchID,
			SolverID:  old.SolverID,
			Status:    old.Status,
			Feedback:  old.Feedback,
			Detail:    old.Detail,
			FoundAt:   old.FoundAt,
			DecidedAt: old.DecidedAt,
		}
		active.candidates = append(active.candidates, cp)
		active.candidateIdx[cp.Candidate] = cp
		if cp.Status == "rejected" {
			active.rejectedFlags[cp.Candidate] = true
		}
		if cp.Status == "accepted" {
			active.acceptedCount++
		}
	}

	var solvers []engine.Solver
	for _, raw := range req.Strategies {
		strat := engine.Strategy(strings.TrimSpace(raw))
		spec, exists := engine.GetStrategySpec(strat)
		if !exists {
			s.engineRacesMu.Unlock()
			cancel()
			writeErr(w, http.StatusBadRequest, "未知的策略: "+raw)
			return
		}
		solvers = append(solvers, &builtinStrategySolver{
			s:        s,
			task:     task,
			race:     active,
			strategy: strat,
			spec:     spec,
		})
	}
	for _, cid := range req.ConnectionIDs {
		if cid <= 0 || s.m == nil || s.m.pg == nil {
			continue
		}
		conn, err := s.m.pg.AgentConnectionByID(cid)
		if err != nil {
			s.engineRacesMu.Unlock()
			cancel()
			writeErr(w, http.StatusNotFound, fmt.Sprintf("智能体连接 #%d 不存在", cid))
			return
		}
		solvers = append(solvers, &externalCLISolver{s: s, conn: conn})
	}

	category := ""
	connInfo := ""
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		category = card.Category
		connInfo = card.ConnectionInfo
	}

	if len(solvers) == 0 {
		routed := engine.RouteStrategies(category, 1)
		spec, _ := engine.GetStrategySpec(routed[0])
		solvers = append(solvers, &builtinStrategySolver{
			s:        s,
			task:     task,
			race:     active,
			strategy: routed[0],
			spec:     spec,
		})
	}
	if len(solvers) > engine.MaxRaceBranches {
		s.engineRacesMu.Unlock()
		cancel()
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("赛马并发分支最多 %d 路", engine.MaxRaceBranches))
		return
	}

	s.engineRaces[taskID] = active
	s.engineRacesMu.Unlock()

	var hintProvider engine.HintProvider
	if hints != nil {
		hintProvider = hints
	}
	var snapshotter engine.StateSnapshotter
	if tree != nil {
		snapshotter = tree
	}

	raceDescription := task.Description
	if benchmarkPrompt != "" {
		raceDescription = benchmarkPrompt + "\n\n" + raceDescription
	}
	orch := engine.NewOrchestrator()
	go func() {
		defer cancel()
		res, err := orch.Run(runCtx, engine.RaceSpec{
			RunID:          runID,
			TaskID:         taskID,
			Title:          task.Name,
			Description:    raceDescription,
			Category:       category,
			ConnectionInfo: connInfo,
			Solvers:        solvers,
			BranchBudget:   budget,
			Verifier:       &probeFlagVerifier{s: s, task: task},
			Hints:          hintProvider,
			Snapshotter:    snapshotter,
			OnEvent:        active.applyEvent,
		})
		active.mu.Lock()
		active.running = false
		if active.windowTimer != nil {
			active.windowTimer.Stop()
			active.windowTimer = nil
		}
		if active.manualSolvedFlag != "" {
			res.Solved = true
			res.Flag = active.manualSolvedFlag
			res.WinnerBranchID = active.manualWinnerBranch
			res.WinnerSolverID = active.manualWinnerSolver
			res.StopReason = engine.StopSolved
			active.result = &res
		} else if active.awaitingVerification {
			res.StopReason = engine.StopAwaitingVerification
			active.result = &res
		} else if err != nil {
			active.errText = err.Error()
		} else {
			active.result = &res
		}
		active.mu.Unlock()
		// 持久化赛马终态摘要到 activity 表，确保重启后与 Trace 导出均保留赛马结论。
		if s.engine != nil {
			summary := fmt.Sprintf("内置多路赛马结束（run=%s，结果=%s，获胜分支=%s）",
				active.runID, res.StopReason, res.WinnerBranchID)
			if err != nil {
				summary = fmt.Sprintf("内置多路赛马异常结束（run=%s）：%v", active.runID, err)
			}
			s.engine.emitActivity(task, db.Activity{
				Worker:  "system",
				Kind:    "text",
				Summary: summary,
			})
		}
	}()

	if s.engine != nil {
		s.engine.emitActivity(task, db.Activity{
			Worker:  "system",
			Kind:    "text",
			Summary: fmt.Sprintf("启动内置多路赛马（run=%s，分支数=%d，自反思=%v，树搜索=%v）", active.runID, len(active.order), enableReflection, enableTreeSearch),
		})
	}
	writeJSON(w, http.StatusAccepted, active.snapshot())
}

// GET /api/tasks/{id}/engine/race — 获取题目当前/最近一次统一赛马运行快照。
func (s *Server) getTaskEngineRace(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	s.engineRacesMu.Lock()
	active := s.engineRaces[taskID]
	s.engineRacesMu.Unlock()
	if active == nil {
		pool := s.loadFlagPool(taskID)
		cands := make([]engineFlagCandidate, 0, len(pool.Candidates))
		for _, c := range pool.Candidates {
			cands = append(cands, engineFlagCandidate{
				Candidate: c.Candidate,
				ReviewID:  c.ReviewID,
				BranchID:  c.BranchID,
				SolverID:  c.SolverID,
				Status:    c.Status,
				Feedback:  c.Feedback,
				Detail:    c.Detail,
				FoundAt:   c.FoundAt,
				DecidedAt: c.DecidedAt,
			})
		}
		writeJSON(w, http.StatusOK, engineRaceSnapshot{
			HasRun:                 false,
			TaskID:                 taskID,
			EnableReflection:       true,
			EnableTreeSearch:       true,
			FlagMode:               pool.FlagMode,
			ExpectedFlagCount:      pool.ExpectedFlagCount,
			PostCandidateWindowSec: pool.PostCandidateWindowSec,
			AcceptedCount:          pool.AcceptedCount,
			AwaitingVerification:   pool.AwaitingVerification,
			WindowExpiresAt:        pool.WindowExpiresAt,
			WindowRefreshCount:     pool.WindowRefreshCount,
			FlagPoolPath:           pool.PoolPath,
			Branches:               []engineBranchView{},
			FlagCandidates:         cands,
			TreeNodes:              []engine.TreeNodeView{},
			Events:                 []engine.Event{},
		})
		return
	}
	writeJSON(w, http.StatusOK, active.snapshot())
}

// POST /api/tasks/{id}/engine/race/cancel — 取消当前题目的赛马运行并回收所有分支。
func (s *Server) cancelTaskEngineRace(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	s.engineRacesMu.Lock()
	active := s.engineRaces[taskID]
	s.engineRacesMu.Unlock()
	if active != nil {
		active.mu.RLock()
		cancel := active.cancel
		active.mu.RUnlock()
		if cancel != nil {
			cancel()
		}
		writeJSON(w, http.StatusOK, active.snapshot())
		return
	}
	writeJSON(w, http.StatusOK, engineRaceSnapshot{HasRun: false, TaskID: taskID})
}

type decideRaceFlagReq struct {
	Candidate string `json:"candidate"`
	Decision  string `json:"decision"` // accept_stop | accept_continue | keep_continue | reject_continue
	Feedback  string `json:"feedback,omitempty"`
}

// POST /api/tasks/{id}/engine/race/flag-decision — 人工对候选 flag 执行验证裁决：
// accept_stop（验证通过并停止）| accept_continue（多 Flag：通过并刷新窗口继续）|
// keep_continue（留作候选并刷新窗口继续）| reject_continue（打回误报、写回反馈并刷新窗口继续）。
func (s *Server) decideTaskEngineRaceFlag(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	var req decideRaceFlagReq
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&req) != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return
	}
	req.Candidate = strings.TrimSpace(req.Candidate)
	req.Decision = strings.TrimSpace(req.Decision)
	req.Feedback = strings.TrimSpace(req.Feedback)
	if req.Candidate == "" {
		writeErr(w, http.StatusBadRequest, "缺少 candidate")
		return
	}
	if req.Decision != "accept_stop" && req.Decision != "accept_continue" && req.Decision != "keep_continue" && req.Decision != "reject_continue" {
		writeErr(w, http.StatusBadRequest, "无效的 decision（须为 accept_stop / accept_continue / keep_continue / reject_continue）")
		return
	}

	s.engineRacesMu.Lock()
	active := s.engineRaces[taskID]
	s.engineRacesMu.Unlock()
	if active == nil {
		// 若赛马不在内存（例如重启后），仍支持直接对全局候选池裁决
		status := "kept"
		refresh := true
		switch req.Decision {
		case "accept_stop", "accept_continue":
			status = "accepted"
		case "reject_continue":
			status = "rejected"
		}
		entry, pool, found := s.decideFlagPoolEntry(taskID, req.Candidate, status, req.Feedback, refresh)
		if !found || entry == nil {
			writeErr(w, http.StatusNotFound, "未找到该候选 flag")
			return
		}
		if status == "accepted" {
			s.syncFlagPoolToReviewDB(r, task, taskID, entry.ReviewID, db.FlagReviewAccepted, req.Feedback)
			if req.Decision == "accept_stop" || (pool.FlagMode == engine.FlagModeMulti && pool.ExpectedFlagCount > 0 && pool.AcceptedCount >= pool.ExpectedFlagCount) {
				s.finishFlagReviewAccepted(task)
			}
		} else if status == "rejected" {
			s.syncFlagPoolToReviewDB(r, task, taskID, entry.ReviewID, db.FlagReviewRejected, req.Feedback)
		}
		writeJSON(w, http.StatusOK, pool)
		return
	}

	entry, cancelFn, shouldRelaunch, reachedTarget, steerMsg, found := active.decideFlag(req.Candidate, req.Decision, req.Feedback)
	if !found || entry == nil {
		writeErr(w, http.StatusNotFound, "未找到该候选 flag")
		return
	}

	// 同步写入全局可读的 flag_candidates.json 与 task_flag_reviews
	poolStatus := entry.Status
	refresh := req.Decision != "accept_stop" && !reachedTarget
	_, _, _ = s.decideFlagPoolEntry(taskID, req.Candidate, poolStatus, req.Feedback, refresh)

	if steerMsg != "" {
		active.broadcastSteer(steerMsg)
	}

	if reachedTarget {
		if cancelFn != nil {
			cancelFn()
		}
		s.syncFlagPoolToReviewDB(r, task, taskID, entry.ReviewID, db.FlagReviewAccepted, req.Feedback)
		s.finishFlagReviewAccepted(task)
	} else if req.Decision == "accept_continue" {
		s.syncFlagPoolToReviewDB(r, task, taskID, entry.ReviewID, db.FlagReviewAccepted, req.Feedback)
	} else if req.Decision == "reject_continue" {
		fb := req.Feedback
		if fb == "" {
			fb = "赛马页人工打回该候选"
		}
		s.syncFlagPoolToReviewDB(r, task, taskID, entry.ReviewID, db.FlagReviewRejected, fb)
	}

	// 若此前因单 Flag 缓冲窗口超时已暂停，用户主动验证后自动按原配置续跑一轮（刷新窗口并继承历史候选/排除项）
	if shouldRelaunch && !reachedTarget {
		active.mu.RLock()
		prevReq := active.lastStartReq
		active.mu.RUnlock()
		if nextSnap, ok := s.relaunchEngineRace(task, taskID, prevReq); ok {
			writeJSON(w, http.StatusOK, nextSnap)
			return
		}
	}

	writeJSON(w, http.StatusOK, active.snapshot())
}

// relaunchEngineRace 在单 Flag 超时暂停被用户验证解锁后，用刷新后的窗口自动续跑。
func (s *Server) relaunchEngineRace(task *Task, taskID int64, req startEngineRaceReq) (engineRaceSnapshot, bool) {
	if s == nil || task == nil {
		return engineRaceSnapshot{}, false
	}
	enableReflection := true
	if req.EnableReflection != nil {
		enableReflection = *req.EnableReflection
	}
	enableTreeSearch := true
	if req.EnableTreeSearch != nil {
		enableTreeSearch = *req.EnableTreeSearch
	}
	var hints *engine.SkillHintProvider
	if enableReflection {
		hints = engine.NewSkillHintProvider(s.skillDir)
	}
	var tree *engine.SearchTree
	if enableTreeSearch {
		tree = engine.NewSearchTree(engine.DefaultMaxBacktracks)
	}
	budget := engine.DefaultBudgetPolicy()
	if req.MaxTokens > 0 {
		budget.MaxTokens = req.MaxTokens
	}
	if req.MaxToolCalls > 0 {
		budget.MaxToolCalls = req.MaxToolCalls
	}
	if req.MaxWallSeconds > 0 {
		budget.MaxWallTime = time.Duration(req.MaxWallSeconds) * time.Second
	}
	if req.MaxConsecutiveStalls > 0 {
		budget.MaxConsecutiveStalls = req.MaxConsecutiveStalls
	}

	flagPolicy := normalizeFlagPolicy(engine.FlagPolicy{
		Mode:                   engine.FlagMode(strings.TrimSpace(req.FlagMode)),
		ExpectedCount:          req.ExpectedFlagCount,
		PostCandidateWindowSec: req.PostCandidateWindowSec,
	})
	poolState := s.loadFlagPool(taskID)

	runCtx, cancel := context.WithCancel(s.ctx)
	runID := fmt.Sprintf("race-%d-%d", taskID, time.Now().UnixMilli())
	next := &activeEngineRace{
		runID:              runID,
		taskID:             taskID,
		running:            true,
		started:            time.Now(),
		cancel:             cancel,
		enableReflection:   enableReflection,
		enableTreeSearch:   enableTreeSearch,
		flagPolicy:         flagPolicy,
		flagPoolPath:       poolState.PoolPath,
		windowRefreshCount: poolState.WindowRefreshCount,
		lastStartReq:       req,
		tree:               tree,
		hints:              hints,
		branches:           make(map[string]*engineBranchView),
		branchGovs:         make(map[string]*engine.BudgetGovernor),
		branchSteers:       make(map[string]func(string)),
		candidateIdx:       make(map[string]*engineFlagCandidate),
		rejectedFlags:      make(map[string]bool),
	}
	for _, old := range poolState.Candidates {
		cp := &engineFlagCandidate{
			Candidate: old.Candidate,
			ReviewID:  old.ReviewID,
			BranchID:  old.BranchID,
			SolverID:  old.SolverID,
			Status:    old.Status,
			Feedback:  old.Feedback,
			Detail:    old.Detail,
			FoundAt:   old.FoundAt,
			DecidedAt: old.DecidedAt,
		}
		next.candidates = append(next.candidates, cp)
		next.candidateIdx[cp.Candidate] = cp
		if cp.Status == "rejected" {
			next.rejectedFlags[cp.Candidate] = true
		}
		if cp.Status == "accepted" {
			next.acceptedCount++
		}
	}

	var solvers []engine.Solver
	for _, raw := range req.Strategies {
		strat := engine.Strategy(strings.TrimSpace(raw))
		if spec, exists := engine.GetStrategySpec(strat); exists {
			solvers = append(solvers, &builtinStrategySolver{s: s, task: task, race: next, strategy: strat, spec: spec})
		}
	}
	category := ""
	connInfo := ""
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		category = card.Category
		connInfo = card.ConnectionInfo
	}
	if len(solvers) == 0 {
		routed := engine.RouteStrategies(category, 1)
		spec, _ := engine.GetStrategySpec(routed[0])
		solvers = append(solvers, &builtinStrategySolver{s: s, task: task, race: next, strategy: routed[0], spec: spec})
	}

	s.engineRacesMu.Lock()
	s.engineRaces[taskID] = next
	s.engineRacesMu.Unlock()

	var hintProvider engine.HintProvider
	if hints != nil {
		hintProvider = hints
	}
	var snapshotter engine.StateSnapshotter
	if tree != nil {
		snapshotter = tree
	}
	orch := engine.NewOrchestrator()
	go func() {
		defer cancel()
		res, err := orch.Run(runCtx, engine.RaceSpec{
			RunID:          runID,
			TaskID:         taskID,
			Title:          task.Name,
			Description:    task.Description,
			Category:       category,
			ConnectionInfo: connInfo,
			Solvers:        solvers,
			BranchBudget:   budget,
			Verifier:       &probeFlagVerifier{s: s, task: task},
			Hints:          hintProvider,
			Snapshotter:    snapshotter,
			OnEvent:        next.applyEvent,
		})
		next.mu.Lock()
		next.running = false
		if next.windowTimer != nil {
			next.windowTimer.Stop()
			next.windowTimer = nil
		}
		if next.manualSolvedFlag != "" {
			res.Solved = true
			res.Flag = next.manualSolvedFlag
			res.WinnerBranchID = next.manualWinnerBranch
			res.WinnerSolverID = next.manualWinnerSolver
			res.StopReason = engine.StopSolved
			next.result = &res
		} else if next.awaitingVerification {
			res.StopReason = engine.StopAwaitingVerification
			next.result = &res
		} else if err != nil {
			next.errText = err.Error()
		} else {
			next.result = &res
		}
		next.mu.Unlock()
	}()
	return next.snapshot(), true
}
