package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/agent"
)

// ---------- 统一解题派发门面（融合引擎 × 多路赛马唯一入口） ----------
//
// POST /api/tasks/{id}/dispatch
// 支持两种内置模式（统一跑在 Engine 持久化图谱 + SSE + Docker/OpenVPN 底座上）：
//  - mode = "single"（缺省）：单路内置 LLM 自主规划 + Worker 引擎
//  - mode = "race"：内置融合多路异构策略赛马（1~3 路，可选 L1 侦察底座先跑再分叉）
// 外接 CLI（direct_cli / external）已下线并返回 410 Gone。

type unifiedDispatchReq struct {
	Mode                   string                  `json:"mode,omitempty"` // single | race
	Branches               int                     `json:"branches,omitempty"`
	BranchSpecs            []launchRaceBranchInput `json:"branch_specs,omitempty"`
	Strategies             []string                `json:"strategies,omitempty"`
	ScoutFirst             bool                    `json:"scout_first,omitempty"`
	Title                  string                  `json:"title,omitempty"`
	ChallengeKey           string                  `json:"challenge_key,omitempty"`
	FlagMode               string                  `json:"flag_mode,omitempty"`
	ExpectedFlagCount      int                     `json:"expected_flag_count,omitempty"`
	PostCandidateWindowSec int                     `json:"post_candidate_window_sec,omitempty"`
	TargetAuthorized       bool                    `json:"target_authorized,omitempty"`
	SeedFirstIntent        bool                    `json:"seed_first_intent,omitempty"`
}

func (s *Server) unifiedDispatchTask(w http.ResponseWriter, r *http.Request) {
	var req unifiedDispatchReq
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "请求格式错误")
			return
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "direct_cli", "external", "external_cli", "cli":
		writeErr(w, http.StatusGone, "外接 CLI 派发已从主流程下线，请改用内置 LLM 引擎（mode=single）或内置融合赛马（mode=race）")
		return
	case "", "single", "builtin", "builtin_llm":
		payload, _ := json.Marshal(startTaskReq{
			StartEngine:      true,
			TargetAuthorized: req.TargetAuthorized,
			SeedFirstIntent:  req.SeedFirstIntent,
		})
		r.Body = io.NopCloser(bytes.NewReader(payload))
		s.startTask(w, r)
		return
	case "race", "builtin_race":
		t, ok := s.taskForRequest(w, r)
		if !ok {
			return
		}
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		specs := req.BranchSpecs
		if len(specs) == 0 {
			strats := req.Strategies
			if len(strats) == 0 {
				n := req.Branches
				if n <= 0 {
					n = 2
				}
				if n > 3 {
					n = 3
				}
				presets := []string{"hypothesis_first", "deep_analysis", "waf_protocol"}
				strats = presets[:n]
			}
			for _, st := range strats {
				specs = append(specs, launchRaceBranchInput{Strategy: agent.NormalizeStrategy(st)})
			}
		}
		rg, intentIDs, err := s.launchFusedRaceGroup(t, taskID, launchRaceGroupReq{
			Title:                  req.Title,
			ChallengeKey:           req.ChallengeKey,
			ScoutFirst:             req.ScoutFirst,
			Branches:               specs,
			FlagMode:               req.FlagMode,
			ExpectedFlagCount:      req.ExpectedFlagCount,
			PostCandidateWindowSec: req.PostCandidateWindowSec,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "启动融合赛马失败: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"mode":        "race",
			"race_group":  rg,
			"intent_ids":  intentIDs,
			"scout_first": req.ScoutFirst,
		})
		return
	default:
		writeErr(w, http.StatusBadRequest, "不支持的派发模式，仅支持 single 或 race")
		return
	}
}
