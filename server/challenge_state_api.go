package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// ---------- 题目级「活态战果账本」与多阶段效能审计 API（S4）----------
//
// 权限契约与 intel_graph_api.go 完全一致：
// - 读接口（GET）：canAccessTask（owner / 教练看学员 / 本人任务），越权统一 404；
// - 写接口（PATCH）：canWriteIntelTask（仅 owner 或任务归属人且 mode=='solve'），越权统一 404。

type challengeStatesSummary struct {
	TotalChallenges   int     `json:"total_challenges"`
	Phase1Count       int     `json:"phase1_count"`
	Phase2Count       int     `json:"phase2_count"`
	CompletedCount    int     `json:"completed_count"`
	HotContainers     int     `json:"hot_containers"`
	FlagsSolved       int     `json:"flags_solved"`
	FlagsTotal        int     `json:"flags_total"`
	HotReuses         int     `json:"hot_reuses"`
	ContainerRestarts int     `json:"container_restarts"`
	HotReuseRate      float64 `json:"hot_reuse_rate"`
	AutoContinuations int     `json:"auto_continuations"`
	MilestoneBonuses  int     `json:"milestone_bonuses"`
	CircuitBreaks     int     `json:"circuit_breaks"`
	Phase1Turns       int     `json:"phase1_turns"`
	Phase2Turns       int     `json:"phase2_turns"`
}

func aggregateChallengeStates(states []*db.TaskChallengeState) challengeStatesSummary {
	var sum challengeStatesSummary
	sum.TotalChallenges = len(states)
	for _, st := range states {
		switch st.Phase {
		case db.ChallengePhaseCompleted:
			sum.CompletedCount++
		case db.ChallengePhaseIntranetLateral:
			sum.Phase2Count++
		default:
			sum.Phase1Count++
		}
		if st.HotContainer {
			sum.HotContainers++
		}
		sum.FlagsSolved += st.FlagsSolved
		sum.FlagsTotal += st.FlagsTotal
		sum.HotReuses += st.Metrics.HotReuses
		sum.ContainerRestarts += st.Metrics.ContainerRestarts
		sum.AutoContinuations += st.Metrics.AutoContinuations
		sum.MilestoneBonuses += st.Metrics.MilestoneBonuses
		sum.CircuitBreaks += st.Metrics.CircuitBreaks
		sum.Phase1Turns += st.Metrics.Phase1Turns
		sum.Phase2Turns += st.Metrics.Phase2Turns
	}
	if totalLease := sum.HotReuses + sum.ContainerRestarts; totalLease > 0 {
		sum.HotReuseRate = float64(sum.HotReuses) / float64(totalLease)
	}
	return sum
}

// GET /api/tasks/{id}/challenge-states
func (s *Server) getTaskChallengeStates(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 || !s.canAccessTask(r, taskID) {
		errTaskNotFound(w)
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	states, err := pg.ListTaskChallengeStates(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取战果账本失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":   taskID,
		"can_write": s.canWriteIntelTaskBool(r, taskID),
		"states":    states,
		"summary":   aggregateChallengeStates(states),
	})
}

// PATCH /api/tasks/{id}/challenge-states/{key}
func (s *Server) patchTaskChallengeState(w http.ResponseWriter, r *http.Request) {
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return
	}
	_, _, code, msg := s.canWriteIntelTask(r, taskID)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	rawKey := strings.TrimSpace(r.PathValue("key"))
	if unesc, uerr := url.PathUnescape(rawKey); uerr == nil {
		rawKey = strings.TrimSpace(unesc)
	}
	if rawKey == "" {
		writeErr(w, http.StatusBadRequest, "challenge_key 不能为空")
		return
	}
	var req db.ChallengeStateManualPatch
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效: "+err.Error())
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	updated, err := pg.PatchTaskChallengeState(taskID, rawKey, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// S2-3：人工补充内网主机时同步写入任务 assets 台账。
	if req.AddHost != nil && strings.TrimSpace(req.AddHost.IP) != "" && s.m != nil && s.m.assets != nil {
		var bound []string
		if hn := strings.TrimSpace(req.AddHost.Hostname); hn != "" {
			bound = []string{hn}
		}
		_, _ = s.m.assets.UpsertIP(db.UpsertIPReq{
			IP:           strings.TrimSpace(req.AddHost.IP),
			BoundDomains: bound,
			TaskID:       taskID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"state": updated,
	})
}

// POST /api/tasks/{id}/challenges/{key}/profile
//
// 人工/前端显式激活某道题的能力域 Profile（D2 热切账本）。鉴权与 PATCH 战果账本
// 完全一致（canWriteIntelTask：仅 owner 或任务归属人且 mode='solve'，越权统一 404），
// 只做「把 profile 并入 active_profiles」这一件事；二进制工具容器的懒拉起交给
// Worker 的 activate_profile 工具在需要时执行。
func (s *Server) postTaskChallengeProfile(w http.ResponseWriter, r *http.Request) {
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return
	}
	if _, _, code, msg := s.canWriteIntelTask(r, taskID); code != 0 {
		writeErr(w, code, msg)
		return
	}
	rawKey := strings.TrimSpace(r.PathValue("key"))
	if unesc, uerr := url.PathUnescape(rawKey); uerr == nil {
		rawKey = strings.TrimSpace(unesc)
	}
	if rawKey == "" {
		writeErr(w, http.StatusBadRequest, "challenge_key 不能为空")
		return
	}
	var req struct {
		Profile string `json:"profile"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效: "+err.Error())
		return
	}
	profile := strings.ToLower(strings.TrimSpace(req.Profile))
	if profile != ProfilePentest && profile != ProfileBinary && profile != ProfileCloud {
		writeErr(w, http.StatusBadRequest, `profile 只能是 "pentest"、"binary" 或 "cloud"`)
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	if err := s.RecordChallengeProfile(taskID, rawKey, profile); err != nil {
		writeErr(w, http.StatusInternalServerError, "写入 active_profiles 失败: "+err.Error())
		return
	}
	state, err := pg.GetTaskChallengeState(taskID, rawKey)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取战果账本失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"profile": profile,
		"state":   state,
	})
}
