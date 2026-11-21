package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionMCPBoundEndpointAndTool(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/mcp" || r.Header.Get("X-CTF-Run-Epoch") != "2" || r.Header.Get("Authorization") != "Bearer short-run-token" {
			t.Error("unbound MCP request")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"fixture"}]}}`))
	}))
	defer srv.Close()
	c, err := NewSessionMCP(srv.URL, RunStartPayload{SessionID: 12, Epoch: 2, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "short-run-token"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Call(context.Background(), "tools/call", json.RawMessage(`{"name":"submit_flag","arguments":{"flag":"candidate"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Call(context.Background(), "fetch", json.RawMessage(`{}`)); err == nil {
		t.Fatal("arbitrary method accepted")
	}
	if calls != 1 {
		t.Fatal("unauthorized endpoint called")
	}
}
