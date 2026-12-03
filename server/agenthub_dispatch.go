package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub"
	"github.com/Chasingbro/ctftutor/agenthub/cli"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/Chasingbro/ctftutor/probe"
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
	ctx := context.WithValue(context.Background(), checkpointAttemptOnly{}, true)
	for _, cp := range cps {
		if checkpointProbeType(cp) != probe.TypeFlagMatch {
			continue
		}
		run, err := s.runCheckpoint(ctx, task, &cp, cand)
		if err == nil && run.Pass {
			accepted, saveErr := s.m.pg.SetAgentSessionFlagMatch(sess, cand, run.ResultID)
			if saveErr != nil || !accepted {
				return res
			}
			s.recordCheckpointFact(task, &cp)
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
			if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceDispatch, cand, nil); regErr != nil &&
				!errors.Is(regErr, db.ErrFlagReviewPending) {
				log.Printf("[flag-review] task %d 登记派题候选失败: %v", taskID, regErr)
			}
			return r
		}
	}
	// 回复里已写出的具体候选即使本地探针没命中，也要登记给人验证：外部 agent
	// 的结论只作候选来源，平台结论才是终局。登记会暂停本题自动解题。
	if len(candidates) > 0 {
		if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceDispatch, candidates[0], nil); regErr != nil &&
			!errors.Is(regErr, db.ErrFlagReviewPending) {
			log.Printf("[flag-review] task %d 登记派题候选失败: %v", taskID, regErr)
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
		ConnectionID int64  `json:"connection_id"`
		TaskID       int64  `json:"task_id"`
		RequestID    string `json:"request_id,omitempty"`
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
	// 候选 flag 待人工平台验证：自动解题（含外部派题）一律不再新派发。
	if pending, err := s.m.pg.PendingTaskFlagReview(req.TaskID); err == nil && pending != nil {
		writeErr(w, 409, "本题有候选 flag 待人工平台验证，自动解题已暂停；回填结论后才可重新派发")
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
	if cli.IsCLIKind(conn.AdapterKind) {
		s.ahDispatchCLI(w, r, conn, req.TaskID, req.RequestID)
		return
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

// ---------- CLI 智能体派发（P3） ----------

// buildCLIDispatchPrompt 组装 CLI 首条 stdin 消息：题卡摘要 + MCP 工具指引。
// 不给 expected flag，也不给探针 spec 原文。
func buildCLIDispatchPrompt(task *db.Task, card db.ChallengeCard, cps []db.Checkpoint) string {
	var b strings.Builder
	b.WriteString("你是一名 CTF 解题智能体，本机运行。解题所需的题目信息可通过 MCP 工具读取。\n\n")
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
	if card.Category != "" {
		b.WriteString("- 赛道: " + card.Category + "\n")
	}
	if card.Difficulty != "" {
		b.WriteString("- 难度: " + card.Difficulty + "\n")
	}
	if card.ConnectionInfo != "" {
		b.WriteString("- 连接信息: " + card.ConnectionInfo + "\n")
	}
	if len(cps) > 0 {
		b.WriteString("- checkpoint: ")
		ids := make([]string, 0, len(cps))
		for _, cp := range cps {
			ids = append(ids, cp.ID)
		}
		b.WriteString(strings.Join(ids, ", ") + "\n")
	}
	b.WriteString("\n## 工具（MCP，均以本会话身份调用）\n")
	b.WriteString("- get_task_brief：题卡、checkpoint、scope、附件名\n")
	b.WriteString("- list_scope：允许出站的 host/CIDR\n")
	b.WriteString("- probe：运行确定性探针（flag 类必须走 submit_flag）\n")
	b.WriteString("- submit_flag：提交 flag，由本地探针裁决\n")
	b.WriteString("- report_progress：上报阶段\n")
	b.WriteString("- extend_env：平台题环境续期\n")
	b.WriteString("- get_attachment：按名称读取附件内容\n")
	b.WriteString("\n## 纪律\n")
	b.WriteString(agentGuidance + "\n")
	b.WriteString("不要尝试访问 brief/list_scope 之外的地址；退出码 0 不等于解出，必须经 submit_flag 得到 matched。\n")
	return b.String()
}

// hasArg 判断 argv 是否已包含某个 flag。
func hasArg(argv []string, flag string) bool {
	for _, a := range argv {
		if a == flag {
			return true
		}
	}
	return false
}

// cliProcessEnv 拼 CLI 子进程环境：连接自定义 env + MCP 通道。
// MCP 的 URL 与令牌只走环境变量，不进 argv、不进日志、不进 turns。
func cliProcessEnv(conn db.AgentConnection, tok, mcpBaseURL string) []string {
	env := []string{}
	if strings.TrimSpace(conn.EnvJSON) != "" {
		var m map[string]string
		if json.Unmarshal([]byte(conn.EnvJSON), &m) == nil {
			for k, v := range m {
				env = append(env, k+"="+v)
			}
		}
	}
	env = append(env, "CTFTUTOR_MCP_URL="+mcpBaseURL+"/mcp", "CTFTUTOR_MCP_TOKEN="+tok)
	return env
}

// redactedToolInput 替换可能含 flag 明文的工具入参。
const redactedToolInput = "[已脱敏]"

// redactToolEvents 在落库前脱敏工具事件：
//   - submit_flag / probe 的入参本身就是候选明文，整体替换；
//   - 其余工具（Bash/PowerShell/curl 等）按内容兜底：Bearer 令牌与 flag{...}
//     形态一律打码（agent 可能把配置里的令牌或题面 flag 写进命令）。
//
// Output 本实现不采集，统一清空。
func redactToolEvents(events []agenthub.ToolEvent) []agenthub.ToolEvent {
	out := make([]agenthub.ToolEvent, 0, len(events))
	for _, ev := range events {
		if strings.Contains(ev.Name, "submit_flag") || strings.Contains(ev.Name, "probe") {
			ev.Input = redactedToolInput
		} else {
			ev.Input = redactToolText(ev.Input)
		}
		ev.Output = ""
		out = append(out, ev)
	}
	return out
}

var (
	tokenPattern = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/-]{16,}`)
	flagPattern  = regexp.MustCompile(`(?i)flag\{[^}\s]{1,200}\}`)
)

// redactToolText 对任意工具文本做凭据/flag 兜底打码。credentialPatterns 与门禁
// 共用同一份形态表：门禁拒绝的密钥类别，落库/日志也必须同样打码。
func redactToolText(s string) string {
	s = tokenPattern.ReplaceAllString(s, "${1}"+redactedToolInput)
	for _, p := range credentialPatterns {
		s = p.re.ReplaceAllString(s, redactedToolInput)
	}
	return flagPattern.ReplaceAllString(s, "flag{"+strings.Trim(redactedToolInput, "[]")+"}")
}

// verifyCLICompletionEvidence 只重验本地平台账本与已验证的 flag 候选，不改会话
// 状态。文件、predicate、port_open 在退出时不自动执行；任一不支持的 checkpoint
// 都阻止结算，避免 CLI 产物或退出事件触发新的文件读取、命令或网络访问。
func (s *Server) verifyCLICompletionEvidence(sess db.AgentSession) bool {
	if sess.Kind != "cli" || sess.TaskID == nil ||
		(sess.Status != "open" && sess.Status != "awaiting_reply" && sess.Status != "done") {
		return false
	}
	taskID := *sess.TaskID
	_, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || mode != challengeModeSolve {
		return false
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil || len(cps) == 0 {
		return false
	}
	// Preflight the entire set before running anything. A nonempty verified
	// candidate prevents flag_match from falling back to spec.value or a file.
	for _, cp := range cps {
		switch checkpointProbeType(cp) {
		case probe.TypePlatformSubmission:
		case probe.TypeFlagMatch:
			if sess.FlagProbeID == nil || *sess.FlagProbeID <= 0 || sess.FlagCandidate == "" {
				return false
			}
		default:
			return false
		}
	}
	task, err := s.ahTaskForProbe(taskID)
	if err != nil || task == nil {
		return false
	}
	for i := range cps {
		candidate := ""
		if checkpointProbeType(cps[i]) == probe.TypeFlagMatch {
			candidate = sess.FlagCandidate
		}
		run, err := s.runCheckpoint(context.Background(), task, &cps[i], candidate)
		if err != nil || !run.Pass {
			return false
		}
	}
	return true
}

// completeTaskIfEvidenceDone 用任务上任一已结算 cli 会话的证据收尾：兄弟运行
// 留下的完整证据不能因为本运行自己没有证据就作废。exceptSessionID 从存活守卫
// 中排除——调用者的进程已经退出（或即将被记为失败），不该再由它挡住结算。
func (s *Server) completeTaskIfEvidenceDone(taskID, exceptSessionID int64) bool {
	sessions, err := s.m.pg.ListDoneCLISessionsWithEvidence(taskID)
	if err != nil {
		// The skip must be visible instead of silently looking like "no evidence".
		log.Printf("[agenthub] 任务 %d 读取已结算 cli 会话失败，暂不改写任务终态: %v", taskID, err)
		return false
	}
	settled := false
	for _, sess := range sessions {
		if s.verifyCLICompletionEvidence(sess) {
			settled = true
			break
		}
	}
	if !settled {
		return false
	}
	// An old run must never overwrite a new run: while another cli session still
	// has a live process on this task, the task terminal state belongs to that
	// run. DB rows alone are not evidence — a crashed instance leaves its session
	// open forever, so only sessions the supervisor is actually running count.
	ids, err := s.m.pg.ListActiveCLISessionIDs(taskID, exceptSessionID)
	if err != nil {
		log.Printf("[agenthub] 任务 %d 查询其它活跃会话失败，暂不改写任务终态: %v", taskID, err)
		return false
	}
	live := make([]int64, 0, len(ids))
	for _, id := range ids {
		if s.cliSup().Running(id) {
			live = append(live, id)
		}
	}
	// Preserve any task terminal state that won a concurrent timeout/completion;
	// the live-session guard is part of the same statement so no run can slip in
	// between the liveness check and the write.
	won, err := s.m.SetTaskStatusGuardedUnlessLive(strconv.FormatInt(taskID, 10), live)
	if err != nil {
		return false
	}
	if !won && len(live) > 0 {
		log.Printf("[agenthub] 任务 %d 仍有存活 cli 会话 %v，保持未完成", taskID, live)
	}
	return won
}

// reconcileCLISessionCompletion 先把自己的 checkpoint 证据落成 done，再把任务
// 交给「任一已结算会话」的证据池收尾。
func (s *Server) reconcileCLISessionCompletion(sess db.AgentSession, run cliRun) bool {
	if !s.verifyCLICompletionEvidence(sess) {
		return false
	}
	// CLI 结算路径也登记会话已带出的候选：submit_flag 命中若只写了会话证据
	// （旧版本或登记失败），这里补登记；同一候选幂等，人的验证队列不因进程退出而漏。
	if sess.TaskID != nil && strings.TrimSpace(sess.FlagCandidate) != "" {
		if task, err := s.ahTaskForProbe(*sess.TaskID); err == nil && task != nil {
			if _, _, regErr := s.registerFlagCandidate(task, db.FlagReviewSourceSubmitFlag, sess.FlagCandidate, nil); regErr != nil &&
				!errors.Is(regErr, db.ErrFlagReviewPending) {
				log.Printf("[flag-review] 会话 %d 结算时登记候选失败: %v", sess.ID, regErr)
			}
		}
	}
	// 证据成立也要按租约守卫落 done：丢失租约的旧运行不能再宣布完成。
	// 会话已在 submit_flag 命中时落 done 的，视为同一终态，继续尝试任务结算。
	won, err := s.m.pg.CloseAgentRun(sess.ID, run.Owner, run.Epoch, "done", "evidence_verified")
	if err != nil {
		return false
	}
	if !won {
		current, gerr := s.m.pg.AgentSessionByID(sess.ID)
		if gerr != nil || current.Status != "done" {
			return false
		}
	}
	s.completeTaskIfEvidenceDone(*sess.TaskID, sess.ID)
	return true
}

// cliRun 是一次 CLI 执行的租约身份：owner 是服务实例，epoch 在取得执行权时分配。
// Remote=true 表示连接器执行的 Windows 运行：本机没有进程，只有 session+epoch 租约。
type cliRun struct {
	SessionID int64
	Owner     string
	Epoch     int64
	Remote    bool
	Deadline  time.Time
}

// agentLeaseRenew 是租约续期间隔；TTL 是它的数倍，短暂抖动不会误判失租。
const agentLeaseRenew = time.Minute

// watchAgentLease 在进程存活期间续租；续租失败说明运行已被取消/取代，停止进程树。
// Windows 运行没有平台本地进程可查（KTD6）：只按平台租约判断执行权，且不以此为由
// 取消运行——杀树由连接器按本机租约与停止命令执行。
func (s *Server) watchAgentLease(run cliRun) {
	ticker := time.NewTicker(agentLeaseRenew)
	defer ticker.Stop()
	for range ticker.C {
		if run.Remote {
			ok, err := s.m.pg.RenewAgentLease(run.SessionID, run.Owner, run.Epoch, db.DefaultAgentLeaseTTL)
			if err != nil {
				continue
			}
			if !ok {
				log.Printf("[agenthub] 会话 %d 已结束或失去租约，停止续租连接器运行", run.SessionID)
				return
			}
			continue
		}
		if !s.cliSup().Running(run.SessionID) {
			return
		}
		ok, err := s.m.pg.RenewAgentLease(run.SessionID, run.Owner, run.Epoch, db.DefaultAgentLeaseTTL)
		if err != nil {
			continue
		}
		if !ok {
			log.Printf("[agenthub] 会话 %d 失去租约，停止进程", run.SessionID)
			s.cliSup().Cancel(run.SessionID)
			return
		}
	}
}

// startCLIProcess 只负责解析命令/拼 argv/拉起进程（测试友好）。
func (s *Server) startCLIProcess(sessID int64, conn db.AgentConnection, prompt string, run cliRun) error {
	argv, err := cli.ParseCommand(conn.Command)
	if err != nil {
		return err
	}
	tok := s.issueAgentToken(sessID)
	mcpBase := s.mcpBaseURL()
	runtime := cli.RuntimeKindFor(conn.AdapterKind)
	var cleanup = func() {}
	env := cliProcessEnv(conn, tok, mcpBase)
	workdir := strings.TrimSpace(conn.Workdir)
	if workdir == "" {
		// 工作目录绝不能是 taskProbeDir（checkpoint 探针按该目录找 agent 产物），
		// 否则 agent 写文件即可自证 checkpoint。
		workdir = filepath.Join(s.dataDir, "agent-work", fmt.Sprintf("sess-%d", sessID))
		if err := os.MkdirAll(workdir, 0o755); err != nil {
			s.revokeAgentToken(sessID)
			return err
		}
	}
	stderrPath := ""
	switch runtime {
	case "claude":
		cfgPath, clean, cerr := writeAgentMCPConfig(mcpBase, s.dataDir, sessID, tok)
		if cerr != nil {
			s.revokeAgentToken(sessID)
			return cerr
		}
		cleanup = clean
		// 与 pi 一致：stderr 单独落文件，避免并进 stdout 被 stream-json 解析吞掉，
		// 启动失败时终态只剩一句「进程异常退出」而无从排障。
		stderrPath = filepath.Join(workdir, "client-stderr.log")
		if !hasArg(argv, "--mcp-config") {
			argv = append(argv, "--mcp-config", cfgPath)
		}
		if conn.BypassPerms && !hasArg(argv, "--dangerously-skip-permissions") {
			argv = append(argv, "--dangerously-skip-permissions")
		}
	case "pi":
		// 运行专属配置目录：不继承用户的会话/登录/扩展发现。MCP 走项目级 .pi/mcp.json，
		// 工作目录是本次运行独有且不含用户项目扩展。
		piDir := filepath.Join(s.dataDir, "agent-pi", fmt.Sprintf("sess-%d", sessID))
		if err := os.MkdirAll(piDir, 0o700); err != nil {
			s.revokeAgentToken(sessID)
			return err
		}
		// 运行目录隔离会同时隔离登录态；凭据只能由 runner 显式播种（环境变量指定
		// 来源目录），不自动继承用户整个 home。缺凭据时 pi 会以错误退出并留下 stderr。
		if seed := strings.TrimSpace(os.Getenv("CTF_PI_CONFIG_SEED")); seed != "" {
			if err := seedPiConfig(seed, piDir); err != nil {
				clearPiSeededConfig(piDir) // 部分复制失败也要回收已写入的副本
				s.revokeAgentToken(sessID)
				return err
			}
		}
		_, clean, cerr := writePiMCPConfig(mcpBase, workdir, tok)
		if cerr != nil {
			clearPiSeededConfig(piDir)
			s.revokeAgentToken(sessID)
			return cerr
		}
		piClean := clean
		// 退出/取消/重启都不许把登录态副本留在业务卷里（KTD5）：进程收尾时一并删除。
		cleanup = func() {
			piClean()
			clearPiSeededConfig(piDir)
		}
		env = append(env, "PI_CODING_AGENT_DIR="+piDir)
		if !hasArg(argv, "--mode") {
			argv = append(argv, "--mode", "json")
		}
		// 项目级 .pi/mcp.json 需显式信任（-a）；本项目目录只含本会话的 MCP 配置。
		if !hasArg(argv, "-a") && !hasArg(argv, "--approve") {
			argv = append(argv, "-a")
		}
		stderrPath = filepath.Join(workdir, "client-stderr.log")
	}
	timeout := time.Duration(conn.TimeoutMs) * time.Millisecond
	if conn.TimeoutMs <= 0 {
		timeout = 30 * time.Minute
	}
	stdout, err := s.cliSup().Start(sessID, SpawnConfig{
		Argv: argv, Stdin: prompt, Workdir: workdir, Env: env, Timeout: timeout, StderrPath: stderrPath,
		OnExit: func(exitErr error) {
			cleanup()
			s.revokeAgentToken(sessID)
			sess, gerr := s.m.pg.AgentSessionByID(sessID)
			if gerr != nil {
				return
			}
			if s.reconcileCLISessionCompletion(sess, run) {
				return
			}
			switch sess.Status {
			case "done", "canceled", "interrupted":
				return // 裁决/取消路径已定终态
			}
			// 终态按 owner+epoch 守卫：旧实例或迟到回调不能覆盖新运行。
			reason := "not_solved"
			if exitErr != nil {
				reason = "process_error"
			}
			won, err := s.m.pg.CloseAgentRun(sessID, run.Owner, run.Epoch, "failed", reason)
			if err != nil || !won {
				return
			}
			if excerpt := readRedactedStderr(stderrPath, 4096); excerpt != "" {
				_, _ = s.m.pg.InsertAgentTurn(sessID, "system", "客户端 stderr:\n"+excerpt, nil, 0)
			}
			if exitErr != nil {
				_, _ = s.m.pg.InsertAgentTurn(sessID, "system", "CLI 进程异常退出", nil, 0)
			} else {
				_, _ = s.m.pg.InsertAgentTurn(sessID, "system", "CLI 进程退出但未确认全部 checkpoint 通过", nil, 0)
			}
			// 兄弟会话可能已持有完整证据：任务由那份证据结算，本会话自身没通过。
			if sess.TaskID != nil {
				s.completeTaskIfEvidenceDone(*sess.TaskID, sessID)
			}
		},
	})
	if err != nil {
		cleanup()
		s.revokeAgentToken(sessID)
		return err
	}
	go s.readCLIStreamFor(sessID, runtime, stdout, run)
	return nil
}

// readCLIStreamFor 按运行协议分流解析；未声明协议的 custom 命令沿用 Claude 解析（既有能力）。
func (s *Server) readCLIStreamFor(sessID int64, runtime string, stdout io.Reader, run cliRun) {
	if runtime == "pi" {
		s.readPiStream(sessID, stdout, run)
		return
	}
	s.readCLIStream(sessID, stdout)
}

// readPiStream 解析 pi JSONL：session 头记原生 id，message_end 落 assistant 回合。
func (s *Server) readPiStream(sessID int64, stdout io.Reader, run cliRun) {
	col := &cli.PiCollector{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		ev, ok := cli.ParsePiLine(sc.Bytes())
		if !ok {
			continue
		}
		if ev.Type == "session" && run.Owner != "" {
			_ = s.m.pg.SetAgentNativeSessionID(sessID, run.Owner, run.Epoch, ev.SessionID)
		}
		for _, rec := range col.Feed(ev) {
			var events []byte
			if len(rec.ToolEvents) > 0 {
				events, _ = json.Marshal(redactToolEvents(rec.ToolEvents))
			}
			_, _ = s.m.pg.InsertAgentTurn(sessID, rec.Role, rec.Content, events, 0)
			if run.Owner != "" {
				_ = s.m.pg.TouchAgentOutput(sessID, run.Owner, run.Epoch)
			}
		}
	}
	if err := sc.Err(); err != nil && run.Owner != "" {
		_, _ = s.m.pg.InsertAgentTurn(sessID, "system", "客户端输出流错误，后续事件可能缺失", nil, 0)
	}
}

// readCLIStream 逐行解析 stream-json 并落 assistant 回合；读尽后收尾进程。
func (s *Server) readCLIStream(sessID int64, stdout io.Reader) {
	acc := &cli.TurnAccumulator{}
	flush := func() {
		for _, rec := range acc.Flush() {
			var events []byte
			if len(rec.ToolEvents) > 0 {
				events, _ = json.Marshal(redactToolEvents(rec.ToolEvents))
			}
			_, _ = s.m.pg.InsertAgentTurn(sessID, rec.Role, rec.Content, events, 0)
		}
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		ev, ok, err := cli.ParseClaudeLine(sc.Bytes())
		if err != nil || !ok {
			continue
		}
		acc.Feed(ev)
		if ev.Type == "result" || ev.Type == "message" || ev.Type == "text" || ev.Type == "tool" {
			flush()
		}
	}
	flush()
}

// ahDispatchCLI 派发到 CLI 智能体：环境前置 → 建会话 → 令牌/配置 → spawn →
// 流式落 turns；收尾由 OnExit 统一处理。
func (s *Server) ahDispatchCLI(w http.ResponseWriter, r *http.Request, conn db.AgentConnection, taskID int64, requestID string) {
	// Windows 连接先过平台闸门（owner 可见性、电脑绑定、连接级授权，U5/AE5），
	// 未通过时不启动平台环境、不登记会话。进程由连接器 claim 后在本机创建（KTD6）。
	if conn.ExecutionLocation == "windows_connector" {
		v, _ := viewerFrom(r)
		if status, code, msg := ConnectorDispatchGate(conn, v.ID); status != 0 {
			writeJSON(w, status, map[string]any{"error": msg, "code": code})
			return
		}
	}
	// 平台题：环境未运行则先启动（失败即 409，不带着无效地址派题）。
	if pc, ok, err := s.m.pg.PlatformChallengeByTask(taskID); err == nil && ok && pc.EnvironmentStatus != "running" {
		if _, e := s.startPlatformEnvironment(r.Context(), pc); e != nil {
			writeErr(w, 409, "平台环境启动失败: "+platformErrCode(e))
			return
		}
	}
	dbTask, err := s.m.pg.GetTask(taskID)
	if err != nil || dbTask == nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	// 与远程派题同一道闸门：待人工验证期间不启动新的 CLI 运行。
	if pending, err := s.m.pg.PendingTaskFlagReview(taskID); err == nil && pending != nil {
		writeErr(w, 409, "本题有候选 flag 待人工平台验证，自动解题已暂停；回填结论后才可重新派发")
		return
	}
	// Windows 本机连接器（已过上面的闸门）：只登记会话与启动授权，进程在 Windows
	// 主机创建，平台侧不解析 command、不 spawn 本地进程（U5/KTD6）。
	if conn.ExecutionLocation == "windows_connector" {
		s.ahDispatchConnectorRun(w, r, conn, taskID, dbTask, requestID)
		return
	}
	// 隔离执行器（container/linux_vm）：同样只登记会话、环境与启动授权，
	// 实例由受信管理器创建；未登记或未就绪一律拒绝，绝不回退宿主执行。
	if db.IsIsolatedExecutionLocation(conn.ExecutionLocation) {
		viewer, _ := viewerFrom(r)
		if status, code, msg := IsolatedDispatchGate(conn, viewer.ID); status != 0 {
			writeJSON(w, status, map[string]any{"error": msg, "code": code})
			return
		}
		s.ahDispatchIsolatedRun(w, r, conn, taskID, dbTask, requestID)
		return
	}
	if _, err := cli.ParseCommand(conn.Command); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 与内置派发共用同一个范围闸门：环境启动后的最终地址未授权时不得 spawn。
	probeTask := &Task{ID: strconv.FormatInt(taskID, 10), ExpID: dbTask.ExplorationID}
	if dErr := s.ensureChallengeScope(probeTask, card, false); dErr != nil {
		out := map[string]any{"error": dErr.message}
		if dErr.host != "" {
			out["target_host"] = dErr.host
		}
		writeJSON(w, dErr.status, out)
		return
	}
	title := dbTask.Name
	if title == "" {
		title = "task-" + strconv.FormatInt(taskID, 10)
	}
	v, _ := viewerFrom(r)
	res, err := s.AdmitSolveRun(AdmitSolveRunRequest{
		ConnID:      conn.ID,
		TaskID:      taskID,
		Kind:        "cli",
		RuntimeKind: cli.RuntimeKindFor(conn.AdapterKind),
		Title:       title,
		CreatedBy:   v.ID,
		Owner:       s.instanceID,
		RequestID:   strings.TrimSpace(requestID),
		Strategy:    executor.StrategyDirectCLI,
	})
	if err != nil {
		if errors.Is(err, db.ErrTaskBusy) {
			writeErr(w, http.StatusConflict, "任务已有进行中的执行，请等待结束或取消后再派发")
			return
		}
		// 准入层闸门兜住上面检查之后才登记的候选：同样按等待人工结论返回 409。
		if errors.Is(err, db.ErrFlagReviewPending) {
			writeErr(w, http.StatusConflict, "本题有候选 flag 待人工平台验证，自动解题已暂停；回填结论后才可重新派发")
			return
		}
		writeErr(w, 500, "创建会话失败: "+err.Error())
		return
	}
	sessID := res.SessionID
	run := cliRun{SessionID: sessID, Owner: s.instanceID, Epoch: 1}
	if err := s.startCLIProcess(sessID, conn, buildCLIDispatchPrompt(dbTask, card, cps), run); err != nil {
		_, _ = s.m.pg.CloseAgentRun(sessID, run.Owner, run.Epoch, "failed", "spawn_error")
		writeErr(w, 500, "启动 CLI 进程失败: "+err.Error())
		return
	}
	go s.watchAgentLease(run)
	detail, _ := json.Marshal(map[string]any{"task_id": taskID, "connection_id": conn.ID, "kind": "cli"})
	_ = s.m.pg.InsertPlatformAudit("agenthub_dispatch_created", v.ID, "agent_session", sessID, string(detail))
	writeJSON(w, 200, map[string]any{"session_id": sessID, "session_status": "running"})
}
