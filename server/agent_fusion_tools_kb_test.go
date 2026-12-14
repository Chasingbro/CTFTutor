package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func mustExec(t *testing.T, pg *db.DB, q string, args ...any) {
	t.Helper()
	if _, err := pg.Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func decodeHits(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out struct {
		Query string           `json:"query"`
		Count int              `json:"count"`
		Hits  []map[string]any `json:"hits"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode result: %v (raw=%s)", err, raw)
	}
	if out.Count != len(out.Hits) {
		t.Fatalf("count=%d but len(hits)=%d", out.Count, len(out.Hits))
	}
	return out.Hits
}

func sourcesOf(hits []map[string]any) map[string]int {
	m := map[string]int{}
	for _, h := range hits {
		if s, _ := h["source"].(string); s != "" {
			m[s]++
		}
	}
	return m
}

// TestSearchLocalKBTool_SkillAndConceptAndHistory exercises all three sources:
// skills playbook match (no DB), kb_nodes concept match, and owner-scoped
// solved-history match, plus flag redaction on the history summary.
func TestSearchLocalKBTool_SkillAndConceptAndHistory(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	pg := m.pg

	skillDir := t.TempDir()
	webDir := filepath.Join(skillDir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	webMD := `---
name: ctf-web
---
# Web Playbook

## SSTI 模板注入排查
Jinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 绕过黑名单，注意过滤前后差异。
`
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(webMD), 0o644); err != nil {
		t.Fatal(err)
	}

	const wantFlag = "flag{local_kb_redaction_probe}"
	uname := "offlinekb_" + strconv.FormatInt(int64(os.Getpid()), 10)
	var ownerID int64
	if err := pg.QueryRow(`INSERT INTO users(username, role, pass_hash) VALUES ($1,'owner','x')
		ON CONFLICT (username) DO UPDATE SET role='owner' RETURNING id`, uname).Scan(&ownerID); err != nil {
		t.Fatalf("owner: %v", err)
	}

	var expID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('probe') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("exploration: %v", err)
	}
	var taskID int64
	if err := pg.QueryRow(`INSERT INTO tasks(description, goal, exploration_id, mode, owner_id, status)
		VALUES ('probe','probe',$1,'solve',$2,'running') RETURNING id`, expID, ownerID).Scan(&taskID); err != nil {
		t.Fatalf("task: %v", err)
	}

	payload := `{"summary":"Jinja2 SSTI 突破，过滤被 __class__ 链绕过，命中 ` + wantFlag + `","detail":"RCE via SSTI in search box"}`
	mustExec(t, pg, `INSERT INTO exploration_nodes(exploration_id, kind, state, payload)
		VALUES ($1,'finding','confirmed',$2::jsonb)`, expID, payload)

	if _, err := pg.Exec(`INSERT INTO kb_nodes(id,name,category,aliases) VALUES ('ssti-basic','模板注入（SSTI）','web',ARRAY['Jinja2','SSTI'])
		ON CONFLICT (id) DO UPDATE SET aliases=ARRAY['Jinja2','SSTI']`); err != nil {
		t.Fatalf("kb node: %v", err)
	}

	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM task_kb_node_hits WHERE task_id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM skill_usage WHERE task_id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		_, _ = pg.Exec(`DELETE FROM kb_nodes WHERE id='ssti-basic'`)
		_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerID)
	})

	s := &Server{m: m, skillDir: skillDir}
	tool := s.searchLocalKBTool(&Task{ID: strconv.FormatInt(taskID, 10)})
	res, err := tool.Call(context.Background(), json.RawMessage(`{"query":"Jinja2 SSTI","limit":10}`), nil)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", res.Flatten())
	}
	hits := decodeHits(t, res.Flatten())
	if len(hits) == 0 {
		t.Fatalf("expected hits, got none")
	}
	src := sourcesOf(hits)
	if src["skill"] == 0 {
		t.Errorf("missing skill hit; sources=%v", src)
	}
	if src["kb_concept"] == 0 {
		t.Errorf("missing kb_concept hit; sources=%v", src)
	}
	if src["solved_history"] == 0 {
		t.Errorf("missing solved_history hit; sources=%v", src)
	}

	if strings.Contains(res.Flatten(), wantFlag) {
		t.Errorf("flag leaked into search_local_kb output")
	}
	var sawRedacted bool
	for _, h := range hits {
		if h["source"] == "solved_history" {
			if sum, _ := h["summary"].(string); strings.Contains(sum, "[REDACTED_FLAG]") {
				sawRedacted = true
			}
		}
	}
	if !sawRedacted {
		t.Errorf("expected [REDACTED_FLAG] marker in solved_history summary")
	}

	// P1-1 验证：search_local_kb 命中 skills/ 片段后，skill_usage 已同步记账 source='kb_search'
	skStats, err := pg.SkillStatsByTask(taskID)
	if err != nil {
		t.Fatalf("SkillStatsByTask: %v", err)
	}
	if len(skStats) != 1 || skStats[0].Skill != "ctf-web" || skStats[0].Calls != 1 || skStats[0].SearchCalls != 1 || skStats[0].InvokeCalls != 0 {
		t.Fatalf("unexpected skill_usage stats after search_local_kb: %+v", skStats)
	}
}

func TestSearchLocalKBTool_EmptyQuery(t *testing.T) {
	s := &Server{skillDir: t.TempDir()}
	tool := s.searchLocalKBTool(&Task{ID: "0"})
	res, err := tool.Call(context.Background(), json.RawMessage(`{"query":"   "}`), nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !res.IsError {
		t.Fatalf("blank query should be an error result")
	}
}
