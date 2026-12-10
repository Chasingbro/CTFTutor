package db

import (
	"database/sql"
	"errors"
)

// KBPack 是一条任务级知识包（schema J9：kb_packs）。
type KBPack struct {
	ID            int64  `json:"id"`
	TaskID        int64  `json:"task_id"`
	ExplorationID *int64 `json:"exploration_id,omitempty"`
	Version       int    `json:"version"`
	Status        string `json:"status"`
	Title         string `json:"title"`
	Summary       string `json:"summary"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	Error         string `json:"error"`
}

// KBStep 是知识包里的一个解题步骤（schema J9：kb_steps）。
type KBStep struct {
	ID          int64  `json:"id"`
	PackID      int64  `json:"pack_id"`
	StepNo      int    `json:"step_no"`
	Title       string `json:"title"`
	Observation string `json:"observation"`
	Hypothesis  string `json:"hypothesis"`
	Action      string `json:"action"`
	Result      string `json:"result"`
	Decision    string `json:"decision"`
	Goal        string `json:"goal"`
	Command     string `json:"command"`
	IsKeyStep   bool   `json:"is_key_step"`
}

// KBPackDraft 是抽取出的知识包与其步骤，供落库使用。
type KBPackDraft struct {
	Title   string
	Summary string
	Model   string
	Steps   []KBStep
}

var (
	errKBPackExists        = errors.New("该任务已有知识包")
	errKBPackNotFound      = errors.New("知识包不存在")
	errKBPackBadTransition = errors.New("不允许的知识包状态迁移")
)

// CreateKBPack 为任务新建一个 extracting 状态的知识包并写入步骤。一个任务只有一个
// 知识包（UNIQUE(task_id, version) + version 固定 1），重复抽取返回已存在的 id。
func (d *DB) CreateKBPack(taskID, expID int64, draft KBPackDraft) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck

	var packID int64
	err = tx.QueryRow(`INSERT INTO kb_packs(task_id, exploration_id, version, status, title, summary, model, prompt_version)
		VALUES ($1,$2,1,'review',$3,$4,$5,'deterministic/v1')
		ON CONFLICT (task_id, version) DO NOTHING
		RETURNING id`, taskID, expID, draft.Title, draft.Summary, draft.Model).Scan(&packID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errKBPackExists
	}
	if err != nil {
		return 0, err
	}
	for _, st := range draft.Steps {
		if _, err := tx.Exec(`INSERT INTO kb_steps(pack_id, step_no, title, observation, hypothesis,
			action, result, decision, goal, command, is_key_step)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			packID, st.StepNo, st.Title, st.Observation, st.Hypothesis,
			st.Action, st.Result, st.Decision, st.Goal, st.Command, st.IsKeyStep); err != nil {
			return 0, err
		}
	}
	return packID, tx.Commit()
}

// KBPackByTask 返回任务的知识包（找不到返回 nil,nil）。
func (d *DB) KBPackByTask(taskID int64) (*KBPack, error) {
	var p KBPack
	var expID sql.NullInt64
	err := d.QueryRow(`SELECT id, task_id, exploration_id, version, status, title, summary, model, prompt_version, error
		FROM kb_packs WHERE task_id=$1 ORDER BY version DESC LIMIT 1`, taskID).
		Scan(&p.ID, &p.TaskID, &expID, &p.Version, &p.Status, &p.Title, &p.Summary, &p.Model, &p.PromptVersion, &p.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if expID.Valid {
		p.ExplorationID = &expID.Int64
	}
	return &p, nil
}

// KBPackSteps 返回某知识包的步骤。
func (d *DB) KBPackSteps(packID int64) ([]KBStep, error) {
	rows, err := d.Query(`SELECT id, pack_id, step_no, title, observation, hypothesis,
		action, result, decision, goal, command, is_key_step
		FROM kb_steps WHERE pack_id=$1 ORDER BY step_no`, packID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KBStep{}
	for rows.Next() {
		var s KBStep
		if err := rows.Scan(&s.ID, &s.PackID, &s.StepNo, &s.Title, &s.Observation, &s.Hypothesis,
			&s.Action, &s.Result, &s.Decision, &s.Goal, &s.Command, &s.IsKeyStep); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetKBPackStatus 只允许合法迁移：review→published/archived，published→archived。
func (d *DB) SetKBPackStatus(packID int64, status string) (bool, error) {
	var cur string
	if err := d.QueryRow(`SELECT status FROM kb_packs WHERE id=$1`, packID).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, errKBPackNotFound
		}
		return false, err
	}
	allowed := map[string]map[string]bool{
		"extracting": {"review": true},
		"review":     {"published": true, "archived": true},
		"published":  {"archived": true},
	}
	if !allowed[cur][status] {
		return false, errKBPackBadTransition
	}
	res, err := d.Exec(`UPDATE kb_packs SET status=$2,
		published_at=CASE WHEN $2='published' THEN now() ELSE published_at END,
		updated_at=now() WHERE id=$1 AND status=$3`, packID, status, cur)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}
