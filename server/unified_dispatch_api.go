package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// ---------- 统一解题派发门面（Phase 2 收口） ----------
//
// POST /api/tasks/{id}/dispatch
// 将原先分裂的内置单路启动（/tasks/{id}/start）与多策略赛马（/tasks/{id}/engine/race）
// 收敛到唯一入口；外接 CLI（direct_cli / external）已从主派发面下线并返回 410 Gone。
//
// 支持两种内置模式（共用 Docker 工具容器、共享情报图谱与持久化 Trace）：
//  - mode = "single"（缺省）：内置 LLM 自主规划 + 多 Worker 引擎
//  - mode = "race"：内置多路专精策略赛马（1–3 路）+ CRAKEN 自反思 + Tree-Search 回溯

type unifiedDispatchReq struct {
	Mode                   string   `json:"mode,omitempty"` // single | race
	Branches               int      `json:"branches,omitempty"`
	Strategies             []string `json:"strategies,omitempty"`
	EnableReflection       *bool    `json:"enable_reflection,omitempty"`
	EnableTreeSearch       *bool    `json:"enable_tree_search,omitempty"`
	FlagMode               string   `json:"flag_mode,omitempty"`
	ExpectedFlagCount      int      `json:"expected_flag_count,omitempty"`
	PostCandidateWindowSec int      `json:"post_candidate_window_sec,omitempty"`
	MaxTokens              int64    `json:"max_tokens,omitempty"`
	MaxToolCalls           int      `json:"max_tool_calls,omitempty"`
	MaxWallSeconds         int      `json:"max_wall_seconds,omitempty"`
	TargetAuthorized       bool     `json:"target_authorized,omitempty"`
	SeedFirstIntent        bool     `json:"seed_first_intent,omitempty"`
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
		writeErr(w, http.StatusGone, "外接 CLI 派发已从主流程下线，请改用内置 LLM 引擎（mode=single）或内置多路赛马（mode=race）")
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
		strategies := req.Strategies
		if len(strategies) == 0 {
			n := req.Branches
			if n <= 0 {
				n = 2
			}
			if n > 3 {
				n = 3
			}
			presets := []string{"direct", "recon", "exploit"}
			strategies = presets[:n]
		}
		raceBody := map[string]any{
			"strategies":        strategies,
			"target_authorized": req.TargetAuthorized,
			"connection_ids":    []int64{}, // 严禁外接 CLI 混入统一赛马
		}
		if req.EnableReflection != nil {
			raceBody["enable_reflection"] = *req.EnableReflection
		}
		if req.EnableTreeSearch != nil {
			raceBody["enable_tree_search"] = *req.EnableTreeSearch
		}
		if strings.TrimSpace(req.FlagMode) != "" {
			raceBody["flag_mode"] = strings.TrimSpace(req.FlagMode)
		}
		if req.ExpectedFlagCount > 0 {
			raceBody["expected_flag_count"] = req.ExpectedFlagCount
		}
		if req.PostCandidateWindowSec > 0 {
			raceBody["post_candidate_window_sec"] = req.PostCandidateWindowSec
		}
		if req.MaxTokens > 0 {
			raceBody["max_tokens"] = req.MaxTokens
		}
		if req.MaxToolCalls > 0 {
			raceBody["max_tool_calls"] = req.MaxToolCalls
		}
		if req.MaxWallSeconds > 0 {
			raceBody["max_wall_seconds"] = req.MaxWallSeconds
		}
		payload, _ := json.Marshal(raceBody)
		r.Body = io.NopCloser(bytes.NewReader(payload))
		s.startTaskEngineRace(w, r)
		return
	default:
		writeErr(w, http.StatusBadRequest, "不支持的派发模式，仅支持 single 或 race")
		return
	}
}
