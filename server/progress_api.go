package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/report"
	"github.com/Chasingbro/ctftutor/score"
)

// progressRow 是一名选手在某道题上的进度摘要（E2 选手进度总览）。
type progressRow struct {
	TaskID           string  `json:"task_id"`
	TaskName         string  `json:"task_name"`
	Category         string  `json:"category"`
	Mode             string  `json:"mode"`
	CCI              float64 `json:"cci"`
	CheckpointsHit   int     `json:"checkpoints_hit"`
	CheckpointsTotal int     `json:"checkpoints_total"`
	HintsUsed        int     `json:"hints_used"`
	HintBudget       int     `json:"hint_budget"`
	Completed        bool    `json:"completed"`
}

// GET /api/users/{id}/progress — 选手进度总览。owner 看全部，coach 只看被指派学员。
func (s *Server) userProgress(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	userID, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "用户 id 无效")
		return
	}
	if !s.canViewUser(v, userID) {
		writeErr(w, 403, "无权查看该选手进度")
		return
	}
	target, err := s.m.pg.GetUser(userID)
	if err != nil || target == nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	tasks, err := s.m.pg.ListTasksByOwners([]int64{userID})
	if err != nil {
		writeErr(w, 500, "读取任务失败: "+err.Error())
		return
	}
	rows := make([]progressRow, 0, len(tasks))
	for _, dbTask := range tasks {
		taskID := dbTask.ID
		card, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
		cps, _ := s.m.pg.ListCheckpoints(taskID)
		latest, _ := s.m.pg.LatestProbePass(taskID)
		hit := 0
		scCps := make([]score.Checkpoint, 0, len(cps))
		for _, cp := range cps {
			if latest[cp.ID] {
				hit++
			}
			scCps = append(scCps, score.Checkpoint{ID: cp.ID, Weight: cp.Weight, Hit: latest[cp.ID]})
		}
		hints, sawL4 := hintUsageForExp(s.m.pg, dbTask.ExplorationID)
		budget := card.HintBudget
		if budget <= 0 {
			budget = 5
		}
		var cci float64
		if bd, err := score.Compute(score.Input{
			Checkpoints: scCps, Steps: 0, ShortestPath: card.ShortestPath,
			HintsUsed: hints, HintBudget: budget, Weights: score.WeightsDefault,
			HintCapped: sawL4 || hints >= budget,
		}); err == nil {
			cci = bd.CCI
		}
		name := dbTask.Name
		if name == "" {
			name = dbTask.Description
		}
		rows = append(rows, progressRow{
			TaskID: strconv.FormatInt(dbTask.ID, 10), TaskName: name,
			Category: card.Category, Mode: mode,
			CCI: cci, CheckpointsHit: hit, CheckpointsTotal: len(cps),
			HintsUsed: hints, HintBudget: budget,
			Completed: dbTask.CompletedAt != nil,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].CCI > rows[j].CCI })
	var avg float64
	for _, row := range rows {
		avg += row.CCI
	}
	if len(rows) > 0 {
		avg /= float64(len(rows))
	}
	writeJSON(w, 200, map[string]any{
		"user": target, "tasks": rows, "count": len(rows), "average_cci": round2(avg),
	})
}

// canViewUser 判定当前调用者能否看某用户的数据：owner 全通；本人可看自己；
// coach 只能看被指派的学员。
func (s *Server) canViewUser(v viewer, targetID int64) bool {
	if v.isOwner() || v.ID == targetID {
		return true
	}
	if v.Role != db.RoleCoach {
		return false
	}
	trainees, err := s.m.pg.ListCoachTrainees(v.ID)
	if err != nil {
		return false
	}
	for _, id := range trainees {
		if id == targetID {
			return true
		}
	}
	return false
}

func round2(f float64) float64 {
	return float64(int64(f*100+0.5)) / 100
}

// GET /api/users/overview — owner 视角的全体选手概览（E2）。
func (s *Server) usersOverview(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可查看全体概览")
		return
	}
	users, err := s.m.pg.ListUsers()
	if err != nil {
		writeErr(w, 500, "读取用户失败: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		if u.Disabled {
			continue
		}
		tasks, _ := s.m.pg.ListTasksByOwners([]int64{u.ID})
		due, _ := s.m.pg.DueReviews(u.ID, time.Now(), 100)
		out = append(out, map[string]any{
			"id": u.ID, "username": u.Username, "role": u.Role, "level": u.Level,
			"task_count": len(tasks), "due_reviews": len(due),
			"last_login_at": u.LastLoginAt,
		})
	}
	writeJSON(w, 200, map[string]any{"users": out})
}

// GET /api/tasks/{id}/review-report/export — 单题复盘导出 Markdown 附件（E4）。
func (s *Server) exportReviewReport(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	md, err := s.buildReviewMarkdown(task)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	name := strings.TrimSpace(task.Name)
	if name == "" {
		name = "review"
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q", safeFilename(name)+"-review.md"))
	_, _ = w.Write([]byte(md))
}

// POST /api/review/export/batch — 批量导出当前用户可见的复盘报告（E4）。
// 返回一个多文档拼接的 Markdown，按题目分节。
func (s *Server) exportReviewBatch(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	ownerIDs := []int64{v.ID}
	if v.isOwner() {
		users, err := s.m.pg.ListUsers()
		if err != nil {
			writeErr(w, 500, "读取用户失败: "+err.Error())
			return
		}
		ownerIDs = ownerIDs[:0]
		for _, u := range users {
			ownerIDs = append(ownerIDs, u.ID)
		}
	} else if v.Role == db.RoleCoach {
		if trainees, err := s.m.pg.ListCoachTrainees(v.ID); err == nil {
			ownerIDs = append(ownerIDs, trainees...)
		}
	}
	tasks, err := s.m.pg.ListTasksByOwners(ownerIDs)
	if err != nil {
		writeErr(w, 500, "读取任务失败: "+err.Error())
		return
	}
	var b strings.Builder
	b.WriteString("# CTF 复盘报告合集\n\n")
	b.WriteString(fmt.Sprintf("- 导出时间：%s\n", time.Now().Format("2006-01-02 15:04:05")))
	b.WriteString(fmt.Sprintf("- 题目数量：%d\n\n---\n\n", len(tasks)))
	written := 0
	for _, dbTask := range tasks {
		md, err := s.buildReviewMarkdownByID(dbTask.ID)
		if err != nil {
			continue // 没有 checkpoint 的题跳过，不让它拖垮整批
		}
		b.WriteString(md)
		b.WriteString("\n---\n\n")
		written++
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="ctf-reviews.md"`)
	_, _ = w.Write([]byte(b.String()))
}

// buildReviewMarkdown 复用与单题接口相同的组装逻辑，避免两处口径漂移。
func (s *Server) buildReviewMarkdown(task *Task) (string, error) {
	return s.buildReviewMarkdownByID(mustParseInt64(task.ID))
}

// buildReviewMarkdownByID 是批量导出用的入口：直接按 task id 组装。
func (s *Server) buildReviewMarkdownByID(taskID int64) (string, error) {
	task := s.serverTaskOrNil(taskID)
	if task == nil {
		return "", fmt.Errorf("任务 %d 未加载", taskID)
	}
	in, err := s.computeScoreInput(task, taskID)
	if err != nil {
		return "", fmt.Errorf("组装复盘数据失败: %w", err)
	}
	budget := in.Card.HintBudget
	if budget <= 0 {
		budget = 5
	}
	bd, err := score.Compute(score.Input{
		Checkpoints: in.Checkpoints, Steps: in.Steps, ShortestPath: in.Card.ShortestPath,
		HintsUsed: in.Hints, HintBudget: budget, Weights: score.WeightsDefault,
		HintCapped: in.SawL4 || in.Hints >= budget,
	})
	if err != nil {
		return "", fmt.Errorf("题目未定义 checkpoint，无法生成复盘")
	}
	cps, _ := s.m.pg.ListCheckpoints(taskID)
	latest, _ := s.m.pg.LatestProbePass(taskID)
	reviewCps := make([]report.ReviewCheckpoint, 0, len(cps))
	for _, cp := range cps {
		reviewCps = append(reviewCps, report.ReviewCheckpoint{
			ID: cp.ID, Title: cp.Title, Hit: latest[cp.ID],
		})
	}
	diag := s.diagnoseTask(task)
	var narrative string
	var refSeq int64
	if len(diag.Evidence) > 0 {
		narrative = diag.Evidence[0].Reason
		refSeq = diag.Evidence[0].Seq
	} else {
		// 报告必须能引用行号（计划书 §7.5 验收项）：没有具体依据时，指向轨迹最后一行。
		narrative = "四类规则未命中，按轨迹整体判断"
		refSeq = s.lastTraceSeq(task)
	}
	title := task.Name
	if title == "" {
		title = task.Description
	}
	return report.RenderReview(report.ReviewInput{
		Title: title, CCI: bd.CCI, C: bd.C, E: bd.E,
		HintsUsed: bd.HintsUsed, HintBudget: bd.HintBudget,
		Checkpoints:     reviewCps,
		BottleneckLabel: diag.Label, BottleneckType: string(diag.Type),
		Narrative: narrative, RefSeq: refSeq,
		GeneratedAt: time.Now(),
	}), nil
}

// lastTraceSeq 返回该任务轨迹最后一行 activity.id；没有轨迹返回 0。
func (s *Server) lastTraceSeq(task *Task) int64 {
	rows, err := s.m.pg.TaskActivity(task.ExpID, 1000)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return rows[len(rows)-1].ID
}

// safeFilename 去掉会破坏 Content-Disposition 的字符。
func safeFilename(name string) string {
	replacer := strings.NewReplacer(`"`, "", `\`, "", "/", "-", "\n", " ", "\r", " ")
	return strings.TrimSpace(replacer.Replace(name))
}

// serverTaskOrNil 按 task id 在内存里取运行时任务；未加载时返回 nil。
func (s *Server) serverTaskOrNil(taskID int64) *Task {
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok {
		return nil
	}
	return t
}

// hintUsageForExp 统计某探索里已释放（consumed）的 hint 数量与是否看过 L4。
// 与 hintUsage 同口径，但只依赖 expID，便于处理 db.Task。
func hintUsageForExp(pg *db.DB, expID int64) (int, bool) {
	exp := pg.Exploration(expID)
	if exp == nil {
		return 0, false
	}
	hints, err := exp.ListByKind(db.KindHint, 1000)
	if err != nil {
		return 0, false
	}
	used := 0
	sawL4 := false
	for _, h := range hints {
		if h.State != "consumed" {
			continue
		}
		used++
		var payload struct {
			Level int `json:"level"`
		}
		if json.Unmarshal(h.Payload, &payload) == nil && payload.Level == 4 {
			sawL4 = true
		}
	}
	return used, sawL4
}
