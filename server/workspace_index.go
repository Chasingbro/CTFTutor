package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Chasingbro/ctftutor/db"
)

// 任务工作区索引：把 data/tasks/<id> 下的产物登记成可查询、可按时间线复盘的表。
// 索引是可重建的派生数据——工作区才是唯一事实源，任何时候重扫都能重建。

// scanWorkspaceIndex 完整遍历任务工作区。单个条目读失败不中断整次扫描：
// 索引少一行比整个审计面板报错更有用。
func (s *Server) scanWorkspaceIndex(taskID int64) ([]db.WorkspaceIndexEntry, error) {
	root := s.taskProbeDir(taskID)
	entries := []db.WorkspaceIndexEntry{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		hash, contentSensitive := db.InspectWorkspaceFile(path, info.Size())
		intentID, uniqueCode := db.InferWorkspaceSemantics(rel)
		entries = append(entries, db.WorkspaceIndexEntry{
			TaskID:     taskID,
			RelPath:    rel,
			SizeBytes:  info.Size(),
			SHA256:     hash,
			MTime:      info.ModTime(),
			Kind:       "file",
			IntentID:   intentID,
			UniqueCode: uniqueCode,
			Sensitive:  contentSensitive || db.WorkspaceNameLooksSensitive(rel),
			Source:     "scan",
		})
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return entries, nil
}

// refreshWorkspaceIndex 重扫工作区并顺带固化一份 flag 池副本。
func (s *Server) refreshWorkspaceIndex(taskID int64) error {
	entries, err := s.scanWorkspaceIndex(taskID)
	if err != nil {
		return err
	}
	if err := s.m.pg.ReplaceWorkspaceIndexScan(taskID, entries); err != nil {
		return err
	}
	s.snapshotFlagPool(taskID)
	return nil
}

// snapshotFlagPool 把落盘的 flag 候选池复制一份进库。文件仍是 agent 的共享黑板，
// 这份副本只为归档搬走目录之后、以及审计查询时还能看到拿了哪些 flag。
func (s *Server) snapshotFlagPool(taskID int64) {
	raw, err := os.ReadFile(s.flagPoolPath(taskID))
	if err != nil || len(raw) == 0 || !json.Valid(raw) {
		return
	}
	_ = s.m.pg.SetTaskFlagPoolSnapshot(taskID, raw)
}

func (s *Server) writeWorkspaceIndex(w http.ResponseWriter, r *http.Request, taskID int64) {
	entries, err := s.m.pg.ListWorkspaceIndex(taskID)
	if err != nil {
		writeErr(w, 500, "读取工作区索引失败: "+err.Error())
		return
	}
	raw, at, err := s.m.pg.TaskFlagPoolSnapshot(taskID)
	if err != nil {
		writeErr(w, 500, "读取 flag 池快照失败: "+err.Error())
		return
	}
	// flag 候选是明文凭据级信息：只有题目管理员能拿到原文，其余人只看数量。
	var pool any
	poolCount := 0
	if len(raw) > 0 {
		var st struct {
			Candidates []json.RawMessage `json:"candidates"`
		}
		if json.Unmarshal(raw, &st) == nil {
			poolCount = len(st.Candidates)
		}
		if s.isChallengeManager(r, taskID) {
			pool = json.RawMessage(raw)
		}
	}
	writeJSON(w, 200, map[string]any{
		"entries":        entries,
		"flag_pool":      pool,
		"flag_pool_at":   at,
		"flag_pool_size": poolCount,
	})
}

// GET /api/tasks/{id}/workspace-index — 列出索引；?refresh=1 时先重扫工作区。
func (s *Server) listWorkspaceIndex(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if r.URL.Query().Get("refresh") == "1" {
		if err := s.refreshWorkspaceIndex(taskID); err != nil {
			writeErr(w, 500, "刷新工作区索引失败: "+err.Error())
			return
		}
	}
	s.writeWorkspaceIndex(w, r, taskID)
}

// POST /api/tasks/{id}/workspace-index/refresh — 强制重扫。
func (s *Server) refreshWorkspaceIndexHandler(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	if err := s.refreshWorkspaceIndex(taskID); err != nil {
		writeErr(w, 500, "刷新工作区索引失败: "+err.Error())
		return
	}
	s.writeWorkspaceIndex(w, r, taskID)
}

// GET /api/task-archives/{id}/workspace-index — 归档冷存后仍可查索引。
// 只读不扫：归档已经把工作区搬走，重扫只会把索引清空。
func (s *Server) listArchivedWorkspaceIndex(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "归档 id 无效")
		return
	}
	item, err := s.m.pg.GetTaskArchive(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if item == nil {
		writeErr(w, 404, "归档不存在")
		return
	}
	if !s.canAccessTask(r, item.TaskID) {
		writeErr(w, 404, "归档不存在")
		return
	}
	s.writeWorkspaceIndex(w, r, item.TaskID)
}
