package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// KBEdge 是 kb_edges 的一行。kind 取 prereq / part_of / alternative / uses。
type KBEdge struct {
	ID        int64           `json:"id"`
	SrcID     string          `json:"src_id"`
	DstID     string          `json:"dst_id"`
	Kind      string          `json:"kind"`
	Source    string          `json:"source"`
	Status    string          `json:"status"`
	Evidence  json.RawMessage `json:"evidence"`
	CreatedAt time.Time       `json:"created_at"`
}

// ValidKBEdgeKind 报告边类型是否合法。
func ValidKBEdgeKind(kind string) bool {
	switch kind {
	case "prereq", "part_of", "alternative", "uses":
		return true
	}
	return false
}

const kbEdgeCols = `id, src_id, dst_id, kind, source, status, evidence, created_at`

func scanKBEdge(scan func(...any) error) (KBEdge, error) {
	var e KBEdge
	var evidence []byte
	if err := scan(&e.ID, &e.SrcID, &e.DstID, &e.Kind, &e.Source, &e.Status, &evidence, &e.CreatedAt); err != nil {
		return e, err
	}
	if len(evidence) == 0 {
		evidence = []byte(`{}`)
	}
	e.Evidence = json.RawMessage(evidence)
	return e, nil
}

// SyncKBSeedEdges 把旧 kb_prereq 中的种子边同步进 kb_edges。
// 每次启动幂等执行；不覆盖已存在边的状态。
func (d *DB) SyncKBSeedEdges() error {
	_, err := d.Exec(`
INSERT INTO kb_edges(src_id, dst_id, kind, source, status)
SELECT node_id, prereq_id, 'prereq', 'seed',
       CASE WHEN node_id = prereq_id THEN 'archived' ELSE 'published' END
FROM kb_prereq
ON CONFLICT (src_id, dst_id, kind) DO NOTHING`)
	return err
}

// ListKBEdges 返回边；publishedOnly 为 true 时只返回已发布边。
// 旧 kb_prereq 中尚未同步的边也会以 prereq/published 形式并入，避免两套数据漂移。
func (d *DB) ListKBEdges(publishedOnly bool) ([]KBEdge, error) {
	q := `SELECT ` + kbEdgeCols + ` FROM kb_edges`
	if publishedOnly {
		q += ` WHERE status='published'`
	}
	q += ` ORDER BY id`
	rows, err := d.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBEdge
	seen := map[string]bool{}
	for rows.Next() {
		e, err := scanKBEdge(rows.Scan)
		if err != nil {
			return nil, err
		}
		seen[e.SrcID+"\x00"+e.DstID+"\x00"+e.Kind] = true
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// union 旧表：只补 kb_edges 缺的 prereq。
	legacy, err := d.queryLegacyPrereqEdges()
	if err != nil {
		return nil, err
	}
	for _, e := range legacy {
		key := e.SrcID + "\x00" + e.DstID + "\x00" + e.Kind
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out, nil
}

func (d *DB) queryLegacyPrereqEdges() ([]KBEdge, error) {
	rows, err := d.Query(`
SELECT node_id, prereq_id FROM kb_prereq WHERE node_id <> prereq_id
ORDER BY node_id, prereq_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBEdge
	for rows.Next() {
		var src, dst string
		if err := rows.Scan(&src, &dst); err != nil {
			return nil, err
		}
		out = append(out, KBEdge{SrcID: src, DstID: dst, Kind: "prereq", Source: "seed", Status: "published"})
	}
	return out, rows.Err()
}

// ListKBEdgesForNodes 返回两端都在给定节点集合内的边（含 draft，供审阅页使用）。
func (d *DB) ListKBEdgesForNodes(ids []string) ([]KBEdge, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.Query(`
SELECT `+kbEdgeCols+` FROM kb_edges
WHERE src_id = ANY($1) AND dst_id = ANY($1)
ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBEdge
	for rows.Next() {
		e, err := scanKBEdge(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetKBPrereq 建立「node 依赖 prereq」的边；双写旧表与 kb_edges。
func (d *DB) SetKBPrereq(nodeID, prereqID string) error {
	if nodeID == prereqID {
		return errors.New("知识节点不能以自己为前置")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`INSERT INTO kb_prereq(node_id, prereq_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, nodeID, prereqID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO kb_edges(src_id, dst_id, kind, source, status) VALUES ($1,$2,'prereq','human','published')
ON CONFLICT (src_id, dst_id, kind) DO UPDATE SET status='published',
    source=CASE WHEN kb_edges.source='seed' THEN 'seed' ELSE 'human' END`, nodeID, prereqID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetKBEdge 按三元组取边；不存在返回 (nil, nil)。
func (d *DB) GetKBEdge(srcID, dstID, kind string) (*KBEdge, error) {
	row := d.QueryRow(`SELECT `+kbEdgeCols+` FROM kb_edges WHERE src_id=$1 AND dst_id=$2 AND kind=$3`,
		srcID, dstID, kind)
	e, err := scanKBEdge(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}
