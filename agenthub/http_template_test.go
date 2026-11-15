package agenthub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const goodTemplate = `{
  "method": "POST",
  "url": "{{base_url}}/run",
  "headers": {"Authorization": "Bearer {{credential}}"},
  "body": "{\"prompt\": {{message_json}}, \"sessionId\": \"{{session_key}}\"}",
  "reply_extract": "$.output.text",
  "done_extract": "$.status == 'completed'",
  "poll": {"url": "{{base_url}}/run/{{id}}", "id_extract": "$.id", "interval_ms": 10, "max_polls": 20}
}`

func TestValidateHTTPTemplate(t *testing.T) {
	if _, err := ValidateHTTPTemplate([]byte(goodTemplate)); err != nil {
		t.Fatalf("good template: %v", err)
	}
	cases := []struct {
		name string
		raw  string
	}{
		{"missing url", `{"reply_extract":"$.a"}`},
		{"missing reply", `{"url":"{{base_url}}/x"}`},
		{"bad var", `{"url":"{{base_url}}/x","reply_extract":"$.a","body":"{{env_secret}}"}`},
		{"id outside poll", `{"url":"{{base_url}}/{{id}}","reply_extract":"$.a"}`},
		{"bad method", `{"url":"x","reply_extract":"$.a","method":"BREW"}`},
		{"poll missing id_extract", `{"url":"x","reply_extract":"$.a","poll":{"url":"{{base_url}}/{{id}}"}}`},
	}
	for _, tc := range cases {
		if _, err := ValidateHTTPTemplate([]byte(tc.raw)); err == nil {
			t.Fatalf("%s must fail", tc.name)
		}
	}
}

func TestJSONPathGet(t *testing.T) {
	obj := map[string]any{"a": map[string]any{"list": []any{
		map[string]any{"text": "hello"},
	}, "n": float64(3)}}
	if v, ok := jsonPathGet(obj, "$.a.list[0].text"); !ok || v != "hello" {
		t.Fatalf("path get: %v %v", v, ok)
	}
	if _, ok := jsonPathGet(obj, "$.a.list[5].text"); ok {
		t.Fatal("out-of-range must fail")
	}
	if _, ok := jsonPathGet(obj, "$.nope"); ok {
		t.Fatal("missing key must fail")
	}
}

func TestHTTPTemplateSendTurnWithPoll(t *testing.T) {
	polls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		// Test() 探活不带 message（空 prompt）；SendTurn 必须带 "solve it"。
		if p, _ := body["prompt"].(string); p != "" && p != "solve it" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer key-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"id":"job-9","status":"running","output":{}}`))
	})
	mux.HandleFunc("GET /run/job-9", func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls < 2 {
			w.Write([]byte(`{"id":"job-9","status":"running","output":{}}`))
			return
		}
		w.Write([]byte(`{"id":"job-9","status":"completed","output":{"text":"done FLAG: flag{x}"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tpl, err := ValidateHTTPTemplate([]byte(goodTemplate))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(tpl)
	conn := Connection{BaseURL: srv.URL, CredentialPlain: "key-1", TemplateRaw: raw}
	ad := ForKind(KindHTTPTemplate)
	if err := ad.Test(context.Background(), conn); err != nil {
		t.Fatalf("test: %v", err)
	}
	out, err := ad.SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "solve it"}}, TurnMeta{SessionKey: "s-1"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if out.Reply != "done FLAG: flag{x}" || polls < 2 {
		t.Fatalf("reply=%q polls=%d", out.Reply, polls)
	}
}

func TestHTTPTemplateImmediateReply(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ask", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"answer":"direct reply"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	tpl := `{"method":"POST","url":"{{base_url}}/ask","body":"{{message_json}}","reply_extract":"$.answer"}`
	raw := []byte(tpl)
	conn := Connection{BaseURL: srv.URL, TemplateRaw: raw}
	ad := ForKind(KindHTTPTemplate)
	out, err := ad.SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "hi"}}, TurnMeta{})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if out.Reply != "direct reply" {
		t.Fatalf("reply=%q", out.Reply)
	}
}

func TestHTTPTemplateUnknownKindNowSupported(t *testing.T) {
	if !KnownKind(KindHTTPTemplate) || ForKind(KindHTTPTemplate) == nil {
		t.Fatal("http-template must be registered")
	}
	// 轮询超时路径：max_polls=1 且不满足 done → 返回空回复而不是卡死。
	mux := http.NewServeMux()
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"id":"j"}`)) })
	mux.HandleFunc("GET /run/j", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.Write([]byte(`{"status":"running"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	tpl := `{"url":"{{base_url}}/run","reply_extract":"$.text","done_extract":"$.status == 'done'","poll":{"url":"{{base_url}}/run/{{id}}","id_extract":"$.id","interval_ms":1,"max_polls":1}}`
	conn := Connection{BaseURL: srv.URL, TemplateRaw: []byte(tpl)}
	out, err := ForKind(KindHTTPTemplate).SendTurn(context.Background(), conn, []TurnInput{{Role: "user", Text: "x"}}, TurnMeta{})
	if err != nil {
		t.Fatalf("exhausted polls must not error: %v", err)
	}
	if out.Reply != "" {
		t.Fatalf("exhausted polls must give empty reply, got %q", out.Reply)
	}
}
