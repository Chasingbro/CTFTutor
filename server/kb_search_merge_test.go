package server

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSearchPublishedKBMerged_AliasesAndSkills 验证两路合流：kb_nodes 的 aliases
// 能命中，且本地 skills 片段也出现在结果里。
func TestSearchPublishedKBMerged_AliasesAndSkills(t *testing.T) {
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
Jinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 绕过黑名单。
`
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(webMD), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := pg.Exec(`INSERT INTO kb_nodes(id,name,category,aliases) VALUES ('ssti-basic','模板注入（SSTI）','web',ARRAY['Jinja2','SSTI'])
		ON CONFLICT (id) DO UPDATE SET aliases=ARRAY['Jinja2','SSTI']`); err != nil {
		t.Fatalf("kb node: %v", err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM kb_nodes WHERE id='ssti-basic'`) })

	s := &Server{m: m, skillDir: skillDir}
	res, err := s.searchPublishedKBMerged("", "Jinja2", 5)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(res.Nodes) == 0 {
		t.Errorf("expected kb_nodes hit via alias, got none")
	}
	if len(res.Skills) == 0 {
		t.Errorf("expected skills hit, got none")
	}
	if res.Steps == nil || res.Nodes == nil || res.Skills == nil {
		t.Errorf("nil slices must be normalized to empty (nodes=%v steps=%v skills=%v)", res.Nodes == nil, res.Steps == nil, res.Skills == nil)
	}
}

// TestSearchPublishedKBMerged_EmptyQuerySkipsSkills 确认空 query 时不检索 skills。
func TestSearchPublishedKBMerged_EmptyQuerySkipsSkills(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m, skillDir: t.TempDir()}
	res, err := s.searchPublishedKBMerged("", "   ", 5)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(res.Skills) != 0 {
		t.Errorf("blank query should skip skills, got %d", len(res.Skills))
	}
}
