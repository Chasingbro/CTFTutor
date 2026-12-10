package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
)

// ---------- AI 解题情报图谱与人类节点级精准干预 API ----------
//
// 权限契约（设计稿 §6.1）：
// - 任务可见性（canAccessTask）不授予写权限。
// - 写接口强制已认证 viewer，且仅允许平台 owner 或任务归属人（tasks.owner_id == viewer.ID）；
//   显式拒绝被指派的 coach 代写学员 solve 图（统一回 404 隐藏写面）。
// - 全部写接口强制 task.Mode == "solve"，对挂起中的 coach 模式零干预。

func (s *Server) canWriteIntelTask(r *http.Request, taskID int64) (int64, *db.Task, int, string) {
	v, ok := viewerFrom(r)
	if !ok {
		return 0, nil, http.StatusUnauthorized, "未登录"
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		return 0, nil, http.StatusNotFound, "任务不存在"
	}
	_, mode, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return 0, nil, http.StatusNotFound, "任务不存在"
	}
	owner := int64(1)
	if ownerID != nil && *ownerID > 0 {
		owner = *ownerID
	}
	// 仅平台 owner 或任务归属人可写；coach 即使有查看权也不得代写。
	if !v.isOwner() && v.ID != owner {
		return 0, nil, http.StatusNotFound, "任务不存在"
	}
	if mode != "solve" {
		return 0, nil, http.StatusBadRequest, "仅自动解题（solve）模式支持情报图谱写入"
	}
	return v.ID, task, 0, ""
}

func (s *Server) canWriteIntelTaskBool(r *http.Request, taskID int64) bool {
	_, _, code, _ := s.canWriteIntelTask(r, taskID)
	return code == 0
}

func (s *Server) resolveIntelTaskForRead(w http.ResponseWriter, r *http.Request) (int64, *db.Task, *db.ExplorationStore, bool) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return 0, nil, nil, false
	}
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return 0, nil, nil, false
	}
	if !s.canAccessTask(r, taskID) {
		errTaskNotFound(w)
		return 0, nil, nil, false
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		errTaskNotFound(w)
		return 0, nil, nil, false
	}
	if task.ExplorationID <= 0 {
		return taskID, task, nil, true
	}
	return taskID, task, s.m.pg.Exploration(task.ExplorationID), true
}

func mapIntelDBErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrIntelStateConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrIntelNodeNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, db.ErrIntelInvalidRef), errors.Is(err, db.ErrIntelNodeImmutable), errors.Is(err, db.ErrIntelInvalidArgument):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

// notifyTaskGuidance 提交成功后 best-effort 唤醒在跑的 planner（不作为送达或采纳回执）。
func (s *Server) notifyTaskGuidance(taskID int64, text string) bool {
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || t == nil {
		return false
	}
	t.NotifyHint([]string{text})
	return true
}

// GET /api/tasks/{id}/intel/graph
func (s *Server) getIntelGraph(w http.ResponseWriter, r *http.Request) {
	taskID, task, store, ok := s.resolveIntelTaskForRead(w, r)
	if !ok {
		return
	}
	canWrite := s.canWriteIntelTaskBool(r, taskID)
	if store == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"task_id":   taskID,
			"status":    task.Status,
			"can_write": canWrite,
			"truncated": false,
			"nodes":     []any{},
			"edges":     []any{},
			"stats":     map[string]int{},
		})
		return
	}

	const nodeCap = 2000
	const edgeCap = 5000
	nodes, err := store.Nodes(nodeCap + 1)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	truncated := false
	if len(nodes) > nodeCap {
		truncated = true
		nodes = nodes[:nodeCap]
	}
	edges, err := store.Edges(edgeCap + 1)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(edges) > edgeCap {
		truncated = true
		edges = edges[:edgeCap]
	}

	// 仅追加调用者有权查看的直接来源任务图（继承节点强制只读）。
	if sources, serr := store.DirectSourceStores(); serr == nil {
		for _, source := range sources {
			if !s.canAccessTask(r, source.Task.TaskID) {
				continue
			}
			sn, nerr := source.Store.Nodes(nodeCap)
			if nerr != nil {
				continue
			}
			se, eerr := source.Store.Edges(edgeCap)
			if eerr != nil {
				continue
			}
			sn, se = inheritedGraphSnapshot(sn, se, source.Task.TaskID)
			nodes = append(nodes, sn...)
			edges = append(edges, se...)
		}
	}

	stats := map[string]int{
		"running_intents":  0,
		"active_facts":     0,
		"hypotheses":       0,
		"dead_ends":        0,
		"active_guidance":  0,
		"adopted_guidance": 0,
		"pinned":           0,
		"probe_facts":      0,
		"findings":         0,
	}
	for _, n := range nodes {
		if n.Inherited {
			continue
		}
		var pm map[string]any
		_ = json.Unmarshal(n.Payload, &pm)
		if p, _ := pm["pinned"].(bool); p && n.State != db.StateFactDismissed {
			stats["pinned"]++
		}
		switch n.Kind {
		case db.KindIntent:
			if n.State == "running" {
				stats["running_intents"]++
			}
		case db.KindFact:
			if n.Origin == "probe" {
				stats["probe_facts"]++
			}
			switch n.State {
			case db.StateFactDismissed:
				stats["dead_ends"]++
			case db.StateFactHypothesis:
				stats["hypotheses"]++
			case db.StateFactConfirmed:
				stats["active_facts"]++
			}
		case db.KindFinding:
			if n.State == db.StateFactDismissed {
				stats["dead_ends"]++
			} else {
				stats["findings"]++
			}
		case db.KindGuidance:
			switch n.State {
			case db.StateGuidanceActive:
				stats["active_guidance"]++
			case db.StateGuidanceAdopted:
				stats["adopted_guidance"]++
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":   taskID,
		"status":    task.Status,
		"can_write": canWrite,
		"truncated": truncated,
		"nodes":     taskNodeDTOs(nodes),
		"edges":     edgeDTOs(edges),
		"stats":     stats,
	})
}

// POST /api/tasks/{id}/intel/guidance
func (s *Server) addIntelGuidance(w http.ResponseWriter, r *http.Request) {
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return
	}
	viewerID, task, code, msg := s.canWriteIntelTask(r, taskID)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	if task.ExplorationID <= 0 {
		writeErr(w, http.StatusBadRequest, "任务尚未初始化探索图")
		return
	}
	var in struct {
		Text          string  `json:"text"`
		TargetNodeIDs []int64 `json:"target_node_ids"`
		Pinned        bool    `json:"pinned"`
		WakePlanner   bool    `json:"wake_planner"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效")
		return
	}
	store := s.m.pg.Exploration(task.ExplorationID)
	node, edges, err := store.AddGuidanceAtomic(db.AddGuidanceRequest{
		Text:          in.Text,
		TargetNodeIDs: in.TargetNodeIDs,
		Pinned:        in.Pinned,
		AuthorUserID:  viewerID,
	})
	if err != nil {
		mapIntelDBErr(w, err)
		return
	}
	notifyRequested := false
	if in.WakePlanner {
		notifyRequested = s.notifyTaskGuidance(taskID, strings.TrimSpace(in.Text))
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"node":             taskNodeDTOs([]*db.Node{node})[0],
		"edges":            edgeDTOs(edges),
		"notify_requested": notifyRequested,
	})
}

// POST /api/tasks/{id}/intel/facts
func (s *Server) addIntelHumanFact(w http.ResponseWriter, r *http.Request) {
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return
	}
	viewerID, task, code, msg := s.canWriteIntelTask(r, taskID)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	if task.ExplorationID <= 0 {
		writeErr(w, http.StatusBadRequest, "任务尚未初始化探索图")
		return
	}
	var in struct {
		Summary       string  `json:"summary"`
		Detail        string  `json:"detail"`
		ParentNodeIDs []int64 `json:"parent_node_ids"`
		AssetIDs      []int64 `json:"asset_ids"`
		Pinned        bool    `json:"pinned"`
		WakePlanner   bool    `json:"wake_planner"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效")
		return
	}
	store := s.m.pg.Exploration(task.ExplorationID)
	node, edges, err := store.AddHumanFactAtomic(db.AddHumanFactRequest{
		Summary:       in.Summary,
		Detail:        in.Detail,
		ParentNodeIDs: in.ParentNodeIDs,
		AssetIDs:      in.AssetIDs,
		Pinned:        in.Pinned,
		AuthorUserID:  viewerID,
	})
	if err != nil {
		mapIntelDBErr(w, err)
		return
	}
	notifyRequested := false
	if in.WakePlanner {
		notifyRequested = s.notifyTaskGuidance(taskID, "人类新增线索："+strings.TrimSpace(in.Summary))
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"node":             taskNodeDTOs([]*db.Node{node})[0],
		"edges":            edgeDTOs(edges),
		"notify_requested": notifyRequested,
	})
}

// PATCH /api/tasks/{id}/intel/nodes/{node_id}
func (s *Server) patchIntelNode(w http.ResponseWriter, r *http.Request) {
	taskID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || taskID <= 0 {
		errTaskNotFound(w)
		return
	}
	nodeID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("node_id")), 10, 64)
	if err != nil || nodeID <= 0 {
		writeErr(w, http.StatusBadRequest, "node_id 无效")
		return
	}
	viewerID, task, code, msg := s.canWriteIntelTask(r, taskID)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	if task.ExplorationID <= 0 {
		writeErr(w, http.StatusBadRequest, "任务尚未初始化探索图")
		return
	}
	var in struct {
		ExpectedState string  `json:"expected_state"`
		State         string  `json:"state"`
		DismissReason *string `json:"dismiss_reason"`
		Pinned        *bool   `json:"pinned"`
		WakePlanner   bool    `json:"wake_planner"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体 JSON 无效")
		return
	}
	store := s.m.pg.Exploration(task.ExplorationID)
	node, err := store.PatchIntelNodeAtomic(db.PatchIntelNodeRequest{
		NodeID:        nodeID,
		ExpectedState: strings.TrimSpace(in.ExpectedState),
		State:         strings.TrimSpace(in.State),
		DismissReason: in.DismissReason,
		Pinned:        in.Pinned,
		AuthorUserID:  viewerID,
	})
	if err != nil {
		mapIntelDBErr(w, err)
		return
	}
	notifyRequested := false
	if in.WakePlanner && node.State == db.StateFactDismissed {
		reason := ""
		if in.DismissReason != nil {
			reason = strings.TrimSpace(*in.DismissReason)
		}
		notifyRequested = s.notifyTaskGuidance(taskID, "人类标记死路 #"+strconv.FormatInt(node.ID, 10)+"："+reason)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node":             taskNodeDTOs([]*db.Node{node})[0],
		"notify_requested": notifyRequested,
	})
}

// GET /api/tasks/{id}/intel/kb-matches
func (s *Server) getIntelKBMatches(w http.ResponseWriter, r *http.Request) {
	taskID, _, _, ok := s.resolveIntelTaskForRead(w, r)
	if !ok {
		return
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	category := ""
	if err == nil {
		category = strings.TrimSpace(card.Category)
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	res, err := s.searchPublishedKBMerged(category, query, 5)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 若带 category 没命中且有关键词，放宽 category 做一次全库已发布检索。
	if len(res.Nodes) == 0 && len(res.Skills) == 0 && category != "" && query != "" {
		if fallback, ferr := s.searchPublishedKBMerged("", query, 5); ferr == nil {
			res = fallback
		}
	}
	writeJSON(w, http.StatusOK, res)
}
