package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/db"
)

func (s *Server) getStudyStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	id, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "任务不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	stats, err := pg.ReadStudyStats(r.Context(), id, v.ID)
	if err != nil {
		writeErr(w, 500, "读取题目统计失败")
		return
	}
	if stats == nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	redactor := newKBRedactor(db.ChallengeCard{})
	for i, item := range stats.Details {
		if gateSensitive("code", item.Code) != nil || len(redactor.Scan(item.Code)) > 0 {
			stats.Details[i].Code = ""
		}
	}
	for _, group := range stats.Categories {
		if gateSensitive("category", group.Category) != nil || len(redactor.Scan(group.Category)) > 0 {
			writeErr(w, 422, "分类数据需要脱敏后才能导出")
			return
		}
	}
	writeJSON(w, 200, stats)
}

type studyMaterial struct {
	Kind       string     `json:"kind"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Revision   string     `json:"revision"`
	Existing   *string    `json:"existing,omitempty"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
}

// Never use patches, structured playbooks or filesystem paths as study material.
func studyCandidate(p retroJudgePayload, pid string) (m studyMaterial) {
	for _, k := range p.KBProposals {
		if k.ID == pid && k.Kind == "concept" {
			m.Kind = "concept"
			m.Title = k.Name
			m.Body = k.Content
			return
		}
	}
	for _, k := range p.SkillProposals {
		if k.ID == pid {
			m.Kind = "skill"
			m.Title = k.SkillName + " · " + k.Section
			m.Body = k.PatchSummary
			return
		}
	}
	return
}

func (s *Server) reviewStudyMaterial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	j, p, pid, ok := s.runtimeRetroProposal(w, r)
	if !ok {
		return
	}
	v, _ := viewerFrom(r)
	var input struct {
		Title    string `json:"title"`
		Revision string `json:"revision"`
		Confirm  bool   `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decodeStrictJSON(r, &input) != nil {
		writeErr(w, 400, "审核参数无效")
		return
	}
	m := studyCandidate(p, pid)
	if m.Kind == "" || strings.TrimSpace(m.Body) == "" {
		writeErr(w, 422, "仅支持概念节点和有摘要的学习资料")
		return
	}
	if input.Title != "" {
		m.Title = input.Title
	}
	m.Title = strings.Join(strings.Fields(m.Title), " ")
	if m.Title == "" || utf8.RuneCountInString(m.Title) > 160 || strings.IndexFunc(m.Title, unicode.IsControl) >= 0 {
		writeErr(w, 400, "请填写 1–160 字的标题")
		return
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(j.TaskID)
	if err != nil {
		writeErr(w, 500, "无法核对资料")
		return
	}
	text := m.Title + "\n" + m.Body
	if gateSensitive("study", text) != nil || len(newKBRedactor(card).Scan(text)) > 0 {
		writeErr(w, 422, "资料需脱敏后才能保存")
		return
	}
	m.Revision = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%s/%s\x00%s\x00%s", v.ID, j.ReportID, pid, m.Kind, m.Title, m.Body))))
	ctx := r.Context()
	pg := s.m.pg
	if !input.Confirm {
		err := pg.QueryRowContext(ctx, `SELECT CASE WHEN r.owner_id=$1 AND COALESCE(NULLIF(t.owner_id,0),1)=$1 AND t.deleted_at IS NULL
 THEN m.body ELSE '该名称已被占用，原资料不可见' END
 FROM retro_study_materials m JOIN task_runtime_retro_reports r ON r.id=m.report_id JOIN tasks t ON t.id=r.task_id
 WHERE m.owner_id=$1 AND m.kind=$2 AND lower(m.title)=lower($3)`, v.ID, m.Kind, m.Title).Scan(&m.Existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeErr(w, 500, "无法核对标题")
			return
		}
		writeJSON(w, 200, m)
		return
	}
	if input.Revision != m.Revision {
		writeErr(w, 409, "内容有变化，请重新预览")
		return
	}
	tx, err := pg.BeginTx(ctx, nil)
	if err != nil {
		writeErr(w, 500, "无法保存")
		return
	}
	defer tx.Rollback()
	var locked int64
	err = tx.QueryRowContext(ctx, `SELECT r.id FROM task_runtime_retro_reports r JOIN tasks t ON t.id=r.task_id
 WHERE r.id=$1 AND r.owner_id=$2 AND COALESCE(NULLIF(t.owner_id,0),1)=$2 AND t.deleted_at IS NULL
 AND r.judge_status=$3 AND r.judge_payload=$4::jsonb AND NOT (coalesce(r.judge_decisions,'{}') ? $5)
 FOR UPDATE OF r,t`, j.ReportID, v.ID, db.RuntimeRetroJudgeDone, string(j.Payload), pid).Scan(&locked)
	if err != nil {
		writeErr(w, 409, "提案已处理或已失效")
		return
	}
	var savedID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO retro_study_materials(owner_id,report_id,proposal_id,kind,title,body,revision)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING RETURNING id,reviewed_at`, v.ID, j.ReportID, pid, m.Kind, m.Title, m.Body, m.Revision).Scan(&savedID, &m.ReviewedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 409, "标题冲突，请改名后重新预览")
		return
	}
	if err != nil {
		writeErr(w, 500, "无法保存资料")
		return
	}
	decision, _ := json.Marshal(retroJudgeDecision{State: "adopted", At: *m.ReviewedAt, Result: map[string]any{"kind": "study", "status": "个人资料已保存", "node_id": fmt.Sprint(savedID), "revision": m.Revision, "reviewer_id": fmt.Sprint(v.ID)}})
	if _, err = tx.ExecContext(ctx, `UPDATE task_runtime_retro_reports SET judge_decisions=jsonb_set(COALESCE(judge_decisions,'{}'),ARRAY[$2::text],$3::jsonb,true),judge_updated_at=now() WHERE id=$1`, locked, pid, string(decision)); err != nil || tx.Commit() != nil {
		writeErr(w, 500, "保存审核记录失败")
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) getStudyMaterials(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	id, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "复盘不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	j, err := pg.GetRuntimeRetroJudge(r.Context(), id, v.ID)
	if err != nil || j == nil {
		writeErr(w, 404, "复盘不存在")
		return
	}
	rows, err := pg.QueryContext(r.Context(), `SELECT m.kind,m.title,m.body,m.revision,m.reviewed_at FROM retro_study_materials m
 JOIN task_runtime_retro_reports r ON r.id=m.report_id JOIN tasks t ON t.id=r.task_id
 WHERE m.report_id=$1 AND m.owner_id=$2 AND r.owner_id=$2 AND COALESCE(NULLIF(t.owner_id,0),1)=$2 AND t.deleted_at IS NULL ORDER BY m.id`, id, v.ID)
	if err != nil {
		writeErr(w, 500, "读取资料失败")
		return
	}
	defer rows.Close()
	list := []studyMaterial{}
	for rows.Next() {
		var m studyMaterial
		if rows.Scan(&m.Kind, &m.Title, &m.Body, &m.Revision, &m.ReviewedAt) != nil {
			writeErr(w, 500, "读取资料失败")
			return
		}
		list = append(list, m)
	}
	if rows.Err() != nil {
		writeErr(w, 500, "读取资料失败")
		return
	}
	writeJSON(w, 200, list)
}
