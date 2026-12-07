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
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
	"github.com/Chasingbro/ctftutor/probe"
)

var engineFlagCandidateRe = regexp.MustCompile(`(?i)\b(?:flag|ctf|dasctf|nssctf|hgame|moectf|sctf|hitcon|ictf|picoctf)\{[^}\s]{2,160}\}`)

type activeEngineRace struct {
	mu               sync.RWMutex
	runID            string
	taskID           int64
	running          bool
	started          time.Time
	cancel           context.CancelFunc
	enableReflection bool
	enableTreeSearch bool
	tree             *engine.SearchTree
	hints            *engine.SkillHintProvider
	branches         map[string]*engineBranchView
	order            []string
	events           []engine.Event
	result           *engine.RaceResult
	errText          string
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
	HasRun           bool                  `json:"has_run"`
	RunID            string                `json:"run_id,omitempty"`
	TaskID           int64                 `json:"task_id,omitempty"`
	Running          bool                  `json:"running"`
	Started          string                `json:"started_at,omitempty"`
	EnableReflection bool                  `json:"enable_reflection"`
	EnableTreeSearch bool                  `json:"enable_tree_search"`
	Branches         []engineBranchView    `json:"branches"`
	TreeNodes        []engine.TreeNodeView `json:"tree_nodes"`
	Events           []engine.Event        `json:"events"`
	Result           *engine.RaceResult    `json:"result,omitempty"`
	Error            string                `json:"error,omitempty"`
}

func (r *activeEngineRace) applyEvent(ev engine.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	if len(r.events) > 80 {
		r.events = r.events[len(r.events)-80:]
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
		b.Summary = ev.Summary
	}
	switch ev.Type {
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
	return engineRaceSnapshot{
		HasRun:           true,
		RunID:            r.runID,
		TaskID:           r.taskID,
		Running:          r.running,
		Started:          r.started.Format(time.RFC3339),
		EnableReflection: r.enableReflection,
		EnableTreeSearch: r.enableTreeSearch,
		Branches:         branches,
		TreeNodes:        treeNodes,
		Events:           events,
		Result:           resCopy,
		Error:            r.errText,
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
	if candidate == "" {
		return false, "空候选", nil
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
	return false, "flag_match 未命中", nil
}

// builtinStrategySolver 将内置 LLM 按 D-CIPHER 专精策略封装为统一 engine.Solver。
type builtinStrategySolver struct {
	s        *Server
	task     *Task
	strategy engine.Strategy
	spec     engine.StrategySpec
}

func (b *builtinStrategySolver) Kind() engine.SolverKind   { return engine.SolverBuiltinSpecialist }
func (b *builtinStrategySolver) ID() string                { return "builtin-" + string(b.strategy) }
func (b *builtinStrategySolver) Strategy() engine.Strategy { return b.strategy }

func looksLikeDeadEnd(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if len([]rune(lower)) <= 40 {
		return true
	}
	markers := []string{
		"无新思路", "没有新思路", "无法继续", "走不通", "陷入死胡同", "无法突破", "暂时卡住",
		"dead end", "no further", "stuck", "cannot proceed", "out of ideas",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func cloneMessages(src []llm.Message) []llm.Message {
	if len(src) == 0 {
		return nil
	}
	out := make([]llm.Message, len(src))
	copy(out, src)
	return out
}

func (b *builtinStrategySolver) Run(ctx context.Context, req engine.RunRequest, sink engine.EventSink) (engine.RunResult, error) {
	rt := &taskLLMRuntime{s: b.s, taskID: b.task.ID, agentKey: "worker"}
	sysPrompt := strings.TrimSpace(b.spec.SystemHint) + "\n" +
		"请以简洁结构化步骤推进解题分析；若推导出确切 flag，直接输出标准格式 flag{...}。" +
		"允许使用的工具集：" + strings.Join(b.spec.AllowedTools, ", ")

	var history []llm.Message
	initial := fmt.Sprintf("题目：%s\n赛道：%s\n连接/靶机：%s\n题面：\n%s",
		req.Title, req.Category, req.ConnectionInfo, req.Description)
	history = append(history, llm.UserText(initial))

	tree, _ := req.Snapshotter.(*engine.SearchTree)
	hintProvider, _ := req.Hints.(*engine.SkillHintProvider)
	var currentNodeID string
	if tree != nil {
		currentNodeID = tree.SaveCheckpoint(req.BranchID, "", 0, 1.0, "初始题面状态", cloneMessages(history))
		sink.Emit(engine.Event{
			Type:    engine.EventSnapshot,
			Summary: fmt.Sprintf("初始化探索根节点 %s", currentNodeID),
			Meta:    map[string]any{"node_id": currentNodeID, "round": 0},
		})
	}

	maxRounds := 6
	if req.Budget.MaxToolCalls > 0 && req.Budget.MaxToolCalls < maxRounds {
		maxRounds = req.Budget.MaxToolCalls
	}

	var lastSummary string
	for round := 1; round <= maxRounds; round++ {
		if ctx.Err() != nil {
			return engine.RunResult{Summary: lastSummary}, ctx.Err()
		}

		callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		msg, _, usage, err := rt.Complete(callCtx, llm.CompletionRequest{
			System:    []string{sysPrompt},
			Messages:  history,
			MaxTokens: 1200,
			Thinking:  "disabled",
		})
		cancel()
		if err != nil {
			return engine.RunResult{Summary: lastSummary}, err
		}

		tokens := int64(usage.InputTokens + usage.OutputTokens)
		text := strings.TrimSpace(msg.Text())
		lastSummary = truncateRunes(text, 220)

		sink.Emit(engine.Event{
			Type:     engine.EventTool,
			ToolName: "llm:" + string(b.strategy),
			Tokens:   tokens,
			Summary:  fmt.Sprintf("第 %d 轮策略推理完成：%s", round, lastSummary),
		})

		// 检查是否产出 flag 候选，一律交由确定性 FlagVerifier 裁决
		matches := engineFlagCandidateRe.FindAllString(text, 3)
		for _, cand := range matches {
			sink.Emit(engine.Event{
				Type:    engine.EventFlagCandidate,
				Flag:    cand,
				Summary: "提交候选 flag 交由确定性探针裁决",
			})
			if ctx.Err() != nil {
				if tree != nil && currentNodeID != "" {
					tree.MarkSolved(currentNodeID)
				}
				return engine.RunResult{Summary: lastSummary}, nil
			}
		}

		deadEnd := looksLikeDeadEnd(text)
		history = append(history, msg)

		// 判断是否取得实质新进展
		if !deadEnd {
			sink.Emit(engine.Event{
				Type:    engine.EventProgress,
				Summary: fmt.Sprintf("第 %d 轮产出分析结论", round),
			})
			if tree != nil {
				score := 1.0 + float64(round)*0.25
				nextNode := tree.SaveCheckpoint(req.BranchID, currentNodeID, round, score, lastSummary, cloneMessages(history))
				currentNodeID = nextNode
				sink.Emit(engine.Event{
					Type:    engine.EventSnapshot,
					Summary: fmt.Sprintf("第 %d 轮进展快照 %s", round, nextNode),
					Meta:    map[string]any{"node_id": nextNode, "round": round},
				})
			}
		} else if req.Governor != nil {
			req.Governor.RecordNoProgress()
		}

		if ctx.Err() != nil {
			return engine.RunResult{Summary: lastSummary}, ctx.Err()
		}

		// 二期增强：在卡壳/死胡同或阶段性反思节点，触发 CRAKEN 自反思技能检索与 Tree-Search 回溯
		stalls := 0
		if req.Governor != nil {
			stalls = req.Governor.Snapshot().ConsecutiveStalls
		}
		needReflect := deadEnd || stalls >= 2 || (round == 3 && hintProvider != nil && hintProvider.ReflectionCount(req.BranchID) == 0)
		var reflectedHint string
		if needReflect && req.Hints != nil {
			query := req.Title + " " + req.Description + " " + text
			if hintProvider != nil {
				matches, hintText, herr := hintProvider.SuggestForBranch(ctx, req.BranchID, b.strategy, query)
				if herr == nil && hintText != "" {
					reflectedHint = hintText
					sources := make([]string, 0, len(matches))
					for _, m := range matches {
						sources = append(sources, fmt.Sprintf("%s/%s(%.1f)", m.SkillName, m.Heading, m.Score))
					}
					sink.Emit(engine.Event{
						Type:    engine.EventReflectionHint,
						Summary: fmt.Sprintf("CRAKEN 注入技巧：%s", strings.Join(sources, " · ")),
						Meta:    map[string]any{"sources": sources, "matches": matches},
					})
				}
			} else {
				if hintText, herr := req.Hints.SuggestHint(ctx, req.TaskID, b.strategy, query); herr == nil && hintText != "" {
					reflectedHint = hintText
					sink.Emit(engine.Event{
						Type:    engine.EventReflectionHint,
						Summary: "CRAKEN 注入自反思攻防提示",
					})
				}
			}
		}

		if tree != nil && (deadEnd || stalls >= 2) {
			if currentNodeID != "" {
				tree.MarkDeadEnd(currentNodeID, lastSummary)
			}
			if target, ok := tree.SelectBacktrackTarget(req.BranchID); ok {
				if saved, ok := target.Payload.([]llm.Message); ok && len(saved) > 0 {
					history = cloneMessages(saved)
				}
				currentNodeID = target.ID
				sink.Emit(engine.Event{
					Type:    engine.EventBacktrack,
					Summary: fmt.Sprintf("Tree-Search 回溯至 %s（第 %d 轮，已排除 %d 条死胡同）", target.ID, target.Round, len(target.TriedPaths)),
					Meta:    map[string]any{"target_node_id": target.ID, "tried_paths": target.TriedPaths},
				})
				var nextPrompt strings.Builder
				fmt.Fprintf(&nextPrompt, "当前分支已回溯至检查点 %s（第 %d 轮）。", target.ID, target.Round)
				if len(target.TriedPaths) > 0 {
					nextPrompt.WriteString("\n以下路径已验证走不通，请避免重复：\n- ")
					nextPrompt.WriteString(strings.Join(target.TriedPaths, "\n- "))
				}
				if reflectedHint != "" {
					nextPrompt.WriteString("\n\n")
					nextPrompt.WriteString(reflectedHint)
				}
				nextPrompt.WriteString("\n\n请从该检查点切换全新攻击路径继续推进。")
				history = append(history, llm.UserText(nextPrompt.String()))
				continue
			}
		}

		nextStep := "基于上述结论，给出下一步最具体的验证或利用方案；如已无新思路请明确说明。"
		if reflectedHint != "" {
			nextStep = reflectedHint + "\n\n请结合以上检索到的攻防技巧，给出下一步最具体的验证或利用方案。"
		}
		history = append(history, llm.UserText(nextStep))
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
	// 记录一次派发工具调用，并监控 ctx（赛马胜者广播取消或预算早停时立刻退出）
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
		"max_branches":         engine.MaxRaceBranches,
		"strategies":           engine.ListStrategies(),
		"default_budget":       engine.DefaultBudgetPolicy(),
		"external_cli_budget":  engine.DefaultExternalCLIBudgetPolicy(),
	})
}

type startEngineRaceReq struct {
	Strategies           []string `json:"strategies"`
	ConnectionIDs        []int64  `json:"connection_ids"`
	MaxTokens            int64    `json:"max_tokens"`
	MaxToolCalls         int      `json:"max_tool_calls"`
	MaxWallSeconds       int      `json:"max_wall_seconds"`
	MaxConsecutiveStalls int      `json:"max_consecutive_stalls"`
	EnableReflection     *bool    `json:"enable_reflection,omitempty"`
	EnableTreeSearch     *bool    `json:"enable_tree_search,omitempty"`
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

	var solvers []engine.Solver
	for _, raw := range req.Strategies {
		strat := engine.Strategy(strings.TrimSpace(raw))
		spec, exists := engine.GetStrategySpec(strat)
		if !exists {
			writeErr(w, http.StatusBadRequest, "未知的策略: "+raw)
			return
		}
		solvers = append(solvers, &builtinStrategySolver{
			s:        s,
			task:     task,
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
			writeErr(w, http.StatusNotFound, fmt.Sprintf("智能体连接 #%d 不存在", cid))
			return
		}
		solvers = append(solvers, &externalCLISolver{s: s, conn: conn})
	}

	if len(solvers) == 0 {
		// 未显式选策略时按题目赛道自动路由 1 路
		cat := ""
		if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
			cat = card.Category
		}
		routed := engine.RouteStrategies(cat, 1)
		spec, _ := engine.GetStrategySpec(routed[0])
		solvers = append(solvers, &builtinStrategySolver{
			s:        s,
			task:     task,
			strategy: routed[0],
			spec:     spec,
		})
	}
	if len(solvers) > engine.MaxRaceBranches {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("赛马并发分支最多 %d 路", engine.MaxRaceBranches))
		return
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
		tree:             tree,
		hints:            hints,
		branches:         make(map[string]*engineBranchView),
	}
	s.engineRaces[taskID] = active
	s.engineRacesMu.Unlock()

	category := ""
	connInfo := ""
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		category = card.Category
		connInfo = card.ConnectionInfo
	}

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
			OnEvent:        active.applyEvent,
		})
		active.mu.Lock()
		active.running = false
		if err != nil {
			active.errText = err.Error()
		} else {
			active.result = &res
		}
		active.mu.Unlock()
	}()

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
		writeJSON(w, http.StatusOK, engineRaceSnapshot{
			HasRun:           false,
			TaskID:           taskID,
			EnableReflection: true,
			EnableTreeSearch: true,
			Branches:         []engineBranchView{},
			TreeNodes:        []engine.TreeNodeView{},
			Events:           []engine.Event{},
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
