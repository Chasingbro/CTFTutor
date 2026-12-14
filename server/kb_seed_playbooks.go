package server

// K5-1：种子 Playbook 幂等入库加载器。
//
// 启动时把 kb/playbooks/seed_playbooks.jsonl 中的结构化实战卡写入 kb_nodes，
// 用于 K3 指纹推卡与 K4 避坑检索的初始语料。文件缺失不阻塞启动（返回 0, nil）。
// 只覆盖 source='seed' 的节点：人工改过（source='human'）或 agent 产出的节点
// 在 ON CONFLICT 时被 WHERE 拦下，绝不被种子覆盖。

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
)

// defaultSeedPlaybooksPath 是相对仓库根（即进程工作目录）的种子文件默认位置。
const defaultSeedPlaybooksPath = "kb/playbooks/seed_playbooks.jsonl"

type seedPlaybookEntry struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Category string          `json:"category"`
	Kind     string          `json:"kind"`
	Aliases  []string        `json:"aliases"`
	Playbook json.RawMessage `json:"playbook"`
}

const upsertSeedPlaybookSQL = `
INSERT INTO kb_nodes(id, name, category, kind, status, aliases, playbook, material, source, updated_at)
VALUES ($1, $2, $3, $4, 'published', $5, $6::jsonb, '[]'::jsonb, 'seed', now())
ON CONFLICT (id) DO UPDATE SET
    name = EXCLUDED.name,
    category = EXCLUDED.category,
    kind = EXCLUDED.kind,
    aliases = EXCLUDED.aliases,
    playbook = EXCLUDED.playbook,
    updated_at = now()
WHERE kb_nodes.source = 'seed'`

// LoadSeedPlaybooks 以 Server 持有的数据库连接加载种子实战卡。
func (s *Server) LoadSeedPlaybooks(ctx context.Context, path string) (loaded int, err error) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return 0, nil
	}
	return LoadSeedPlaybooksDB(ctx, s.m.pg.DB, path)
}

// LoadSeedPlaybooksDB 是纯辅助函数：任何持有 *sql.DB 的调用方（db 包、测试、
// Server）都可直接使用。返回真正写入/更新的行数（被 WHERE 拦下的 human 节点不计）。
func LoadSeedPlaybooksDB(ctx context.Context, db *sql.DB, path string) (int, error) {
	if db == nil {
		return 0, nil
	}
	if strings.TrimSpace(path) == "" {
		path = defaultSeedPlaybooksPath
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()

	loaded := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var e seedPlaybookEntry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			log.Printf("[kb-seed] %s:%d 解析失败，跳过: %v", path, line, err)
			continue
		}
		e.ID = strings.TrimSpace(e.ID)
		e.Name = strings.TrimSpace(e.Name)
		if e.ID == "" || e.Name == "" {
			log.Printf("[kb-seed] %s:%d 缺少 id/name，跳过", path, line)
			continue
		}
		e.Kind = strings.TrimSpace(e.Kind)
		if e.Kind == "" {
			e.Kind = "playbook"
		}
		e.Category = strings.TrimSpace(e.Category)
		if e.Category == "" {
			e.Category = "misc"
		}
		playbook := strings.TrimSpace(string(e.Playbook))
		if playbook == "" || playbook == "null" {
			playbook = "{}"
		}
		aliases := e.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		res, err := db.ExecContext(ctx, upsertSeedPlaybookSQL,
			e.ID, e.Name, e.Category, e.Kind, aliases, playbook)
		if err != nil {
			return loaded, err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			loaded += int(n)
		}
	}
	if err := sc.Err(); err != nil {
		return loaded, err
	}
	return loaded, nil
}
