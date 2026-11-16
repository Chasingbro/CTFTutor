package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/agenthub"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/probe"
)

// ahTaskForProbe 构造探针运行所需的 server Task 最小体（runCheckpoint 只用
// ID/ExpID；fact 落图走 exploration）。
func (s *Server) ahTaskForProbe(taskID int64) (*Task, error) {
	t, err := s.m.pg.GetTask(taskID)
	if err != nil || t == nil {
		return nil, err
	}
	return &Task{ID: strconv.FormatInt(taskID, 10), ExpID: t.ExplorationID, Name: t.Name, Description: t.Description, Goal: t.Goal}, nil
}

// ---------- 派题 Dispatcher（P2） ----------
//
// 裁决哲学不变：外部 agent 的回复只是候选来源，flag 正确性唯一由本地
// flag_match 探针判定；未通过探针的候选值不落 verified flag。

// 默认 flag 提取式：题面未给 flag_regex 时的兜底。
const defaultFlagPattern = `FLAG\s*[:：]\s*(\S+)`

// 通用 flag{} 形态候选（兜底第二来源）。
const genericFlagPattern = `flag\{[^}\s]{1,200}\}`

type dispatchFlagResult struct {
	Matched         bool   `json:"matched"`
	ProbeID         string `json:"probe_id,omitempty"`
	ProbeResultID   int64  `json:"probe_result_id,omitempty"`
	CandidatesTried int    `json:"candidates_tried"`
}

// public 只回显裁决结论，绝不回显候选明文。
func (r *dispatchFlagResult) public() map[string]any {
	out := map[string]any{
		"matched": r.Matched, "candidates_tried": r.CandidatesTried,
	}
	if r.ProbeID != "" {
		out["probe_id"] = r.ProbeID
	}
	if r.ProbeResultID != 0 {
		out["probe_result_id"] = r.ProbeResultID
	}
	return out
}

// extractFlagCandidates 按题目 flag_regex（缺省用默认式）加 flag{} 兜底
// 提取候选，去重后最多 5 个。
func extractFlagCandidates(reply string, card db.ChallengeCard) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] || len(out) >= 5 {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	pattern := card.FlagRegex
	if strings.TrimSpace(pattern) == "" {
		pattern = defaultFlagPattern
	}
	if re, err := regexp.Compile(pattern); err == nil {
		for _, m := range re.FindAllStringSubmatch(reply, 5) {
			if len(m) > 1 {
				add(m[len(m)-1])
			} else if len(m) > 0 {
				add(m[0])
			}
		}
	}
	if re, err := regexp.Compile(genericFlagPattern); err == nil {
		for _, m := range re.FindAllString(reply, 5) {
			add(m)
		}
	}
	return out
}

// judgeFlagCandidate 对单个候选跑全部 flag_match checkpoint；命中即写
// session flag + audit 并返回 matched。候选明文只在本地 DB，不回显、不落日志。
// solve 模式闸门在这里统一判定：dispatch 的文本提取与 MCP submit_flag 共用。
func (s *Server) judgeFlagCandidate(sess db.AgentSession, task *Task, cps []db.Checkpoint, cand string) *dispatchFlagResult {
	res := &dispatchFlagResult{CandidatesTried: 1}
	if sess.TaskID == nil || task == nil {
		return res
	}
	if _, mode, _, err := s.m.pg.TaskChallengeMeta(*sess.TaskID); err != nil || mode != challengeModeSolve {
		return res
	}
	taskID := *sess.TaskID
	ctx := context.Background()
	for _, cp := range cps {
		if checkpointProbeType(cp) != probe.TypeFlagMatch {
			continue
		}
		run, err := s.runCheckpoint(ctx, task, &cp, cand)
		if err == nil && run.Pass {
			_ = s.m.pg.SetAgentSessionFlagMatch(sess.ID, cand, run.ResultID)
			res.Matched = true
			res.ProbeID = cp.ID
			res.ProbeResultID = run.ResultID
			auditDetail, _ := json.Marshal(map[string]any{"task_id": taskID, "probe_id": cp.ID})
			_ = s.m.pg.InsertPlatformAudit("agenthub_flag_matched", 0, "agent_session", sess.ID, string(auditDetail))
			return res
		}
	}
	return res
}

// ahDispatchValidate 对 dispatch 会话的回复做提取与探针裁决。
// 任一 flag_match checkpoint 通过即写 session flag 并返回 matched。
// 其余类型 checkpoint 不在此处运行（外部 agent 无本地产物）。
func (s *Server) ahDispatchValidate(sess db.AgentSession, reply string) *dispatchFlagResult {
	res := &dispatchFlagResult{}
	if sess.TaskID == nil {
		return res
	}
	taskID := *sess.TaskID
	task, err := s.ahTaskForProbe(taskID)
	if err != nil || task == nil {
		return res
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || mode != challengeModeSolve {
		return res
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return res
	}
	candidates := extractFlagCandidates(reply, card)
	res.CandidatesTried = len(candidates)
	for i, cand := range candidates {
		r := s.judgeFlagCandidate(sess, task, cps, cand)
		if r.Matched {
			r.CandidatesTried = i + 1
			return r
		}
	}
	return res
}

// buildDispatchPrompt 组装派题首条消息。只给解题所需事实，不给 expected
// flag、探针定义原文或答案文件。
func buildDispatchPrompt(task *db.Task, card db.ChallengeCard, cps []db.Checkpoint) string {
	var b strings.Builder
	b.WriteString("你是一名 CTF 解题助手，请基于以下信息解题并给出最终 flag。\n\n")
	b.WriteString("## 题目\n")
	if task.Name != "" {
		b.WriteString("- 名称: " + task.Name + "\n")
	}
	if task.Description != "" {
		b.WriteString("- 描述: " + task.Description + "\n")
	}
	if task.Goal != "" {
		b.WriteString("- 目标: " + task.Goal + "\n")
	}
	b.WriteString("\n## 题面\n")
	if card.Category != "" {
		b.WriteString("- 赛道: " + card.Category + "\n")
	}
	if card.Difficulty != "" {
		b.WriteString("- 难度: " + card.Difficulty + "\n")
	}
	if card.ConnectionInfo != "" {
		b.WriteString("- 连接信息: " + card.ConnectionInfo + "\n")
	}
	if card.Notes != "" {
		b.WriteString("- 备注: " + card.Notes + "\n")
	}
	if len(card.Attachments) > 0 {
		b.WriteString("- 附件（你无法直接下载，按名称推测用途）: " + strings.Join(card.Attachments, ", ") + "\n")
	}
	if len(cps) > 0 {
		b.WriteString("\n## 验证点\n")
		for _, cp := range cps {
			b.WriteString("- " + cp.ID + ": " + cp.Title + "\n")
		}
	}
	b.WriteString("\n## 输出要求\n")
	if card.FlagRegex != "" {
		b.WriteString("flag 形态: " + card.FlagRegex + "\n")
	}
	b.WriteString("你没有交互式 shell 或文件系统；基于已知信息推理。需要远程交互的题请给出可操作的步骤说明。\n" +
		"得到答案后，最后单独一行输出 `FLAG: <flag值>`。\n")
	return b.String()
}

// POST /api/agenthub/dispatch — 指派解题：建 dispatch 会话并发首条。
func (s *Server) ahDispatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		ConnectionID int64 `json:"connection_id"`
		TaskID       int64 `json:"task_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.ConnectionID <= 0 || req.TaskID <= 0 {
		writeErr(w, 400, "connection_id 与 task_id 必填")
		return
	}
	if !s.canAccessTask(r, req.TaskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(req.TaskID)
	if err != nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	if mode != challengeModeSolve {
		writeErr(w, 400, "只允许派发 solve 模式的题")
		return
	}
	conn, err := s.m.pg.AgentConnectionByID(req.ConnectionID)
	if err != nil {
		writeErr(w, 404, "连接不存在")
		return
	}
	if conn.Status == "disabled" {
		writeErr(w, 400, "连接已禁用")
		return
	}
	if limit := s.ahSessionLimit(); limit > 0 {
		if n, e := s.m.pg.CountActiveAgentSessionsPerConnection(conn.ID); e == nil && n >= limit {
			writeErr(w, 409, fmt.Sprintf("该连接的活跃会话已达上限 %d", limit))
			return
		}
	}
	dbTask, err := s.m.pg.GetTask(req.TaskID)
	if err != nil || dbTask == nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	task := &Task{ID: strconv.FormatInt(req.TaskID, 10), ExpID: dbTask.ExplorationID, Name: dbTask.Name, Description: dbTask.Description, Goal: dbTask.Goal}
	cps, err := s.m.pg.ListCheckpoints(req.TaskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	prompt := buildDispatchPrompt(dbTask, card, cps)
	title := task.Name
	if title == "" {
		title = "task-" + strconv.FormatInt(req.TaskID, 10)
	}
	v, _ := viewerFrom(r)
	sessID, err := s.m.pg.CreateAgentSession(conn.ID, req.TaskID, "dispatch", title, "", v.ID)
	if err != nil {
		writeErr(w, 500, "创建会话失败: "+err.Error())
		return
	}
	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		writeErr(w, 500, "读取会话失败: "+err.Error())
		return
	}
	out, flagRes, errCode, err := s.ahTurn(r.Context(), sess, prompt, agenthub.TurnMeta{SessionKey: fmt.Sprintf("sess-%d", sessID)})
	detail, _ := json.Marshal(map[string]any{"task_id": req.TaskID, "connection_id": conn.ID})
	_ = s.m.pg.InsertPlatformAudit("agenthub_dispatch_created", v.ID, "agent_session", sessID, string(detail))
	if err != nil {
		writeJSON(w, 502, map[string]any{"session_id": sessID, "error_code": errCode, "error": err.Error()})
		return
	}
	resp := map[string]any{
		"session_id": sessID, "reply": out.Reply, "model": out.Model,
		"session_status": s.ahSessionStatus(sessID),
	}
	if flagRes != nil {
		resp["flag"] = flagRes.public()
	}
	writeJSON(w, 200, resp)
}

// GET /api/tasks/{id}/agenthub — 任务视角的派题会话列表。
func (s *Server) ahTaskSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) {
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	list, err := s.m.pg.ListAgentSessionsByTask(taskID)
	if err != nil {
		writeErr(w, 500, "读取会话失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": list})
}
