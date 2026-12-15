package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/db"
)

func safeStudyText(text string, max int) bool {
	return utf8.RuneCountInString(text) <= max && gateSensitive("study", text) == nil && len(newKBRedactor(db.ChallengeCard{}).Scan(text)) == 0
}
func checkStudyRecord(r *db.StudyRecord) bool {
	if !safeStudyText(r.Platform, 120) {
		r.Platform = ""
	}
	if !safeStudyText(r.Name, 200) {
		r.Name = ""
	}
	redactor := newKBRedactor(db.ChallengeCard{})
	for _, f := range []*db.StudyFrame{&r.Frame, r.Baseline} {
		if f == nil {
			continue
		}
		for i := range f.Rows {
			row := &f.Rows[i]
			if gateSensitive("code", row.Code) != nil || len(redactor.Scan(row.Code)) > 0 {
				row.Code = ""
			}
			if gateSensitive("category", row.Category) != nil || len(redactor.Scan(row.Category)) > 0 {
				row.Category = "未分类"
			}
		}
	}
	return true
}
func (s *Server) listStudyRecords(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	if r.URL.Query().Get("view") == "boards" {
		names, err := pg.StudyBoardNames(r.Context(), v.ID)
		if err != nil {
			writeErr(w, 500, "读取题单失败")
			return
		}
		writeJSON(w, 200, names)
		return
	}
	var task int64
	if r.URL.Query().Has("task") {
		task, ok = parseCanonicalID(r.URL.Query().Get("task"))
		if !ok {
			writeErr(w, 400, "任务编号无效")
			return
		}
	}
	list, err := db.ReadStudyRecords(r.Context(), pg, v.ID, task)
	if err != nil {
		writeErr(w, 500, "读取档案失败")
		return
	}
	for i := range list {
		checkStudyRecord(&list[i])
	}
	writeJSON(w, 200, list)
}
func (s *Server) changeStudyRecord(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	task, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "任务不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var in db.StudyChange
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	if decodeStrictJSON(r, &in) != nil || !safeStudyText(in.Settings.Board, 80) || !safeStudyText(in.Settings.Version, 64) || !safeStudyText(in.Settings.Note, 300) {
		writeErr(w, 400, "请检查名称、版本和备注，勿包含敏感信息")
		return
	}
	in.Settings.Board = strings.Join(strings.Fields(in.Settings.Board), " ")
	err := pg.ChangeStudyRecord(r.Context(), v.ID, task, in, checkStudyRecord)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "任务不存在")
		return
	}
	if errors.Is(err, db.ErrStudyConflict) {
		writeErr(w, 409, "记录已变更或当前状态不允许此操作，请刷新")
		return
	}
	if err != nil {
		writeErr(w, 500, "写入记录失败")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type studyIssueInput struct {
	Material     string `json:"material,omitempty"`
	ID           int64  `json:"id,string,omitempty"`
	Revision     int64  `json:"revision"`
	Report       int64  `json:"report,string,omitempty"`
	Title        string `json:"title"`
	Code         string `json:"code"`
	State        string `json:"state"`
	Evidence     string `json:"evidence"`
	Note         string `json:"note"`
	Commit       string `json:"commit"`
	Verification string `json:"verification"`
}
type studyIssue struct {
	studyIssueInput
	Task    int64     `json:"task,string"`
	Updated time.Time `json:"updated"`
}

var studyGit = regexp.MustCompile("^[a-fA-F0-9]{7,64}$")

func (s *Server) saveStudyIssue(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	task, ok := parseCanonicalID(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "任务不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	var in studyIssueInput
	if decodeStrictJSON(r, &in) != nil || strings.TrimSpace(in.Title) == "" || !safeStudyText(in.Title, 120) || !safeStudyText(in.Code, 64) ||
		!safeStudyText(in.Note, 600) || !safeStudyText(in.Evidence, 400) || !safeStudyText(in.Verification, 400) ||
		(in.Commit != "" && !studyGit.MatchString(in.Commit)) || in.ID < 0 || in.Report < 0 {
		writeErr(w, 400, "请核对问题内容及提交编号，勿包含敏感信息")
		return
	}
	switch in.State {
	case "pending", "confirmed", "handled", "checking":
	case "verified":
		if strings.TrimSpace(in.Verification) == "" {
			writeErr(w, 400, "请填写验证记录")
			return
		}
	default:
		writeErr(w, 400, "无效状态")
		return
	}
	id, rev, report := in.ID, in.Revision, in.Report
	in.ID = 0
	in.Revision = 0
	in.Report = 0
	body, _ := json.Marshal(in)
	ctx := r.Context()
	var saved int64
	err := pg.QueryRowContext(ctx, `WITH allowed AS (
 SELECT t.id FROM tasks t WHERE t.id=$1 AND t.deleted_at IS NULL AND coalesce(nullif(t.owner_id,0),1)=$2
 AND ($7::text='' OR EXISTS (SELECT 1 FROM retro_study_materials m WHERE m.owner_id=$2 AND m.report_id=$3 AND m.revision=$7))
 AND ($3::bigint=0 OR EXISTS (SELECT 1 FROM task_runtime_retro_reports r WHERE r.id=$3 AND r.task_id=t.id AND r.owner_id=$2))
 ), added AS (
 INSERT INTO study_issues(task_id,owner_id,report_id,content)
 SELECT id,$2,nullif($3,0),$4::jsonb FROM allowed WHERE $5::bigint=0 AND $6::bigint=0 RETURNING id
 ), edited AS (
 UPDATE study_issues SET content=$4::jsonb, revision=revision+1,updated_at=now()
 WHERE id=$5 AND revision=$6 AND owner_id=$2 AND task_id IN (SELECT id FROM allowed)
 AND coalesce(report_id,0)=$3 RETURNING id
 ) SELECT id FROM added UNION ALL SELECT id FROM edited`, task, v.ID, report, string(body), id, rev, in.Material).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 409, "来源无效或记录已变化")
		return
	}
	if err != nil {
		writeErr(w, 500, "保存问题失败")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (s *Server) listStudyIssues(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	rows, err := pg.QueryContext(r.Context(), `SELECT i.content,i.id,i.task_id,i.revision,coalesce(i.report_id,0),i.updated_at FROM study_issues i
 JOIN tasks t ON t.id=i.task_id
 LEFT JOIN task_runtime_retro_reports r ON r.id=i.report_id
 WHERE i.owner_id=$1 AND coalesce(nullif(t.owner_id,0),1)=$1 AND (t.deleted_at IS NULL OR t.archived_at IS NOT NULL)
 AND (i.report_id IS NULL OR (r.owner_id=$1 AND r.task_id=i.task_id)) ORDER BY i.updated_at DESC,i.id DESC`, v.ID)
	if err != nil {
		writeErr(w, 500, "读取问题失败")
		return
	}
	defer rows.Close()
	list := []studyIssue{}
	for rows.Next() {
		var i studyIssue
		var b []byte
		if rows.Scan(&b, &i.ID, &i.Task, &i.Revision, &i.Report, &i.Updated) != nil {
			writeErr(w, 500, "读取问题失败")
			return
		}
		rev := i.Revision
		if json.Unmarshal(b, &i.studyIssueInput) != nil {
			writeErr(w, 500, "读取问题失败")
			return
		}
		i.Revision = rev
		list = append(list, i)
	}
	if rows.Err() != nil {
		writeErr(w, 500, "读取问题失败")
		return
	}
	writeJSON(w, 200, list)
}
