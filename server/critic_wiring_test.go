package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/agent"
)

func TestMountCriticSkillSearch(t *testing.T) {
	prev := agent.SkillHintSearch
	defer func() { agent.SkillHintSearch = prev }()

	dir := t.TempDir()
	webDir := filepath.Join(dir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "## SSTI 模板注入排查\nJinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 绕过黑名单过滤。\n"
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cleanup := mountCriticSkillSearch(dir)
	if agent.SkillHintSearch == nil {
		t.Fatal("SkillHintSearch should be set after mount")
	}
	got := agent.SkillHintSearch("Jinja2 SSTI")
	if !strings.Contains(got, "本地 skills 检索命中") {
		t.Fatalf("expected skills hit marker, got %q", got)
	}
	if !strings.Contains(got, "ctf-web") {
		t.Fatalf("expected ctf-web skill name, got %q", got)
	}
	if agent.SkillHintSearch("   ") != "" {
		t.Fatalf("blank query must yield empty")
	}

	summary := agent.SkillHintSearch
	cleanup()
	// cleanup 只保证「恢复原值」，不假设原值一定是 nil（前面可能有别的
	// server.New 已经把全局设为某个目录的函数）。
	if fnEqual(agent.SkillHintSearch, prev) == false {
		t.Fatalf("cleanup should restore previous value")
	}
	_ = summary
}

func TestMountCriticSkillSearch_EmptyDirDisables(t *testing.T) {
	prev := agent.SkillHintSearch
	defer func() { agent.SkillHintSearch = prev }()
	cleanup := mountCriticSkillSearch("")
	if agent.SkillHintSearch != nil {
		t.Fatal("empty dir should disable SkillHintSearch")
	}
	cleanup()
	if !fnEqual(agent.SkillHintSearch, prev) {
		t.Fatalf("cleanup should restore previous value")
	}
}

// fnEqual 比较两个函数是否为同一个（都 nil、或都不是 nil）。
// Go 的函数值不可直接比较，这里只用「是否都为 nil」这一可判定事实。
func fnEqual(a, b func(string) string) bool {
	return (a == nil) == (b == nil)
}
