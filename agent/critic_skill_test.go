package agent

import (
	"context"
	"strings"
	"testing"
)

func TestCriticSkillQuery(t *testing.T) {
	if got := criticSkillQuery(nil); got != "" {
		t.Fatalf("nil samples should yield empty, got %q", got)
	}
	if got := criticSkillQuery([]criticSample{{Tool: "Bash", Output: "   "}}); got != "" {
		t.Fatalf("blank output should yield empty, got %q", got)
	}
	samples := []criticSample{
		{Tool: "Bash", Output: "Traceback (most recent call last): Jinja2 SSTI failed"},
		{Tool: "Bash", Output: "Connection refused: no such host"},
	}
	got := criticSkillQuery(samples)
	if !strings.Contains(got, "Jinja2") || !strings.Contains(got, "Connection") {
		t.Fatalf("query should include sample keywords, got %q", got)
	}
	// 超长输出被截断到每条约 200 rune。
	long := criticSample{Tool: "Bash", Output: strings.Repeat("x", 1000)}
	if q := criticSkillQuery([]criticSample{long}); len([]rune(q)) > 220 {
		t.Fatalf("long query not truncated: %d runes", len([]rune(q)))
	}
}

func TestCriticSkillAugmentsReminder(t *testing.T) {
	prev := SkillHintSearch
	defer func() { SkillHintSearch = prev }()
	SkillHintSearch = func(query string) string {
		return "【本地 skills 检索命中】\n- [ctf-web / SSTI] 先测 {{7*7}}"
	}

	h := &criticHooks{} // inner=nil, advisor=nil → fallback 文本
	ctx := context.Background()
	out := []byte("Traceback (most recent call last): boom")
	for i := 0; i < criticFailureThreshold; i++ {
		h.recordFailure(ctx, "Bash", []byte("run exploit"), out)
	}
	if h.pending == "" {
		t.Fatal("expected pending reminder after threshold")
	}
	if !strings.Contains(h.pending, "本地 skills 检索命中") {
		t.Fatalf("skills hit marker missing from pending: %q", h.pending)
	}
	if !strings.Contains(h.pending, criticFallbackReminder[:30]) {
		t.Fatalf("fallback reminder body missing: %q", h.pending)
	}
}

func TestCriticSkillNilIsNoop(t *testing.T) {
	prev := SkillHintSearch
	defer func() { SkillHintSearch = prev }()
	SkillHintSearch = nil

	h := &criticHooks{}
	ctx := context.Background()
	out := []byte("Traceback (most recent call last): boom")
	for i := 0; i < criticFailureThreshold; i++ {
		h.recordFailure(ctx, "Bash", []byte("run"), out)
	}
	if h.pending == "" {
		t.Fatal("expected fallback reminder after threshold")
	}
	if strings.Contains(h.pending, "本地 skills 检索命中") {
		t.Fatalf("nil SkillHintSearch must not add skills marker: %q", h.pending)
	}
	if h.pending != criticFallbackReminder {
		t.Fatalf("pending should equal fallback exactly, got %q", h.pending)
	}
}

func TestSkillHintsForSamples_Truncates(t *testing.T) {
	prev := SkillHintSearch
	defer func() { SkillHintSearch = prev }()
	SkillHintSearch = func(query string) string {
		return strings.Repeat("z", criticSkillHintMaxRunes+200)
	}
	got := skillHintsForSamples([]criticSample{{Tool: "Bash", Output: "Jinja2 crash"}})
	if len([]rune(got)) > criticSkillHintMaxRunes+1 {
		t.Fatalf("skills hint not truncated to %d runes: %d", criticSkillHintMaxRunes, len([]rune(got)))
	}
}
