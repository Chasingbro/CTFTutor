package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// 通用 CTF Flag 候选正则：兼容 flag/bctf/HTB/SEKAI/gctf/hkcert22/dasctf/nssctf 等任意比赛前缀。
var fusedFlagCandidateRe = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9_-]{1,20}\{[^}\s"'<>]{3,160}\}`)

var nonFlagPrefixSet = map[string]bool{
	"func": true, "struct": true, "interface": true, "map": true, "class": true,
	"style": true, "script": true, "return": true, "else": true, "try": true,
	"catch": true, "switch": true, "case": true, "default": true, "enum": true,
	"type": true, "import": true, "export": true, "const": true, "var": true,
	"function": true, "while": true, "for": true, "if": true, "rgba": true,
	"rgb": true, "hsl": true, "url": true, "calc": true, "media": true,
	"keyframes": true, "font": true, "json": true, "data": true, "body": true,
	"head": true, "html": true, "div": true, "span": true, "main": true,
}

func isFusedPlaceholderFlag(cand string) bool {
	lower := strings.ToLower(strings.TrimSpace(cand))
	idx := strings.IndexByte(lower, '{')
	end := strings.LastIndexByte(lower, '}')
	if idx < 0 || end <= idx+1 {
		return true
	}
	prefix := strings.TrimSpace(lower[:idx])
	if nonFlagPrefixSet[prefix] {
		return true
	}
	inner := strings.TrimSpace(lower[idx+1 : end])
	switch inner {
	case "...", "xxx", "xxxx", "example", "test", "your_flag", "your_flag_here", "here", "flag", "placeholder", "todo", "redacted", "dummy", "unique_code", "id", "name", "token":
		return true
	}
	if strings.Contains(inner, "...") || strings.Contains(inner, "{{") || strings.Contains(inner, "}}") {
		return true
	}
	return false
}

func newRaceGroupID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "rg-" + hex.EncodeToString(b[:])
}

// raceCoordinatorMu serializes state transitions on RaceGroups (candidate flag
// updates, scout->fork transitions, early-stop sibling cancellation).
var raceCoordinatorMu sync.Mutex

// resolveBranchLLMProvider builds a dedicated llm.Provider when a race branch
// specifies an optional llm_profile_id override.
func (s *Server) resolveBranchLLMProvider(profileID int64) (llm.Provider, string) {
	if profileID <= 0 {
		return nil, ""
	}
	cfg, ok := s.loadProfileConfig(profileID)
	if !ok {
		return nil, ""
	}
	prov, err := cfg.NewProvider()
	if err != nil {
		log.Printf("[race] branch llm_profile_id=%d init failed: %v", profileID, err)
		return nil, ""
	}
	return prov, cfg.Model
}

type launchRaceBranchInput struct {
	Strategy     string `json:"strategy"`
	LLMProfileID int64  `json:"llm_profile_id,omitempty"`
	PromptHint   string `json:"prompt_hint,omitempty"`
	TurnBudget   int    `json:"turn_budget,omitempty"`
}

type launchRaceGroupReq struct {
	Title                  string                  `json:"title,omitempty"`
	ChallengeKey           string                  `json:"challenge_key,omitempty"`
	ScoutFirst             bool                    `json:"scout_first,omitempty"`
	Branches               []launchRaceBranchInput `json:"branches,omitempty"`
	FlagMode               string                  `json:"flag_mode,omitempty"`
	ExpectedFlagCount      int                     `json:"expected_flag_count,omitempty"`
	PostCandidateWindowSec int                     `json:"post_candidate_window_sec,omitempty"`
}

// launchFusedRaceGroup creates a persisted RaceGroup on the unified Engine:
// - If ScoutFirst=true: launches one L1 scout_recon intent; when it finishes,
//   onRaceIntentFinish automatically forks the planned heterogeneous branches.
// - If ScoutFirst=false: immediately launches 1~3 heterogeneous branch intents.
func (s *Server) launchFusedRaceGroup(t *Task, taskID int64, req launchRaceGroupReq) (*db.RaceGroup, []int64, error) {
	if s.m == nil || s.m.pg == nil || t == nil || t.Store == nil {
		return nil, nil, fmt.Errorf("engine store unavailable")
	}
	chalKey := strings.TrimSpace(req.ChallengeKey)
	if chalKey == "" {
		chalKey = fmt.Sprintf("task:%d", taskID)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		if row, err := s.m.pg.GetTask(taskID); err == nil && row != nil {
			title = strings.TrimSpace(row.Name)
		}
	}
	if title == "" {
		title = fmt.Sprintf("任务 #%d", taskID)
	}

	branches := req.Branches
	if len(branches) == 0 {
		branches = []launchRaceBranchInput{
			{Strategy: "hypothesis_first"},
			{Strategy: "deep_analysis"},
		}
	}
	if len(branches) > 3 {
		branches = branches[:3]
	}

	gid := newRaceGroupID()
	specs := make([]db.RaceBranchSpec, 0, len(branches))
	for i, br := range branches {
		strat := agent.NormalizeStrategy(br.Strategy)
		specs = append(specs, db.RaceBranchSpec{
			BranchID:     fmt.Sprintf("b%d-%s", i+1, strat),
			Strategy:     strat,
			LLMProfileID: br.LLMProfileID,
			PromptHint:   strings.TrimSpace(br.PromptHint),
			Source:       "initial",
		})
	}

	flagMode := strings.TrimSpace(req.FlagMode)
	if flagMode != "multi" {
		flagMode = "single"
	}
	expectedFlags := req.ExpectedFlagCount
	if expectedFlags <= 0 {
		expectedFlags = 1
	}
	windowSec := req.PostCandidateWindowSec
	if windowSec <= 0 {
		windowSec = 45
	}

	rg := &db.RaceGroup{
		ID:                     gid,
		TaskID:                 taskID,
		ChallengeKey:           chalKey,
		Title:                  title,
		Status:                 "running",
		FlagMode:               flagMode,
		ExpectedFlagCount:      expectedFlags,
		PostCandidateWindowSec: windowSec,
		FlagCandidates:         []db.RaceFlagCandidate{},
		BranchSpecs:            specs,
	}
	if req.ScoutFirst {
		rg.Status = "scouting"
	}

	if err := s.m.pg.CreateRaceGroup(rg); err != nil {
		return nil, nil, err
	}

	var createdIDs []int64
	if req.ScoutFirst {
		scoutID, err := s.spawnRaceBranchIntent(t, rg, db.RaceBranchSpec{
			BranchID:   "scout",
			Strategy:   "scout_recon",
			PromptHint: "先对本目标做 L1 快速摸底（端口/服务指纹/路由/附件/WAF），将已证实线索写入 record_fact 后立即结束，供后续多路赛马分支共享。",
			Source:     "scout",
		}, 8)
		if err != nil {
			return nil, nil, err
		}
		rg.ScoutIntentID = scoutID
		_ = s.m.pg.UpdateRaceGroup(rg)
		createdIDs = append(createdIDs, scoutID)
	} else {
		for i := range rg.BranchSpecs {
			budget := 24
			if i < len(branches) && branches[i].TurnBudget > 0 {
				budget = branches[i].TurnBudget
			}
			iid, err := s.spawnRaceBranchIntent(t, rg, rg.BranchSpecs[i], budget)
			if err != nil {
				return nil, nil, err
			}
			rg.BranchSpecs[i].IntentID = iid
			createdIDs = append(createdIDs, iid)
		}
		_ = s.m.pg.UpdateRaceGroup(rg)
	}

	// Ensure task is running and Engine loops are alive.
	_ = s.m.SetTaskStatus(t.ID, "running")
	s.engine.Resume(t)
	s.engine.Run(s.ctx, t)
	t.Notify()
	return rg, createdIDs, nil
}

func (s *Server) spawnRaceBranchIntent(t *Task, rg *db.RaceGroup, spec db.RaceBranchSpec, turnBudget int) (int64, error) {
	if turnBudget <= 0 {
		turnBudget = 24
	}
	desc, goal, _ := t.Store.Root()
	summary := fmt.Sprintf("[%s] 攻克 %s", strategyDisplayLabel(spec.Strategy), rg.Title)
	if spec.PromptHint != "" {
		summary += " · " + preview(spec.PromptHint, 80)
	}
	direction := fmt.Sprintf(
		"目标：%s\n题目描述：%s\n赛道分支：%s（策略：%s）\n请结合本题目已证实线索与死路，围绕本分支策略推进解题并获取有效 Flag；关键发现与排除方向务必用 record_fact 写回黑板。",
		strings.TrimSpace(goal), preview(strings.TrimSpace(desc), 400), spec.BranchID, spec.Strategy,
	)
	if spec.PromptHint != "" {
		direction += "\n\n【定向指引】\n" + spec.PromptHint
	}
	payload := map[string]any{
		"summary":       summary,
		"direction":     direction,
		"challenge_key": rg.ChallengeKey,
		"race_group_id": rg.ID,
		"branch_id":     spec.BranchID,
		"strategy":      spec.Strategy,
		"turn_budget":   turnBudget,
		"turn_used":     0,
	}
	if spec.LLMProfileID > 0 {
		payload["llm_profile_id"] = spec.LLMProfileID
	}
	var parents []int64
	if rg.ScoutIntentID > 0 && spec.Strategy != "scout_recon" {
		parents = []int64{rg.ScoutIntentID}
	}
	return t.Store.AddIntentWithLineage(payload, 90, nil, parents, "race")
}

func strategyDisplayLabel(key string) string {
	for _, st := range agent.ListWorkerStrategies() {
		if st.Key == key {
			return st.Label
		}
	}
	if key == "" {
		return "默认"
	}
	return key
}

// onRaceIntentFinish handles two automated transitions on the unified Engine:
// 1. L1 scout_recon finished -> fork the planned racing branches sharing L1 facts.
// 2. A single-branch RaceGroup exhausted -> if a free worker slot exists, auto-fork
//    a 2nd heterogeneous branch (deep_analysis / waf_protocol) without starving other challenges.
func (s *Server) onRaceIntentFinish(t *Task, intent *db.Node, state string, wrote agent.WriteCounts) {
	if s.m == nil || s.m.pg == nil || t == nil || intent == nil {
		return
	}
	s.recordBenchmarkZeroYield(t, intent, state, wrote)
	meta := intent.RaceMeta()
	if meta.RaceGroupID == "" {
		return
	}

	raceCoordinatorMu.Lock()
	defer raceCoordinatorMu.Unlock()

	rg, err := s.m.pg.GetRaceGroup(meta.RaceGroupID)
	if err != nil || rg == nil {
		return
	}
	if rg.Status == "solved" || rg.Status == "cancelled" {
		return
	}

	// Case 1: L1 Scout finished -> fork all planned branches now.
	if rg.ScoutIntentID == intent.ID && rg.Status == "scouting" {
		rg.Status = "running"
		for i := range rg.BranchSpecs {
			if rg.BranchSpecs[i].IntentID > 0 {
				continue
			}
			iid, spawnErr := s.spawnRaceBranchIntent(t, rg, rg.BranchSpecs[i], 24)
			if spawnErr == nil {
				rg.BranchSpecs[i].IntentID = iid
			}
		}
		_ = s.m.pg.UpdateRaceGroup(rg)
		t.Notify()
		log.Printf("[race] group=%s L1 scout #%d finished (%s) -> forked %d branches", rg.ID, intent.ID, state, len(rg.BranchSpecs))
		return
	}

	// Case 2: Stall auto-escalation when a single-branch race exhausts and worker slots are free.
	if state == "exhausted" && len(rg.BranchSpecs) == 1 {
		nextStrat := "deep_analysis"
		if rg.BranchSpecs[0].Strategy == "deep_analysis" {
			nextStrat = "waf_protocol"
		}
		spec := db.RaceBranchSpec{
			BranchID:   fmt.Sprintf("b%d-%s", len(rg.BranchSpecs)+1, nextStrat),
			Strategy:   nextStrat,
			PromptHint: fmt.Sprintf("上一路分支(%s)已耗尽预算，请避开黑板中已证伪死路，切换至「%s」视角攻克。", rg.BranchSpecs[0].Strategy, strategyDisplayLabel(nextStrat)),
			Source:     "auto_escalate",
		}
		if iid, spawnErr := s.spawnRaceBranchIntent(t, rg, spec, 26); spawnErr == nil {
			spec.IntentID = iid
			rg.BranchSpecs = append(rg.BranchSpecs, spec)
			_ = s.m.pg.UpdateRaceGroup(rg)
			t.Notify()
			log.Printf("[race] group=%s auto-escalated after #%d exhausted -> spawned #%d (%s)", rg.ID, intent.ID, iid, nextStrat)
		}
	}
}

// onRaceCandidateFlag is invoked by Engine whenever a worker emits a non-placeholder
// flag candidate (or verified submit/probe hit).
// - verified=true: immediately marks winner & cancels all sibling branches in the RaceGroup!
// - verified=false: records pending candidate & opens observation window for human decision.
func (s *Server) onRaceCandidateFlag(t *Task, intent *db.Node, flag string, verified bool, detail string) {
	if s.m == nil || s.m.pg == nil || t == nil || intent == nil {
		return
	}
	flag = strings.TrimSpace(flag)
	if flag == "" || isFusedPlaceholderFlag(flag) {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	meta := intent.RaceMeta()
	if verified && taskID > 0 {
		solverTag := meta.BranchID
		if solverTag == "" {
			solverTag = fmt.Sprintf("intent#%d", intent.ID)
		}
		s.recordVerifiedBenchmarkFlag(taskID, solverTag, flag, detail)
	}
	if meta.RaceGroupID == "" {
		return
	}

	raceCoordinatorMu.Lock()
	defer raceCoordinatorMu.Unlock()

	rg, err := s.m.pg.GetRaceGroup(meta.RaceGroupID)
	if err != nil || rg == nil || rg.Status == "solved" || rg.Status == "cancelled" {
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	foundIdx := -1
	for i := range rg.FlagCandidates {
		if strings.EqualFold(rg.FlagCandidates[i].Candidate, flag) {
			foundIdx = i
			break
		}
	}
	if foundIdx >= 0 {
		if rg.FlagCandidates[foundIdx].Status == "rejected" {
			return
		}
		if verified && !rg.FlagCandidates[foundIdx].Verified {
			rg.FlagCandidates[foundIdx].Verified = true
			rg.FlagCandidates[foundIdx].Status = "accepted"
			rg.FlagCandidates[foundIdx].DecidedAt = nowStr
		} else {
			return
		}
	} else {
		st := "pending"
		decidedAt := ""
		if verified {
			st = "accepted"
			decidedAt = nowStr
		}
		rg.FlagCandidates = append(rg.FlagCandidates, db.RaceFlagCandidate{
			Candidate: flag,
			IntentID:  intent.ID,
			BranchID:  meta.BranchID,
			Strategy:  meta.Strategy,
			Status:    st,
			Verified:  verified,
			Detail:    detail,
			FoundAt:   nowStr,
			DecidedAt: decidedAt,
		})
	}

	if verified {
		s.finalizeRaceWinnerLocked(t, rg, intent.ID, flag)
	} else {
		rg.Status = "awaiting_decision"
		exp := time.Now().Add(time.Duration(rg.PostCandidateWindowSec) * time.Second)
		rg.WindowExpiresAt = &exp
		_ = s.m.pg.UpdateRaceGroup(rg)
	}
}

func (s *Server) finalizeRaceWinnerLocked(t *Task, rg *db.RaceGroup, winnerIntentID int64, flag string) {
	rg.Status = "solved"
	rg.WinnerIntentID = winnerIntentID
	rg.WinnerFlag = flag
	rg.WindowExpiresAt = nil
	_ = s.m.pg.UpdateRaceGroup(rg)

	if t != nil && t.Store != nil {
		if winnerIntentID > 0 {
			_ = t.Store.UpdateIntentProgress(winnerIntentID, map[string]any{"race_outcome": "winner"})
		}
		if intents, err := t.Store.ListIntentsByRaceGroup(rg.ID); err == nil {
			for _, in := range intents {
				if in.ID == winnerIntentID {
					continue
				}
				if in.State == "running" || in.State == "open" || in.State == "paused" {
					_ = t.Store.UpdateIntentProgress(in.ID, map[string]any{"race_outcome": "race_lost"})
					if in.State == "running" {
						_ = s.engine.KillWork(in.ID)
					} else {
						_ = t.Store.SetIntentState(in.ID, "stopped")
					}
				}
			}
		}
	}
	log.Printf("[race] group=%s SOLVED by intent #%d (flag=%s) -> cancelled sibling branches", rg.ID, winnerIntentID, preview(flag, 32))
}

// ---------- HTTP API Endpoints ----------

// GET /api/engine/strategies — 返回内置融合赛马策略模板列表。
func (s *Server) listEngineStrategies(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"strategies": agent.ListWorkerStrategies(),
	})
}

// GET /api/tasks/{id}/race-groups
func (s *Server) listTaskRaceGroups(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	groups, err := s.m.pg.ListRaceGroups(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if groups == nil {
		groups = []*db.RaceGroup{}
	}
	// Enrich with live intent progress per group.
	type branchLive struct {
		IntentID        int64  `json:"intent_id"`
		BranchID        string `json:"branch_id"`
		Strategy        string `json:"strategy"`
		StrategyLabel   string `json:"strategy_label"`
		LLMProfileID    int64  `json:"llm_profile_id,omitempty"`
		State           string `json:"state"`
		TurnUsed        int    `json:"turn_used"`
		TurnBudget      int    `json:"turn_budget"`
		ReflectionCount int    `json:"reflection_count"`
		LatestAction    string `json:"latest_action,omitempty"`
		RaceOutcome     string `json:"race_outcome,omitempty"`
	}
	type groupView struct {
		*db.RaceGroup
		LiveBranches []branchLive `json:"live_branches"`
	}
	views := make([]groupView, 0, len(groups))
	for _, g := range groups {
		intents, _ := t.Store.ListIntentsByRaceGroup(g.ID)
		live := make([]branchLive, 0, len(intents))
		for _, in := range intents {
			m := in.RaceMeta()
			live = append(live, branchLive{
				IntentID:        in.ID,
				BranchID:        m.BranchID,
				Strategy:        m.Strategy,
				StrategyLabel:   strategyDisplayLabel(m.Strategy),
				LLMProfileID:    m.LLMProfileID,
				State:           in.State,
				TurnUsed:        m.TurnUsed,
				TurnBudget:      m.TurnBudget,
				ReflectionCount: m.ReflectionCount,
				LatestAction:    m.LatestAction,
				RaceOutcome:     m.RaceOutcome,
			})
		}
		views = append(views, groupView{RaceGroup: g, LiveBranches: live})
	}
	writeJSON(w, 200, map[string]any{
		"groups":     views,
		"strategies": agent.ListWorkerStrategies(),
	})
}

// POST /api/tasks/{id}/intents/{iid}/steer — 4-layer human intervention (Level 2: live branch steer).
func (s *Server) steerTaskIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, 400, "invalid intent id")
		return
	}
	var req struct {
		Message        string `json:"message"`
		BroadcastGroup bool   `json:"broadcast_group"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		writeErr(w, 400, "message is required")
		return
	}
	formatted := "【人工实时指令】" + msg

	var targets []int64
	if req.BroadcastGroup {
		if node, err := t.Store.GetNode(iid); err == nil && node != nil {
			if gid := node.RaceMeta().RaceGroupID; gid != "" {
				if peers, err := t.Store.ListIntentsByRaceGroup(gid); err == nil {
					for _, p := range peers {
						if p.State == "running" {
							targets = append(targets, p.ID)
						}
					}
				}
			}
		}
	}
	if len(targets) == 0 {
		targets = []int64{iid}
	}

	steered := make([]int64, 0, len(targets))
	for _, tid := range targets {
		if err := s.engine.SteerWork(tid, formatted); err == nil {
			steered = append(steered, tid)
			nid := tid
			s.engine.emitActivity(t, db.Activity{
				NodeID:  &nid,
				Worker:  "human",
				Kind:    "text",
				Summary: formatted,
			})
		}
	}
	if len(steered) == 0 {
		writeErr(w, 409, "目标 Worker 当前未在运行中，无法实时插话（可先恢复运行或在情报图注入人工线索）")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "steered_intent_ids": steered})
}

// POST /api/tasks/{id}/race-groups/{gid}/fork — 4-layer human intervention (Level 3: append human branch).
func (s *Server) forkRaceGroupBranch(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	gid := strings.TrimSpace(r.PathValue("gid"))
	var req struct {
		Strategy     string `json:"strategy"`
		LLMProfileID int64  `json:"llm_profile_id,omitempty"`
		PromptHint   string `json:"prompt_hint"`
		TurnBudget   int    `json:"turn_budget,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}

	raceCoordinatorMu.Lock()
	defer raceCoordinatorMu.Unlock()

	rg, err := s.m.pg.GetRaceGroup(gid)
	if err != nil || rg == nil || rg.TaskID != taskID {
		writeErr(w, 404, "race group not found")
		return
	}
	strat := agent.NormalizeStrategy(req.Strategy)
	spec := db.RaceBranchSpec{
		BranchID:     fmt.Sprintf("b%d-%s", len(rg.BranchSpecs)+1, strat),
		Strategy:     strat,
		LLMProfileID: req.LLMProfileID,
		PromptHint:   strings.TrimSpace(req.PromptHint),
		Source:       "human_fork",
	}
	iid, err := s.spawnRaceBranchIntent(t, rg, spec, req.TurnBudget)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	spec.IntentID = iid
	rg.BranchSpecs = append(rg.BranchSpecs, spec)
	if rg.Status == "exhausted" || rg.Status == "cancelled" {
		rg.Status = "running"
	}
	_ = s.m.pg.UpdateRaceGroup(rg)
	_ = s.m.SetTaskStatus(t.ID, "running")
	s.engine.Resume(t)
	s.engine.Run(s.ctx, t)
	t.Notify()

	writeJSON(w, 200, map[string]any{
		"ok":        true,
		"intent_id": iid,
		"branch":    spec,
		"group":     rg,
	})
}

// POST /api/tasks/{id}/race-groups/{gid}/flag-decision — Level 4: candidate flag arbitration.
func (s *Server) decideRaceGroupFlag(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	gid := strings.TrimSpace(r.PathValue("gid"))
	var req struct {
		Candidate string `json:"candidate"`
		Decision  string `json:"decision"` // accept_stop | accept_continue | reject_continue
		Feedback  string `json:"feedback,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	cand := strings.TrimSpace(req.Candidate)
	if cand == "" {
		writeErr(w, 400, "candidate is required")
		return
	}

	raceCoordinatorMu.Lock()
	defer raceCoordinatorMu.Unlock()

	rg, err := s.m.pg.GetRaceGroup(gid)
	if err != nil || rg == nil || rg.TaskID != taskID {
		writeErr(w, 404, "race group not found")
		return
	}
	idx := -1
	for i := range rg.FlagCandidates {
		if strings.EqualFold(rg.FlagCandidates[i].Candidate, cand) {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeErr(w, 404, "candidate not found")
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	targetIntentID := rg.FlagCandidates[idx].IntentID
	switch req.Decision {
	case "accept_stop":
		rg.FlagCandidates[idx].Status = "accepted"
		rg.FlagCandidates[idx].Verified = true
		rg.FlagCandidates[idx].DecidedAt = nowStr
		rg.FlagCandidates[idx].Feedback = strings.TrimSpace(req.Feedback)
		s.finalizeRaceWinnerLocked(t, rg, targetIntentID, cand)
	case "accept_continue":
		rg.FlagCandidates[idx].Status = "accepted"
		rg.FlagCandidates[idx].Verified = true
		rg.FlagCandidates[idx].DecidedAt = nowStr
		rg.FlagCandidates[idx].Feedback = strings.TrimSpace(req.Feedback)
		accepted := 0
		for _, c := range rg.FlagCandidates {
			if c.Status == "accepted" {
				accepted++
			}
		}
		if accepted >= rg.ExpectedFlagCount {
			s.finalizeRaceWinnerLocked(t, rg, targetIntentID, cand)
		} else {
			rg.Status = "running"
			rg.WindowExpiresAt = nil
			_ = s.m.pg.UpdateRaceGroup(rg)
		}
	case "reject_continue":
		rg.FlagCandidates[idx].Status = "rejected"
		rg.FlagCandidates[idx].DecidedAt = nowStr
		rg.FlagCandidates[idx].Feedback = strings.TrimSpace(req.Feedback)
		rg.Status = "running"
		rg.WindowExpiresAt = nil
		_ = s.m.pg.UpdateRaceGroup(rg)
		if targetIntentID > 0 {
			fb := strings.TrimSpace(req.Feedback)
			if fb == "" {
				fb = "人工判定该候选为假 Flag / 占位符，请避开此值继续寻找真实 Flag。"
			}
			_ = s.engine.SteerWork(targetIntentID, fmt.Sprintf("【人工驳回候选 Flag】%s 被驳回：%s", cand, fb))
		}
	default:
		writeErr(w, 400, "decision must be accept_stop|accept_continue|reject_continue")
		return
	}

	writeJSON(w, 200, map[string]any{"ok": true, "group": rg})
}
