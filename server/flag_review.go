package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
)

// 候选 flag 人工平台验证（writeup 复核链路）。
//
// 流程：真实通路（submit_flag 工具 / 人工探针 / 派题回复 / 协作 finding /
// 产出捕获）登记候选 → 自动解题暂停 → 报告展示候选 → owner 自行去平台提交并
// 回填结论。服务端不自动外部提交；只有 accepted 能把任务落 done，pending /
// rejected 都会被完成判定和终态写入挡下。候选明文只存在 platformBox 密文里，
// 不进日志、不进 MCP、不进普通 DTO。

const (
	maxFlagReviewFeedbackRunes = 2000
	// flagReviewFeedbackPlaceholder 在精确脱敏所需的题卡或历史候选取不到时整体
	// 替换人工反馈：只剩通用规则就会漏掉无格式候选（十六进制口令、自定义
	// token），所以宁可整段不展示，也不把原文带进事实与活动。
	flagReviewFeedbackPlaceholder = "反馈内容暂不可安全展示，请查看报告中的人工反馈"
	// maxFlagCaptureBytes 限制产出捕获的扫描窗口：flag 出现在工具输出尾部很常见，
	// 但没必要为一条巨型输出反复编译正则。
	maxFlagCaptureBytes = 64 << 10
)

var (
	flagReviewPendingCause = agent.Causef("flag_review_pending", "候选 flag 待人工平台验证",
		"本题已登记候选 flag，等待 owner 自行去平台提交并回填结论。本次自动解题（Planner/Worker/外部协作/CLI）已暂停，"+
			"主会话仍可查看 writeup 与报告；结论为 accepted 后才继续收尾")
	flagReviewAcceptedCause = agent.Causef("flag_review_accepted", "人工平台验证通过",
		"人工已在平台确认候选 flag 通过并把任务落为 done；正在运行的自动解题已全部停止")
)

// flagReviewView 是 writeup 接口里的复核视图。candidate 是平台提交所需的明文，
// 只出现在这里；reviewed_at 在 pending 时省略。
type flagReviewView struct {
	ID         int64      `json:"id"`
	State      string     `json:"state"`
	Candidate  string     `json:"candidate"`
	Source     string     `json:"source"`
	Feedback   string     `json:"feedback"`
	CreatedAt  time.Time  `json:"created_at"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
}

// registerFlagReviewRoutes 挂复核接口，并把产出捕获接到引擎活动写入点。
// Handler() 幂等：重复注册只是覆盖同一回调，不会重复登记。
func (s *Server) registerFlagReviewRoutes(mux *http.ServeMux) {
	// 裸 Server（只装配 m/jwtKey 的测试或窄接口）没有引擎：接线跳过，捕获关闭。
	if s.engine != nil {
		s.engine.SetFlagCapture(s.scanActivityFlagCandidate, s.registerCapturedFlagCandidate)
	}
	mux.HandleFunc("GET /api/tasks/{id}/flag-review", s.getTaskFlagReview)
	mux.HandleFunc("POST /api/tasks/{id}/flag-review/{reviewId}", s.decideTaskFlagReview)
}

// GET /api/tasks/{id}/flag-review — 返回任务最新候选 flag 复核与历史记录（带明文供人工平台提交）。
func (s *Server) getTaskFlagReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.flagReviewAccessOwner(r, taskID) {
		writeJSON(w, http.StatusOK, map[string]any{
			"latest":  nil,
			"history": []flagReviewView{},
		})
		return
	}
	latest, history := s.flagReviewDTOs(task)
	writeJSON(w, http.StatusOK, map[string]any{
		"latest":  latest,
		"history": history,
	})
}

// flagReviewDTOs 返回最新一条复核与更早的历史（新记录在前）；没有记录时
// latest 为 nil、history 为空切片，保证 JSON 输出 [] 而不是 null。
func (s *Server) flagReviewDTOs(t *Task) (*flagReviewView, []flagReviewView) {
	history := []flagReviewView{}
	rows, err := s.m.pg.ListTaskFlagReviews(mustParseInt64(t.ID))
	if err != nil {
		log.Printf("[flag-review] task %s 读取复核记录失败: %v", t.ID, err)
		return nil, history
	}
	if len(rows) == 0 {
		return nil, history
	}
	for _, row := range rows[1:] {
		history = append(history, s.flagReviewViewOf(row))
	}
	latest := s.flagReviewViewOf(rows[0])
	return &latest, history
}

func (s *Server) flagReviewViewOf(row db.TaskFlagReview) flagReviewView {
	return flagReviewView{
		ID: row.ID, State: row.State, Candidate: s.decryptFlagReviewCandidate(row.FlagEnc),
		Source: row.Source, Feedback: row.Feedback, CreatedAt: row.CreatedAt, ReviewedAt: row.ReviewedAt,
	}
}

// decryptFlagReviewCandidate 解出候选明文；密钥或密文不可用时返回空串，不影响
// 复核状态展示（只记录任务无关的错误，绝不打印密文或明文）。
func (s *Server) decryptFlagReviewCandidate(enc string) string {
	box, err := s.platformBox()
	if err != nil {
		log.Printf("[flag-review] 读取候选 flag 密钥失败: %v", err)
		return ""
	}
	cand, err := box.Decrypt(enc)
	if err != nil {
		log.Printf("[flag-review] 候选 flag 解密失败: %v", err)
		return ""
	}
	return cand
}

// registerFlagCandidate 登记一个待人工验证的候选；created=false 表示同一候选
// 已登记过（幂等），或该题已有其他 pending（返回 ErrFlagReviewPending）。
func (s *Server) registerFlagCandidate(t *Task, source, candidate string, activityID *int64) (*db.TaskFlagReview, bool, error) {
	if s == nil || s.m == nil || t == nil {
		return nil, false, nil
	}
	cand := strings.TrimSpace(candidate)
	if cand == "" || strings.ContainsAny(cand, "\r\n") || utf8.RuneCountInString(cand) > 200 {
		return nil, false, nil
	}
	taskID := mustParseInt64(t.ID)
	if taskID <= 0 {
		return nil, false, nil
	}
	card, mode, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return nil, false, err
	}
	if mode != challengeModeSolve && mode != challengeModeCoach {
		return nil, false, nil
	}
	// 整场无人评测（多题连续求解）：豁免单题 flag 嗅探阻塞与人工确认结单。
	// 仅非阻塞记录到候选池供复盘追溯，绝不暂停运行中的 Worker 或把整场 40 题任务标 done。
	if card.Benchmark != nil && card.Benchmark.Enabled {
		_, _ = s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
			Candidate: cand,
			SolverID:  source,
			Status:    "recorded",
			FoundAt:   time.Now().Format(time.RFC3339),
		})
		s.emitFlagReviewNote(t, "已记录无人评测候选 flag（非阻塞，继续求解其余题目）")
		return nil, true, nil
	}
	owner := int64(1)
	if ownerID != nil && *ownerID > 0 {
		owner = *ownerID
	}
	box, err := s.platformBox()
	if err != nil {
		return nil, false, err
	}
	enc, err := box.Encrypt(cand)
	if err != nil {
		return nil, false, err
	}
	row, created, err := s.m.pg.CreateTaskFlagReview(db.FlagReviewCreate{
		TaskID: taskID, OwnerID: owner, FlagHMAC: box.FlagHMAC(cand), FlagEnc: enc,
		Source: source, ActivityID: activityID,
	})
	if err != nil {
		return nil, false, err
	}
	if !created {
		return row, false, nil
	}
	_, _ = s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
		Candidate: cand,
		ReviewID:  row.ID,
		SolverID:  source,
		Status:    "pending",
		FoundAt:   time.Now().Format(time.RFC3339),
	})
	pool := s.loadFlagPool(taskID)
	if pool.FlagMode == engine.FlagModeMulti {
		s.emitFlagReviewNote(t, "已登记多 Flag 候选（非堵塞，继续探索下一枚）")
		return row, true, nil
	}
	s.emitFlagReviewNote(t, "已登记候选 flag，等待人工平台验证；自动解题已暂停")
	s.suspendFlagReviewAutomation(t)
	return row, true, nil
}

// registerFlagCandidateNonBlocking 供多策略赛马与非堵塞默认候选路径使用：
// 写入 task_flag_reviews 与全局 flag_candidates.json，但不立即硬暂停运行中的 Agent。
func (s *Server) registerFlagCandidateNonBlocking(t *Task, source, candidate string, activityID *int64) (*db.TaskFlagReview, bool, error) {
	if s == nil || s.m == nil || t == nil {
		return nil, false, nil
	}
	cand := strings.TrimSpace(candidate)
	if cand == "" || strings.ContainsAny(cand, "\r\n") || utf8.RuneCountInString(cand) > 200 {
		return nil, false, nil
	}
	taskID := mustParseInt64(t.ID)
	if taskID <= 0 {
		return nil, false, nil
	}
	card, mode, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return nil, false, err
	}
	if mode != challengeModeSolve && mode != challengeModeCoach {
		return nil, false, nil
	}
	// 整场无人评测（多题连续求解）：豁免单题 flag 嗅探阻塞与人工确认结单。
	// 仅非阻塞记录到候选池供复盘追溯，绝不暂停运行中的 Worker 或把整场 40 题任务标 done。
	if card.Benchmark != nil && card.Benchmark.Enabled {
		_, _ = s.upsertFlagPoolCandidate(taskID, flagPoolEntry{
			Candidate: cand,
			SolverID:  source,
			Status:    "recorded",
			FoundAt:   time.Now().Format(time.RFC3339),
		})
		s.emitFlagReviewNote(t, "已记录无人评测候选 flag（非阻塞，继续求解其余题目）")
		return nil, true, nil
	}
	owner := int64(1)
	if ownerID != nil && *ownerID > 0 {
		owner = *ownerID
	}
	box, err := s.platformBox()
	if err != nil {
		return nil, false, err
	}
	enc, err := box.Encrypt(cand)
	if err != nil {
		return nil, false, err
	}
	row, created, err := s.m.pg.CreateTaskFlagReview(db.FlagReviewCreate{
		TaskID: taskID, OwnerID: owner, FlagHMAC: box.FlagHMAC(cand), FlagEnc: enc,
		Source: source, ActivityID: activityID,
	})
	if err != nil {
		return nil, false, err
	}
	return row, created, nil
}

// emitFlagReviewNote 写一条系统说明；没有探索图的最小 Task（探针/派题构造）跳过，
// 避免活动写入对 nil store 崩溃。说明文本永不含候选明文，也不经过候选扫描——
// 捕获登记自己产生的说明若再被扫描会递归。
func (s *Server) emitFlagReviewNote(t *Task, summary string) {
	if s == nil || t == nil || t.Store == nil {
		return
	}
	s.engine.emitSystemActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: summary})
}

// suspendFlagReviewAutomation 暂停一切自动解题：宿主引擎、协作 planner 与
// 外部派题/CLI 运行。主会话（用户主导）不受影响。
func (s *Server) suspendFlagReviewAutomation(t *Task) {
	if t == nil {
		return
	}
	s.engine.Pause(t.ID, flagReviewPendingCause)
	s.stopAutomatedAgentRuns(t)
}

// resumeAfterFlagReviewRejected 把人工反馈作为新的 planner 可见事实写回，解除
// 本轮等待并按既有准入恢复；用户此前手动暂停的任务保持暂停。反馈原文只留在
// 复核账本与报告视图里，事实与活动（含 SSE）写脱敏后的文本。
func (s *Server) resumeAfterFlagReviewRejected(t *Task, feedback string) {
	if t == nil {
		return
	}
	text := "人工平台验证未通过"
	if safe := s.redactFlagReviewFeedback(t, feedback); safe != "" {
		text += "：" + safe
	}
	if exp := s.m.pg.Exploration(t.ExpID); exp != nil {
		payload := map[string]any{"text": text, "flag_review": db.FlagReviewRejected}
		if _, err := exp.AddNode(db.KindFact, payload, 0, "confirmed", "human_review", nil); err != nil {
			log.Printf("[flag-review] task %s 写复核反馈事实失败: %v", t.ID, err)
		}
	}
	s.emitFlagReviewNote(t, text)

	lifecycle := t.lifecycleSnapshot()
	if lifecycle.Paused {
		// 用户暂停优先：反馈已入库，但不自动继续。
		s.engine.Pause(t.ID, agent.AbortPausedByUser)
		return
	}
	if isTerminalStatus(lifecycle.Status) {
		return
	}
	if _, err := s.admitTask(t, "resume"); err != nil {
		log.Printf("[flag-review] task %s 解除等待后恢复失败: %v", t.ID, err)
	}
}

// redactFlagReviewFeedback 把人工原文转成可进 planner 事实与活动流的安全文本：
// 先精确替换本题全部已知候选（含历史），再走 kbRedactor 的通用 flag / 凭据 /
// 靶场地址规则。题卡、历史候选或任一候选密文取不到时整体 fail closed，返回
// 安全占位——只靠通用规则会漏掉无格式候选。
func (s *Server) redactFlagReviewFeedback(t *Task, feedback string) string {
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		return ""
	}
	card, candidates, ok := s.flagReviewFeedbackInputs(t)
	if !ok {
		return flagReviewFeedbackPlaceholder
	}
	return flagReviewRedactor(card, candidates).Redact(feedback)
}

// flagReviewFeedbackInputs 收集精确脱敏所需的题卡与全部历史候选明文；任何一步
// 失败都返回 ok=false，由调用方整体隐藏反馈。
func (s *Server) flagReviewFeedbackInputs(t *Task) (db.ChallengeCard, []string, bool) {
	taskID := mustParseInt64(t.ID)
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		log.Printf("[flag-review] task %s 读题卡失败，反馈整体隐藏: %v", t.ID, err)
		return db.ChallengeCard{}, nil, false
	}
	rows, err := s.m.pg.ListTaskFlagReviews(taskID)
	if err != nil {
		log.Printf("[flag-review] task %s 读历史候选失败，反馈整体隐藏: %v", t.ID, err)
		return card, nil, false
	}
	box, err := s.platformBox()
	if err != nil {
		log.Printf("[flag-review] task %s 读取候选 flag 密钥失败，反馈整体隐藏: %v", t.ID, err)
		return card, nil, false
	}
	candidates := make([]string, 0, len(rows))
	for _, row := range rows {
		cand, err := box.Decrypt(row.FlagEnc)
		if err != nil {
			log.Printf("[flag-review] task %s 候选 flag 解密失败，反馈整体隐藏: %v", t.ID, err)
			return card, nil, false
		}
		if cand = strings.TrimSpace(cand); cand != "" {
			candidates = append(candidates, cand)
		}
	}
	return card, candidates, true
}

// flagReviewRedactor 在 kbRedactor 的通用规则前插入已知候选的精确替换：
// 不是 flag{} 形态的候选（十六进制串、口令式 token）同样要被抹掉。
func flagReviewRedactor(card db.ChallengeCard, candidates []string) *kbRedactor {
	red := newKBRedactor(card)
	precise := make([]*regexp.Regexp, 0, len(candidates))
	seen := map[string]bool{}
	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		// 题目不约束 flag 长度，短候选（口令式 token）也可能是真实答案，不能按
		// 长度跳过；只有空串会让 QuoteMeta 退化成匹配一切的空正则。
		if cand == "" || seen[cand] {
			continue
		}
		seen[cand] = true
		precise = append(precise, regexp.MustCompile(regexp.QuoteMeta(cand)))
	}
	red.flagRes = append(precise, red.flagRes...)
	return red
}

// finishFlagReviewAccepted 同步 accepted 已提交的 done：先把内存句柄与 DB 对齐，
// 再停掉其余自动工作。
func (s *Server) finishFlagReviewAccepted(t *Task) {
	if t == nil {
		return
	}
	if err := s.m.RefreshTaskLifecycle(t.ID); err != nil {
		log.Printf("[flag-review] task %s 同步完成状态失败: %v", t.ID, err)
	}
	s.engine.Pause(t.ID, flagReviewAcceptedCause)
	s.stopAutomatedAgentRuns(t)
	s.emitFlagReviewNote(t, "人工平台验证通过，候选 flag 已确认，任务完成")
}

// stopAutomatedAgentRuns 停掉该题的外部协作与 CLI 运行；已结束的会话不动。
func (s *Server) stopAutomatedAgentRuns(t *Task) {
	if t == nil || s.m == nil || s.m.pg == nil {
		return
	}
	taskID := mustParseInt64(t.ID)
	if ref := s.plannerWorkerRun(taskID); ref != nil {
		go s.engine.StopCollaborativePlanner(t.ID, ref.SessionID, ref.Epoch)
	}
	rows, err := s.m.pg.ListAgentSessionsByTask(taskID)
	if err != nil {
		log.Printf("[flag-review] task %s 读取派题会话失败: %v", t.ID, err)
		return
	}
	for _, row := range rows {
		if row.Kind != "cli" {
			continue
		}
		switch row.Status {
		case "done", "canceled", "failed":
			continue
		}
		sess, err := s.m.pg.AgentSessionByID(row.ID)
		if err != nil {
			continue
		}
		s.stopAgentRunAfterTerminal(sess, connector.RunFinalStatusCanceled, "flag_review_pending")
	}
}

// scanActivityFlagCandidate 在活动落库与广播之前扫描明确产出的 flag：只认工具
// 输出（tool_result）与最终结论（result），不认 thinking / 用户输入 / 意图示例，
// 也不从提示词或预期答案取值。summary 与 detail 一律脱敏，返回的记录不含候选；
// 题卡读不到时只按通用形态脱敏且不登记候选（失败安全，不泄漏也不假成功）。
func (s *Server) scanActivityFlagCandidate(t *Task, r db.Activity) (db.Activity, string) {
	if s == nil || s.m == nil || t == nil {
		return r, ""
	}
	if r.Kind != "tool_result" && r.Kind != "result" {
		return r, ""
	}
	if r.Summary == "" && r.Detail == "" {
		return r, ""
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(t.ID))
	if err != nil {
		red := newKBRedactor(db.ChallengeCard{})
		r.Summary = red.Redact(r.Summary)
		r.Detail = red.Redact(r.Detail)
		return r, ""
	}
	if mode != challengeModeSolve && mode != challengeModeCoach {
		return r, ""
	}
	cand := ""
	if !r.IsError {
		text := r.Detail
		if text == "" {
			text = r.Summary
		}
		if len(text) > maxFlagCaptureBytes {
			text = text[:maxFlagCaptureBytes]
		}
		cand = firstDeclaredFlagCandidate(text, card)
	}
	red := flagReviewRedactor(card, []string{cand})
	r.Summary = red.Redact(r.Summary)
	r.Detail = red.Redact(r.Detail)
	return r, cand
}

// registerCapturedFlagCandidate 在安全活动落库后登记候选，锚点用真实活动 id；
// 登记失败只记错误（不含候选明文），不伪造成功。
func (s *Server) registerCapturedFlagCandidate(t *Task, activityID int64, cand string) {
	if s == nil || s.m == nil || t == nil || cand == "" || activityID <= 0 {
		return
	}
	anchor := activityID
	if _, _, err := s.registerFlagCandidate(t, db.FlagReviewSourceActivityCapture, cand, &anchor); err != nil &&
		!errors.Is(err, db.ErrFlagReviewPending) {
		log.Printf("[flag-review] task %s 产出捕获登记失败 (activity=%d): %v", t.ID, activityID, err)
	}
}

// firstDeclaredFlagCandidate 复用题目 flag_regex，缺省回落到通用 flag{} 形态。
func firstDeclaredFlagCandidate(text string, card db.ChallengeCard) string {
	if pattern := strings.TrimSpace(card.FlagRegex); pattern != "" {
		if re, err := regexp.Compile(pattern); err == nil {
			if m := re.FindStringSubmatch(text); len(m) > 0 {
				if cand := strings.TrimSpace(m[len(m)-1]); cand != "" {
					return cand
				}
			}
		}
	}
	if re, err := regexp.Compile(genericFlagPattern); err == nil {
		return re.FindString(text)
	}
	return ""
}

// flagReviewAccessOwner 判定当前调用者能否回填结论：角色 owner 或该题归属人。
// 其余（含只读 coach）一律按 404 处理，避免探测验证记录。
func (s *Server) flagReviewAccessOwner(r *http.Request, taskID int64) bool {
	v, ok := viewerFrom(r)
	if !ok {
		return false
	}
	if v.isOwner() {
		return true
	}
	_, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return false
	}
	owner := int64(1)
	if ownerID != nil && *ownerID > 0 {
		owner = *ownerID
	}
	return v.ID == owner
}

// POST /api/tasks/{id}/flag-review/{reviewId} — owner 回填人工平台验证结论。
func (s *Server) decideTaskFlagReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.flagReviewAccessOwner(r, taskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	reviewID := mustParseInt64(r.PathValue("reviewId"))
	if reviewID <= 0 {
		writeErr(w, 400, "验证记录 id 无效")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		Decision string `json:"decision"`
		Feedback string `json:"feedback"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	decision := strings.TrimSpace(req.Decision)
	if decision != db.FlagReviewAccepted && decision != db.FlagReviewRejected {
		writeErr(w, 400, "decision 只能是 accepted / rejected")
		return
	}
	feedback := strings.TrimSpace(req.Feedback)
	if decision == db.FlagReviewRejected && feedback == "" {
		writeErr(w, 400, "rejected 需要填写反馈说明")
		return
	}
	if utf8.RuneCountInString(feedback) > maxFlagReviewFeedbackRunes {
		feedback = string([]rune(feedback)[:maxFlagReviewFeedbackRunes])
	}
	v, _ := viewerFrom(r)
	out, err := s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID: taskID, ReviewID: reviewID, ActorID: v.ID, Decision: decision, Feedback: feedback,
	})
	switch {
	case errors.Is(err, db.ErrFlagReviewNotFound):
		writeErr(w, 404, "验证记录不存在")
		return
	case errors.Is(err, db.ErrFlagReviewInvalid):
		writeErr(w, 400, "验证结论不合法")
		return
	case err != nil:
		log.Printf("[flag-review] task %s 保存验证结论失败: %v", task.ID, err)
		writeErr(w, 500, "保存验证结论失败")
		return
	}
	if !out.Changed {
		// 同一结论重复提交幂等；已确定的相反结论按 409 返回当前状态。
		if out.State == decision {
			writeJSON(w, 200, map[string]any{"state": out.State})
			return
		}
		writeJSON(w, 409, map[string]any{"error": "验证结论已确定，不能覆盖", "state": out.State})
		return
	}
	if decision == db.FlagReviewAccepted {
		s.finishFlagReviewAccepted(task)
	} else {
		s.resumeAfterFlagReviewRejected(task, feedback)
	}
	writeJSON(w, 200, map[string]any{"state": decision})
}
