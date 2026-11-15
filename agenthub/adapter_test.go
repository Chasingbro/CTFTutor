package agenthub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestConn(t *testing.T, kind, model string) (Connection, *int) {
	t.Helper()
	hits := 0
	mux := http.NewServeMux()
	switch kind {
	case KindOpenAIChat:
		mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
			hits++
			if r.Header.Get("Authorization") != "Bearer test-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
		})
		mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
			hits++
			var body struct {
				Model    string          `json:"model"`
				Messages []openaiMessage `json:"messages"`
				Stream   bool            `json:"stream"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.Stream {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.Model != model {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Write([]byte(`{"choices":[{"message":{"content":"hello reply","role":"assistant"},"finish_reason":"stop"}],"model":"` + model + `","usage":{"prompt_tokens":11,"completion_tokens":7}}`))
		})
	case KindAnthropic:
		mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
			hits++
			if r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") != anthropicVersion {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
				Messages  []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(body.Messages) == 1 && body.Messages[0].Content == "ping" {
				w.Write([]byte(`{"content":[{"type":"text","text":"pong"}],"model":"` + body.Model + `","usage":{"input_tokens":1,"output_tokens":1}}`))
				return
			}
			w.Write([]byte(`{"content":[{"type":"text","text":"part1 "},{"type":"text","text":"part2"}],"model":"` + body.Model + `","usage":{"input_tokens":9,"output_tokens":5}}`))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return Connection{ID: 1, Label: "t", AdapterKind: kind, BaseURL: srv.URL, Model: model, CredentialPlain: "test-key"}, &hits
}

func TestOpenAIChatTestAndSendTurn(t *testing.T) {
	conn, hits := newTestConn(t, KindOpenAIChat, "deepseek-chat")
	ad := ForKind(KindOpenAIChat)
	if ad.Kind() != KindOpenAIChat {
		t.Fatalf("kind mismatch: %s", ad.Kind())
	}
	if err := ad.Test(context.Background(), conn); err != nil {
		t.Fatalf("test: %v", err)
	}
	out, err := ad.SendTurn(context.Background(), conn, []TurnInput{
		{Role: "user", Text: "hi"},
		{Role: "assistant", Text: "hello"},
		{Role: "user", Text: "solve"},
	}, TurnMeta{})
	if err != nil {
		t.Fatalf("send turn: %v", err)
	}
	if out.Reply != "hello reply" || out.Model != "deepseek-chat" || out.UsageIn != 11 || out.UsageOut != 7 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if *hits != 2 {
		t.Fatalf("expected 2 upstream hits, got %d", *hits)
	}
}

func TestOpenAIChatRequiresModel(t *testing.T) {
	conn, _ := newTestConn(t, KindOpenAIChat, "deepseek-chat")
	conn.Model = ""
	ad := ForKind(KindOpenAIChat)
	if _, err := ad.SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "x"}}, TurnMeta{}); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("expected model-required error, got %v", err)
	}
}

func TestAnthropicTestAndSendTurn(t *testing.T) {
	conn, hits := newTestConn(t, KindAnthropic, "claude-test")
	ad := ForKind(KindAnthropic)
	if err := ad.Test(context.Background(), conn); err != nil {
		t.Fatalf("test: %v", err)
	}
	out, err := ad.SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "go"}}, TurnMeta{})
	if err != nil {
		t.Fatalf("send turn: %v", err)
	}
	if out.Reply != "part1 part2" || out.UsageIn != 9 || out.UsageOut != 5 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if *hits != 2 {
		t.Fatalf("expected 2 upstream hits, got %d", *hits)
	}
}

func TestAPIError5xxMarkedRetryable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"upstream"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	conn := Connection{BaseURL: srv.URL, Model: "m", CredentialPlain: "k"}
	ad := ForKind(KindOpenAIChat)
	_, err := ad.SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "x"}}, TurnMeta{})
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("expected APIError, got %v", err)
	}
	if ae.HTTPStatus() != 502 || !ae.IsRetryable() || ae.ErrCode() != "http_502" {
		t.Fatalf("unexpected APIError: %+v", ae)
	}
}

func TestUnknownKind(t *testing.T) {
	if ForKind("nope") != nil || KnownKind("nope") {
		t.Fatal("unknown kind must be rejected")
	}
	if !KnownKind(KindOpenAIChat) || !KnownKind(KindAnthropic) {
		t.Fatal("known kinds must pass")
	}
}
