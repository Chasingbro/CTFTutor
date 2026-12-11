package db

import (
	"database/sql"
	"time"
)

// KBNodeUsage 是一条知识点调用记录：AI 检索命中某个 kb_node 时写入一行。
// 只记维度（哪个节点、哪个任务/Agent、来自哪条检索路径），不记查询原文。
// 无外键：任务或节点删除后统计仍保留（与 skill_usage / tool_usage 同口径）。
type KBNodeUsage struct {
	NodeID   string `json:"node_id"`
	TaskID   int64  `json:"task_id"`   // 0 表示非任务来源
	AgentKey string `json:"agent_key"` // worker/planner/... 或外部 Agent 标识
	Origin   string `json:"origin"`    // search_local_kb | mcp_kb_search
}

// InsertKBNodeUsage 追加一条知识点调用记录。best-effort：调用方失败只记日志，
// 不能让计量失败拖垮检索本身。
func (d *DB) InsertKBNodeUsage(u *KBNodeUsage) error {
	_, err := d.Exec(`
INSERT INTO kb_node_usage(node_id, task_id, agent_key, origin)
VALUES ($1, NULLIF($2,0), NULLIF($3,''), COALESCE($4,''))`,
		u.NodeID, u.TaskID, u.AgentKey, u.Origin)
	return err
}

// InsertKBNodeUsages 批量写入一次检索命中的多个节点（同一事务语义，best-effort）。
func (d *DB) InsertKBNodeUsages(nodeIDs []string, taskID int64, agentKey, origin string) error {
	if len(nodeIDs) == 0 {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, id := range nodeIDs {
		if _, err := tx.Exec(`
INSERT INTO kb_node_usage(node_id, task_id, agent_key, origin)
VALUES ($1, NULLIF($2,0), NULLIF($3,''), COALESCE($4,''))`, id, taskID, agentKey, origin); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// KBNodeUsageStat 是单个知识点的聚合调用统计。
type KBNodeUsageStat struct {
	NodeID   string     `json:"node_id"`
	Calls    int        `json:"calls"`
	LastUsed *time.Time `json:"last_used"`
}

// KBNodeUsageStats 按节点聚合全部调用记录，调用次数降序（再按 node_id 稳定）。
func (d *DB) KBNodeUsageStats() ([]KBNodeUsageStat, error) {
	rows, err := d.Query(`
SELECT node_id, COUNT(*) AS calls, MAX(ts) AS last_used
FROM kb_node_usage
GROUP BY node_id
ORDER BY COUNT(*) DESC, node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KBNodeUsageStat{}
	for rows.Next() {
		var s KBNodeUsageStat
		var lastUsed sql.NullTime
		if err := rows.Scan(&s.NodeID, &s.Calls, &lastUsed); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			t := lastUsed.Time
			s.LastUsed = &t
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// KBNodeUsageTotal 返回知识点累计调用总次数（不含任何去重）。
func (d *DB) KBNodeUsageTotal() (int, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(*) FROM kb_node_usage`).Scan(&n)
	return n, err
}
