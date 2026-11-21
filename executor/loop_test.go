package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoopRejectsPolicyAndPersistsReplay(t *testing.T) {
	p := RunStartPayload{ProtocolVersion: 1, RunID: "12-1", SessionID: 12, Epoch: 1, ConnectionID: 1, ConnectorID: 1, Backend: "container", RuntimeKind: "claude", Image: "worker", Network: "internal", Workspace: "run-12-1", PolicyDigest: "sha256:" + strings.Repeat("1", 64), Resources: RunResources{VCPUs: 1, MemoryBytes: 1, DiskBytes: 1, ArtifactBytes: 1}, Deadline: time.Now().Add(time.Minute), TimeoutMS: 60000, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "fixture"}}
	var sequence []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		action := strings.TrimPrefix(r.URL.Path, "/api/agenthub/executor/runs/")
		sequence = append(sequence, action)
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "lease":
			json.NewEncoder(w).Encode(RunLeaseResponse{ProtocolVersion: 1, Valid: true})
		case "events":
			json.NewEncoder(w).Encode(RunEventsResponse{ProtocolVersion: 1, Accepted: 1, LastSeq: 1})
		case "stop":
			json.NewEncoder(w).Encode(RunStopResponse{ProtocolVersion: 1, OK: true})
		case "cleanup":
			json.NewEncoder(w).Encode(RunCleanupResponse{ProtocolVersion: 1, OK: true})
		}
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "fixture-device")
	calls := 0
	run := func(ctx context.Context, p RunStartPayload, emit func(string, string) error) (RunResult, error) {
		calls++
		if err := emit("stdout", "fixture"); err != nil {
			return RunResult{}, err
		}
		return RunResult{ExitCode: 0}, nil
	}
	clean := func(context.Context, RunStartPayload) (string, error) { return "fixture-cleaned", nil }
	opts := LoopOptions{Client: c, PolicyDigest: p.PolicyDigest, LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), Run: run, Clean: clean, LeaseInterval: time.Second}
	loop, err := NewLoop(opts)
	if err != nil {
		t.Fatal(err)
	}
	bad := p
	bad.PolicyDigest = "sha256:" + strings.Repeat("2", 64)
	if loop.RunOne(context.Background(), bad) == nil || calls != 0 {
		t.Fatal("wrong policy ran")
	}
	if err := loop.RunOne(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	loop, err = NewLoop(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.RunOne(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("replayed %d", calls)
	}
	if strings.Join(sequence, ",") != "lease,events,stop,cleanup" {
		t.Fatal(sequence)
	}
}

func TestLoopCleanupFailurePreventsReplay(t *testing.T) {
	p := RunStartPayload{ProtocolVersion: 1, RunID: "12-1", SessionID: 12, Epoch: 1, ConnectionID: 1, ConnectorID: 1, Backend: "container", RuntimeKind: "claude", Image: "worker", Network: "internal", Workspace: "run-12-1", PolicyDigest: "sha256:" + strings.Repeat("1", 64), Resources: RunResources{VCPUs: 1, MemoryBytes: 1, DiskBytes: 1, ArtifactBytes: 1}, Deadline: time.Now().Add(time.Minute), TimeoutMS: 60000, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "fixture"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(RunLeaseResponse{ProtocolVersion: 1, Valid: true})
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "fixture-device")
	calls := 0
	loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: p.PolicyDigest, LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), Run: func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
		calls++
		return RunResult{}, nil
	}, Clean: func(context.Context, RunStartPayload) (string, error) { return "", fmt.Errorf("cleanup blocked") }})
	if err != nil {
		t.Fatal(err)
	}
	if loop.RunOne(context.Background(), p) == nil {
		t.Fatal("cleanup failure ignored")
	}
	if loop.RunOne(context.Background(), p) == nil || calls != 1 {
		t.Fatal("unclean run replayed")
	}
}

func TestLoopCanceledBeforeRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l := &Loop{}
	if l.RunOne(ctx, RunStartPayload{}) != context.Canceled {
		t.Fatal("canceled not rejected")
	}
}
