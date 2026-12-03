package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// 任务复盘 T3：只读技能目录与真实调用统计。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T3。
//
// 本文件只有 GET：没有执行、写入或修改技能版本的端点。统计按任务归属与运行
// 归属校验，调用方不能自报运行或技能范围。生产采集未接线，响应显式携带
// observation_mode / production_observed，界面必须按未观测处理。

// taskRetroSkillCatalogRoot 是唯一允许读的技能范围目录。
// 默认空串 = 空态：不读共享技能根、不创建目录、不把候选当正式技能。
// 后续接线通过 SetTaskRetroSkillCatalogRoot 显式提供范围目录。
var taskRetroSkillCatalogRoot string

// SetTaskRetroSkillCatalogRoot 设置技能目录读取范围（夹具与后续接线共用入口）。
func SetTaskRetroSkillCatalogRoot(dir string) {
	taskRetroSkillCatalogRoot = strings.TrimSpace(dir)
}

func (s *Server) registerTaskRetroSkillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/retro-skill-usage", s.ownerOnly(s.getTaskRetroSkillUsage))
	mux.HandleFunc("GET /api/task-retro-skill-catalog", s.ownerOnly(s.getTaskRetroSkillCatalog))
}

// getTaskRetroSkillUsage 按本任务选中的已结束运行汇总调用观测。
// run_id 可重复出现（报告的多运行选择）；任一运行不属于该任务/该用户、
// 不是文档质检来源或尚未结束，一律 404，不泄漏存在性。
func (s *Server) getTaskRetroSkillUsage(w http.ResponseWriter, r *http.Request) {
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

	raw := r.URL.Query()["run_id"]
	if len(raw) == 0 {
		writeErr(w, http.StatusBadRequest, "至少指定一个 run_id")
		return
	}
	refs := make([]db.TaskRetroSkillRunRef, 0, len(raw))
	seen := make(map[int64]bool, len(raw))
	for _, item := range raw {
		runID, err := strconv.ParseInt(strings.TrimSpace(item), 10, 64)
		if err != nil || runID <= 0 {
			writeErr(w, http.StatusBadRequest, "run_id 无效")
			return
		}
		if seen[runID] {
			continue
		}
		seen[runID] = true
		run, err := pg.TaskRetroEvidenceRunByID(runID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取复盘运行失败: "+err.Error())
			return
		}
		if run == nil || run.TaskID != taskID || run.OwnerID != v.ID ||
			run.SourceKind != db.TaskRetroSourceDocumentQA ||
			!db.TaskRetroRunFinished(run.Status, run.EndedAt) {
			writeErr(w, http.StatusNotFound, "运行不存在")
			return
		}
		refs = append(refs, db.TaskRetroSkillRunRef{RunID: runID, TaskID: taskID})
	}

	usage, err := pg.DocumentQASkillUsage(v.ID, refs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取技能调用统计失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":             taskID,
		"usage":               usage,
		"observation_mode":    db.TaskRetroSkillObservationModeFixture,
		"production_observed": false,
		"limitation":          db.TaskRetroSkillObservationLimitation,
	})
}

// getTaskRetroSkillCatalog 返回显式范围目录中的正式技能。
// 范围目录未接线时返回空态与 available:false，不创建路径、不扫描共享根。
func (s *Server) getTaskRetroSkillCatalog(w http.ResponseWriter, r *http.Request) {
	entries, available, err := db.TaskRetroSkillCatalog(taskRetroSkillCatalogRoot)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取技能目录失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"skills":              entries,
		"available":           available,
		"observation_mode":    db.TaskRetroSkillObservationModeFixture,
		"production_observed": false,
		"limitation":          db.TaskRetroSkillObservationLimitation,
	})
}
