package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

type keyedMutex struct {
	mu    sync.Mutex
	locks map[int64]*sync.Mutex
}

func (k *keyedMutex) lock(id int64) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[int64]*sync.Mutex{}
	}
	m := k.locks[id]
	if m == nil {
		m = &sync.Mutex{}
		k.locks[id] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}

type dispatchError struct {
	status  int
	message string
	// host 只用于「未授权远程靶机」的 409，前端据此提示是哪台机器。
	host string
}

func (e *dispatchError) Error() string { return e.message }

// ensureChallengeScope 是派发前的 ScopeGuard 闸门。回环地址免登记；远程地址
// 必须 authorized=true，且只能登记精确 host，不写 CIDR/通配。
func (s *Server) ensureChallengeScope(task *Task, card db.ChallengeCard, authorized bool) *dispatchError {
	host, loopback, err := connectionTarget(card.ConnectionInfo)
	if err != nil {
		return &dispatchError{status: http.StatusBadRequest, message: err.Error()}
	}
	if host == "" || loopback {
		return nil
	}
	taskID := mustParseInt64(task.ID)
	as := s.m.Assets()
	if as == nil {
		return &dispatchError{status: http.StatusServiceUnavailable, message: "asset store 未启用"}
	}
	rows, err := as.ListTaskScope(taskID)
	if err != nil {
		return &dispatchError{status: http.StatusInternalServerError, message: "读取任务范围失败: " + err.Error()}
	}
	if probe.AllowedTarget(host, taskScopeAllowValues(rows)) {
		return nil
	}
	if !authorized {
		return &dispatchError{
			status:  http.StatusConflict,
			message: "靶机地址未登记授权范围，需显式授权（target_authorized=true）后才能派发",
			host:    host,
		}
	}
	kind, value := scopeForHost(host)
	// source 必须落在 task_scope_source_check 的 auto/agent/manual 内；派发是
	// 人工确认的动作，来源记为 manual，具体由 reason 保留可追溯性。
	if _, err := as.AddAgentScope(taskID, kind, value, "challenge dispatch: "+host, "manual"); err != nil {
		return &dispatchError{status: http.StatusBadRequest, message: "登记靶机范围失败: " + err.Error()}
	}
	return nil
}

// ensureBenchmarkPreflightScope 确保无人评测预检地址（如 VPN 内网 http://10.0.100.58）
// 同样受 ScopeGuard 保护：回环地址免登记，非回环地址需人工勾选 authorized 后仅登记精确 host。
func (s *Server) ensureBenchmarkPreflightScope(task *Task, card db.ChallengeCard, authorized bool) *dispatchError {
	if card.Benchmark == nil || !card.Benchmark.Enabled || strings.TrimSpace(card.Benchmark.PreflightURL) == "" {
		return nil
	}
	tmp := card
	tmp.ConnectionInfo = strings.TrimSpace(card.Benchmark.PreflightURL)
	return s.ensureChallengeScope(task, tmp, authorized)
}

type startTaskReq struct {
	StartEngine      bool `json:"start_engine"`
	TargetAuthorized bool `json:"target_authorized,omitempty"`
	SeedFirstIntent  bool `json:"seed_first_intent,omitempty"`
}

// POST /api/tasks/{id}/start — 唯一派发入口。coach + start_engine=false 只登记
// 派发（供生成提示），solve 或 coach+engine=true 才真正启动引擎。
func (s *Server) startTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.isChallengeManager(r, taskID) {
		// spec §5.2：非管理者一律 404，不暴露任务是否存在。
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	var req startTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	unlock := s.dispatchLocks.lock(taskID)
	defer unlock()

	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取题目元数据失败: "+err.Error())
		return
	}
	if !validTaskMode(mode) {
		writeErr(w, http.StatusConflict, "只有 solve / coach 题目可以派发")
		return
	}
	// 平台容器题：环境必须先 ready 且卡上地址与账本当前环境一致（spec §7.4.1）。
	if pc, found, perr := s.m.pg.PlatformChallengeByTask(taskID); perr == nil && found && pc.HasContainer() {
		if strings.TrimSpace(card.ConnectionInfo) == "" || !pc.ConnectionInfoMatches(card.ConnectionInfo) {
			writeErr(w, http.StatusConflict, "平台容器题需先启动环境并写入最新靶机地址")
			return
		}
	}
	lifecycle := task.lifecycleSnapshot()
	switch {
	case isTerminalStatus(lifecycle.Status):
		writeErr(w, http.StatusConflict, "任务已结束，不能重复派发")
		return
	case lifecycle.Queued || lifecycle.Paused || s.engine.Started(task.ID):
		writeErr(w, http.StatusConflict, "任务已在执行中，不能重复派发")
		return
	}
	// 跨实例检查：同一任务的 CLI 运行未结束时，内置引擎不得再启动。
	if active, err := s.m.pg.HasActiveCLIRun(taskID); err == nil && active {
		writeErr(w, http.StatusConflict, "任务已有进行中的 CLI 运行，不能同时启动内置引擎")
		return
	}
	// 需真正启动内置引擎时，按任务解析 LLM 就绪态，避免静默进入 engine idle。
	if mode == challengeModeSolve || req.StartEngine {
		if ready, reason := s.taskLLMReady(taskID); !ready {
			writeErr(w, http.StatusBadRequest, reason)
			return
		}
	}
	if dErr := s.ensureChallengeScope(task, card, req.TargetAuthorized); dErr != nil {
		out := map[string]any{"error": dErr.message}
		if dErr.host != "" {
			out["target_host"] = dErr.host
		}
		writeJSON(w, dErr.status, out)
		return
	}
	if dErr := s.ensureBenchmarkPreflightScope(task, card, req.TargetAuthorized); dErr != nil {
		out := map[string]any{"error": dErr.message}
		if dErr.host != "" {
			out["target_host"] = dErr.host
		}
		writeJSON(w, dErr.status, out)
		return
	}

	if card.DispatchedAt == "" {
		card.DispatchedAt = time.Now().UTC().Format(time.RFC3339)
		card.DispatchedBy = mustViewerID(r)
	}
	// 写入失败不能继续：没有 dispatched_at 的 coach 任务仍会被 generateHint 拒绝。
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, nil); err != nil {
		writeErr(w, http.StatusInternalServerError, "记录派发状态失败: "+err.Error())
		return
	}

	if mode == challengeModeCoach && !req.StartEngine {
		writeJSON(w, http.StatusOK, map[string]any{
			"started": false, "dispatched": true, "engine_started": false, "mode": mode,
		})
		return
	}
	seedText := taskSeedText(task, card)
	// 无人评测任务与绑定 Arena 通道的普通任务都走同一准备入口：后者没有评测提示词，
	// 但工具容器与出口环境要在 Worker 开跑前就绪，docker_bash 才不会退回宿主机直连。
	if s.benchmarkPreparationNeeded(r.Context(), taskID, card) {
		bmPrompt, berr := s.PrepareBenchmarkContext(r.Context(), taskID, card)
		if berr != nil {
			writeErr(w, http.StatusPreconditionFailed, berr.Error())
			return
		}
		if bmPrompt != "" {
			seedText = bmPrompt + "\n\n" + seedText
			// 同步写入 task.Description 与 DB，确保 Planner 第 0/1 轮唤醒就能直接看到完整评测协议，
			// 不会因为 description 为空而误以为是空任务去扫描宿主机目录。
			if !strings.Contains(task.Description, "【Agent 无人评测模式") {
				newDesc := bmPrompt
				if strings.TrimSpace(task.Description) != "" {
					newDesc = bmPrompt + "\n\n" + strings.TrimSpace(task.Description)
				}
				task.Description = newDesc
				_, _ = s.m.pg.Exec(`UPDATE tasks SET description=$2 WHERE id=$1`, taskID, newDesc)
				if task.Store != nil {
					originSummary := "任务起点：" + newDesc + "；目标：" + task.Goal
					_, _ = s.m.pg.Exec(
						`UPDATE exploration_nodes
						 SET payload = jsonb_set(COALESCE(payload, '{}'::jsonb), '{summary}', to_jsonb($2::text), true)
						 WHERE exploration_id=$1 AND kind='fact' AND state='origin'`,
						task.Store.ID(), originSummary,
					)
				}
			}
		}
	}
	seedFirst := req.SeedFirstIntent
	// 无人评测模式强制禁用单条全局种子意图：无论从哪个入口启动，一律唤醒 Planner 拆题多 Worker 并发，
	// 彻底防止单个 Worker 吞下整场 60 题并占死 3 个容器配额。
	if card.Benchmark != nil && card.Benchmark.Enabled {
		seedFirst = false
	}
	if err := s.launchTask(task, seedText, seedFirst); err != nil {
		writeErr(w, http.StatusInternalServerError, "启动失败: "+err.Error())
		return
	}
	log.Printf("[dispatch] task %s mode=%s engine=started", task.ID, mode)
	writeJSON(w, http.StatusOK, map[string]any{
		"started": true, "dispatched": true, "engine_started": true, "mode": mode,
	})
}

func mustViewerID(r *http.Request) int64 {
	v, _ := viewerFrom(r)
	return v.ID
}
