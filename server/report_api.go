package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/coach"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/report"
	"github.com/Chasingbro/ctftutor/score"
)

// GET /api/tasks/{id}/writeup — 解题模式的 writeup（计划书 §7.7）。
func (s *Server) taskWriteup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	card, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if mode == "" {
		mode = "pentest"
	}
	if mode == "pentest" {
		writeErr(w, 409, "该任务是渗透测试模式，不生成 writeup")
		return
	}
	// 候选 / 已验证 flag / 人工反馈只对 owner 或任务归属人可见；指派 coach
	// 仍可读 writeup，但响应与 markdown 都不带这些字段（含历史与复核反馈事实）。
	privileged := s.flagReviewAccessOwner(r, taskID)
	in := report.WriteupInput{
		Title: task.Name, Category: card.Category, Goal: task.Goal,
		GeneratedAt: time.Now(),
	}
	if in.Title == "" {
		in.Title = task.Description
	}
	// 思路链来自探索图：intent / fact / finding 三类节点按 id 升序。
	exp := s.m.pg.Exploration(task.ExpID)
	if exp != nil {
		for _, kind := range []string{db.KindIntent, db.KindFact, db.KindFinding} {
			nodes, err := exp.ListByKind(kind, 500)
			if err != nil {
				continue
			}
			for _, n := range nodes {
				var payload struct {
					Text       string `json:"text"`
					Summary    string `json:"summary"`
					PoC        string `json:"poc"`
					FlagReview string `json:"flag_review"`
				}
				_ = json.Unmarshal(n.Payload, &payload)
				if payload.FlagReview != "" && !privileged {
					continue
				}
				text := payload.Text
				if text == "" {
					text = payload.Summary
				}
				step := report.WriteupStep{Kind: kind, Text: text, Command: payload.PoC}
				if n.State == "dismissed" || n.State == "exhausted" || n.State == "blocked" {
					in.Failures = append(in.Failures, step)
					continue
				}
				in.Build = append(in.Build, step)
			}
		}
	}
	// flag 只取自通过探针校验的 checkpoint，绝不回显未验证的候选值。
	if p, err := s.flagFromVerifiedProbe(task, taskID, card); err == nil && privileged {
		in.Flag = p
	}
	// 人工平台验证状态来自复核账本：这是报告里的候选来源，不能由 GET 产生副作用。
	latest, history := s.flagReviewDTOs(task)
	if !privileged {
		latest, history = nil, []flagReviewView{}
	}
	if latest != nil {
		in.CandidateFlag = latest.Candidate
		in.VerificationStatus = latest.State
		in.VerificationFeedback = latest.Feedback
		in.FlagSource = latest.Source
	}
	out := report.RenderWriteup(in)
	writeJSON(w, 200, map[string]any{
		"markdown": out, "mode": mode,
		"flag_review": latest, "flag_review_history": history,
	})
}

// flagFromVerifiedProbe 从最近一次通过的 flag_match 探针里取候选值。探针历史
// 只存哈希前缀，所以明文来自「本次提交并已被判定通过」的请求——这里通过
// challenge_card 中记录的 last_flag 读取；没有就返回空。
func (s *Server) flagFromVerifiedProbe(task *Task, taskID int64, card db.ChallengeCard) (string, error) {
	latest, err := s.m.pg.LatestProbePass(taskID)
	if err != nil {
		return "", err
	}
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil {
		return "", err
	}
	for _, cp := range cps {
		if !latest[cp.ID] {
			continue
		}
		var spec struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(cp.Probe, &spec) == nil && spec.Type == "flag_match" {
			return card.VerifiedFlag, nil
		}
	}
	return "", nil
}

// GET /api/tasks/{id}/review-report — 指导模式复盘报告，一页四格（§7.7）。
func (s *Server) taskReviewReport(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	in, err := s.computeScoreInput(task, taskID)
	if err != nil {
		writeErr(w, 500, "组装复盘数据失败: "+err.Error())
		return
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
		writeErr(w, 409, "题目未定义 checkpoint，无法生成复盘")
		return
	}

	// checkpoint 命中图。
	cps, _ := s.m.pg.ListCheckpoints(taskID)
	latest, _ := s.m.pg.LatestProbePass(taskID)
	reviewCps := make([]report.ReviewCheckpoint, 0, len(cps))
	for _, cp := range cps {
		reviewCps = append(reviewCps, report.ReviewCheckpoint{
			ID: cp.ID, Title: cp.Title, Hit: latest[cp.ID],
		})
	}

	// 卡点分类（规则先行）。
	diag := s.diagnoseTask(task)

	// 补什么：未命中 checkpoint 关联的知识节点 + 前置。
	var nextSteps []string
	seen := map[string]bool{}
	for _, cp := range cps {
		if latest[cp.ID] || cp.Concept == "" || seen[cp.Concept] {
			continue
		}
		seen[cp.Concept] = true
		step := cp.Concept
		if node, err := s.m.pg.GetKBNode(cp.Concept); err == nil && node != nil {
			step = node.Name + "（" + node.ID + "）"
			if prereqs, err := s.m.pg.ListKBPrereqs(node.ID); err == nil && len(prereqs) > 0 {
				step += "，前置：" + strings.Join(prereqs, "、")
			}
		}
		nextSteps = append(nextSteps, step)
	}
	if len(nextSteps) == 0 && len(reviewCps) > 0 {
		nextSteps = append(nextSteps, "重做本题，要求零提示通过")
	}

	var narrative string
	var refSeq int64
	if len(diag.Evidence) > 0 {
		narrative = diag.Evidence[0].Reason
		refSeq = diag.Evidence[0].Seq
	}
	title := task.Name
	if title == "" {
		title = task.Description
	}
	out := report.RenderReview(report.ReviewInput{
		Title: title, CCI: bd.CCI, C: bd.C, E: bd.E,
		HintsUsed: bd.HintsUsed, HintBudget: bd.HintBudget,
		Checkpoints:     reviewCps,
		BottleneckLabel: diag.Label, BottleneckType: string(diag.Type),
		Narrative:   narrative,
		RefSeq:      refSeq,
		NextSteps:   nextSteps,
		GeneratedAt: time.Now(),
	})
	writeJSON(w, 200, map[string]any{
		"markdown": out, "score": bd, "diagnosis": diag,
	})
}

// coachTrace 把活动轨迹整理成 coach 需要的行；复盘、诊断与 LLM 复核共用。
func (s *Server) coachTrace(task *Task) []coach.Activity {
	rows, _ := s.m.pg.TaskActivity(task.ExpID, 1000)
	trace := make([]coach.Activity, 0, len(rows))
	for _, row := range rows {
		if row.Kind != "tool_use" && row.Kind != "tool_result" {
			continue
		}
		trace = append(trace, coach.Activity{
			Seq: row.ID, Tool: row.Tool, IsError: row.IsError,
			Summary: row.Summary, Detail: row.Detail, Input: row.Input,
		})
	}
	return trace
}

// coachCard 组装规则分类需要的题面信号。
func (s *Server) coachCard(task *Task, trace []coach.Activity) coach.Card {
	taskID := mustParseInt64(task.ID)
	cps, _ := s.m.pg.ListCheckpoints(taskID)
	files, _ := s.m.pg.ListChallengeFiles(taskID, "")
	materialPaths := make([]string, 0, len(files))
	for _, f := range files {
		materialPaths = append(materialPaths, f.StoredPath)
	}
	card := coach.Card{
		MaterialTouched: coach.TouchedMaterial(trace, materialPaths),
		HitOrder:        s.checkpointHitOrder(task),
	}
	for _, cp := range cps {
		card.Checkpoints = append(card.Checkpoints, cp.ID)
	}
	if meta, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
		card.Category = meta.Category
	}
	return card
}

// diagnoseTask 把轨迹整理成 coach 的输入并分类，供复盘与诊断接口共用。
func (s *Server) diagnoseTask(task *Task) coach.Diagnosis {
	trace := s.coachTrace(task)
	return coach.Classify(trace, s.coachCard(task, trace))
}

// POST /api/tasks/{id}/shortest-path/derive — D10：有参考解则自动推导最短路径，
// 结果标记为 derived 待人工确认；无参考解返回 409 要求手工填。
func (s *Server) deriveShortestPath(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	if v, _ := viewerFrom(r); !v.isOwner() {
		writeErr(w, 403, "仅 owner 可推导最短路径")
		return
	}
	taskID := mustParseInt64(task.ID)
	cps, err := s.m.pg.ListCheckpoints(taskID)
	if err != nil || len(cps) == 0 {
		writeErr(w, 409, "题目未定义 checkpoint，无法推导")
		return
	}
	// 参考解 = 官方 solve_script 附件；没有则不猜。
	files, _ := s.m.pg.ListChallengeFiles(taskID, "solve_script")
	if len(files) == 0 {
		writeErr(w, 409, "本题没有参考解（solve_script），请手工填写 shortest_path")
		return
	}
	// 有参考解时，最短路径取 checkpoint 定义数的下界：参考解每步至少命中一个。
	derived := len(cps)
	card, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 500, "读取题目元数据失败: "+err.Error())
		return
	}
	card.ShortestPath = derived
	card.ShortestPathSource = "derived"
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, ownerID); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"shortest_path": derived, "source": "derived",
		"note": "自动推导结果，请在题目设置中确认后才会用于正式评分",
	})
}
