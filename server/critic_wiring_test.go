package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCriticSkillSearch(t *testing.T) {
	dir := t.TempDir()
	webDir := filepath.Join(dir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "## SSTI 模板注入排查\nJinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 绕过黑名单过滤。\n"
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	fn := criticSkillSearch(dir)
	if fn == nil {
		t.Fatal("criticSkillSearch should return a function for a valid dir")
	}
	got := fn("Jinja2 SSTI")
	if !strings.Contains(got, "本地 skills 检索命中") {
		t.Fatalf("expected skills hit marker, got %q", got)
	}
	if !strings.Contains(got, "ctf-web") {
		t.Fatalf("expected ctf-web skill name, got %q", got)
	}
	if fn("   ") != "" {
		t.Fatalf("blank query must yield empty")
	}
}

func TestCriticSkillSearch_EmptyDirDisabled(t *testing.T) {
	if criticSkillSearch("") != nil {
		t.Fatal("empty dir should yield nil function")
	}
	if criticSkillSearch("   ") != nil {
		t.Fatal("blank dir should yield nil function")
	}
}
