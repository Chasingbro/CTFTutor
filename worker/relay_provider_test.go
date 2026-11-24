package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/executor"
)

// U5：RelayProvider 经中继 DTO 完成 Complete，转回 norma 消息/用量。
func TestRelayProviderComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing capability token")
		}
		if _, err := executor.DecodeModelRequest(r.Body); err != nil {
			t.Errorf("relay must receive valid DTO: %v", err)
		}
		out := executor.CompleteResponseDTO{
			ProtocolVersion: executor.ModelProtocolVersion, CallID: "c1",
			Message:      executor.ModelMessageDTO{Role: "assistant", Content: []executor.ModelContentBlockDTO{{Type: "text", Text: "hi"}}},
			FinishReason: "stop", Usage: executor.ModelUsageDTO{InputTokens: 10, OutputTokens: 5},
		}
		frame, _ := executor.EncodeModelFrame(out)
		_, _ = w.Write(frame)
	}))
	defer srv.Close()

	p := NewRelayProvider(srv.URL, "tok", 1, 1)
	msg, stop, usage, err := p.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("x")}})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if msg.Text() != "hi" || stop != "stop" || usage.OutputTokens != 5 {
		t.Fatalf("relay must return model output: %q %q %+v", msg.Text(), stop, usage)
	}
}

// U5：RelayProvider Stream 解析 SSE DTO 帧转回 norma 事件。
func TestRelayProviderStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		write := func(ev executor.StreamEventDTO) {
			frame, _ := executor.EncodeModelFrame(ev)
			fmt.Fprintf(w, "data: %s\n\n", frame)
			f.Flush()
		}
		write(executor.StreamEventDTO{ProtocolVersion: executor.ModelProtocolVersion, CallID: "c1", Seq: 1, Type: executor.ModelEventTextDelta, Text: "hello"})
		write(executor.StreamEventDTO{ProtocolVersion: executor.ModelProtocolVersion, CallID: "c1", Seq: 2, Type: executor.ModelEventMessageDelta, StopReason: "stop", Usage: &executor.ModelUsageDTO{InputTokens: 10, OutputTokens: 5}})
	}))
	defer srv.Close()

	p := NewRelayProvider(srv.URL, "tok", 1, 1)
	var text string
	var usage llm.Usage
	for ev, err := range p.Stream(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("x")}}) {
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		if ev.Type == llm.SETextDelta {
			text += ev.Text
		}
		if ev.Usage.OutputTokens > 0 {
			usage = ev.Usage
		}
	}
	if text != "hello" || usage.OutputTokens != 5 {
		t.Fatalf("stream must yield text+usage: %q %+v", text, usage)
	}
}

// U5：中继拒绝（非 200）→ ErrRelayRejected，guest 不静默重试。
func TestRelayProviderRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	p := NewRelayProvider(srv.URL, "tok", 1, 1)
	if _, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("x")}}); err == nil {
		t.Fatal("relay rejection must surface error")
	}
}