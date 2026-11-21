package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecutorClientBaseURL(t *testing.T) {
	for _, raw := range []string{"http://example.com", "ftp://localhost", "https://u:p@example.com", "https://example.com?q=x", "https://example.com#x", "https://example.com/prefix", "https://example.com?", "https://example.com#"} {
		if _, err := NewClient(raw, "fixture-device-token"); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:1234", "http://[::1]:1234", "http://localhost:1234", "https://example.com"} {
		c, err := NewClient(raw, "fixture-device-token")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(c)
		if strings.Contains(string(b)+fmt.Sprintf("%+v", c), "fixture-device-token") {
			t.Fatal("device token exposed")
		}
	}
}

func TestExecutorClientPathsAndLimits(t *testing.T) {
	paths := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture-device-token" {
			t.Error("bad authentication/method")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["protocol_version"] != float64(RunProtocolVersion) {
			t.Error("missing version")
		}
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/api/agenthub/executor/runs/claim" {
			fmt.Fprint(w, strings.Repeat("x", MaxClientResponseBytes+1))
			return
		}
		fmt.Fprint(w, `{"protocol_version":1,"ok":true}`)
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "fixture-device-token")
	ctx := context.Background()
	if _, err := c.Claim(ctx); err == nil {
		t.Fatal("oversized response accepted")
	}
	c.Events(ctx, RunEventsRequest{ProtocolVersion: 1, SessionID: 12, Epoch: 1, Events: []RunEvent{{Seq: 1, Stream: StreamStdout, Text: "x"}}})
	c.Lease(ctx, RunLeaseRequest{ProtocolVersion: 1, SessionID: 12, Epoch: 1})
	c.Stop(ctx, RunStopRequest{ProtocolVersion: 1, SessionID: 12, Epoch: 1})
	c.Cleanup(ctx, RunCleanupRequest{ProtocolVersion: 1, SessionID: 12, Epoch: 1, Report: CleanupReport{Outcome: CleanupOutcomeClosed, EvidenceRef: "fixture"}})
	if strings.Join(paths, ",") != "/api/agenthub/executor/runs/claim,/api/agenthub/executor/runs/events,/api/agenthub/executor/runs/lease,/api/agenthub/executor/runs/stop,/api/agenthub/executor/runs/cleanup" {
		t.Fatal(paths)
	}
}

func TestExecutorClientRejectsRedirect(t *testing.T) {
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "fixture-device-token")
	if _, err := c.Claim(context.Background()); err == nil || reached {
		t.Fatal("redirect followed or accepted")
	}
}
