package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"iter"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// 检索命中：临时 skills 目录里放一个 playbook，按词元重合检索要能命中并带出小节。
func TestSearchLocalKBToolHits(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctf-web"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# CTF Web\n\n## SQL injection playbook\n\nUse sqlmap or manual union select; always test for sqli in id parameters.\n"
	if err := os.WriteFile(filepath.Join(dir, "ctf-web", "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	tl := SearchLocalKBTool(dir)
	if tl.Name() != "search_local_kb" {
		t.Fatalf("name = %s", tl.Name())
	}
	if !tl.IsReadOnly(json.RawMessage(`{}`)) || !tl.IsConcurrencySafe(json.RawMessage(`{}`)) {
		t.Fatal("kb tool must be read-only and concurrency-safe")
	}
	if tl.InputSchema() == nil {
		t.Fatal("input schema must be advertised")
	}

	res, err := tl.Call(context.Background(), json.RawMessage(`{"query":"sql injection"}`), nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	out := res.Flatten()
	if !strings.Contains(out, "ctf-web") || !strings.Contains(out, "SQL injection") {
		t.Fatalf("hit = %q", out)
	}
}

// 无命中给换词提示而不是报错；空 query 是错误结果。
func TestSearchLocalKBToolMissAndEmpty(t *testing.T) {
	tl := SearchLocalKBTool(t.TempDir())
	res, err := tl.Call(context.Background(), json.RawMessage(`{"query":"nonexistent-topic"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("miss must be a normal empty hint: %v %+v", err, res)
	}
	if !strings.Contains(res.Flatten(), "无命中") {
		t.Fatalf("miss hint = %q", res.Flatten())
	}
	res2, err := tl.Call(context.Background(), json.RawMessage(`{}`), nil)
	if err != nil || !res2.IsError {
		t.Fatalf("empty query must be an error result: %v", err)
	}
}

// 目录缺失时不注册工具：solver 行为与无该能力时完全一致。
func TestKBToolForMissingDir(t *testing.T) {
	if tl := kbToolFor(filepath.Join(t.TempDir(), "absent")); tl != nil {
		t.Fatal("missing dir must not register a tool")
	}
	if tl := kbToolFor(""); tl != nil {
		t.Fatal("empty dir must not register a tool")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctf-pwn"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctf-pwn", "SKILL.md"), []byte("# pwn\n\n## ROP\n\nret2libc steps\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tl := kbToolFor(dir); tl == nil {
		t.Fatal("existing dir must register a tool")
	}
}

// 注册后：kb.ready 日志可见，且系统提示附加离线检索指引。
func TestSolverSupervisorKBRegistered(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctf-rev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctf-rev", "SKILL.md"), []byte("# rev\n\n## UPX\n\nupx -d first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch := &fakeSolverChannel{submitOK: true}
	prov := &recordingProvider{text: "flag{kb}"}
	buf := &bytes.Buffer{}
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Challenge:    "c-06",
		Channel:      ch,
		Provider:     prov,
		Log:          log.New(buf, "arena-solver ", 0),
		PollInterval: time.Millisecond,
		HandoutsDir:  t.TempDir(),
		KBDir:        dir,
	})
	if err != nil {
		t.Fatalf("NewSolverSupervisor: %v", err)
	}
	logs := buf

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(logs.String(), "event=kb.ready") {
		t.Fatalf("logs = %s", logs.String())
	}
	if !prov.sawHint {
		t.Fatal("system prompt must carry the kb hint when the tool is registered")
	}
}

// recordingProvider 记录系统提示是否带了知识检索指引。
type recordingProvider struct {
	text    string
	sawHint bool
}

func (p *recordingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	for _, p2 := range req.System {
		if strings.Contains(p2, "search_local_kb") {
			p.sawHint = true
		}
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.text)}}, "stop", llm.Usage{}, nil
}

func (p *recordingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, seg := range req.System {
			if strings.Contains(seg, "search_local_kb") {
				p.sawHint = true
			}
		}
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: p.text}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}
