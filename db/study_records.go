package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

var ErrStudyConflict = errors.New("study record changed")

type StudyPreferences struct {
	Board   string   `json:"board"`
	Version string   `json:"version"`
	Note    string   `json:"note"`
	Scope   string   `json:"scope"`
	Codes   []string `json:"codes"`
}
type StudyFrame struct {
	Rows        []StudyDetail `json:"rows"`
	At          *time.Time    `json:"at"`
	Source      string        `json:"source"`
	Competition string        `json:"competition"`
	Digest      string        `json:"digest"`
	Unassigned  StudyTiming   `json:"unassigned"`
	Invalid     int           `json:"invalid"`
}
type StudyRecord struct {
	BoardRequired bool             `json:"board_required"`
	Platform      string           `json:"platform"`
	Name          string           `json:"name"`
	Stamp         string           `json:"stamp"`
	Task          int64            `json:"task,string"`
	Created       time.Time        `json:"created"`
	Status        string           `json:"status"`
	Paused        bool             `json:"paused"`
	Queued        bool             `json:"queued"`
	Archived      bool             `json:"archived"`
	TaskArchived  bool             `json:"task_archived"`
	Revision      int64            `json:"revision"`
	Settings      StudyPreferences `json:"settings"`
	Baseline      *StudyFrame      `json:"baseline"`
	FrozenAt      *time.Time       `json:"frozen_at"`
	Frame         StudyFrame       `json:"frame"`
}

func fingerprint(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:24] }

type studyReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadStudyRecords(ctx context.Context, q studyReader, owner, task int64) ([]StudyRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT t.id,coalesce((t.challenge_card#>>'{benchmark,enabled}')='true' OR t.benchmark_snapshot IS NOT NULL,false),coalesce(t.name,''),coalesce(p.label,''),t.created_at,t.status,t.paused,t.queued,t.archived_at IS NOT NULL,
 coalesce(s.archived,false),coalesce(s.revision,0),s.settings,s.baseline,s.frozen,s.frozen_at,
 t.benchmark_snapshot_at,coalesce(t.challenge_card#>>'{benchmark,adapter_id}',''),
 coalesce(t.challenge_card#>>'{arena,competition_id}',''),`+studyProjection+`
 FROM tasks t LEFT JOIN platform_adapters p ON p.id::text=t.challenge_card#>>'{benchmark,adapter_id}'
 LEFT JOIN study_records s ON s.task_id=t.id AND s.owner_id=$1
 WHERE coalesce(nullif(t.owner_id,0),1)=$1 AND ($2::bigint=0 OR t.id=$2)
 AND (t.deleted_at IS NULL OR (t.archived_at IS NOT NULL AND s.frozen IS NOT NULL))
 AND ($2<>0 OR s.task_id IS NOT NULL OR t.benchmark_snapshot IS NOT NULL OR t.challenge_card ? 'benchmark' OR t.challenge_card ? 'category' OR t.challenge_card ? 'arena')
 ORDER BY t.created_at DESC,t.id DESC`, owner, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []StudyRecord{}
	for rows.Next() {
		var r StudyRecord
		var settings, base, frozen, a, b []byte
		var terminal, solved bool
		var category *string
		var code, source, comp string
		if err = rows.Scan(&r.Task, &r.BoardRequired, &r.Name, &r.Platform, &r.Created, &r.Status, &r.Paused, &r.Queued, &r.TaskArchived, &r.Archived, &r.Revision, &settings, &base, &frozen, &r.FrozenAt, &r.Frame.At, &source, &comp, &terminal, &category, &code, &solved, &a, &b); err != nil {
			return nil, err
		}
		r.Settings.Scope = "unknown"
		if len(settings) > 0 {
			if err = json.Unmarshal(settings, &r.Settings); err != nil {
				return nil, err
			}
		}
		if len(base) > 0 {
			if err = json.Unmarshal(base, &r.Baseline); err != nil {
				return nil, err
			}
		}
		if len(frozen) > 0 {
			if err = json.Unmarshal(frozen, &r.Frame); err != nil {
				return nil, err
			}
		} else {
			items, workers, single, err := decodeStudyProjection(a, b, category, code, solved, true)
			if err != nil {
				return nil, err
			}
			outcomes, gaps := studyOutcomes(items, workers, terminal, single)
			r.Frame.Rows = []StudyDetail{}
			r.Frame.Unassigned = gaps.unassigned
			r.Frame.Invalid = gaps.invalid
			if source != "" {
				r.Frame.Source = fingerprint("adapter/" + source)
			}
			if comp != "" {
				r.Frame.Competition = fingerprint("arena/" + comp)
			}
			keys := []string{}
			for _, o := range outcomes {
				r.Frame.Rows = append(r.Frame.Rows, o.detail())
				if o.code != "" {
					keys = append(keys, studyKey(o.code))
				}
			}
			sort.Slice(r.Frame.Rows, func(i, j int) bool { return r.Frame.Rows[i].Position < r.Frame.Rows[j].Position })
			sort.Strings(keys)
			if len(keys) > 0 && len(keys) == len(items) {
				r.Frame.Digest = fingerprint(strings.Join(keys, "\n"))
			}
		}
		raw, _ := json.Marshal(r.Frame)
		r.Stamp = fingerprint(string(raw))
		list = append(list, r)
	}
	return list, rows.Err()
}

// BindStudyBoardTx records the explicit attribution alongside the new task.
func BindStudyBoardTx(tx *sql.Tx, owner, task int64, board string) error {
	board = strings.Join(strings.Fields(board), " ")
	if board == "" {
		return ErrStudyConflict
	}
	result, err := tx.Exec(`INSERT INTO study_records(owner_id,task_id,settings)
    SELECT owner_id,id,jsonb_build_object('board',$3::text,'scope','unknown')
    FROM tasks WHERE id=$1 AND owner_id=$2 AND deleted_at IS NULL`, task, owner, board)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStudyConflict
	}
	return nil
}

func (d *DB) StudyBoardNames(ctx context.Context, owner int64) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT s.settings->>'board' AS board
      FROM study_records s JOIN tasks t ON t.id=s.task_id
      WHERE s.owner_id=$1 AND coalesce(nullif(t.owner_id,0),1)=$1
      AND (t.deleted_at IS NULL OR (t.archived_at IS NOT NULL AND s.frozen IS NOT NULL))
      AND s.settings->>'board'<>''
      ORDER BY board`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		name = strings.Join(strings.Fields(name), " ")
		key := strings.ToLower(name)
		if key != "" && !seen[key] {
			names = append(names, name)
			seen[key] = true
		}
	}
	return names, rows.Err()
}

type StudyChange struct {
	Stamp    string           `json:"stamp"`
	Action   string           `json:"action"`
	Revision int64            `json:"revision"`
	Settings StudyPreferences `json:"settings"`
	Digest   string           `json:"digest"`
}

func (d *DB) ChangeStudyRecord(ctx context.Context, owner, task int64, in StudyChange, check func(*StudyRecord) bool) error {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id=$1 AND COALESCE(NULLIF(owner_id,0),1)=$2 AND deleted_at IS NULL FOR UPDATE`, task, owner).Scan(&id); err != nil {
		return err
	}
	list, err := ReadStudyRecords(ctx, tx, owner, task)
	if err != nil {
		return err
	}
	if len(list) != 1 {
		return sql.ErrNoRows
	}
	r := list[0]
	if in.Revision != r.Revision || !check(&r) {
		return ErrStudyConflict
	}
	var baseline, frozen any
	if r.Baseline != nil {
		v, _ := json.Marshal(r.Baseline)
		baseline = string(v)
	}
	if r.FrozenAt != nil {
		if in.Action != "archive" && in.Action != "restore" {
			return ErrStudyConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE study_records SET archived=$3,revision=revision+1 WHERE owner_id=$1 AND task_id=$2`, owner, task, in.Action == "archive")
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	if r.BoardRequired && strings.TrimSpace(in.Settings.Board) == "" {
		return ErrStudyConflict
	}
	if in.Digest != r.Frame.Digest || (in.Action != "save" && in.Stamp != r.Stamp) {
		return ErrStudyConflict
	}
	switch in.Settings.Scope {
	case "unknown", "full":
		in.Settings.Codes = nil
	case "subset":
		valid := map[string]bool{}
		for _, row := range r.Frame.Rows {
			if row.Code != "" {
				valid[row.Code] = true
			}
		}
		if len(in.Settings.Codes) == 0 {
			return ErrStudyConflict
		}
		for _, key := range in.Settings.Codes {
			if !valid[key] {
				return ErrStudyConflict
			}
			delete(valid, key)
		}
	default:
		return ErrStudyConflict
	}
	switch in.Action {
	case "save":
	case "baseline":
		if r.Baseline != nil || r.Frame.At == nil || r.Frame.Digest == "" {
			return ErrStudyConflict
		}
		data, _ := json.Marshal(r.Frame)
		baseline = string(data)
	case "freeze":
		if r.Queued || (!r.Paused && r.Status != "done" && r.Status != "failed" && r.Status != "timeout") || len(r.Frame.Rows) == 0 {
			return ErrStudyConflict
		}
		data, _ := json.Marshal(r.Frame)
		frozen = string(data)
	default:
		return ErrStudyConflict
	}
	settings, _ := json.Marshal(in.Settings)
	res, err := tx.ExecContext(ctx, `INSERT INTO study_records(owner_id,task_id,settings,baseline,frozen,frozen_at)
 VALUES($1,$2,$3::jsonb,$4::jsonb,$5::jsonb,CASE WHEN $5::jsonb IS NOT NULL THEN now() END)
 ON CONFLICT(owner_id,task_id) DO UPDATE SET settings=excluded.settings,baseline=excluded.baseline,
 frozen=excluded.frozen,frozen_at=excluded.frozen_at,revision=study_records.revision+1
 WHERE study_records.frozen_at IS NULL AND study_records.revision=$6`, owner, task, string(settings), baseline, frozen, r.Revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrStudyConflict
	}
	return tx.Commit()
}
