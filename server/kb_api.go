package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// ── 请求/响应 DTO ──────────────────────────────────────────────

type kbGenerateReq struct {
	TaskID int64 `json:"task_id"`
}

type kbReviewReq struct {
	Action string `json:"action"`
	Notes  string `json:"notes"`
}

// kbStepPatch 的 writeup 字段用指针：老客户端不传这些字段时保持库里原值，
// 传空字符串才表示显式清空。
type kbStepPatch struct {
	StepNo           int                `json:"step_no"`
	Title            string             `json:"title"`
	Observation      string             `json:"observation"`
	Hypothesis       string             `json:"hypothesis"`
	Action           string             `json:"action"`
	Result           string             `json:"result"`
	ToolNodeID       string             `json:"tool_node_id"`
	ConceptIDs       []string           `json:"concept_ids"`
	ActivityIDs      []int64            `json:"activity_ids"`
	IsKeyStep        bool               `json:"is_key_step"`
	PredictionPrompt string             `json:"prediction_prompt"`
	PredictionAnswer string             `json:"prediction_answer"`
	Folded           bool               `json:"folded"`
	Goal             *string            `json:"goal"`
	Command          *string            `json:"command"`
	LogFull          *string            `json:"log_full"`
	LogTruncated     *bool              `json:"log_truncated"`
	LogFindings      *[]db.KBLogFinding `json:"log_findings"`
	Decision         *string            `json:"decision"`
}

type kbNodePatch struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Aliases  []string        `json:"aliases"`
	Teaching json.RawMessage `json:"teaching"`
}

type kbPatchReq struct {
	Title             string           `json:"title"`
	Summary           string           `json:"summary"`
	Report            *json.RawMessage `json:"report"`
	Steps             []kbStepPatch    `json:"steps"`
	Node              *kbNodePatch     `json:"node"`
	ExpectedUpdatedAt *string          `json:"expected_updated_at"`
}

type kbGraphNode struct {
	db.KBNode
	Role    string `json:"role,omitempty"`
	StepNos []int  `json:"step_nos,omitempty"`
}

type kbGraphResp struct {
	Nodes     []kbGraphNode `json:"nodes"`
	Edges     []db.KBEdge   `json:"edges"`
	Truncated bool          `json:"truncated,omitempty"`
}

// ── 权限 ──────────────────────────────────────────────────────

// kbCanReadTask：登录用户可读自己有权限的任务。
func (s *Server) kbCanReadTask(r *http.Request, taskID int64) bool {
	return s.canAccessTask(r, taskID)
}

// kbPackForManager 取 pack 并校验管理者身份；越权/不存在统一 404。
func (s *Server) kbPackForManager(w http.ResponseWriter, r *http.Request) (*db.KBPack, bool) {
	packID, err := strconv.ParseInt(r.PathValue("pack"), 10, 64)
	if err != nil || packID <= 0 {
		writeErr(w, 404, "知识包不存在")
		return nil, false
	}
	pack, err := s.m.pg.GetKBPack(packID)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return nil, false
	}
	if pack == nil || !s.isChallengeManager(r, pack.TaskID) {
		writeErr(w, 404, "知识包不存在")
		return nil, false
	}
	return pack, true
}

// ── 生成 ──────────────────────────────────────────────────────

// POST /api/kb/packs/generate — 为任务生成知识包草稿（异步）。
func (s *Server) generateKBPack(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	var req kbGenerateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TaskID <= 0 {
		writeErr(w, 400, "task_id 必填")
		return
	}
	taskIDStr := strconv.FormatInt(req.TaskID, 10)
	task, ok := s.m.Task(taskIDStr)
	if !ok || !s.canAccessTask(r, req.TaskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	if v.Role == db.RoleTrainee {
		writeErr(w, 403, "学员不能生成知识包")
		return
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(req.TaskID)
	if err != nil {
		writeErr(w, 500, "读取题目元数据失败: "+err.Error())
		return
	}
	if mode != "solve" && mode != "coach" {
		writeErr(w, 409, "只有 solve/coach 模式的任务可以生成知识包")
		return
	}
	cps, err := s.m.pg.ListCheckpoints(req.TaskID)
	if err != nil {
		writeErr(w, 500, "读取 checkpoint 失败: "+err.Error())
		return
	}
	if len(cps) == 0 {
		writeErr(w, 409, "本题没有 checkpoint，无法确认确定性成功")
		return
	}
	latest, err := s.m.pg.LatestProbePass(req.TaskID)
	if err != nil {
		writeErr(w, 500, "读取探针状态失败: "+err.Error())
		return
	}
	missing := make([]string, 0)
	for _, cp := range cps {
		if !latest[cp.ID] {
			missing = append(missing, cp.ID)
		}
	}
	if len(missing) > 0 {
		writeJSON(w, 409, map[string]any{"error": "checkpoint 未全部通过，不能提取知识包", "missing": missing})
		return
	}
	if n, berr := s.m.pg.ImportCLITurnsToActivity(r.Context(), task.ExpID, req.TaskID); berr != nil {
		log.Printf("[kb] 任务 %d 外部 CLI 轨迹导入失败: %v", req.TaskID, berr)
	} else if n > 0 {
		log.Printf("[kb] 任务 %d 导入外部 CLI 工具调用 %d 条", req.TaskID, n)
	}
	actN, err := s.m.pg.CountActivities(task.ExpID)
	if err != nil {
		writeErr(w, 500, "读取轨迹失败: "+err.Error())
		return
	}
	if actN == 0 {
		writeErr(w, 409, "没有可提取的解题轨迹")
		return
	}
	packs, err := s.m.pg.ListKBPacksByTask(req.TaskID)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return
	}
	for _, p := range packs {
		if p.Status == db.KBPackExtracting {
			writeErr(w, 409, "该任务已有提取任务在进行")
			return
		}
	}
	pack, err := s.startKBExtraction(task, card)
	if err != nil {
		writeErr(w, 500, "创建知识包失败: "+err.Error())
		return
	}
	writeJSON(w, 202, map[string]any{"pack_id": pack.ID, "status": pack.Status, "version": pack.Version})
}

// ── 列表 / 详情 / 审阅 / 编辑 ──────────────────────────────────

// GET /api/kb/packs?task_id= — 管理者看全部版本；学员只看已发布。
func (s *Server) listKBPacks(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	taskID, err := strconv.ParseInt(r.URL.Query().Get("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeErr(w, 400, "task_id 必填")
		return
	}
	if !s.kbCanReadTask(r, taskID) {
		writeErr(w, 404, "任务不存在")
		return
	}
	packs, err := s.m.pg.ListKBPacksByTask(taskID)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return
	}
	manager := s.isChallengeManager(r, taskID)
	out := make([]db.KBPack, 0, len(packs))
	for _, p := range packs {
		if !manager && p.Status != db.KBPackPublished {
			continue
		}
		out = append(out, p)
	}
	_ = v
	writeJSON(w, 200, map[string]any{"packs": out})
}

// GET /api/kb/packs/{pack} — 管理者看任意状态；学员只看已发布。
func (s *Server) getKBPack(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, 401, "未授权")
		return
	}
	packID, err := strconv.ParseInt(r.PathValue("pack"), 10, 64)
	if err != nil || packID <= 0 {
		writeErr(w, 404, "知识包不存在")
		return
	}
	pack, err := s.m.pg.GetKBPack(packID)
	if err != nil {
		writeErr(w, 500, "读取知识包失败: "+err.Error())
		return
	}
	if pack == nil || !s.kbCanReadTask(r, pack.TaskID) {
		writeErr(w, 404, "知识包不存在")
		return
	}
	if pack.Status != db.KBPackPublished && !s.isChallengeManager(r, pack.TaskID) {
		writeErr(w, 404, "知识包不存在")
		return
	}
	detail, err := s.m.pg.GetKBPackDetail(packID)
	if err != nil {
		writeErr(w, 500, "读取知识包内容失败: "+err.Error())
		return
	}
	writeJSON(w, 200, detail)
}

// POST /api/kb/packs/{pack}/review — 通过/驳回。发布前重跑确定性校验。
func (s *Server) reviewKBPack(w http.ResponseWriter, r *http.Request) {
	pack, ok := s.kbPackForManager(w, r)
	if !ok {
		return
	}
	v, _ := viewerFrom(r)
	var req kbReviewReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Action != "publish" && req.Action != "reject" {
		writeErr(w, 400, "action 只能是 publish 或 reject")
		return
	}
	if pack.Status != db.KBPackReview {
		writeErr(w, 409, "当前状态不可审阅")
		return
	}
	if req.Action == "publish" {
		detail, err := s.m.pg.GetKBPackDetail(pack.ID)
		if err != nil {
			writeErr(w, 500, "读取知识包失败: "+err.Error())
			return
		}
		valid, err := s.m.pg.ActivityIDsForTask(pack.ExplorationID)
		if err != nil {
			writeErr(w, 500, "读取轨迹编号失败: "+err.Error())
			return
		}
		card, _, _, err := s.m.pg.TaskChallengeMeta(pack.TaskID)
		if err != nil {
			writeErr(w, 500, "读取题目元数据失败: "+err.Error())
			return
		}
		if issues := kbPublishIssues(detail, newKBRedactor(card), valid); len(issues) > 0 {
			writeJSON(w, 422, map[string]any{"error": "发布前校验未通过", "issues": issues})
			return
		}
	}
	if err := s.m.pg.ReviewKBPack(pack.ID, req.Action, strings.TrimSpace(req.Notes), v.ID); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	status := db.KBPackPublished
	if req.Action == "reject" {
		status = db.KBPackArchived
	}
	writeJSON(w, 200, map[string]any{"ok": true, "status": status})
}

// kbPublishIssues 是发布前的硬校验：证据覆盖、teaching 完整、脱敏复查。
func kbPublishIssues(detail *db.KBPackDetail, red *kbRedactor, validActs map[int64]bool) []string {
	var issues []string
	if detail == nil {
		return []string{"知识包内容为空"}
	}
	if len(detail.Steps) == 0 {
		issues = append(issues, "没有步骤")
	}
	member := map[string]bool{}
	for _, n := range detail.Nodes {
		member[n.ID] = true
	}
	for _, st := range detail.Steps {
		valid := 0
		for _, id := range st.ActivityIDs {
			if validActs[id] {
				valid++
			}
		}
		if valid == 0 {
			issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 缺少有效 activity 证据")
		}
		if st.ToolNodeID != "" && !member[st.ToolNodeID] {
			issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 的工具节点不在子图中")
		}
		for _, c := range st.ConceptIDs {
			if !member[c] {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 引用了子图外的概念 "+c)
			}
		}
		// 逐字段扫描：拼接相邻字段会在边界处造出假命中（如 "token=" + 中文解读）。
		for _, text := range []string{st.Title, st.Observation, st.Hypothesis, st.Action, st.Result, st.PredictionPrompt, st.PredictionAnswer} {
			if hits := red.Scan(text); len(hits) > 0 {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 未脱敏："+strings.Join(hits, "、"))
				break
			}
		}
	}
	role := map[string]string{}
	evidence := map[string]json.RawMessage{}
	for _, pn := range detail.PackNodes {
		role[pn.NodeID] = pn.Role
		evidence[pn.NodeID] = pn.Evidence
	}
	for _, n := range detail.Nodes {
		if role[n.ID] == "introduced" {
			if len(db.ValidateKBTeaching(n.Kind, db.ParseKBTeaching(n.Teaching))) > 0 {
				issues = append(issues, "节点 "+n.ID+" 的 teaching 不完整")
			}
			if k := strings.TrimSpace(string(evidence[n.ID])); k == "" || k == "{}" {
				issues = append(issues, "节点 "+n.ID+" 缺少证据")
			}
		}
		// teaching 是 JSON，整段扫描会让前一字段末尾的 "flag{" 与后一字段的 "}"
		// 拼成假命中；解析后逐字段扫描，命中只报一次。
		for _, text := range kbNodeScanTexts(n) {
			if hits := red.Scan(text); len(hits) > 0 {
				issues = append(issues, "节点 "+n.ID+" 未脱敏："+strings.Join(hits, "、"))
				break
			}
		}
	}
	for _, e := range detail.Edges {
		if e.Kind == "uses" && len(strings.TrimSpace(string(e.Evidence))) <= 2 {
			issues = append(issues, "uses 边 "+e.SrcID+"→"+e.DstID+" 缺少证据")
		}
	}
	issues = append(issues, kbWriteupPublishIssues(detail, red)...)
	return issues
}

// kbNodeScanTexts 取节点中参与脱敏复查的自然语言字段。teaching 先解析再取，
// examples 只有编号与数字，不参与扫描。
func kbNodeScanTexts(n db.KBNode) []string {
	t := db.NormalizeKBTeaching(db.ParseKBTeaching(n.Teaching))
	texts := make([]string, 0, 6+len(t.Recognition)+len(t.Procedure)+len(t.Tools)+len(t.Pitfalls))
	texts = append(texts, n.Name, t.Definition)
	texts = append(texts, t.Recognition...)
	texts = append(texts, t.Procedure...)
	texts = append(texts, t.Tools...)
	texts = append(texts, t.Pitfalls...)
	return texts
}

// kbWriteupGateRequired reports whether a pack's format requires the v2+
// writeup gate. v1 packs predate the writeup fields and stay ungated; every
// later version is gated; an unknown non-empty version is gated (fail-closed)
// so bumping kbPromptVersion can never silently disable the gate.
func kbWriteupGateRequired(version string) bool {
	v := strings.TrimSpace(version)
	if v == "" || v == "kb-extract-v1" {
		return false
	}
	const prefix = "kb-extract-v"
	if strings.HasPrefix(v, prefix) {
		if n, err := strconv.Atoi(strings.TrimPrefix(v, prefix)); err == nil {
			return n >= 2
		}
	}
	return true
}

// kbWriteupPublishIssues 是 v2 知识包的 writeup 闸门：报告必填、日志必须带解读
// 与判断、长度上限、报告与步骤文本脱敏复查。v1 包返回 nil，保持原发布行为。
func kbWriteupPublishIssues(detail *db.KBPackDetail, red *kbRedactor) []string {
	if detail == nil || !kbWriteupGateRequired(detail.Pack.PromptVersion) {
		return nil
	}
	var issues []string
	report := db.ParseKBPackReport(detail.Pack.Report)
	issues = append(issues, db.ValidateKBPackReport(report, len(detail.Steps))...)
	if n := len([]rune(report.Goal)); n > kbReportGoalMaxRunes {
		issues = append(issues, "report.goal 超过 "+strconv.Itoa(kbReportGoalMaxRunes)+" 字")
	}
	if n := len([]rune(report.Conclusion)); n > kbReportConclusionMaxRunes {
		issues = append(issues, "report.conclusion 超过 "+strconv.Itoa(kbReportConclusionMaxRunes)+" 字")
	}
	for _, st := range detail.Steps {
		if n := len([]rune(st.Goal)); n > kbGoalMaxRunes {
			issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 的 goal 超过 "+strconv.Itoa(kbGoalMaxRunes)+" 字")
		}
		if n := len([]rune(st.Decision)); n > kbDecisionMaxRunes {
			issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 的 decision 超过 "+strconv.Itoa(kbDecisionMaxRunes)+" 字")
		}
		for _, f := range st.LogFindings {
			if len([]rune(f.Line)) > kbLogLineMaxRunes || len([]rune(f.Meaning)) > kbLogMeaningMaxRunes {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 的日志解读超过长度上限")
				break
			}
		}
		if !st.Folded {
			if st.LogFull != "" {
				if len(st.LogFindings) == 0 {
					issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 有日志但缺少日志解读")
				}
				if strings.TrimSpace(st.Decision) == "" {
					issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 有日志但缺少判断与下一步")
				}
			}
			// 有 activity 证据的步骤必须留下可复现的终端快照；纯推理步骤
			// 允许没有命令与日志，但目的与判断不能空。
			if len(st.ActivityIDs) > 0 && strings.TrimSpace(st.Command) == "" && strings.TrimSpace(st.LogFull) == "" {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 缺少命令或日志快照")
			}
			if len(st.ActivityIDs) == 0 && (strings.TrimSpace(st.Goal) == "" || strings.TrimSpace(st.Decision) == "") {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 纯推理步骤缺少目的或判断")
			}
		}
		for _, text := range []string{st.Goal, st.Command, st.LogFull, st.Decision} {
			if hits := red.Scan(text); len(hits) > 0 {
				issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 未脱敏："+strings.Join(hits, "、"))
				break
			}
		}
		for _, f := range st.LogFindings {
			for _, text := range []string{f.Line, f.Meaning} {
				if hits := red.Scan(text); len(hits) > 0 {
					issues = append(issues, "步骤 "+strconv.Itoa(st.StepNo)+" 的日志解读未脱敏："+strings.Join(hits, "、"))
					break
				}
			}
		}
	}
	if hits := kbScanPackTexts(red, nil, nil, nil, report, "", ""); len(hits) > 0 {
		issues = append(issues, "报告未脱敏："+strings.Join(hits, "、"))
	}
	return issues
}

// kbStepInputFromPatch 把 PATCH 的步骤合并进旧步骤：writeup 字段指针为 nil 时
// 沿用 old，非 nil 时以客户端显式值为准。
func kbStepInputFromPatch(st kbStepPatch, old *db.KBStep) db.KBStepInput {
	out := db.KBStepInput{
		StepNo: st.StepNo, Title: st.Title, Observation: st.Observation,
		Hypothesis: st.Hypothesis, Action: st.Action, Result: st.Result,
		ToolNodeID: st.ToolNodeID, ConceptIDs: st.ConceptIDs, ActivityIDs: st.ActivityIDs,
		IsKeyStep: st.IsKeyStep, PredictionPrompt: st.PredictionPrompt,
		PredictionAnswer: st.PredictionAnswer, Folded: st.Folded,
	}
	if old != nil {
		out.Goal = old.Goal
		out.Command = old.Command
		out.LogFull = old.LogFull
		out.LogTruncated = old.LogTruncated
		out.LogFindings = old.LogFindings
		out.Decision = old.Decision
	}
	if st.Goal != nil {
		out.Goal = *st.Goal
	}
	if st.Command != nil {
		out.Command = *st.Command
	}
	if st.LogFull != nil {
		out.LogFull = *st.LogFull
	}
	if st.LogTruncated != nil {
		out.LogTruncated = *st.LogTruncated
	}
	if st.LogFindings != nil {
		out.LogFindings = *st.LogFindings
	}
	if st.Decision != nil {
		out.Decision = *st.Decision
	}
	return out
}

// PATCH /api/kb/packs/{pack} — 审阅页编辑摘要、步骤与 draft 节点。
func (s *Server) patchKBPack(w http.ResponseWriter, r *http.Request) {
	pack, ok := s.kbPackForManager(w, r)
	if !ok {
		return
	}
	var req kbPatchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	// 先校验 node 再写库：否则 step 已提交、node 报 400，客户端无从得知半应用。
	if req.Node != nil {
		if strings.TrimSpace(req.Node.ID) == "" {
			writeErr(w, 400, "node.id 必填")
			return
		}
		if len(req.Node.Teaching) == 0 {
			req.Node.Teaching = json.RawMessage(`{}`)
		}
	}
	var steps []db.KBStepInput
	var detail *db.KBPackDetail
	if req.Steps != nil || req.Report != nil {
		d, err := s.m.pg.GetKBPackDetail(pack.ID)
		if err != nil {
			writeErr(w, 500, "读取知识包失败: "+err.Error())
			return
		}
		detail = d
	}
	if req.Steps != nil {
		oldByNo := make(map[int]db.KBStep, len(detail.Steps))
		for _, s := range detail.Steps {
			oldByNo[s.StepNo] = s
		}
		steps = make([]db.KBStepInput, 0, len(req.Steps))
		for _, st := range req.Steps {
			var old *db.KBStep
			if v, ok := oldByNo[st.StepNo]; ok {
				old = &v
			}
			steps = append(steps, kbStepInputFromPatch(st, old))
		}
	}
	// 报告编辑只对 v2+ 知识包开放；v1 模板没有 writeup 字段可写。
	if req.Report != nil {
		if !kbWriteupGateRequired(pack.PromptVersion) {
			writeErr(w, 409, "该知识包为 v1 模板，不支持整篇报告编辑")
			return
		}
		stepCount := len(detail.Steps)
		if steps != nil {
			stepCount = len(steps)
		}
		if issues := db.ValidateKBPackReport(db.ParseKBPackReport(*req.Report), stepCount); len(issues) > 0 {
			writeJSON(w, 422, map[string]any{"error": "报告校验未通过", "issues": issues})
			return
		}
	}
	patch := db.KBPackContentPatch{Steps: steps, Report: req.Report}
	// 空 title/summary 表示本次不改（010 的合并语义）。
	if req.Title != "" {
		patch.Title = &req.Title
	}
	if req.Summary != "" {
		patch.Summary = &req.Summary
	}
	if req.ExpectedUpdatedAt != nil {
		expected, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.ExpectedUpdatedAt))
		if err != nil {
			writeErr(w, 400, "expected_updated_at 必须是 RFC3339 时间")
			return
		}
		patch.ExpectedUpdatedAt = &expected
	}
	updatedAt, err := s.m.pg.UpdateKBPackContentV2(pack.ID, patch)
	if errors.Is(err, db.ErrKBPackConflict) {
		writeErr(w, 409, "知识包已被其他人修改，请刷新后重试")
		return
	}
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if req.Node != nil {
		if err := s.m.pg.UpdateDraftKBNode(req.Node.ID, req.Node.Name, req.Node.Aliases, req.Node.Teaching); err != nil {
			writeErr(w, 409, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "updated_at": updatedAt.Format(time.RFC3339Nano)})
}

// ── 学生端读取 ────────────────────────────────────────────────

// GET /api/kb/graph?pack_id= | ?scope=global&category=
func (s *Server) kbGraph(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, 401, "未授权")
		return
	}
	q := r.URL.Query()
	if raw := q.Get("pack_id"); raw != "" {
		packID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || packID <= 0 {
			writeErr(w, 400, "pack_id 无效")
			return
		}
		pack, err := s.m.pg.GetKBPack(packID)
		if err != nil {
			writeErr(w, 500, "读取知识包失败: "+err.Error())
			return
		}
		if pack == nil || !s.kbCanReadTask(r, pack.TaskID) {
			writeErr(w, 404, "知识包不存在")
			return
		}
		if pack.Status != db.KBPackPublished && !s.isChallengeManager(r, pack.TaskID) {
			writeErr(w, 404, "知识包不存在")
			return
		}
		detail, err := s.m.pg.GetKBPackDetail(packID)
		if err != nil {
			writeErr(w, 500, "读取子图失败: "+err.Error())
			return
		}
		members := map[string]bool{}
		nodes := make([]kbGraphNode, 0, len(detail.Nodes))
		for _, n := range detail.Nodes {
			members[n.ID] = true
			nodes = append(nodes, kbGraphNode{KBNode: n})
		}
		for _, pn := range detail.PackNodes {
			for i := range nodes {
				if nodes[i].ID == pn.NodeID {
					nodes[i].Role = pn.Role
					nodes[i].StepNos = pn.StepNos
				}
			}
		}
		edges := make([]db.KBEdge, 0, len(detail.Edges))
		for _, e := range detail.Edges {
			if members[e.SrcID] && members[e.DstID] {
				edges = append(edges, e)
			}
		}
		writeJSON(w, 200, kbGraphResp{Nodes: nodes, Edges: edges})
		return
	}

	category := strings.TrimSpace(q.Get("category"))
	nodes, err := s.m.pg.ListPublishedKBNodes(category)
	if err != nil {
		writeErr(w, 500, "读取知识图谱失败: "+err.Error())
		return
	}
	truncated := false
	if len(nodes) > 150 {
		nodes = nodes[:150]
		truncated = true
	}
	members := map[string]bool{}
	out := make([]kbGraphNode, 0, len(nodes))
	for _, n := range nodes {
		members[n.ID] = true
		out = append(out, kbGraphNode{KBNode: n})
	}
	allEdges, err := s.m.pg.ListKBEdges(true)
	if err != nil {
		writeErr(w, 500, "读取知识图谱失败: "+err.Error())
		return
	}
	edges := make([]db.KBEdge, 0, len(allEdges))
	for _, e := range allEdges {
		if members[e.SrcID] && members[e.DstID] {
			edges = append(edges, e)
		}
	}
	writeJSON(w, 200, kbGraphResp{Nodes: out, Edges: edges, Truncated: truncated})
}

// GET /api/kb/nodes/{id} — 节点详情 + 本题例子 + 相关边。
func (s *Server) kbNodeDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, 401, "未授权")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, 400, "节点 id 必填")
		return
	}
	node, err := s.m.pg.GetKBNode(id)
	if err != nil {
		writeErr(w, 500, "读取节点失败: "+err.Error())
		return
	}
	if node == nil || node.Status != db.KBStatusPublished {
		writeErr(w, 404, "知识节点不存在")
		return
	}
	examples, err := s.m.pg.ListKBNodeExamples(id, 10)
	if err != nil {
		writeErr(w, 500, "读取本题例子失败: "+err.Error())
		return
	}
	edges, err := s.m.pg.ListKBEdgesForNodes([]string{id})
	if err != nil {
		writeErr(w, 500, "读取相关概念失败: "+err.Error())
		return
	}
	related := make([]string, 0, len(edges))
	published := make([]db.KBEdge, 0, len(edges))
	for _, e := range edges {
		if e.Status != db.KBStatusPublished {
			continue
		}
		published = append(published, e)
		other := e.SrcID
		if other == id {
			other = e.DstID
		}
		related = append(related, other)
	}
	sort.Strings(related)
	writeJSON(w, 200, map[string]any{
		"node": node, "examples": examples, "edges": published, "related": related,
	})
}

// kbSearchReason 返回节点与查询的命中字段名；无命中返回空串。
// 顺序即优先级：标识类字段先于教学正文。
func kbSearchReason(n db.KBNode, q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return ""
	}
	if strings.Contains(strings.ToLower(n.ID), q) {
		return "id"
	}
	if strings.Contains(strings.ToLower(n.Name), q) {
		return "名称"
	}
	for _, a := range n.Aliases {
		if strings.Contains(strings.ToLower(a), q) {
			return "别名"
		}
	}
	t := db.ParseKBTeaching(n.Teaching)
	if strings.Contains(strings.ToLower(t.Definition), q) {
		return "定义"
	}
	if kbAnyContains(t.Recognition, q) {
		return "识别信号"
	}
	if kbAnyContains(t.Procedure, q) {
		return "操作步骤"
	}
	if kbAnyContains(t.Pitfalls, q) {
		return "常见坑"
	}
	if kbAnyContains(t.Tools, q) {
		return "工具"
	}
	return ""
}

func kbAnyContains(items []string, q string) bool {
	for _, s := range items {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

// GET /api/kb/search?q= — 标识/别名/定义/识别信号/步骤/坑/工具搜索（只含已发布节点）。
func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, 401, "未授权")
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" {
		writeErr(w, 400, "q 必填")
		return
	}
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	nodes, err := s.m.pg.ListPublishedKBNodes(category)
	if err != nil {
		writeErr(w, 500, "搜索失败: "+err.Error())
		return
	}
	type hit struct {
		db.KBNode
		Reason string `json:"reason"`
	}
	out := make([]hit, 0, 20)
	for _, n := range nodes {
		reason := kbSearchReason(n, q)
		if reason == "" {
			continue
		}
		out = append(out, hit{KBNode: n, Reason: reason})
		if len(out) >= 20 {
			break
		}
	}
	writeJSON(w, 200, map[string]any{"nodes": out})
}
