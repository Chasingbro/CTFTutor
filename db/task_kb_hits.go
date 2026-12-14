package db

import (
	"database/sql"
)

// TaskKBNodeHitStat 是某任务内某知识节点被命中的次数。
type TaskKBNodeHitStat struct {
	NodeID string `json:"node_id"`
	Calls  int    `json:"calls"`
}

// InsertTaskKBNodeHits 记录一次检索在某个任务里命中的知识节点（批量，best-effort）。
// 只用于任务「会话」tab 的当前任务命中统计；taskID<=0 时忽略（非任务来源不记）。
func (d *DB) InsertTaskKBNodeHits(taskID int64, nodeIDs []string) error {
	if taskID <= 0 || len(nodeIDs) == 0 {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, id := range nodeIDs {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO task_kb_node_hits(task_id, node_id) VALUES ($1,$2)`, taskID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TaskKBNodeHitStats 汇总某任务命中的知识节点，按次数降序（再按 node_id 稳定）。
func (d *DB) TaskKBNodeHitStats(taskID int64) ([]TaskKBNodeHitStat, error) {
	rows, err := d.Query(`
SELECT node_id, COUNT(*) AS calls
FROM task_kb_node_hits
WHERE task_id=$1
GROUP BY node_id
ORDER BY COUNT(*) DESC, node_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskKBNodeHitStat{}
	for rows.Next() {
		var s TaskKBNodeHitStat
		if err := rows.Scan(&s.NodeID, &s.Calls); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SkillStatsByTask 汇总某任务内被加载的技能，按次数降序（只计 found=true 的成功加载）。
func (d *DB) SkillStatsByTask(taskID int64) ([]SkillStat, error) {
	rows, err := d.Query(`
SELECT skill,
       COUNT(*) AS calls,
       COUNT(*) FILTER (WHERE COALESCE(source, 'invoke') <> 'kb_search') AS invoke_calls,
       COUNT(*) FILTER (WHERE source = 'kb_search') AS search_calls,
       MAX(ts) AS last_used
FROM skill_usage
WHERE task_id=$1 AND found
GROUP BY skill
ORDER BY COUNT(*) DESC, skill`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillStat{}
	for rows.Next() {
		var s SkillStat
		var lastUsed sql.NullTime
		if err := rows.Scan(&s.Skill, &s.Calls, &s.InvokeCalls, &s.SearchCalls, &lastUsed); err != nil {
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
