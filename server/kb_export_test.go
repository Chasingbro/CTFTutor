package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestKBExportSlug(t *testing.T) {
	cases := []struct{ in, fallback, want string }{
		{"SQL 注入 入门", "x", "sql-注入-入门"},
		{"../etc/passwd", "x", "etc-passwd"},
		{"   ", "pack-1", "pack-1"},
		{"A__B..C", "x", "a-b-c"},
	}
	for _, c := range cases {
		if got := kbExportSlug(c.in, c.fallback); got != c.want {
			t.Errorf("kbExportSlug(%q)=%q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("长", 100)
	if got := kbExportSlug(long, "x"); len([]rune(got)) > 60 {
		t.Errorf("slug not truncated: %d runes", len([]rune(got)))
	}
}

func TestKBExportFileNameAndPathGuard(t *testing.T) {
	if got := kbExportFileName("../../x y"); strings.ContainsAny(got, `/\`) || strings.Contains(got, "..") {
		t.Errorf("filename not sanitized: %q", got)
	}
	base := t.TempDir()
	if kbPathWithin(base, base+"/a/b.md") != true {
		t.Error("plain child should be within base")
	}
	outside := base + "/../escape.md"
	if kbPathWithin(base, outside) {
		t.Errorf("%q should be rejected", outside)
	}
}

func TestKBExportLayersChain(t *testing.T) {
	nodes := []db.KBNode{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	edges := []db.KBEdge{
		{SrcID: "a", DstID: "b", Kind: "prereq"},
		{SrcID: "b", DstID: "c", Kind: "prereq"},
		{SrcID: "c", DstID: "d", Kind: "prereq"},
		{SrcID: "d", DstID: "d", Kind: "prereq"},
	}
	got := kbExportLayers(nodes, edges)
	if got["a"] != 0 || got["b"] != 1 || got["c"] != 2 || got["d"] != 3 {
		t.Errorf("unexpected layers: %#v", got)
	}
}

func TestKBRenderPackMarkdownRedacts(t *testing.T) {
	flag := "flag{real_secret_value}"
	red := newKBRedactor(db.ChallengeCard{VerifiedFlag: flag, ConnectionInfo: "http://10.0.0.9:8080"})
	p := db.KBPack{ID: 3, TaskID: 7, Version: 2, Title: "SQL 注入 " + flag, Summary: "靶场 http://10.0.0.9:8080/admin", Model: "m", PromptVersion: "v1"}
	detail := &db.KBPackDetail{
		Steps: []db.KBStep{{
			StepNo:      1,
			Title:       "提交 " + flag,
			Observation: "访问 http://10.0.0.9:8080/login",
			Action:      "Authorization: Bearer abcdefghijklmnop",
			IsKeyStep:   true,
		}},
	}
	out, err := kbRenderPackMarkdown(red, "题目 A", p, detail, nil)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	for _, bad := range []string{flag, "10.0.0.9", "abcdefghijklmnop"} {
		if strings.Contains(out, bad) {
			t.Errorf("output still contains %q", bad)
		}
	}
	if !strings.Contains(out, "[REDACTED_FLAG]") || !strings.Contains(out, "[TARGET]") {
		t.Error("expected redaction placeholders in output")
	}
	if !strings.Contains(out, "题目 A") || !strings.Contains(out, "graph.html") {
		t.Error("expected task name and graph link in output")
	}
}

func TestKBRenderPackMarkdownV2(t *testing.T) {
	red := newKBRedactor(db.ChallengeCard{})
	report := db.KBPackReport{
		Goal:       "拿到 flag",
		Plan:       []string{"侦察", "注入", "取数"},
		Conclusion: "完成",
		Decisions: []db.KBPackDecision{
			{StepNo: 1, Signal: "SQL 报错", Judgement: "存在注入", Choice: "UNION 取数"},
		},
		Reuse: []string{"先测列数再 UNION"},
	}
	rawReport, _ := json.Marshal(report)
	p := db.KBPack{ID: 1, TaskID: 2, Version: 1, Title: "SQL 注入", PromptVersion: kbPromptVersion, Report: rawReport}
	detail := &db.KBPackDetail{Steps: []db.KBStep{{
		StepNo: 1, Title: "确认注入点", Goal: "确认参数进入 SQL",
		Observation: "页面报 SQL 错误", Hypothesis: "存在注入", Action: "发送 payload",
		Command:      "curl 'http://x/?id=1'",
		LogFull:      "HTTP/1.1 200 OK\nSQL syntax error",
		LogTruncated: true,
		LogFindings:  []db.KBLogFinding{{Line: "SQL syntax error", Meaning: "输入被拼进 SQL"}},
		Decision:     "下一步测列数",
	}}}
	out, err := kbRenderPackMarkdown(red, "题目 A", p, detail, nil)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	for _, want := range []string{
		"## 实验目标", "## 总体思路", "## 关键决策链", "## 分步执行",
		"**命令**", "**关键日志**", "完整日志", "SQL syntax error", "下一步测列数",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in v2 markdown", want)
		}
	}
	// 围栏内容必须另起一行，否则首行会被 Obsidian 当成 info string。
	if !strings.Contains(out, "**命令**\n\n```\ncurl") {
		t.Fatalf("command fence shape wrong:\n%s", out)
	}
	if !strings.Contains(out, "<details><summary>完整日志（已截断）</summary>\n\n```\nHTTP") {
		t.Fatalf("details/truncated shape wrong:\n%s", out)
	}
	prev := -1
	for _, heading := range []string{"## 实验目标", "## 总体思路", "## 关键决策链", "## 分步执行", "## 结论与复用"} {
		idx := strings.Index(out, heading)
		if idx < 0 {
			t.Fatalf("missing section %q", heading)
		}
		if idx <= prev {
			t.Fatalf("section %q out of order", heading)
		}
		prev = idx
	}
}

// 日志行以 token= 结尾时，整篇扫描会跨过换行把下一行拼成「键=值」，
// 误判为凭据字段；逐行扫描不应跨行。
func TestKBRenderPackMarkdownV2DoesNotCrossJoinLogLines(t *testing.T) {
	red := newKBRedactor(db.ChallengeCard{})
	report := db.KBPackReport{Goal: "拿到 flag", Plan: []string{"侦察"}}
	rawReport, _ := json.Marshal(report)
	p := db.KBPack{ID: 1, TaskID: 2, Version: 1, Title: "SQL 注入", Report: rawReport}
	detail := &db.KBPackDetail{Steps: []db.KBStep{{
		StepNo: 1, Title: "抓 token",
		LogFindings: []db.KBLogFinding{{Line: "token=", Meaning: "正则没匹配到 user_token，需要看源码"}},
	}}}
	out, err := kbRenderPackMarkdown(red, "题目 A", p, detail, nil)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	for _, want := range []string{"\ntoken=\n", "解读：正则没匹配到 user_token，需要看源码"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}
}

func TestKBMarkdownFence(t *testing.T) {
	if got := kbMarkdownFence("no backticks"); got != "```" {
		t.Fatalf("fence = %q, want triple backticks", got)
	}
	if got := kbMarkdownFence("``` inside"); got != "````" {
		t.Fatalf("fence = %q, want four backticks", got)
	}
}

func TestKBRenderGraphHTMLEscapes(t *testing.T) {
	teaching, _ := json.Marshal(db.KBTeaching{Definition: "<script>alert(1)</script>"})
	nodes := []db.KBNode{{ID: "x", Name: "<b>节点</b>", Kind: db.KBKindConcept, Category: "web", Teaching: teaching}}
	out := string(kbRenderGraphHTML(nodes, nil))
	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Error("teaching not escaped")
	}
	if strings.Contains(out, "<b>节点</b>") {
		t.Error("node name not escaped")
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Error("expected escaped teaching text")
	}
}

func TestKBRenderGraphHTMLInteractive(t *testing.T) {
	teaching, _ := json.Marshal(db.KBTeaching{Definition: "定义"})
	nodes := []db.KBNode{{ID: "x", Name: "节点", Kind: db.KBKindTool, Category: "web", Teaching: teaching}}
	out := string(kbRenderGraphHTML(nodes, nil))
	for _, want := range []string{
		`data-kind-toggle="concept"`,
		`data-node-kind="tool"`,
		`location.hash`,
		`el.open = true`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in graph html", want)
		}
	}
}

func TestKBExportIndexLinks(t *testing.T) {
	packs := []db.KBPack{{ID: 1, TaskID: 2, Title: "包", Summary: "摘要", Version: 1}}
	out := kbRenderExportIndex(packs, nil, map[int64]string{2: "题目"}, map[int64]string{1: "tasks/t/pack-v1"})
	if !strings.Contains(out, "[[tasks/t/pack-v1|包]]") || !strings.Contains(out, "题目") {
		t.Errorf("unexpected index output:\n%s", out)
	}
}
