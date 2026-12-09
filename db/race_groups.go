package db

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// NodeRaceMeta captures the fused race & progress metadata stored inside
// exploration_nodes.payload JSONB (keeping existing SELECT scans unchanged).
type NodeRaceMeta struct {
	ChallengeKey    string `json:"challenge_key,omitempty"`
	RaceGroupID     string `json:"race_group_id,omitempty"`
	BranchID        string `json:"branch_id,omitempty"`
	Strategy        string `json:"strategy,omitempty"`
	LLMProfileID    int64  `json:"llm_profile_id,omitempty"`
	TurnUsed        int    `json:"turn_used,omitempty"`
	TurnBudget      int    `json:"turn_budget,omitempty"`
	ReflectionCount int    `json:"reflection_count,omitempty"`
	LatestAction    string `json:"latest_action,omitempty"`
	RaceOutcome     string `json:"race_outcome,omitempty"` // winner | race_lost | ""
}

// RaceMeta extracts fused race/progress metadata from a node's JSONB payload.
func (n *Node) RaceMeta() NodeRaceMeta {
	if n == nil || len(n.Payload) == 0 {
		return NodeRaceMeta{}
	}
	var m NodeRaceMeta
	_ = json.Unmarshal(n.Payload, &m)
	m.ChallengeKey = strings.TrimSpace(m.ChallengeKey)
	m.RaceGroupID = strings.TrimSpace(m.RaceGroupID)
	m.BranchID = strings.TrimSpace(m.BranchID)
	m.Strategy = strings.TrimSpace(m.Strategy)
	m.LatestAction = strings.TrimSpace(m.LatestAction)
	m.RaceOutcome = strings.TrimSpace(m.RaceOutcome)
	return m
}

// RaceBranchSpec describes one planned or launched branch inside a RaceGroup.
type RaceBranchSpec struct {
	BranchID     string `json:"branch_id"`
	Strategy     string `json:"strategy"`
	LLMProfileID int64  `json:"llm_profile_id,omitempty"`
	PromptHint   string `json:"prompt_hint,omitempty"`
	IntentID     int64  `json:"intent_id,omitempty"`
	Source       string `json:"source,omitempty"` // initial | auto_escalate | human_fork
}

// RaceFlagCandidate records a candidate flag discovered by any branch in a RaceGroup.
type RaceFlagCandidate struct {
	Candidate string `json:"candidate"`
	IntentID  int64  `json:"intent_id,omitempty"`
	BranchID  string `json:"branch_id,omitempty"`
	Strategy  string `json:"strategy,omitempty"`
	Status    string `json:"status"` // pending | accepted | kept | rejected
	Verified  bool   `json:"verified"`
	Feedback  string `json:"feedback,omitempty"`
	Detail    string `json:"detail,omitempty"`
	FoundAt   string `json:"found_at"`
	DecidedAt string `json:"decided_at,omitempty"`
}

// RaceGroup is a persisted multi-branch racing group scoped to one task/challenge.
type RaceGroup struct {
	ID                     string              `json:"id"`
	TaskID                 int64               `json:"task_id"`
	ChallengeKey           string              `json:"challenge_key"`
	Title                  string              `json:"title"`
	Status                 string              `json:"status"` // scouting | running | awaiting_decision | solved | exhausted | cancelled
	ScoutIntentID          int64               `json:"scout_intent_id,omitempty"`
	WinnerIntentID         int64               `json:"winner_intent_id,omitempty"`
	WinnerFlag             string              `json:"winner_flag,omitempty"`
	FlagMode               string              `json:"flag_mode"`
	ExpectedFlagCount      int                 `json:"expected_flag_count"`
	PostCandidateWindowSec int                 `json:"post_candidate_window_sec"`
	WindowExpiresAt        *time.Time          `json:"window_expires_at,omitempty"`
	FlagCandidates         []RaceFlagCandidate `json:"flag_candidates"`
	BranchSpecs            []RaceBranchSpec    `json:"branch_specs"`
	CreatedAt              time.Time           `json:"created_at"`
	UpdatedAt              time.Time           `json:"updated_at"`
}

// CreateRaceGroup inserts a new persisted RaceGroup.
func (d *DB) CreateRaceGroup(g *RaceGroup) error {
	if g.FlagMode == "" {
		g.FlagMode = "single"
	}
	if g.ExpectedFlagCount <= 0 {
		g.ExpectedFlagCount = 1
	}
	if g.PostCandidateWindowSec <= 0 {
		g.PostCandidateWindowSec = 45
	}
	if g.Status == "" {
		g.Status = "running"
	}
	cands, err := json.Marshal(nonNilCandidates(g.FlagCandidates))
	if err != nil {
		return err
	}
	specs, err := json.Marshal(nonNilBranches(g.BranchSpecs))
	if err != nil {
		return err
	}
	var scoutID, winnerID sql.NullInt64
	if g.ScoutIntentID > 0 {
		scoutID = sql.NullInt64{Int64: g.ScoutIntentID, Valid: true}
	}
	if g.WinnerIntentID > 0 {
		winnerID = sql.NullInt64{Int64: g.WinnerIntentID, Valid: true}
	}
	return d.QueryRow(`
		INSERT INTO race_groups (
			id, task_id, challenge_key, title, status,
			scout_intent_id, winner_intent_id, winner_flag,
			flag_mode, expected_flag_count, post_candidate_window_sec,
			window_expires_at, flag_candidates, branch_specs
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14::jsonb)
		RETURNING created_at, updated_at`,
		g.ID, g.TaskID, utf8Clean(g.ChallengeKey), utf8Clean(g.Title), g.Status,
		scoutID, winnerID, utf8Clean(g.WinnerFlag),
		g.FlagMode, g.ExpectedFlagCount, g.PostCandidateWindowSec,
		g.WindowExpiresAt, string(jsonbClean(cands)), string(jsonbClean(specs)),
	).Scan(&g.CreatedAt, &g.UpdatedAt)
}

// UpdateRaceGroup persists mutable fields of a RaceGroup.
func (d *DB) UpdateRaceGroup(g *RaceGroup) error {
	cands, err := json.Marshal(nonNilCandidates(g.FlagCandidates))
	if err != nil {
		return err
	}
	specs, err := json.Marshal(nonNilBranches(g.BranchSpecs))
	if err != nil {
		return err
	}
	var scoutID, winnerID sql.NullInt64
	if g.ScoutIntentID > 0 {
		scoutID = sql.NullInt64{Int64: g.ScoutIntentID, Valid: true}
	}
	if g.WinnerIntentID > 0 {
		winnerID = sql.NullInt64{Int64: g.WinnerIntentID, Valid: true}
	}
	_, err = d.Exec(`
		UPDATE race_groups SET
			status = $2,
			scout_intent_id = $3,
			winner_intent_id = $4,
			winner_flag = $5,
			flag_mode = $6,
			expected_flag_count = $7,
			post_candidate_window_sec = $8,
			window_expires_at = $9,
			flag_candidates = $10::jsonb,
			branch_specs = $11::jsonb,
			updated_at = now()
		WHERE id = $1`,
		g.ID, g.Status, scoutID, winnerID, utf8Clean(g.WinnerFlag),
		g.FlagMode, g.ExpectedFlagCount, g.PostCandidateWindowSec,
		g.WindowExpiresAt, string(jsonbClean(cands)), string(jsonbClean(specs)),
	)
	return err
}

// GetRaceGroup loads one RaceGroup by ID.
func (d *DB) GetRaceGroup(id string) (*RaceGroup, error) {
	row := d.QueryRow(`
		SELECT id, task_id, challenge_key, title, status,
		       scout_intent_id, winner_intent_id, winner_flag,
		       flag_mode, expected_flag_count, post_candidate_window_sec,
		       window_expires_at, flag_candidates, branch_specs,
		       created_at, updated_at
		FROM race_groups WHERE id = $1`, id)
	return scanRaceGroup(row)
}

// ListRaceGroups lists all RaceGroups for a task, newest first.
func (d *DB) ListRaceGroups(taskID int64) ([]*RaceGroup, error) {
	rows, err := d.Query(`
		SELECT id, task_id, challenge_key, title, status,
		       scout_intent_id, winner_intent_id, winner_flag,
		       flag_mode, expected_flag_count, post_candidate_window_sec,
		       window_expires_at, flag_candidates, branch_specs,
		       created_at, updated_at
		FROM race_groups
		WHERE task_id = $1
		ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RaceGroup
	for rows.Next() {
		g, err := scanRaceGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func scanRaceGroup(sc interface{ Scan(...any) error }) (*RaceGroup, error) {
	var g RaceGroup
	var scoutID, winnerID sql.NullInt64
	var winExp sql.NullTime
	var candsRaw, specsRaw []byte
	if err := sc.Scan(
		&g.ID, &g.TaskID, &g.ChallengeKey, &g.Title, &g.Status,
		&scoutID, &winnerID, &g.WinnerFlag,
		&g.FlagMode, &g.ExpectedFlagCount, &g.PostCandidateWindowSec,
		&winExp, &candsRaw, &specsRaw,
		&g.CreatedAt, &g.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if scoutID.Valid {
		g.ScoutIntentID = scoutID.Int64
	}
	if winnerID.Valid {
		g.WinnerIntentID = winnerID.Int64
	}
	if winExp.Valid {
		t := winExp.Time
		g.WindowExpiresAt = &t
	}
	if len(candsRaw) > 0 {
		_ = json.Unmarshal(candsRaw, &g.FlagCandidates)
	}
	if len(specsRaw) > 0 {
		_ = json.Unmarshal(specsRaw, &g.BranchSpecs)
	}
	g.FlagCandidates = nonNilCandidates(g.FlagCandidates)
	g.BranchSpecs = nonNilBranches(g.BranchSpecs)
	return &g, nil
}

func nonNilCandidates(in []RaceFlagCandidate) []RaceFlagCandidate {
	if in == nil {
		return []RaceFlagCandidate{}
	}
	return in
}

func nonNilBranches(in []RaceBranchSpec) []RaceBranchSpec {
	if in == nil {
		return []RaceBranchSpec{}
	}
	return in
}

// UpdateIntentProgress atomically merges progress & race fields into an intent's
// JSONB payload without touching its title/summary/anchors.
func (s *ExplorationStore) UpdateIntentProgress(intentID int64, patch map[string]any) error {
	if s == nil || s.db == nil || intentID <= 0 || len(patch) == 0 {
		return nil
	}
	b, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
		UPDATE exploration_nodes
		SET payload = COALESCE(payload, '{}'::jsonb) || $2::jsonb,
		    updated_at = now()
		WHERE id = $1 AND exploration_id = $3`,
		intentID, string(jsonbClean(b)), s.expID)
	return err
}

// ListIntentsByRaceGroup returns all intent nodes belonging to a RaceGroup.
func (s *ExplorationStore) ListIntentsByRaceGroup(raceGroupID string) ([]*Node, error) {
	if s == nil || s.db == nil || strings.TrimSpace(raceGroupID) == "" {
		return nil, nil
	}
	rows, err := s.db.Query(`
		SELECT id, kind, payload, priority, state, COALESCE(origin,''), COALESCE(owner,''),
		       COALESCE(blocked_reason,''), COALESCE(delete_reason,''), created_at
		FROM exploration_nodes
		WHERE exploration_id = $1
		  AND kind = 'intent'
		  AND payload->>'race_group_id' = $2
		ORDER BY id ASC`, s.expID, raceGroupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Node
	for rows.Next() {
		n := &Node{}
		if err := rows.Scan(
			&n.ID, &n.Kind, &n.Payload, &n.Priority, &n.State,
			&n.Origin, &n.Owner, &n.BlockedReason, &n.DeleteReason, &n.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
