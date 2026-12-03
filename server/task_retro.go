package server

import (
	"encoding/json"
	"net/http"

	"github.com/Chasingbro/ctftutor/db"
)

// 任务复盘 T1：运行选择、冻结报告与读回。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T1。
//
// 本文件只读证据库、只追加报告：不发起任务、不调用模型、不碰技能目录，
// 也不接任何解题/进攻运行器。资格（哪些运行可选）由服务端按任务归属与
// 运行终态决定，调用方不能自报。

func (s *Server) registerTaskRetroRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/retro-runs", s.ownerOnly(s.listTaskRetroRuns))
	mux.HandleFunc("POST /api/task-retros", s.ownerOnly(s.createTaskRetro))
	mux.HandleFunc("GET /api/task-retros/{id}", s.ownerOnly(s.getTaskRetro))
}

// listTaskRetroRuns 返回本任务下当前用户可见的已结束文档质检运行，最新在前。
// 没有合格历史时返回空列表与 default_run_id:null（缺证据），不是 404。
func (s *Server) listTaskRetroRuns(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	taskID := mustParseInt64(task.ID)
	runs, err := pg.FinishedDocumentQARuns(taskID, v.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘运行失败: "+err.Error())
		return
	}
	var defaultRunID *int64
	if len(runs) > 0 {
		id := runs[0].ID
		defaultRunID = &id
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":        taskID,
		"default_run_id": defaultRunID,
		"runs":           runs,
	})
}

type taskRetroCreateReq struct {
	Selections []db.TaskRetroSelection `json:"selections"`
}

// createTaskRetro 校验归属与终态后追加一份不可变报告。
// 校验失败不写任何行；生成成功返回 201 与完整报告快照。
func (s *Server) createTaskRetro(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	var req taskRetroCreateReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误: "+err.Error())
		return
	}
	if len(req.Selections) == 0 {
		writeErr(w, http.StatusBadRequest, "至少选择一个任务")
		return
	}

	seen := make(map[int64]bool, len(req.Selections))
	for _, sel := range req.Selections {
		if sel.TaskID <= 0 {
			writeErr(w, http.StatusBadRequest, "task_id 无效")
			return
		}
		if seen[sel.TaskID] {
			writeErr(w, http.StatusBadRequest, "同一任务不能重复选择")
			return
		}
		seen[sel.TaskID] = true
	}

	selections := make([]db.TaskRetroReportSelection, 0, len(req.Selections))
	skillRefs := make([]db.TaskRetroSkillRunRef, 0, len(req.Selections))
	for _, sel := range req.Selections {
		if !s.canAccessTask(r, sel.TaskID) {
			writeErr(w, http.StatusNotFound, "任务不存在")
			return
		}
		task, err := pg.GetTask(sel.TaskID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取任务失败: "+err.Error())
			return
		}
		if task == nil {
			writeErr(w, http.StatusNotFound, "任务不存在")
			return
		}
		// 报告归属跟任务归属：不能对别人的任务生成自己的复盘报告。
		ownerID, err := taskOwnerID(pg, sel.TaskID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取任务归属失败: "+err.Error())
			return
		}
		if ownerID != v.ID {
			writeErr(w, http.StatusNotFound, "任务不存在")
			return
		}

		if sel.RunID == nil {
			finished, err := pg.FinishedDocumentQARuns(sel.TaskID, v.ID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "读取复盘运行失败: "+err.Error())
				return
			}
			if len(finished) > 0 {
				writeErr(w, http.StatusConflict, "该任务存在已结束运行，必须显式指定 run_id")
				return
			}
			selections = append(selections, db.MissingEvidenceSelection(sel.TaskID))
			continue
		}

		if *sel.RunID <= 0 {
			writeErr(w, http.StatusBadRequest, "run_id 无效")
			return
		}
		run, err := pg.TaskRetroEvidenceRunByID(*sel.RunID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取复盘运行失败: "+err.Error())
			return
		}
		// 运行不存在、属于别的任务/别的用户、或不是文档质检来源，一律 404。
		if run == nil || run.TaskID != sel.TaskID || run.OwnerID != v.ID ||
			run.SourceKind != db.TaskRetroSourceDocumentQA {
			writeErr(w, http.StatusNotFound, "运行不存在")
			return
		}
		if !db.TaskRetroRunFinished(run.Status, run.EndedAt) {
			writeErr(w, http.StatusConflict, "运行尚未结束，不能作为已结束运行复盘")
			return
		}
		selections = append(selections, db.FinishedRunSelection(*run))
		skillRefs = append(skillRefs, db.TaskRetroSkillRunRef{RunID: run.ID, TaskID: sel.TaskID})
	}

	decisions, err := buildTaskRetroDecisions(selections)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成复盘决策失败: "+err.Error())
		return
	}
	skillUsage, err := buildTaskRetroSkillUsage(pg, v.ID, skillRefs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成技能调用统计失败: "+err.Error())
		return
	}
	report, err := pg.CreateTaskRetroReport(db.CreateTaskRetroReportReq{
		OwnerID:    v.ID,
		Selections: selections,
		Decisions:  decisions.Decisions,
		Patterns:   decisions.Patterns,
		Candidates: decisions.Candidates,
		SkillUsage: skillUsage,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成复盘报告失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, report)
}

// getTaskRetro 读回授权快照。报告本身不可变；这里只按当前证据重算每条选择的
// 来源可用性（ok / changed / unavailable / missing），不改冻结内容。
func (s *Server) getTaskRetro(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未授权")
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, http.StatusBadRequest, "报告 id 无效")
		return
	}
	report, err := pg.TaskRetroReportByID(v.ID, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘报告失败: "+err.Error())
		return
	}
	if report == nil {
		writeErr(w, http.StatusNotFound, "复盘报告不存在")
		return
	}

	runIDs := make([]int64, 0, len(report.Selections))
	for _, sel := range report.Selections {
		if sel.RunID != nil {
			runIDs = append(runIDs, *sel.RunID)
		}
	}
	live, err := pg.TaskRetroEvidenceRunsByIDs(runIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取复盘来源失败: "+err.Error())
		return
	}
	for i := range report.Selections {
		sel := &report.Selections[i]
		if sel.RunID == nil {
			sel.SourceState = db.TaskRetroSourceMissing
			continue
		}
		run, found := live[*sel.RunID]
		switch {
		case !found || run.SourceKind != db.TaskRetroSourceDocumentQA:
			sel.SourceState = db.TaskRetroSourceUnavailable
		case run.SourceDigest() != sel.SourceDigest:
			sel.SourceState = db.TaskRetroSourceChanged
		default:
			sel.SourceState = db.TaskRetroSourceOK
		}
	}
	writeJSON(w, http.StatusOK, report)
}

// taskRetroSkillUsageStateNoRuns 是新报告「一条运行都没有选中」的冻结状态。
// 它不是零调用结论：没有运行就没有观测来源，不能把缺证据条目写成 0 次调用。
// 其余观测状态沿用 db.TaskRetroObservation*，由 db.DocumentQASkillUsage 给出。
const taskRetroSkillUsageStateNoRuns = "no_runs"

// taskRetroNoRunSkillUsage 是无运行报告的 skill_usage 形状：只陈述「没有运行」，
// 刻意不带 successes / failures 字段，避免读成已核对的零调用。
type taskRetroNoRunSkillUsage struct {
	State        string                        `json:"state"`
	SelectedRuns int                           `json:"selected_runs"`
	Skills       []db.TaskRetroSkillUsageSkill `json:"skills"`
	Note         string                        `json:"note"`
}

// buildTaskRetroSkillUsage 在生成报告时冻结选中运行的技能调用统计。
// 只统计报告里实际引用且已通过归属/来源/终态校验的运行；统计本身只读观测表，
// 不写入任何采集行。读回报告不重算，观测后续变化不会改写已冻结的结论。
func buildTaskRetroSkillUsage(pg *db.DB, ownerID int64, refs []db.TaskRetroSkillRunRef) (json.RawMessage, error) {
	if len(refs) == 0 {
		raw, err := json.Marshal(taskRetroNoRunSkillUsage{
			State: taskRetroSkillUsageStateNoRuns, SelectedRuns: 0,
			Skills: []db.TaskRetroSkillUsageSkill{},
			Note:   "本报告没有选中任何运行，没有可汇总的调用观测；零调用不是结论",
		})
		if err != nil {
			return nil, err
		}
		return json.RawMessage(raw), nil
	}
	usage, err := pg.DocumentQASkillUsage(ownerID, refs)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// taskOwnerID 返回任务的有效归属；未设归属的历史任务按 id=1 的 owner 处理。
func taskOwnerID(pg *db.DB, taskID int64) (int64, error) {
	_, _, ownerID, err := pg.TaskChallengeMeta(taskID)
	if err != nil {
		return 0, err
	}
	if ownerID == nil || *ownerID <= 0 {
		return 1, nil
	}
	return *ownerID, nil
}
