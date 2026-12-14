package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// verifiedBenchmarkFlags tracks platform-verified flags per task/intent in memory
// (backed by persisted flagPool on disk) so report_finding can accept deterministic
// platform-verified flags without relaxing the LLM self-certification prohibition.
var (
	verifiedFlagMu    sync.RWMutex
	verifiedFlagTasks = map[int64]map[string]bool{} // taskID -> flag -> true
)

func markTaskPlatformFlagVerified(taskID int64, flag string) {
	flag = strings.TrimSpace(flag)
	if taskID <= 0 || flag == "" {
		return
	}
	verifiedFlagMu.Lock()
	defer verifiedFlagMu.Unlock()
	if verifiedFlagTasks[taskID] == nil {
		verifiedFlagTasks[taskID] = map[string]bool{}
	}
	verifiedFlagTasks[taskID][flag] = true
}

func hasTaskPlatformFlagVerified(taskID int64) bool {
	verifiedFlagMu.RLock()
	defer verifiedFlagMu.RUnlock()
	return len(verifiedFlagTasks[taskID]) > 0
}

// recordVerifiedBenchmarkFlag persists a platform-verified flag (submit correct=true)
// into the task's flagPool so /benchmark/status flag counts always match solved challenges.
func (s *Server) recordVerifiedBenchmarkFlag(taskID int64, solverID, flag, detail string) {
	flag = strings.TrimSpace(flag)
	if taskID <= 0 || flag == "" || isFusedPlaceholderFlag(flag) {
		return
	}
	markTaskPlatformFlagVerified(taskID, flag)
	if s.dataDir == "" {
		return
	}
	s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
		Candidate: flag,
		SolverID:  solverID,
		Status:    "accepted",
		Detail:    detail,
		FoundAt:   nowRFC3339(),
	})
	_, _, _ = s.decideFlagPoolEntry(taskID, flag, "accepted", detail, false)
	// P0-1：同步已验证 Flag 数量到 task_challenge_state，驱动 Milestone Bonus、热容器保活与前端战果展示。
	if s.m != nil && s.m.pg != nil {
		rawCode := strings.SplitN(strings.TrimSpace(solverID), "#", 2)[0]
		ck := db.NormalizeChallengeKey(rawCode, detail)
		if ck != "" {
			solvedCnt := 1
			if fp := s.loadFlagPool(taskID); fp != nil {
				uniq := map[string]struct{}{}
				for _, c := range fp.Candidates {
					if c.Status != "accepted" {
						continue
					}
					cCode := strings.SplitN(strings.TrimSpace(c.SolverID), "#", 2)[0]
					if db.NormalizeChallengeKey(cCode, c.Detail) == ck {
						uniq[strings.TrimSpace(c.Candidate)] = struct{}{}
					}
				}
				if len(uniq) > solvedCnt {
					solvedCnt = len(uniq)
				}
			}
			_ = s.m.pg.RecordChallengeMetric(taskID, ck, db.ChallengeMetrics{}, nil, &solvedCnt, nil)
		}
	}
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// buildTaskStrategyPrompt renders the active TaskStrategyConfig (attitude, per-difficulty
// concurrency, Scout slots, network isolation) for Planner & Worker prompts.
func buildTaskStrategyPrompt(cfg db.TaskStrategyConfig, isBenchmark bool) string {
	var sb strings.Builder
	sb.WriteString("\n\n【当前任务调度与网络策略（可盘中动态调整）】\n")
	switch cfg.AttitudeStrategy {
	case "hard_first":
		sb.WriteString("- 做题态度倾向：**冲刺高分（先难后易）** — 优先调度 Hard / 高分值题目并尽早启动 L1 Scout + 多路并攻，确保难题获得充足时间窗口。\n")
	case "score_ratio":
		sb.WriteString("- 做题态度倾向：**性价比优先（单位耗时得分最高）** — 综合题目分值、类型与预估耗时，优先抢占高分易破题，避免在低分硬骨头上空转。\n")
	case "balanced":
		sb.WriteString("- 做题态度倾向：**混排均衡** — 保持约 2 道 Easy/Medium 稳步拿分 + 1 道 Hard 持续攻坚的并发组合，避免所有槽位同时卡死在难题。\n")
	case "custom":
		sb.WriteString("- 做题态度倾向：**自定义意图优先** — 严格优先按下方【用户自定义派题意图】派发题目；若无法理解意图或与题单无匹配，则自动回退默认「稳分保底（先易后难）」策略。\n")
	default:
		sb.WriteString("- 做题态度倾向：**稳分保底（先易后难）** — 优先快速清空 Easy 与常规 Medium 题稳定累积分数，再集中兵力攻克 Hard 题。\n")
	}
	if dir := strings.TrimSpace(cfg.CustomDirective); dir != "" {
		fmt.Fprintf(&sb, "- **【用户自定义派题意图（最高优先级）】**：%s\n", dir)
		sb.WriteString("  - 执行规则：若能清晰理解用户指定的目标题号、题型、优先顺序或做题数量上限（例如“优先解 b-03”、“只解 2 道题”），请严格遵循该意图派发并控制范围；若意图表述模糊、无法解析或当前题单中不存在对应题目，则忽略该自定义意图，自动按上述默认做题策略执行。\n")
	}
	scoutEnabled := cfg.ScoutFirst == nil || *cfg.ScoutFirst
	fmt.Fprintf(&sb, "- 分难度并发配额（单题内部 Worker 上限，共享该题容器不额外占平台容器槽）：Easy=%d 路、Medium=%d 路（先 1 路、卡死可扩）、Hard=%d 路（建议先派 Scout 再并攻）；独立 Scout 轻量槽位=%d（L1 Scout 先行=%v）。\n",
		cfg.EasyConcurrency, cfg.MediumConcurrency, cfg.HardConcurrency, cfg.ScoutSlots, scoutEnabled)
	sb.WriteString("- Planner 可直接调用 `dispatch_scout` 派发独立 L1 侦察兵，或调用 `launch_race_group` 对中难题发起 2~3 路异构赛马（假设快攻 / 源码深挖 / WAF绕过），并在进度受阻时主动收束或补路。\n")
	if cfg.EffectiveOffline(isBenchmark) {
		sb.WriteString("- **网络隔离模式（离线评测）**：严禁使用公网搜索引擎或外网博客检索；遇到未知技术点或套路，请优先调用 `search_local_kb` 检索本地知识库与历史已解题经验，并结合共享情报图推理。\n")
	} else {
		sb.WriteString("- **网络模式（本地可联网）**：允许在必要时结合本地知识库（`search_local_kb`）与搜索工具查证公开 CVE/文档。\n")
	}
	fmt.Fprintf(&sb, "- **多阶段渗透与弹性预算**：多 Flag / Hard 题单 Worker 弹性步数=%d、最大自动接力深度=%d、里程碑重置=%v、热容器保活 TTL=%ds、Phase 2 单链收敛=%v。\n",
		cfg.MultiFlagTurnBudget, cfg.MaxContinuationDepth, cfg.EffectiveMilestoneBonus(), cfg.HotContainerTTLSec, cfg.EffectivePhase2SingleChain())
	if cfg.EffectivePhase2SingleChain() {
		sb.WriteString("- **二阶段收敛策略已开启**：题目一旦拿到首个立足点或首 Flag 进入 Phase 2（intranet_lateral），立即收敛为 1 条主攻长链复用既有立足点/隧道/凭据向内网横向收割，不再另开外网破口路线。\n")
	}
	return sb.String()
}

// getTaskStrategyConfig returns normalized TaskStrategyConfig for a task.
func (s *Server) getTaskStrategyConfig(taskID int64) (db.TaskStrategyConfig, bool) {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return db.NormalizeStrategyConfig(nil, false), false
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return db.NormalizeStrategyConfig(nil, false), false
	}
	isBench := card.Benchmark != nil && card.Benchmark.Enabled
	return db.NormalizeStrategyConfig(card.Strategy, isBench), isBench
}

// GET /api/tasks/{id}/strategy-config
func (s *Server) handleGetTaskStrategyConfig(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	cfg, isBench := s.getTaskStrategyConfig(taskID)
	writeJSON(w, 200, map[string]any{
		"strategy":          cfg,
		"is_benchmark":      isBench,
		"effective_offline": cfg.EffectiveOffline(isBench),
	})
}

// PATCH /api/tasks/{id}/strategy-config — 外置策略配置热更新（设置抽屉 / 主 Agent 共用）。
func (s *Server) handlePatchTaskStrategyConfig(w http.ResponseWriter, r *http.Request) {
	t, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	var patch db.TaskStrategyConfig
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	updated, isBench, err := s.updateTaskStrategyConfig(t, taskID, patch)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"strategy":          updated,
		"is_benchmark":      isBench,
		"effective_offline": updated.EffectiveOffline(isBench),
	})
}

func (s *Server) updateTaskStrategyConfig(t *Task, taskID int64, patch db.TaskStrategyConfig) (db.TaskStrategyConfig, bool, error) {
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return db.TaskStrategyConfig{}, false, err
	}
	isBench := card.Benchmark != nil && card.Benchmark.Enabled
	cur := db.NormalizeStrategyConfig(card.Strategy, isBench)
	if patch.AttitudeStrategy != "" {
		cur.AttitudeStrategy = patch.AttitudeStrategy
	}
	if patch.CustomDirective != "" || patch.AttitudeStrategy == "custom" {
		cur.CustomDirective = strings.TrimSpace(patch.CustomDirective)
	} else if patch.AttitudeStrategy != "" && patch.AttitudeStrategy != "custom" {
		// 显式切回预设策略且未附带自定义指令时，保留空串或既有指令由前端传值控制；
		// 若前端显式传空且非 custom，清空避免旧指令残留覆盖新策略。
		cur.CustomDirective = ""
	}
	if patch.ScoutFirst != nil {
		v := *patch.ScoutFirst
		cur.ScoutFirst = &v
	}
	if patch.EasyConcurrency > 0 {
		cur.EasyConcurrency = patch.EasyConcurrency
	}
	if patch.MediumConcurrency > 0 {
		cur.MediumConcurrency = patch.MediumConcurrency
	}
	if patch.HardConcurrency > 0 {
		cur.HardConcurrency = patch.HardConcurrency
	}
	if patch.ScoutSlots >= 0 && patch.ScoutSlots <= 2 && (patch.ScoutSlots > 0 || patch.AttitudeStrategy == "") {
		cur.ScoutSlots = patch.ScoutSlots
	}
	if patch.NetworkMode != "" {
		cur.NetworkMode = patch.NetworkMode
	}
	if patch.MultiFlagTurnBudget > 0 {
		cur.MultiFlagTurnBudget = patch.MultiFlagTurnBudget
	}
	if patch.MaxContinuationDepth > 0 {
		cur.MaxContinuationDepth = patch.MaxContinuationDepth
	}
	if patch.MilestoneBonusEnabled != nil {
		v := *patch.MilestoneBonusEnabled
		cur.MilestoneBonusEnabled = &v
	}
	if patch.Phase2SingleChain != nil {
		v := *patch.Phase2SingleChain
		cur.Phase2SingleChain = &v
	}
	if patch.HotContainerTTLSec > 0 {
		cur.HotContainerTTLSec = patch.HotContainerTTLSec
	}
	norm := db.NormalizeStrategyConfig(&cur, isBench)
	card.Strategy = &norm
	raw, err := json.Marshal(card)
	if err != nil {
		return norm, isBench, err
	}
	if _, err := s.m.pg.Exec(`UPDATE tasks SET challenge_card=$2, updated_at=now() WHERE id=$1`, taskID, raw); err != nil {
		return norm, isBench, err
	}
	// 通知 Planner 立刻读取新策略配置
	if t != nil {
		t.Notify()
	}
	return norm, isBench, nil
}
