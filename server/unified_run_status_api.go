package server

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// taskLLMReady 按任务实际解析链路（task_llm_profiles → ActiveProfile → engine.Ready）
// 判断内置 LLM 引擎是否具备本地可解析配置；不发起上游网络调用。
func (s *Server) taskLLMReady(taskID int64) (bool, string) {
	if s.m != nil && s.m.pg != nil {
		if tps, err := s.m.pg.TaskLLMProfiles(taskID); err == nil && len(tps) > 0 {
			for _, tp := range tps {
				if p, perr := s.m.pg.ProfileByID(tp.ProfileID); perr == nil && p != nil {
					return true, "已绑定任务级模型：" + p.Name + " (" + p.Model + ")"
				}
			}
			return false, "任务绑定的 LLM Profile 已失效，请重新绑定或设为默认模型"
		}
		if active, err := s.m.pg.ActiveProfile(); err != nil {
			return false, "读取默认 LLM 配置失败：" + err.Error()
		} else if active != nil {
			return true, "使用默认激活模型：" + active.Name + " (" + active.Model + ")"
		}
		if s.engine != nil && s.engine.Ready() {
			return true, "使用环境变量/全局引擎模型"
		}
		if all, err := s.m.pg.ListProfiles(); err == nil && len(all) > 0 {
			return false, "已有模型配置但尚未设为默认，请前往「模型配置 (LLM)」将其中一个设为默认"
		}
		return false, "未配置任何可用 LLM Profile，请先前往「模型配置 (LLM)」添加并设为默认"
	}
	if s.engine != nil && s.engine.Ready() {
		return true, "使用环境变量/全局引擎模型"
	}
	return false, "未配置任何可用 LLM Profile，请先前往「模型配置 (LLM)」添加并设为默认"
}

// GET /api/tasks/{id}/runs/status — 只读统一运行态投影：
// 严格区分当前占用者（current_occupant）、最近终态（latest_terminal）与当前调用者可执行动作（allowed_actions）。
func (s *Server) getUnifiedRunStatus(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.canAccessTask(r, taskID) {
		errTaskNotFound(w)
		return
	}

	_, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if mode == "" {
		mode = "pentest"
	}
	lifecycle := task.lifecycleSnapshot()
	started := s.engine.Started(task.ID)
	llmReady, llmReason := s.taskLLMReady(taskID)

	inFlight := 0
	if task.ExpID > 0 {
		_ = s.m.pg.QueryRow(`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state='running'`, task.ExpID).Scan(&inFlight)
	}

	// 查询当前活跃占用会话与最近终态会话（严格分开，不把历史会话混作当前占用者）。
	type sessSnap struct {
		SessionID       int64  `json:"session_id"`
		ConnectionID    int64  `json:"connection_id"`
		ConnectionLabel string `json:"connection_label"`
		AdapterKind     string `json:"adapter_kind"`
		Strategy        string `json:"strategy"` // direct_cli | planner_worker
		Status          string `json:"status"`
		TerminalReason  string `json:"terminal_reason,omitempty"`
		TurnCount       int    `json:"turn_count"`
		UpdatedAt       string `json:"updated_at"`
	}
	scanSess := func(where string) *sessSnap {
		var item sessSnap
		var updatedAt sql.NullTime
		err := s.m.pg.QueryRow(`
			SELECT s.id, s.connection_id, COALESCE(c.label,''), COALESCE(c.adapter_kind,''),
			       COALESCE(cr.strategy, 'direct_cli'), s.status, COALESCE(s.terminal_reason,''),
			       (SELECT COUNT(*) FROM agent_session_turns t WHERE t.session_id=s.id),
			       s.updated_at
			FROM agent_sessions s
			LEFT JOIN agent_connections c ON c.id = s.connection_id
			LEFT JOIN collaborative_runs cr ON cr.session_id = s.id
			WHERE s.task_id = $1 AND `+where+`
			ORDER BY s.id DESC LIMIT 1`, taskID).Scan(
			&item.SessionID, &item.ConnectionID, &item.ConnectionLabel, &item.AdapterKind,
			&item.Strategy, &item.Status, &item.TerminalReason, &item.TurnCount, &updatedAt,
		)
		if err != nil {
			return nil
		}
		if updatedAt.Valid {
			item.UpdatedAt = updatedAt.Time.UTC().Format(time.RFC3339)
		}
		return &item
	}

	activeSess := scanSess(`s.status IN ('open','awaiting_reply')`)
	latestTerm := scanSess(`s.status NOT IN ('open','awaiting_reply')`)

	var executorsOnline int
	_ = s.m.pg.QueryRow(`SELECT COUNT(*) FROM agent_connectors WHERE status='online' AND last_seen_at > now() - interval '60 seconds'`).Scan(&executorsOnline)

	// 计算当前占用者（current_occupant）
	var occupant map[string]any
	builtinLive := lifecycle.Status == "running" || lifecycle.Queued || started
	if activeSess != nil {
		occupant = map[string]any{
			"kind":             activeSess.Strategy,
			"session_id":       activeSess.SessionID,
			"connection_id":    activeSess.ConnectionID,
			"connection_label": activeSess.ConnectionLabel,
			"adapter_kind":     activeSess.AdapterKind,
			"status":           activeSess.Status,
			"turn_count":       activeSess.TurnCount,
			"updated_at":       activeSess.UpdatedAt,
		}
	} else if builtinLive || lifecycle.Paused {
		st := lifecycle.Status
		if lifecycle.Paused {
			st = "paused"
		} else if lifecycle.Queued {
			st = "queued"
		}
		occupant = map[string]any{
			"kind":              "builtin_llm",
			"status":            st,
			"in_flight_intents": inFlight,
		}
	}

	// 按当前调用者角色与动作分别授权（不扩大 trainee / coach 权限）。
	isMgr := s.isChallengeManager(r, taskID)
	isOwner := v.isOwner()
	isSolve := mode == challengeModeSolve
	hasOccupant := occupant != nil && occupant["status"] != "paused"
	terminal := isTerminalStatus(lifecycle.Status)

	allowed := map[string]bool{
		"can_dispatch_builtin": isSolve && isMgr && !terminal && !hasOccupant && !lifecycle.Paused,
		"can_dispatch_cli":     isSolve && isOwner && s.agentHubEnabled() && !terminal && !hasOccupant && !lifecycle.Paused,
		"can_dispatch_collab":  isSolve && isMgr && s.agentHubEnabled() && !terminal && !hasOccupant && !lifecycle.Paused,
		"can_pause_builtin":    isMgr && builtinLive && !lifecycle.Paused && !terminal,
		"can_resume_builtin":   isMgr && lifecycle.Paused && !terminal,
		"can_cancel_session":   isOwner && activeSess != nil,
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":          taskID,
		"mode":             mode,
		"current_occupant": occupant,
		"latest_terminal":  latestTerm,
		"builtin": map[string]any{
			"status":            lifecycle.Status,
			"paused":            lifecycle.Paused,
			"queued":            lifecycle.Queued,
			"started":           started,
			"in_flight_intents": inFlight,
			"llm_ready":         llmReady,
			"llm_reason":        llmReason,
		},
		"executors_online": executorsOnline,
		"allowed_actions":  allowed,
		"agent_hub_on":     s.agentHubEnabled(),
		"checked_at":       time.Now().UTC().Format(time.RFC3339),
	})
}

func formatSessionID(id int64) string {
	return strconv.FormatInt(id, 10)
}

var _ = strings.TrimSpace
var _ = formatSessionID
