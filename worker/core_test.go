package worker

import (
	"context"
	"iter"
	"testing"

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