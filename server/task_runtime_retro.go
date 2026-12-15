package server

// 任务运行复盘 6A：资格、不可变快照、列表/详情与人工标注。
// 计划：docs/plans/2026-12-11-task-retro-center.md。
//
// 只读已持久化的任务运行审计证据（db.TaskRuntimeAudit*ledger），不扫描活动、
// 不读命令/工具输出/题面/凭据，不调用运行器、模型、发布或技能写盘。越权与
// 缺失统一 404；列表只返回当前用户且任务未删除的报告。跨端 ID 一律十进制字符串。

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

const (
	// runtimeRetroBatchMin/Max 是有界批量任务数。
	runtimeRetroBatchMin = 1
	runtimeRetroBatchMax = 25
)

func (s *Server) registerTaskRuntimeRetroRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/study-records", s.listStudyRecords)
	mux.HandleFunc("POST /api/tasks/{id}/study-record", s.changeStudyRecord)
	mux.HandleFunc("GET /api/study-issues", s.listStudyIssues)
	mux.HandleFunc("POST /api/tasks/{id}/study-issues", s.saveStudyIssue)
	mux.HandleFunc("GET /api/tasks/{id}/study-stats", s.getStudyStats)
	mux.HandleFunc("GET /api/runtime-retros/{id}/study-materials", s.getStudyMaterials)
	mux.HandleFunc("POST /api/runtime-retros/{id}/proposals/{pid}/study", s.reviewStudyMaterial)
	mux.HandleFunc("GET /api/tasks/{id}/runtime-retro/eligibility", s.getRuntimeRetroEligibility)
	mux.HandleFunc("POST /api/runtime-retros", s.createRuntimeRetros)
	mux.HandleFunc("GET /api/runtime-retros", s.listRuntimeRetros)
	mux.HandleFunc("GET /api/runtime-retros/{id}", s.getRuntimeRetro)
	mux.HandleFunc("GET /api/runtime-retros/{id}/quality", s.getRuntimeQuality)
	mux.HandleFunc("PATCH /api/runtime-retros/{id}/recommendations/{key}", s.patchRuntimeRetroRecommendation)
	// P3：异步 LLM Judge 与提案人工决策（实现见 task_runtime_retro_judge.go）。
	mux.HandleFunc("POST /api/runtime-retros/{id}/judge", s.postRuntimeRetroJudge)
	mux.HandleFunc("POST /api/runtime-retros/{id}/proposals/{pid}/adopt", s.postRuntimeRetroProposalAdopt)
	mux.HandleFunc("POST /api/runtime-retros/{id}/proposals/{pid}/ignore", s.postRuntimeRetroProposalIgnore)
}

// parseCanonicalID 只接受规范十进制正整数串，拒绝符号、空白、前导零与溢出，
// 保证 JSON/路径 ID 边界唯一且可回写。
func parseCanonicalID(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	if strconv.FormatInt(n, 10) != raw {
		return 0, false
	}
	return n, true
}

func idString(n int64) string { return strconv.FormatInt(n, 10) }

// decodeStrictJSON 复用严格解码：拒绝未知字段与尾随内容（如 array 后跟第二个
// JSON 值或垃圾），也不接受自由文本/执行请求混入请求体。
func decodeStrictJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("请求体含尾随内容")
		}
		return err
	}
	return nil
}

// getRuntimeRetroEligibility 返回任务资格与原因；只读任务元数据。
// 越权与缺失都 404，不因角色跨用户放行。
func (s *Server) getRuntimeRetroEligibility(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	taskID, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		errTaskNotFound(w)
		return
	}
	gate, err := pg.TaskRuntimeRetroEligibility(r.Context(), taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取任务资格失败: "+err.Error())
		return
	}
	if gate == nil || gate.OwnerID != v.ID {
		errTaskNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":  idString(gate.TaskID),
		"eligible": gate.Eligible,
		"reason":   gate.Reason,
	})
}

type runtimeRetroBatchRequest struct {
	TaskIDs []string `json:"task_ids"`
}

type runtimeRetroBatchResult struct {
	TaskID   string `json:"task_id"`
	Status   string `json:"status"`
	ReportID string `json:"report_id,omitempty"`
}

// createRuntimeRetros 接收有界任务 ID 列表，逐项独立事务创建/复用快照。
// 任一项失败只影响该项；预览没有副作用，提交前在事务内重新校验资格。
func (s *Server) createRuntimeRetros(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	var req runtimeRetroBatchRequest
	if err := decodeStrictJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误: "+err.Error())
		return
	}
	if len(req.TaskIDs) < runtimeRetroBatchMin || len(req.TaskIDs) > runtimeRetroBatchMax {
		writeErr(w, http.StatusBadRequest, "任务数量需在 1–25 之间")
		return
	}
	ids := make([]int64, len(req.TaskIDs))
	for i, raw := range req.TaskIDs {
		id, ok := parseCanonicalID(raw)
		if !ok {
			writeErr(w, http.StatusBadRequest, "非法任务 ID: "+raw)
			return
		}
		ids[i] = id
	}

	results := make([]runtimeRetroBatchResult, 0, len(ids))
	for _, id := range ids {
		res := runtimeRetroBatchResult{TaskID: idString(id)}
		reportID, created, err := pg.CreateTaskRuntimeRetro(r.Context(), id, v.ID)
		switch {
		case errors.Is(err, db.ErrRuntimeRetroNotFound):
			res.Status = db.RuntimeRetroReasonNotFound
		case errors.Is(err, db.ErrRuntimeRetroIneligible):
			res.Status = "ineligible"
		case err != nil:
			res.Status = "failed"
		case created:
			res.Status = db.RuntimeRetroOutcomeCreated
			res.ReportID = idString(reportID)
		default:
			res.Status = db.RuntimeRetroOutcomeExisting
			res.ReportID = idString(reportID)
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// listRuntimeRetros 只列当前用户、任务未删除的报告，按创建时间与 id 倒序。
func (s *Server) listRuntimeRetros(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	reports, err := pg.ListTaskRuntimeRetros(r.Context(), v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘列表失败: "+err.Error())
		return
	}
	items := make([]map[string]any, 0, len(reports))
	for _, rep := range reports {
		items = append(items, map[string]any{
			"id":             idString(rep.ID),
			"task_id":        idString(rep.TaskID),
			"created_at":     rep.CreatedAt,
			"evidence_state": rep.EvidenceState,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": items})
}

// Separate from the frozen audit. Fetch only on explicit expansion.
func (s *Server) getRuntimeQuality(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	id, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	window, err := pg.ReadRuntimeQuality(r.Context(), id, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取运行质量失败")
		return
	}
	if window == nil {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	writeJSON(w, http.StatusOK, window)
}

// getRuntimeRetro 读回一份不可变快照与建议当前标注；越权/缺失/任务已删都 404。
func (s *Server) getRuntimeRetro(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	reportID, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	rep, err := pg.GetTaskRuntimeRetro(r.Context(), reportID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘失败: "+err.Error())
		return
	}
	if rep == nil {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	evidence := make([]map[string]any, 0, len(rep.Evidence))
	for _, e := range rep.Evidence {
		var eventID any // 无具体来源（如 observation_gap）时为 JSON null
		if e.EventID != nil {
			eventID = idString(*e.EventID)
		}
		evidence = append(evidence, map[string]any{
			"event_id":    eventID,
			"evidence_id": e.EvidenceID,
			"category":    e.Category,
			"count":       e.Count,
		})
	}
	recs := make([]map[string]any, 0, len(rep.Recommendations))
	for _, rec := range rep.Recommendations {
		recs = append(recs, map[string]any{
			"key":                rec.Key,
			"title":              rec.Title,
			"action":             rec.Action,
			"verification":       rec.Verification,
			"adoption_state":     rec.AdoptionState,
			"verification_state": rec.VerificationState,
		})
	}
	// Judge 状态与提案决策随报告详情一起返回：前端不本地乐观写入，一律重读。
	judge, err := s.runtimeRetroJudgeView(r.Context(), rep.ID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘 Judge 失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":              idString(rep.ID),
		"task_id":         idString(rep.TaskID),
		"created_at":      rep.CreatedAt,
		"evidence_state":  rep.EvidenceState,
		"task_status":     rep.TaskStatus,
		"coverage":        rep.Coverage,
		"evidence":        evidence,
		"recommendations": recs,
		"judge":           judge,
	})
}

type runtimeRetroPatchRequest struct {
	AdoptionState     *string `json:"adoption_state"`
	VerificationState *string `json:"verification_state"`
}

var (
	runtimeRetroAdoptionValues = map[string]string{
		db.RuntimeRetroAdoptionPending:  "adoption",
		db.RuntimeRetroAdoptionAdopted:  "adoption",
		db.RuntimeRetroAdoptionRejected: "adoption",
	}
	runtimeRetroVerificationValues = map[string]string{
		db.RuntimeRetroVerificationUnverified: "verification",
		db.RuntimeRetroVerificationVerified:   "verification",
		db.RuntimeRetroVerificationFailed:     "verification",
	}
)

// patchRuntimeRetroRecommendation 只允许人工更新一条建议的采纳或验证状态。
// 每次仅一项字段；拒绝自由文本与执行请求。必须先采纳才能验证。
func (s *Server) patchRuntimeRetroRecommendation(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	reportID, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "复盘不存在")
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	if key == "" || len(key) > 64 {
		writeErr(w, http.StatusNotFound, "建议不存在")
		return
	}
	var req runtimeRetroPatchRequest
	if err := decodeStrictJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误: "+err.Error())
		return
	}
	if (req.AdoptionState == nil) == (req.VerificationState == nil) {
		writeErr(w, http.StatusBadRequest, "每次只能更新采纳或验证其中一项")
		return
	}
	var field, value string
	if req.AdoptionState != nil {
		field = "adoption"
		value = *req.AdoptionState
		if _, ok := runtimeRetroAdoptionValues[value]; !ok {
			writeErr(w, http.StatusBadRequest, "非法采纳状态")
			return
		}
	} else {
		field = "verification"
		value = *req.VerificationState
		if _, ok := runtimeRetroVerificationValues[value]; !ok {
			writeErr(w, http.StatusBadRequest, "非法验证状态")
			return
		}
	}

	outcome, err := pg.UpdateTaskRuntimeRetroRecommendation(r.Context(), reportID, v.ID, key, field, value)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "更新标注失败: "+err.Error())
		return
	}
	switch outcome {
	case db.RuntimeRetroUpdateNotFound:
		writeErr(w, http.StatusNotFound, "建议不存在")
	case db.RuntimeRetroUpdateConflict:
		writeErr(w, http.StatusConflict, "状态转换不允许：需先采纳该建议")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}
