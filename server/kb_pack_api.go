package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// kbPackStepMaxRunes 限制单个步骤字段的长度，避免把整段轨迹塞进一行。
const kbPackStepMaxRunes = 600

// kbPackMaxSteps 限制抽取出的步骤数，防止超长任务撑爆知识包。
const kbPackMaxSteps = 40

// extractKBPackDraft 从任务的探索轨迹与事实节点确定性抽取一个知识包草稿：
// 只做结构化归纳（观察/动作/结果），不调用模型、不猜测语义，因此可复跑、零成本。
// 输入是未截断的 activity 轨迹（TaskActivityFull）与事实/发现节点（Nodes）。
//
// 所有文本在拼接前都过 kbRedact：知识包会被「发布」进已发布知识库，外部 Agent 的
// kb_search 能检索到，flag / token / 凭据绝不能落进去。轨迹里的命令与输出常含
// 明文 flag（如 CTF2{...}），必须先打码再截断。
func extractKBPackDraft(title, summary string, acts []db.TaskActivityFullRow, nodes []*db.Node) db.KBPackDraft {
	draft := db.KBPackDraft{
		Title:   kbRedact(title),
		Summary: kbRedact(summary),
		Model:   "deterministic",
	}
	// 事实节点先落成「观察」步：confirmed 的 fact/finding 是解法骨架。
	stepNo := 0
	for _, n := range nodes {
		if n == nil || (n.Kind != "fact" && n.Kind != "finding") {
			continue
		}
		if n.State != "confirmed" {
			continue
		}
		sum, detail := kbFactText(n.Payload)
		if sum == "" {
			continue
		}
		stepNo++
		draft.Steps = append(draft.Steps, db.KBStep{
			StepNo:      stepNo,
			Title:       kbTruncate(kbRedact(fmt.Sprintf("%s #%d", kbKindLabel(n.Kind), n.ID)), 120),
			Observation: kbTruncate(kbRedact(sum), kbPackStepMaxRunes),
			Result:      kbTruncate(kbRedact(detail), kbPackStepMaxRunes),
			IsKeyStep:   n.Kind == "finding",
		})
		if stepNo >= kbPackMaxSteps {
			break
		}
	}
	// 再按轨迹补充「动作」步：成对的 tool_use / tool_result 记命令与结果。
	for _, a := range acts {
		if stepNo >= kbPackMaxSteps {
			break
		}
		if a.Kind != "tool_use" || a.IsError {
			continue
		}
		cmd := strings.TrimSpace(a.Input)
		if cmd == "" {
			cmd = strings.TrimSpace(a.Summary)
		}
		if cmd == "" {
			continue
		}
		stepNo++
		draft.Steps = append(draft.Steps, db.KBStep{
			StepNo: stepNo,
			Title:  kbTruncate(kbRedact(fmt.Sprintf("%s 调用", nonEmpty(a.Tool, "工具"))), 120),
			Action: kbTruncate(kbRedact(cmd), kbPackStepMaxRunes),
			Result: kbTruncate(kbRedact(strings.TrimSpace(a.Summary)), kbPackStepMaxRunes),
		})
	}
	return draft
}

// kbRedact 对将写入知识包的文本打码。知识包会被「发布」进已发布知识库，外部
// Agent 的 kb_search 能检索到，因此 flag / token / 凭据绝不能落进去。用多层：
//  1. broadFlagRe 覆盖任意 `PREFIX{suffix}`（前缀字母/数字/_/-，后缀不含空格花括号），
//     比 fusedFlagCandidateRe 宽，能吃 1CTF{...} 这类数字开头前缀与长后缀；
//  2. redactToolText 兜底 token / 凭据 / flag{} 形态。
//
// 注意：这是「降低泄漏概率」的启发式，不是完备性证明；发布前还会用任务已知 flag
// 做精确拒绝（见 publishKBPackHandler），编码/变形后的 flag 不会被当作无 flag。
var broadFlagRe = regexp.MustCompile(`\b[A-Za-z0-9][A-Za-z0-9_\-]{0,24}\{[^}\r\n]{2,400}\}`)

// bareBraceFlagRe 覆盖无前缀的 {...}（如 {abc123}），补 broadFlagRe 的盲区。
// 要求 8+ 字符且不含空格，避免把代码块 {...} 或短集合记法误判为 flag。
var bareBraceFlagRe = regexp.MustCompile(`\{[^\s{}]{8,200}\}`)

// bareBraceAnyRe 匹配任意无空格的裸花括号（≥4 字符），仅在「flag 上下文」下使用：
// 短于 8 字符的串单独不判定为 flag，但紧跟 flag / 提交 / 答案 等语义词时按 flag 处理。
// 4 字符下限避免把 {ok} / {x} 这类正常短记法误杀。
var bareBraceAnyRe = regexp.MustCompile(`\{[^\s{}]{4,200}\}`)

// flagContextRe 是 flag 专属语义词；命中其一才把邻近的短裸花括号当作 flag 脱敏。
// 刻意不含通用的 token / secret——它们在正常 API 文档里高频出现，会误伤合法内容。
var flagContextRe = regexp.MustCompile(`(?i)(flag|提交|答案|口令|密钥)`)

func kbRedact(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	s = broadFlagRe.ReplaceAllString(s, "[REDACTED_FLAG]")
	s = fusedFlagCandidateRe.ReplaceAllString(s, "[REDACTED_FLAG]")
	// flag 上下文的短裸花括号（< 8 字符，bareBraceFlagRe 不覆盖）：仅当本行/本段
	// 出现 flag / 提交 / 答案 等语义词时，把邻近裸花括号也按 flag 处理。
	if flagContextRe.MatchString(s) {
		s = bareBraceAnyRe.ReplaceAllString(s, "[REDACTED_FLAG]")
	}
	return redactToolText(s)
}

// kbFactText 从节点 payload 里取 summary / detail（兼容 text / evidence 字段）。
func kbFactText(raw json.RawMessage) (summary, detail string) {
	var p map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return "", ""
	}
	get := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := p[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	return get("summary", "text"), get("detail", "evidence")
}

func kbKindLabel(kind string) string {
	if kind == "finding" {
		return "突破"
	}
	return "事实"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func kbTruncate(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// extractTaskKBPack 读取任务轨迹与节点，抽取并落库一个知识包（review 态）。
// 已存在时返回已存在的包，幂等。
func (s *Server) extractTaskKBPack(taskID int64) (*db.KBPack, error) {
	task, err := s.m.pg.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("任务不存在")
	}
	if p, err := s.m.pg.KBPackByTask(taskID); err != nil {
		return nil, err
	} else if p != nil {
		return p, nil
	}
	store := s.m.pg.Exploration(task.ExplorationID)
	nodes, err := store.Nodes(2000)
	if err != nil {
		return nil, err
	}
	acts, err := s.m.pg.TaskActivityFull(task.ExplorationID, 2000)
	if err != nil {
		return nil, err
	}
	title := task.Name
	if strings.TrimSpace(title) == "" {
		title = fmt.Sprintf("任务 #%d 知识包", taskID)
	}
	draft := extractKBPackDraft(title, task.Goal, acts, nodes)
	if _, err := s.m.pg.CreateKBPack(taskID, task.ExplorationID, draft); err != nil {
		// 并发下已有知识包：回读返回，保持幂等。
		if p, e2 := s.m.pg.KBPackByTask(taskID); e2 == nil && p != nil {
			return p, nil
		}
		return nil, err
	}
	return s.m.pg.KBPackByTask(taskID)
}

// kbPackView 是知识包的对外视图：包元数据 + 步骤。
type kbPackView struct {
	Pack  *db.KBPack  `json:"pack"`
	Steps []db.KBStep `json:"steps"`
}

// registerKBPackRoutes 挂知识包抽取/查询/发布路由（owner 限定）与全局知识检索。
func (s *Server) registerKBPackRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/extract", s.extractKBPackHandler)
	mux.HandleFunc("GET /api/tasks/{id}/kb-pack", s.getKBPackHandler)
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/publish", s.publishKBPackHandler)
	mux.HandleFunc("POST /api/tasks/{id}/kb-pack/archive", s.archiveKBPackHandler)
	// 任务「会话」tab：当前任务命中知识库的统计（命中技能 + 命中知识节点）。
	mux.HandleFunc("GET /api/tasks/{id}/kb-hits", s.taskKBHitsHandler)
	// 任务无关的全局知识检索：知识库查看页用（已发布节点 + 已发布步骤 + skills）。
	mux.HandleFunc("GET /api/kb/search", s.kbSearchHandler)
}

// taskKBHitsView 是任务「会话」tab 的知识库命中统计：命中技能 + 命中知识节点。
type taskKBHitsView struct {
	Total     int                 `json:"total"`
	SkillHits []taskKBHitSkillRow `json:"skill_hits"`
	NodeHits  []taskKBHitNodeRow  `json:"node_hits"`
}

type taskKBHitSkillRow struct {
	Skill       string `json:"skill"`
	Calls       int    `json:"calls"`
	InvokeCalls int    `json:"invoke_calls"`
	SearchCalls int    `json:"search_calls"`
}

type taskKBHitNodeRow struct {
	NodeID   string `json:"node_id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Calls    int    `json:"calls"`
}

// taskKBHitsHandler 汇总当前任务命中的技能（skill_usage 按 task_id）与知识节点
// （task_kb_node_hits 按 task_id），按命中次数降序。total = 技能命中 + 节点命中。
func (s *Server) taskKBHitsHandler(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveKBPackTask(w, r)
	if !ok {
		return
	}
	skills, err := s.m.pg.SkillStatsByTask(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取技能命中失败: "+err.Error())
		return
	}
	nodeStats, err := s.m.pg.TaskKBNodeHitStats(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取知识节点命中失败: "+err.Error())
		return
	}
	view := taskKBHitsView{
		SkillHits: make([]taskKBHitSkillRow, 0, len(skills)),
		NodeHits:  make([]taskKBHitNodeRow, 0, len(nodeStats)),
	}
	for _, sk := range skills {
		view.SkillHits = append(view.SkillHits, taskKBHitSkillRow{
			Skill:       sk.Skill,
			Calls:       sk.Calls,
			InvokeCalls: sk.InvokeCalls,
			SearchCalls: sk.SearchCalls,
		})
		view.Total += sk.Calls
	}
	for _, ns := range nodeStats {
		row := taskKBHitNodeRow{NodeID: ns.NodeID, Calls: ns.Calls}
		if node, _ := s.m.pg.GetKBNode(ns.NodeID); node != nil {
			row.Name = node.Name
			row.Category = node.Category
			row.Kind = node.Kind
		} else {
			row.Name = ns.NodeID // 节点已删：退化显示 id
		}
		view.NodeHits = append(view.NodeHits, row)
		view.Total += ns.Calls
	}
	writeJSON(w, http.StatusOK, view)
}

// kbSearchHandler 提供任务无关的知识库检索：与 intel kb-matches 同源（DB+skills 合流），
// 但不绑定具体任务，供全局知识库查看页使用。query 为空时只返回已发布节点（含全部概念）。
func (s *Server) kbSearchHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	if limit > 50 {
		limit = 50
	}
	res, err := s.searchPublishedKBMerged(category, query, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "检索知识库失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// resolveKBPackTask 解析路径里的任务 id 并做归属校验：用仓库既有的
// canAccessTask（owner 直通 / 教练看学员 / 本人任务），越权与不存在都返回
// 404，不泄漏任务是否存在——与 resolveIntelTaskForRead 口径一致。
func (s *Server) resolveKBPackTask(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return 0, false
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return 0, false
	}
	if !s.canAccessTask(r, id) {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return 0, false
	}
	return id, true
}

func (s *Server) extractKBPackHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := s.resolveKBPackTask(w, r)
	if !ok {
		return
	}
	pack, err := s.extractTaskKBPack(id)
	if err != nil {
		writeErr(w, 500, "抽取知识包失败: "+err.Error())
		return
	}
	steps, _ := s.m.pg.KBPackSteps(pack.ID)
	writeJSON(w, 200, kbPackView{Pack: pack, Steps: steps})
}

func (s *Server) getKBPackHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := s.resolveKBPackTask(w, r)
	if !ok {
		return
	}
	pack, err := s.m.pg.KBPackByTask(id)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return
	}
	if pack == nil {
		writeJSON(w, 200, kbPackView{Pack: nil, Steps: []db.KBStep{}})
		return
	}
	steps, _ := s.m.pg.KBPackSteps(pack.ID)
	writeJSON(w, 200, kbPackView{Pack: pack, Steps: steps})
}

func (s *Server) publishKBPackHandler(w http.ResponseWriter, r *http.Request) {
	s.setKBPackStatusHandler(w, r, "published")
}

// kbPackContainsSecret 在发布前做一道精确拒绝：若知识包正文里出现该任务已验证明文
// flag，或出现任何形似 flag 的串，则拒绝发布。脱敏是启发式，这里用「任务已知 flag」
// 这个确定性事实兜底，防止正则变形漏网的明文被发布出去。
//
// 判据三层：
//  1. 任务已验证 flag 原文出现（最可靠，覆盖任何前缀/变形，因为就是那串字节）；
//  2. broadFlagRe（有前缀的 PREFIX{...}）；
//  3. bareBraceFlagRe（无前缀的 {...}，补 broadFlagRe 的盲区；要求 8+ 字符且无空格，
//     降低把正常代码块 / 集合记法误判的概率）。
//
// 已知边界：既无前缀、又短于 8 字符的裸花括号（如 {abc12}）不会被规则 3 命中，
// 除非它恰好就是该任务的已验证 flag（规则 1 兜住）。这是刻意取舍——放宽到 6 字符
// 会把过多正常 {...} 误判为阻塞发布；若某任务确实用这种短裸串作 flag 且未记 verified_flag，
// 需人工在发布前核对正文。
func (s *Server) kbPackContainsSecret(taskID, packID int64) bool {
	text := strings.Join(kbStepTexts(s.m.pg, packID), "\n")
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		if known := strings.TrimSpace(card.VerifiedFlag); known != "" && strings.Contains(text, known) {
			return true
		}
	}
	return broadFlagRe.MatchString(text) || bareBraceFlagRe.MatchString(text)
}

// kbStepTexts 把知识包各步骤的可见字段拼成文本列表，供发布前敏感扫描。
func kbStepTexts(pg *db.DB, packID int64) []string {
	steps, _ := pg.KBPackSteps(packID)
	out := make([]string, 0, len(steps)*5)
	for _, st := range steps {
		out = append(out, st.Title, st.Observation, st.Hypothesis, st.Action, st.Result)
	}
	return out
}

func (s *Server) archiveKBPackHandler(w http.ResponseWriter, r *http.Request) {
	s.setKBPackStatusHandler(w, r, "archived")
}

func (s *Server) setKBPackStatusHandler(w http.ResponseWriter, r *http.Request, status string) {
	if !s.requireOwner(w, r) {
		return
	}
	id, ok := s.resolveKBPackTask(w, r)
	if !ok {
		return
	}
	pack, err := s.m.pg.KBPackByTask(id)
	if err != nil || pack == nil {
		writeErr(w, 404, "知识包不存在")
		return
	}
	// 发布前做一次确定性脱敏拒绝：正文含任务已验证 flag 或形似 flag 串则不发布。
	if status == "published" && s.kbPackContainsSecret(id, pack.ID) {
		writeErr(w, 409, "知识包正文仍含疑似 flag，拒绝发布；请先重新抽取或清理")
		return
	}
	ok2, err := s.m.pg.SetKBPackStatus(pack.ID, status)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if !ok2 {
		writeErr(w, 409, "不允许的知识包状态迁移")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "status": status})
}
