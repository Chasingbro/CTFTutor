package worker

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

// fakeCoreProvider 返回一段文本即结束（无工具调用），驱动 agentcore 循环完成。
type fakeCoreProvider struct{}

func (fakeCoreProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("solved")}}, "stop",
		llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
}

func (fakeCoreProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "solved"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop, Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}, nil)
	}
}

// U5：db-free LLM 循环核心跑通意图并收尾（不伪报 done，终态原因来自 SDK）。
func TestRunIntentCompletes(t *testing.T) {
	res, err := RunIntent(context.Background(), CoreConfig{
		Provider: fakeCoreProvider{}, SystemPrompt: []string{"you are a CTF worker"},
	}, "solve the challenge")
	if err != nil {
		t.Fatalf("run intent: %v", err)
	}
	if res.Summary != "solved" {
		t.Fatalf("summary must collect assistant text: %q", res.Summary)
	}
	if res.Reason != "completed" {
		t.Fatalf("loop must complete: %q", res.Reason)
	}
}

// U5：ctx 取消即停止循环（kill 边界）。
func TestRunIntentCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunIntent(ctx, CoreConfig{Provider: fakeCoreProvider{}}, "x"); err == nil {
		t.Fatal("canceled context must stop the loop")
	}
}

// C5：流中途报错也要把已收到的文本带出去——solver 收尾靠 Summary 收割候选。
func TestDrainPromptKeepsTextOnStreamError(t *testing.T) {
	boom := errors.New("stream broke")
	seq := func(yield func(harness.Event, error) bool) {
		if !yield(harness.Event{Kind: harness.KindText, Text: "found flag{partial}"}, nil) {
			return
		}
		yield(harness.Event{}, boom)
	}
	res, err := drainPrompt(seq)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if res.Summary != "found flag{partial}" {
		t.Fatalf("流错误不得丢弃已产出文本: %q", res.Summary)
	}
}

// C5：终态事件带错误时，文本与终态原因照常合成（既有路径不回归）。
func TestDrainPromptTerminalErrorKeepsText(t *testing.T) {
	boom := errors.New("model error")
	seq := func(yield func(harness.Event, error) bool) {
		if !yield(harness.Event{Kind: harness.KindText, Text: "flag{one}"}, nil) {
			return
		}
		yield(harness.Event{Kind: harness.KindResult, Terminal: &harness.Terminal{
			Reason: "model_error", Err: boom, Turns: 3,
		}}, nil)
	}
	res, err := drainPrompt(seq)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if res.Summary != "flag{one}" || res.Turns != 3 || res.Reason != "model_error" {
		t.Fatalf("res = %+v", res)
	}
}
