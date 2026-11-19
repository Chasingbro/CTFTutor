package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/coach"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/score"
)

// GET /api/kb/nodes — 知识节点列表（可按 category 过滤）。
func (s *Server) listKBNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.m.pg.ListKBNodes(r.URL.Query().Get("category"))
	if err != nil {
		writeErr(w, 500, "读取知识节点失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": nodes})
}

// POST /api/kb/nodes — owner 新建/更新节点。
func (s *Server) upsertKBNode(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可维护知识节点")
		return
	}
	var req struct {
		ID       string            `json:"id"`
		Name     string            `json:"name"`
		Category string            `json:"category"`
		Material []json.RawMessage `json:"material"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" || req.Name == "" {
		writeErr(w, 400, "id 与 name 必填")
		return
	}
	material, _ := json.Marshal(req.Material)
	if err := s.m.pg.UpsertKBNode(db.KBNode{
		ID: req.ID, Name: req.Name, Category: req.Category, Material: material,
	}); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/kb/prereq — 建前置边。
func (s *Server) setKBPrereq(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可维护知识图谱")
		return
	}
	var req struct {
		NodeID   string `json:"node_id"`
		PrereqID string `json:"prereq_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.NodeID == "" || req.PrereqID == "" {
		writeErr(w, 400, "node_id 与 prereq_id 必填")
		return
	}
	if err := s.m.pg.SetKBPrereq(req.NodeID, req.PrereqID); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// GET /api/review/due — 当前选手到期的复习节点；owner 可加 ?user_id= 查他人。
func (s *Server) listDueReviews(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	userID := v.ID
	if raw := r.URL.Query().Get("user_id"); raw != "" {
		if !v.isOwner() {
			writeErr(w, 403, "仅 owner 可查看他人复习状态")
			return
		}
		if n, err := parsePositiveInt(raw); err == nil {
			userID = n
		}
	}
	rows, err := s.m.pg.DueReviews(userID, time.Now(), 50)
	if err != nil {
		writeErr(w, 500, "读取复习计划失败: "+err.Error())
		return
	}
	// 附带节点名，前端不必再查一次。
	type dueItem struct {
		db.ReviewStateRow
		Name     string `json:"name"`
		Category string `json:"category"`
	}
	out := make([]dueItem, 0, len(rows))
	for _, row := range rows {
		item := dueItem{ReviewStateRow: row}
		if n, err := s.m.pg.GetKBNode(row.NodeID); err == nil && n != nil {
			item.Name = n.Name
			item.Category = n.Category
		}
		out = append(out, item)
	}
	writeJSON(w, 200, map[string]any{"due": out})
}

// POST /api/review/{node}/result — 提交复习结果，按 SM-2 推进（计划书 §7.6）。
func (s *Server) submitReviewResult(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	nodeID := r.PathValue("node")
	if nodeID == "" {
		writeErr(w, 400, "node 不能为空")
		return
	}
	if n, err := s.m.pg.GetKBNode(nodeID); err != nil || n == nil {
		writeErr(w, 404, "知识节点不存在")
		return
	}
	var req struct {
		Correct bool `json:"correct"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	now := time.Now()
	state := coach.NewReviewState(now)
	if existing, err := s.m.pg.GetReviewState(v.ID, nodeID); err == nil && existing != nil {
		state = coach.ReviewState{
			EF: existing.EF, IntervalDays: existing.IntervalDays,
			DueAt: existing.DueAt, LastResult: existing.LastResult,
		}
	}
	next := coach.UpdateReview(state, req.Correct, now)
	row := db.ReviewStateRow{
		UserID: v.ID, NodeID: nodeID, EF: next.EF, IntervalDays: next.IntervalDays,
		DueAt: next.DueAt, LastResult: next.LastResult,
	}
	if err := s.m.pg.UpsertReviewState(row); err != nil {
		writeErr(w, 500, "保存复习状态失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"state": row, "next_due": next.DueAt})
}

// GET /api/review/weakness — 薄弱知识节点 top3（可追溯到 checkpoint）。
func (s *Server) weaknessTop(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	userID := v.ID
	if raw := r.URL.Query().Get("user_id"); raw != "" && v.isOwner() {
		if n, err := parsePositiveInt(raw); err == nil {
			userID = n
		}
	}
	// 数据来源：该选手所有 task 的 checkpoint concept + 是否命中。
	// owner 查自己时用全量任务：他自己的 task 与「代建/指派给学员」的 task 都在
	// 视野里，否则管理员看不到任何薄弱点。指定 user_id 时仍按归属精确过滤。
	var tasks []*db.Task
	var err error
	if v.isOwner() && userID == v.ID {
		tasks, err = s.m.pg.ListTasks()
	} else {
		tasks, err = s.m.pg.ListTasksByOwners([]int64{userID})
	}
	if err != nil {
		writeErr(w, 500, "读取任务失败: "+err.Error())
		return
	}
	type stat struct {
		Concept string   `json:"concept"`
		Total   int      `json:"total"`
		Missed  int      `json:"missed"`
		Refs    []string `json:"checkpoints"`
	}
	stats := map[string]*stat{}
	for _, task := range tasks {
		taskID := task.ID
		cps, err := s.m.pg.ListCheckpoints(taskID)
		if err != nil {
			continue
		}
		latest, _ := s.m.pg.LatestProbePass(taskID)
		for _, cp := range cps {
			concept := cp.Concept
			if concept == "" {
				continue // flag 这类哑节点不参与薄弱点统计
			}
			st := stats[concept]
			if st == nil {
				st = &stat{Concept: concept}
				stats[concept] = st
			}
			st.Total++
			if !latest[cp.ID] {
				st.Missed++
			}
			st.Refs = append(st.Refs, strconv.FormatInt(task.ID, 10)+":"+cp.ID)
		}
	}
	list := make([]*stat, 0, len(stats))
	for _, st := range stats {
		if st.Missed > 0 {
			list = append(list, st)
		}
	}
	// 按未命中率降序，同率按未命中数降序；取 top3。
	sort.SliceStable(list, func(i, j int) bool {
		ri := float64(list[i].Missed) / float64(maxInt(list[i].Total, 1))
		rj := float64(list[j].Missed) / float64(maxInt(list[j].Total, 1))
		if ri != rj {
			return ri > rj
		}
		return list[i].Missed > list[j].Missed
	})
	if len(list) > 3 {
		list = list[:3]
	}
	writeJSON(w, 200, map[string]any{"weak": list})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func parsePositiveInt(raw string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0, errNotPositive
	}
	return n, nil
}

type positiveIntError struct{}

func (positiveIntError) Error() string { return "需要正整数" }

var errNotPositive = positiveIntError{}

// GET /api/review/recommend?node=<id> — D6 复习题推荐。
// 排除刚做过的题（可传 just_done=a,b），优先同节点不同题目。
func (s *Server) recommendReview(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	if nodeID == "" {
		writeErr(w, 400, "node 不能为空")
		return
	}
	node, err := s.m.pg.GetKBNode(nodeID)
	if err != nil || node == nil {
		writeErr(w, 404, "知识节点不存在")
		return
	}
	var candidates []coach.MaterialRef
	for _, m := range db.KBNodeMaterial(*node) {
		candidates = append(candidates, coach.MaterialRef{Kind: m.Kind, Ref: m.Ref, Note: m.Note})
	}
	var justDone []string
	if raw := r.URL.Query().Get("just_done"); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				justDone = append(justDone, p)
			}
		}
	}
	pick, reason, ok := coach.Recommend(coach.RecommendInput{
		NodeID: nodeID, Candidates: candidates, JustDone: justDone,
	})
	if !ok {
		writeJSON(w, 200, map[string]any{"recommended": nil, "reason": reason})
		return
	}
	writeJSON(w, 200, map[string]any{"recommended": pick, "reason": reason})
}

// POST /api/score/calibrate — D2 三锚点单调性校准。
// 参数化而非把默认锚点写死：不同题库的权重需要各自校准。
func (s *Server) calibrateWeights(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可校准权重")
		return
	}
	var req struct {
		Anchors []score.Input `json:"anchors"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if len(req.Anchors) != 3 {
		writeErr(w, 400, "需要恰好 3 条锚点轨迹（新手 / 中等 / 高手）")
		return
	}
	anchors, ok, reason := score.Calibrate(req.Anchors)
	if !ok {
		writeJSON(w, 409, map[string]any{"ok": false, "reason": reason, "anchors": anchors})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "anchors": anchors})
}
