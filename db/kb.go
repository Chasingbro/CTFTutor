package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// KBNode 是一个知识节点（计划书 §7.6）。
type KBNode struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Category string          `json:"category"`
	Material json.RawMessage `json:"material"`
}

// KBMaterial 是 kb_nodes.material 数组的一项。
type KBMaterial struct {
	Kind string `json:"kind"` // doc / challenge / url
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

// ReviewStateRow 是 kb_review_state 的一行。
type ReviewStateRow struct {
	UserID       int64     `json:"user_id"`
	NodeID       string    `json:"node_id"`
	EF           float64   `json:"ef"`
	IntervalDays int       `json:"interval_days"`
	DueAt        time.Time `json:"due_at"`
	LastResult   string    `json:"last_result"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// UpsertKBNode 写入或更新知识节点。
func (d *DB) UpsertKBNode(n KBNode) error {
	material := n.Material
	if len(material) == 0 {
		material = json.RawMessage(`[]`)
	}
	_, err := d.Exec(`
INSERT INTO kb_nodes(id, name, category, material) VALUES ($1,$2,$3,$4)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, category=EXCLUDED.category`, n.ID, n.Name, n.Category, string(material))
	return err
}

// ListKBNodes 列出知识节点；category 为空表示全部。
func (d *DB) ListKBNodes(category string) ([]KBNode, error) {
	q := `SELECT id, name, category, material FROM kb_nodes`
	args := []any{}
	if category != "" {
		q += ` WHERE category=$1`
		args = append(args, category)
	}
	q += ` ORDER BY id`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBNode
	for rows.Next() {
		var n KBNode
		var material []byte
		if err := rows.Scan(&n.ID, &n.Name, &n.Category, &material); err != nil {
			return nil, err
		}
		n.Material = json.RawMessage(material)
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetKBNode 按 id 取节点；不存在返回 (nil, nil)。
func (d *DB) GetKBNode(id string) (*KBNode, error) {
	var n KBNode
	var material []byte
	err := d.QueryRow(`SELECT id, name, category, material FROM kb_nodes WHERE id=$1`, id).
		Scan(&n.ID, &n.Name, &n.Category, &material)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n.Material = json.RawMessage(material)
	return &n, nil
}

// CountKBNodes 返回节点总数（验收要求 ≥30）。
func (d *DB) CountKBNodes() (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM kb_nodes`).Scan(&n)
	return n, err
}

// KBNodeMaterial 解析 kb_nodes.material 成结构化列表。
func KBNodeMaterial(n KBNode) []KBMaterial {
	var out []KBMaterial
	_ = json.Unmarshal(n.Material, &out)
	return out
}

// SetKBPrereq 建立「node 依赖 prereq」的边；幂等。
func (d *DB) SetKBPrereq(nodeID, prereqID string) error {
	if nodeID == prereqID {
		return errors.New("知识节点不能以自己为前置")
	}
	_, err := d.Exec(`INSERT INTO kb_prereq(node_id, prereq_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, nodeID, prereqID)
	return err
}

// ListKBPrereqs 返回某节点的全部前置 id。
func (d *DB) ListKBPrereqs(nodeID string) ([]string, error) {
	rows, err := d.Query(`SELECT prereq_id FROM kb_prereq WHERE node_id=$1 ORDER BY prereq_id`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// GetReviewState 取某选手在某节点上的复习状态；不存在返回 (nil, nil)。
func (d *DB) GetReviewState(userID int64, nodeID string) (*ReviewStateRow, error) {
	var r ReviewStateRow
	err := d.QueryRow(`
SELECT user_id, node_id, ef, interval_days, due_at, last_result, updated_at
FROM kb_review_state WHERE user_id=$1 AND node_id=$2`, userID, nodeID).
		Scan(&r.UserID, &r.NodeID, &r.EF, &r.IntervalDays, &r.DueAt, &r.LastResult, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// UpsertReviewState 写入复习状态。
func (d *DB) UpsertReviewState(r ReviewStateRow) error {
	_, err := d.Exec(`
INSERT INTO kb_review_state(user_id, node_id, ef, interval_days, due_at, last_result, updated_at)
VALUES ($1,$2,$3,$4,$5,$6, now())
ON CONFLICT (user_id, node_id) DO UPDATE SET
    ef=EXCLUDED.ef, interval_days=EXCLUDED.interval_days,
    due_at=EXCLUDED.due_at, last_result=EXCLUDED.last_result, updated_at=now()`,
		r.UserID, r.NodeID, r.EF, r.IntervalDays, r.DueAt, r.LastResult)
	return err
}

// DueReviews 返回某选手在 now 之前到期的复习节点。
func (d *DB) DueReviews(userID int64, now time.Time, limit int) ([]ReviewStateRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`
SELECT user_id, node_id, ef, interval_days, due_at, last_result, updated_at
FROM kb_review_state WHERE user_id=$1 AND due_at <= $2
ORDER BY due_at LIMIT `+strconv.Itoa(limit), userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewStateRow
	for rows.Next() {
		var r ReviewStateRow
		if err := rows.Scan(&r.UserID, &r.NodeID, &r.EF, &r.IntervalDays, &r.DueAt,
			&r.LastResult, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

