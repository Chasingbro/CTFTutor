package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"
)

type retryTaskReq struct {
	LLMProfileID     int64  `json:"llm_profile_id"`
	ConnectionInfo   string `json:"connection_info"`
	TargetAuthorized bool   `json:"target_authorized"`
	ResetHistory     bool   `json:"reset_history"`
}

// POST /api/tasks/{id}/retry — 重试任务：
// 支持切换指定 LLM 模型、更新靶场地址（并同步 task_scope 合规校验），
// 以及在原有历史上继续执行或清空历史重新开始。
func (s *Server) retryTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if !s.flagReviewAccessOwner(r, taskID) {
		writeErr(w, http.StatusForbidden, "需要 owner 或任务归属者权限才能重试任务")
		return
	}

	var req retryTaskReq
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	// 1. 停止正在运行的内置引擎与赛马组，避免并发写冲突。
	if s.engine != nil {
		s.engine.StopTask(task.ID)
	}
	s.engineRacesMu.Lock()
	if active := s.engineRaces[taskID]; active != nil {
		active.mu.RLock()
		cancel := active.cancel
		active.mu.RUnlock()
		if cancel != nil {
			cancel()
		}
	}
	s.engineRacesMu.Unlock()

	// 2. 可选切换模型。
	if req.LLMProfileID > 0 {
		if _, err := s.m.ReplaceTaskLLMProfiles(task.ID, []int64{req.LLMProfileID}, req.LLMProfileID); err != nil {
			writeErr(w, http.StatusBadRequest, "切换任务模型失败: "+err.Error())
			return
		}
	}

	// 3. 读取题目卡片；若提供新靶场地址则更新并走 ScopeGuard 校验。
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取题目卡片失败: "+err.Error())
		return
	}
	newConn := strings.TrimSpace(req.ConnectionInfo)
	if newConn != "" && newConn != strings.TrimSpace(card.ConnectionInfo) {
		card.ConnectionInfo = newConn
		if dErr := s.ensureChallengeScope(task, card, req.TargetAuthorized); dErr != nil {
			out := map[string]any{"error": dErr.message}
			if dErr.host != "" {
				out["target_host"] = dErr.host
			}
			writeJSON(w, dErr.status, out)
			return
		}
	}
	if card.DispatchedAt == "" {
		card.DispatchedAt = time.Now().UTC().Format(time.RFC3339)
		card.DispatchedBy = mustViewerID(r)
	}
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, nil); err != nil {
		writeErr(w, http.StatusInternalServerError, "更新题目信息失败: "+err.Error())
		return
	}

	// 校验 LLM 就绪态。
	if ready, reason := s.taskLLMReady(taskID); !ready {
		writeErr(w, http.StatusBadRequest, reason)
		return
	}

	// 4. 分支：覆盖当前历史重开 vs 在原历史上继续。
	if req.ResetHistory {
		if err := s.resetTaskExecutionHistory(task, taskID); err != nil {
			writeErr(w, http.StatusInternalServerError, "重置任务历史失败: "+err.Error())
			return
		}
		if err := s.launchTask(task, taskSeedText(task, card), true); err != nil {
			writeErr(w, http.StatusInternalServerError, "重新启动任务失败: "+err.Error())
			return
		}
		log.Printf("[retry] task %s reset_history=true mode=%s restarted", task.ID, mode)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"reset_history": true,
			"status":        "running",
		})
		return
	}

	// 在原有历史上继续：解除暂停并恢复/重新启动引擎。
	_ = s.m.SetTaskPaused(task.ID, false)
	if s.engine != nil && s.engine.Started(task.ID) {
		s.engine.Resume(task)
	} else {
		// 任务此前已结束（done/failed/timeout/stopped）：重置状态为 created 后重新入队继续执行。
		_, _ = s.m.pg.Exec(`UPDATE tasks SET status='created', paused=false, queued=false WHERE id=$1`, taskID)
		_ = s.m.SetTaskStatus(task.ID, "created")
		if err := s.launchTask(task, taskSeedText(task, card), false); err != nil {
			writeErr(w, http.StatusInternalServerError, "继续执行任务失败: "+err.Error())
			return
		}
	}
	log.Printf("[retry] task %s reset_history=false mode=%s resumed", task.ID, mode)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"reset_history": false,
		"status":        "running",
	})
}

func (s *Server) resetTaskExecutionHistory(task *Task, taskID int64) error {
	tx, err := s.m.pg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	if task.ExpID > 0 {
		for _, stmt := range []string{
			`DELETE FROM exploration_activities WHERE exploration_id=$1`,
			`DELETE FROM exploration_edges WHERE exploration_id=$1`,
			`DELETE FROM exploration_nodes WHERE exploration_id=$1`,
		} {
			if _, err := tx.Exec(stmt, task.ExpID); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM task_flag_reviews WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tasks SET status='created', paused=false, queued=false WHERE id=$1`, taskID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_ = s.m.SetTaskStatus(task.ID, "created")
	return nil
}
