package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// sidebarTestProvider 是可控 fake provider：只实现 Complete，Stream 返回空序列。
type sidebarTestProvider struct {
	calls  int
	reply  string
	err    error
	onCall func(ctx context.Context)
}

func (p *sidebarTestProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *sidebarTestProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.calls++
	if p.onCall != nil {
		p.onCall(ctx)
	}
	if err := ctx.Err(); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.reply)}}, "end_turn", llm.Usage{}, nil
}

type sidebarTestHost struct {
	events        []string
	eventPayloads []map[string]any
	published     int
	reply         *SidebarModelReply
	publishErr    error
	sources       []SidebarSource
	registerErr   error
}

func (h *sidebarTestHost) AppendEvent(_ context.Context, _, eventType string, payload any) error {
	h.events = append(h.events, eventType)
	if m, ok := payload.(map[string]any); ok {
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		h.eventPayloads = append(h.eventPayloads, cp)
	} else {
		h.eventPayloads = append(h.eventPayloads, map[string]any{})
	}
	return nil
}

func (h *sidebarTestHost) RegisterSource(_ context.Context, _ string, src SidebarSource) (string, error) {
	if h.registerErr != nil {
		return "", h.registerErr
	}
	h.sources = append(h.sources, src)
	return fmt.Sprintf("src-%d", len(h.sources)), nil
}

func (h *sidebarTestHost) PublishProposal(_ context.Context, _ string, reply SidebarModelReply) error {
	h.published++
	if h.publishErr != nil {
		return h.publishErr
	}
	cp := reply
	h.reply = &cp
	return nil
}

func sidebarTestSnapshot() SidebarRunSnapshot {
	return SidebarRunSnapshot{
		RunID:        "run-1",
		TargetLabel:  "表单",
		TargetRoute:  "/ctf",
		BaseRevision: "rev-1",
		Fields: []SidebarSnapshotField{
			{FieldID: "name", Label: "题名", Type: "string", Value: "旧题名", Required: true},
		},
		Context: map[string]any{"category": "web"},
		Text:    "帮我填题名",
	}
}

func TestSidebarRunnerSuccessProposal(t *testing.T) {
	prov := &sidebarTestProvider{reply: `{"assistant_text":"已整理","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]}}`}
	host := &sidebarTestHost{}
	runner := &SidebarRunner{Provider: prov, Host: host}
	if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if prov.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", prov.calls)
	}
	if len(host.events) != 1 || host.events[0] != SidebarEventText {
		t.Fatalf("events = %v", host.events)
	}
	if host.published != 1 || host.reply == nil || len(host.reply.Proposal) != 1 {
		t.Fatalf("proposal not published: published=%d reply=%+v", host.published, host.reply)
	}
	if got := host.reply.Proposal[0]; got.FieldID != "name" || got.SuggestedValue != "新题名" || got.Basis != "inferred" {
		t.Fatalf("proposal field = %+v", got)
	}
}

func TestSidebarRunnerModelFailure(t *testing.T) {
	wantErr := errors.New("provider down")
	prov := &sidebarTestProvider{err: wantErr}
	host := &sidebarTestHost{}
	err := (&SidebarRunner{Provider: prov, Host: host}).Run(context.Background(), sidebarTestSnapshot())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run err = %v, want %v", err, wantErr)
	}
	if host.published != 0 {
		t.Fatalf("失败时不应发布提案，published=%d", host.published)
	}
}

func TestSidebarRunnerCancelNoProposal(t *testing.T) {
	prov := &sidebarTestProvider{reply: `{"assistant_text":"ok","proposal":{"fields":[{"fieldId":"name","suggestedValue":"x","sourceIds":[],"basis":"inferred"}]}}`}
	host := &sidebarTestHost{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&SidebarRunner{Provider: prov, Host: host}).Run(ctx, sidebarTestSnapshot()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run err = %v, want context.Canceled", err)
	}
	if prov.calls != 0 || host.published != 0 {
		t.Fatalf("取消前不应调用模型或发布提案: calls=%d published=%d", prov.calls, host.published)
	}
}

func TestSidebarRunnerCancelDuringModelCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prov := &sidebarTestProvider{
		reply: `{"assistant_text":"ok","proposal":{"fields":[{"fieldId":"name","suggestedValue":"x","sourceIds":[],"basis":"inferred"}]}}`,
		onCall: func(context.Context) {
			cancel()
		},
	}
	host := &sidebarTestHost{}
	err := (&SidebarRunner{Provider: prov, Host: host}).Run(ctx, sidebarTestSnapshot())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel-during-call err = %v, want context.Canceled", err)
	}
	if host.published != 0 {
		t.Fatalf("cancel-during-call 不应发布提案: published=%d", host.published)
	}
}

func TestSidebarRunnerRejectedProposalNotPublished(t *testing.T) {
	prov := &sidebarTestProvider{reply: `{"assistant_text":"ok","proposal":{"fields":[{"fieldId":"token","suggestedValue":"sk-live","sourceIds":[],"basis":"inferred"}]}}`}
	host := &sidebarTestHost{publishErr: errors.New("forbidden field")}
	err := (&SidebarRunner{Provider: prov, Host: host}).Run(context.Background(), sidebarTestSnapshot())
	if err == nil {
		t.Fatal("非法提案应返回错误")
	}
	if host.published != 1 {
		t.Fatalf("host 应被调用一次并拒绝，published=%d", host.published)
	}
	if host.reply != nil {
		t.Fatalf("被拒绝的提案不应视为已发布: %+v", host.reply)
	}
}

func TestSidebarRunnerInvalidJSON(t *testing.T) {
	prov := &sidebarTestProvider{reply: "这不是 JSON"}
	host := &sidebarTestHost{}
	err := (&SidebarRunner{Provider: prov, Host: host}).Run(context.Background(), sidebarTestSnapshot())
	if !errors.Is(err, errSidebarModelNoJSON) {
		t.Fatalf("Run err = %v, want errSidebarModelNoJSON", err)
	}
	if host.published != 0 {
		t.Fatalf("解析失败不应发布提案: published=%d", host.published)
	}
}

func TestParseSidebarModelReply(t *testing.T) {
	raw := "前置说明\n" + `{"assistant_text":" hi ","proposal":{"fields":[{"fieldId":"name","suggestedValue":"x","sourceIds":[],"basis":"extracted"}]}}` + "\n后缀"
	reply, err := ParseSidebarModelReply(raw)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "hi" || len(reply.Proposal) != 1 || reply.Proposal[0].FieldID != "name" {
		t.Fatalf("reply = %+v", reply)
	}
	if _, err := ParseSidebarModelReply(strings.Repeat("x", 10)); !errors.Is(err, errSidebarModelNoJSON) {
		t.Fatalf("无 JSON 时应报错，got %v", err)
	}
}

// ---------- P3 受限工具循环 ----------

type sidebarScriptProvider struct {
	calls int
	next  func(ctx context.Context, call int, req llm.CompletionRequest) (llm.Message, error)
}

func (p *sidebarScriptProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *sidebarScriptProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.calls++
	msg, err := p.next(ctx, p.calls, req)
	return msg, "end_turn", llm.Usage{}, err
}

func sidebarTextMessage(text string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(text)}}
}

func sidebarToolUseMessage(id, name, input string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
		Type: llm.BlockToolUse, ID: id, Name: name, Input: json.RawMessage(input),
	}}}
}

type sidebarFakeSearch struct {
	hits    []SidebarSearchHit
	err     error
	block   bool
	started chan struct{}
	queries []string
}

func (s *sidebarFakeSearch) Search(ctx context.Context, query string, limit int) ([]SidebarSearchHit, error) {
	s.queries = append(s.queries, query)
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.err != nil {
		return nil, s.err
	}
	out := s.hits
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sidebarTestToolBudget() SidebarToolBudget {
	return SidebarToolBudget{
		MaxToolCalls:  4,
		MaxDuration:   2 * time.Second,
		FetchTimeout:  time.Second,
		SearchTimeout: time.Second,
		PythonTimeout: time.Second,
	}
}

func TestSidebarRunnerToolSourceRegisteredAndCitable(t *testing.T) {
	search := &sidebarFakeSearch{hits: []SidebarSearchHit{{
		Title: "例子", URL: "https://example.com/a?secret=1", Description: "公开摘要",
	}}}
	var secondSystem string
	prov := &sidebarScriptProvider{next: func(_ context.Context, call int, req llm.CompletionRequest) (llm.Message, error) {
		if call == 1 {
			return sidebarToolUseMessage("u1", "search_web", `{"query":"公开检索词"}`), nil
		}
		secondSystem = strings.Join(req.System, "\n")
		return sidebarTextMessage(`{"assistant_text":"整理完成","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":["src-1"],"basis":"extracted"}]}}`), nil
	}}
	host := &sidebarTestHost{}
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Search: search}}
	if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(host.events) != 3 || host.events[0] != "tool_started" || host.events[1] != "tool_finished" || host.events[2] != SidebarEventText {
		t.Fatalf("events = %v", host.events)
	}
	if host.eventPayloads[1]["ok"] != true {
		t.Fatalf("tool_finished = %v", host.eventPayloads[1])
	}
	if host.published != 1 || host.reply == nil || len(host.reply.Proposal) != 1 {
		t.Fatalf("proposal not published: %+v", host.reply)
	}
	if got := host.reply.Proposal[0].SourceIDs; len(got) != 1 || got[0] != "src-1" {
		t.Fatalf("proposal sourceIds = %v", got)
	}
	if len(host.sources) != 1 {
		t.Fatalf("registered sources = %d", len(host.sources))
	}
	if strings.Contains(host.sources[0].URL, "secret=1") || host.sources[0].Kind != "web" {
		t.Fatalf("source 未脱敏: %+v", host.sources[0])
	}
	if !strings.Contains(secondSystem, "src-1") || !strings.Contains(secondSystem, "example.com") {
		t.Fatalf("第二轮 system 未包含已登记来源: %q", secondSystem)
	}
	if len(search.queries) != 1 || search.queries[0] != "公开检索词" {
		t.Fatalf("search queries = %v", search.queries)
	}
}

func TestSidebarRunnerToolBudgetExceeded(t *testing.T) {
	search := &sidebarFakeSearch{hits: []SidebarSearchHit{{Title: "x", URL: "https://example.com/x"}}}
	prov := &sidebarScriptProvider{next: func(context.Context, int, llm.CompletionRequest) (llm.Message, error) {
		return sidebarToolUseMessage("u", "search_web", `{"query":"q"}`), nil
	}}
	host := &sidebarTestHost{}
	budget := sidebarTestToolBudget()
	budget.MaxToolCalls = 2
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: budget, Search: search}}
	err := runner.Run(context.Background(), sidebarTestSnapshot())
	if !errors.Is(err, ErrSidebarToolBudgetExceeded) {
		t.Fatalf("Run err = %v, want budget exceeded", err)
	}
	if len(search.queries) != 2 {
		t.Fatalf("工具实际执行 %d 次，预算上限 2", len(search.queries))
	}
	if host.published != 0 {
		t.Fatalf("预算耗尽不应发布提案: %d", host.published)
	}
}

func TestSidebarRunnerUnknownToolRejected(t *testing.T) {
	prov := &sidebarScriptProvider{next: func(_ context.Context, call int, _ llm.CompletionRequest) (llm.Message, error) {
		if call == 1 {
			return sidebarToolUseMessage("u1", "Bash", `{"command":"id"}`), nil
		}
		return sidebarTextMessage(`{"assistant_text":"无法执行","proposal":{"fields":[]}}`), nil
	}}
	host := &sidebarTestHost{}
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Search: &sidebarFakeSearch{}}}
	if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if host.eventPayloads[1]["ok"] != false {
		t.Fatalf("未知工具应标记失败: %v", host.eventPayloads[1])
	}
	if host.published != 0 || len(host.sources) != 0 {
		t.Fatalf("未知工具不应发布提案或登记来源: published=%d sources=%d", host.published, len(host.sources))
	}
}

func TestSidebarRunnerCancelDuringTool(t *testing.T) {
	started := make(chan struct{}, 1)
	search := &sidebarFakeSearch{block: true, started: started}
	prov := &sidebarScriptProvider{next: func(context.Context, int, llm.CompletionRequest) (llm.Message, error) {
		return sidebarToolUseMessage("u1", "search_web", `{"query":"q"}`), nil
	}}
	host := &sidebarTestHost{}
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Search: search}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx, sidebarTestSnapshot()) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("工具未开始执行")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后运行未返回")
	}
	if host.published != 0 || len(host.sources) != 0 {
		t.Fatalf("取消后不应发布提案或登记来源: published=%d sources=%d", host.published, len(host.sources))
	}
}

func TestSidebarRunnerTotalDurationBudget(t *testing.T) {
	search := &sidebarFakeSearch{block: true}
	prov := &sidebarScriptProvider{next: func(context.Context, int, llm.CompletionRequest) (llm.Message, error) {
		return sidebarToolUseMessage("u1", "search_web", `{"query":"q"}`), nil
	}}
	host := &sidebarTestHost{}
	budget := sidebarTestToolBudget()
	budget.MaxDuration = 50 * time.Millisecond
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: budget, Search: search}}
	err := runner.Run(context.Background(), sidebarTestSnapshot())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run err = %v, want DeadlineExceeded", err)
	}
	if host.published != 0 {
		t.Fatalf("超时不应发布提案: %d", host.published)
	}
}

func TestSidebarRunnerPythonUnavailableReportsBlocked(t *testing.T) {
	prov := &sidebarScriptProvider{next: func(_ context.Context, call int, _ llm.CompletionRequest) (llm.Message, error) {
		if call == 1 {
			return sidebarToolUseMessage("u1", "run_python", `{"code":"print(1)"}`), nil
		}
		return sidebarTextMessage(`{"assistant_text":"不可用","proposal":{"fields":[]}}`), nil
	}}
	host := &sidebarTestHost{}
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Search: &sidebarFakeSearch{}}}
	if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if host.eventPayloads[1]["ok"] != false {
		t.Fatalf("python 不可用应标记失败: %v", host.eventPayloads[1])
	}
	if !strings.Contains(fmt.Sprint(host.eventPayloads[1]["error"]), "python unavailable") {
		t.Fatalf("error = %v", host.eventPayloads[1]["error"])
	}
}

func TestSidebarRunnerNoToolsKeepsSingleCall(t *testing.T) {
	prov := &sidebarTestProvider{reply: `{"assistant_text":"ok","proposal":{"fields":[]}}`}
	host := &sidebarTestHost{}
	if err := (&SidebarRunner{Provider: prov, Host: host}).Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if prov.calls != 1 || host.published != 0 {
		t.Fatalf("无工具时应只调用一次模型: calls=%d", prov.calls)
	}
}

// ---------- 出站失败脱敏 ----------

func sidebarModelInput(req llm.CompletionRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		for _, block := range m.Content {
			b.WriteString(block.Text)
			b.Write(block.Input)
			for _, c := range block.Content {
				b.WriteString(c.Text)
				b.Write(c.Input)
			}
		}
	}
	return b.String()
}

func TestSidebarRunnerFetchFailureRedactsSensitiveQuery(t *testing.T) {
	const secret = "SECRETQUERY123"
	rawURL := "https://example.com/a?token=" + secret
	cases := []struct {
		name string
		rt   http.RoundTripper
	}{
		{"连接失败", sidebarErrorTransport{err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}},
		{"TLS 失败", sidebarErrorTransport{err: &tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}}},
		{"重定向失败", sidebarRedirectTransport{location: "https://example.com/next?token=" + secret}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var secondInput string
			prov := &sidebarScriptProvider{next: func(_ context.Context, call int, req llm.CompletionRequest) (llm.Message, error) {
				if call == 1 {
					return sidebarToolUseMessage("u1", "fetch_url", fmt.Sprintf(`{"url":%q}`, rawURL)), nil
				}
				secondInput = sidebarModelInput(req)
				return sidebarTextMessage(`{"assistant_text":"抓取失败","proposal":{"fields":[]}}`), nil
			}}
			host := &sidebarTestHost{}
			f := newSidebarTestFetcher(sidebarTestToolBudget(), sidebarTestPublicResolver(), tc.rt)
			runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Fetch: f}}
			if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if host.published != 0 {
				t.Fatalf("失败工具不应发布提案: %d", host.published)
			}
			if len(host.events) != 3 || host.events[1] != "tool_finished" {
				t.Fatalf("events = %v", host.events)
			}
			finished := host.eventPayloads[1]
			if finished["status"] != "failed" || finished["ok"] != false {
				t.Fatalf("tool_finished = %v", finished)
			}
			for _, field := range []string{"summary", "error"} {
				if s, _ := finished[field].(string); strings.Contains(s, secret) {
					t.Fatalf("%s 泄漏敏感 query: %q", field, s)
				}
			}
			if host.eventPayloads[0]["summary"] == "" {
				t.Fatalf("tool_started 缺少 summary: %v", host.eventPayloads[0])
			}
			if strings.Contains(secondInput, secret) {
				t.Fatalf("模型输入泄漏敏感 query: %q", secondInput)
			}
			if !strings.Contains(secondInput, "抓取失败") {
				t.Fatalf("模型应收到失败结果: %q", secondInput)
			}
		})
	}
}

func TestSidebarRunnerLoginWallEvent(t *testing.T) {
	prov := &sidebarScriptProvider{next: func(_ context.Context, call int, _ llm.CompletionRequest) (llm.Message, error) {
		if call == 1 {
			return sidebarToolUseMessage("u1", "fetch_url", `{"url":"https://example.com/private"}`), nil
		}
		return sidebarTextMessage(`{"assistant_text":"需要登录","proposal":{"fields":[]}}`), nil
	}}
	host := &sidebarTestHost{}
	f := newSidebarTestFetcher(sidebarTestToolBudget(), sidebarTestPublicResolver(), &sidebarFakeTransport{status: 403, contentType: "text/html", body: "forbidden"})
	runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{Budget: sidebarTestToolBudget(), Fetch: f}}
	if err := runner.Run(context.Background(), sidebarTestSnapshot()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	finished := host.eventPayloads[1]
	if finished["loginWall"] != true {
		t.Fatalf("登录墙必须显式置位: %v", finished)
	}
	if !strings.Contains(fmt.Sprint(finished["summary"]), "登录墙") || !strings.Contains(fmt.Sprint(finished["error"]), "登录墙") {
		t.Fatalf("summary/error 应含登录墙提示: %v", finished)
	}
	if finished["status"] != "ok" || finished["ok"] != true {
		t.Fatalf("登录墙不是工具错误: %v", finished)
	}
}

// ---------- Python 容器回收失败是致命错误 ----------

type sidebarFakePython struct {
	res SidebarPythonResult
	err error
}

func (p sidebarFakePython) RunPython(context.Context, string) (SidebarPythonResult, error) {
	return p.res, p.err
}

func TestSidebarRunnerPythonCleanupFailureIsFatal(t *testing.T) {
	cases := []struct {
		name string
		res  SidebarPythonResult
	}{
		{"执行成功后清理失败", SidebarPythonResult{ExitCode: 0, Stdout: "15"}},
		{"超时后清理失败", SidebarPythonResult{TimedOut: true, ExitCode: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := &sidebarScriptProvider{next: func(context.Context, int, llm.CompletionRequest) (llm.Message, error) {
				return sidebarToolUseMessage("u1", "run_python", `{"code":"print(1)"}`), nil
			}}
			host := &sidebarTestHost{}
			runner := &SidebarRunner{Provider: prov, Host: host, Tools: &SidebarToolbox{
				Budget: sidebarTestToolBudget(),
				Python: sidebarFakePython{res: tc.res, err: ErrSidebarPythonCleanupFailed},
			}}
			err := runner.Run(context.Background(), sidebarTestSnapshot())
			if !errors.Is(err, ErrSidebarPythonCleanupFailed) {
				t.Fatalf("清理失败必须向上传播为致命错误，got %v", err)
			}
			if prov.calls != 1 {
				t.Fatalf("致命错误必须立即终止本轮，provider calls=%d", prov.calls)
			}
			if host.published != 0 {
				t.Fatalf("致命错误禁止发布提案: published=%d", host.published)
			}
			finished := host.eventPayloads[1]
			if finished["status"] != "failed" {
				t.Fatalf("tool_finished = %v", finished)
			}
			for _, field := range []string{"summary", "error"} {
				if s := fmt.Sprint(finished[field]); strings.Contains(s, "已强制回收") || strings.Contains(s, "已回收") {
					t.Fatalf("不得谎报容器已回收: %s=%q", field, s)
				}
			}
		})
	}
}
