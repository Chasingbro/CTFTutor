package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type serveFakeClient struct {
	runs   []RunStartPayload
	calls  atomic.Int64
	leases atomic.Int64
}

func (c *serveFakeClient) Claim(ctx context.Context) (RunClaimResponse, error) {
	i := int(c.calls.Add(1)) - 1
	if i < len(c.runs) {
		return RunClaimResponse{ProtocolVersion: RunProtocolVersion, Run: &c.runs[i]}, nil
	}
	select {
	case <-ctx.Done():
	case <-time.After(50 * time.Millisecond):
	}
	return RunClaimResponse{ProtocolVersion: RunProtocolVersion}, nil
}
func (c *serveFakeClient) Events(context.Context, RunEventsRequest) (RunEventsResponse, error) {
	return RunEventsResponse{ProtocolVersion: RunProtocolVersion}, nil
}
func (c *serveFakeClient) Lease(context.Context, RunLeaseRequest) (RunLeaseResponse, error) {
	c.leases.Add(1)
	return RunLeaseResponse{ProtocolVersion: RunProtocolVersion, Valid: true}, nil
}
func (c *serveFakeClient) Stop(context.Context, RunStopRequest) (RunStopResponse, error) {
	return RunStopResponse{ProtocolVersion: RunProtocolVersion, OK: true}, nil
}
func (c *serveFakeClient) Cleanup(context.Context, RunCleanupRequest) (RunCleanupResponse, error) {
	return RunCleanupResponse{ProtocolVersion: RunProtocolVersion, OK: true}, nil
}

func servePayload(id string, session int64) RunStartPayload {
	return RunStartPayload{ProtocolVersion: RunProtocolVersion, RunID: id, SessionID: session, Epoch: 1,
		ConnectionID: 1, ConnectorID: 1, Backend: BackendContainer, RuntimeKind: "claude", Image: "worker",
		Network: "internal", Workspace: "run-" + id, PolicyDigest: "sha256:" + strings.Repeat("3", 64),
		Resources: RunResources{VCPUs: 1, MemoryBytes: 1 << 20, DiskBytes: 1 << 20, ArtifactBytes: 1 << 16},
		Deadline:  time.Now().Add(time.Minute), TimeoutMS: 30000, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "fixture"}}
}

func TestLoopServeFencesUnconfirmedCleanup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence string
		err      error
	}{
		{name: "cleanup_error", evidence: "partial", err: errors.New("synthetic-sensitive-detail")},
		{name: "empty_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &serveFakeClient{runs: []RunStartPayload{servePayload("1-1", 1), servePayload("2-1", 2)}}
			var handled int
			path := filepath.Join(t.TempDir(), "ledger.json")
			loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: c.runs[0].PolicyDigest, LedgerPath: path,
				Run: func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
					handled++
					return RunResult{}, nil
				},
				Clean: func(context.Context, RunStartPayload) (string, error) { return tc.evidence, tc.err },
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			err = loop.Serve(ctx)
			if c.calls.Load() != 1 || handled != 1 {
				t.Fatalf("cleanup uncertainty allowed another run: claims=%d runs=%d", c.calls.Load(), handled)
			}
			if !errors.Is(err, ErrCleanupFenced) {
				t.Fatalf("want cleanup fence, got %v", err)
			}
			if strings.Contains(err.Error(), "synthetic-sensitive-detail") {
				t.Fatal("cleanup detail leaked")
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var records map[string]loopRecord
			if err := json.Unmarshal(b, &records); err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || records["1:1"].Closed {
				t.Fatal("unconfirmed cleanup marked closed")
			}
		})
	}
}

func TestLoopReopenedLedgerFencesBeforeClientSideEffects(t *testing.T) {
	for _, mode := range []string{"serve", "run_one"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.json")
			// A closed legacy entry must not hide an unresolved entry from another session.
			ledger := `{"1:1":{"run_id":"1-1","session_id":1,"epoch":1,"closed":false},"2:1":{"run_id":"2-1","session_id":2,"epoch":1,"closed":true}}`
			if err := os.WriteFile(path, []byte(ledger), 0600); err != nil {
				t.Fatal(err)
			}
			c := &serveFakeClient{runs: []RunStartPayload{servePayload("3-1", 3)}}
			handled := 0
			loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: c.runs[0].PolicyDigest, LedgerPath: path,
				Run: func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
					handled++
					return RunResult{}, nil
				},
				Clean: func(context.Context, RunStartPayload) (string, error) { return "absent", nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			if mode == "serve" {
				err = loop.Serve(ctx)
			} else {
				err = loop.RunOne(ctx, c.runs[0])
			}
			if c.calls.Load() != 0 || c.leases.Load() != 0 || handled != 0 {
				t.Fatalf("unresolved ledger reached client/runtime: claims=%d leases=%d runs=%d", c.calls.Load(), c.leases.Load(), handled)
			}
			if !errors.Is(err, ErrCleanupFenced) {
				t.Fatalf("want cleanup fence, got %v", err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != ledger {
				t.Fatal("unresolved ledger was modified")
			}
		})
	}
}

func TestLoopClosedLegacyLedgerStillServes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(path, []byte(`{"1:1":{"run_id":"1-1","session_id":1,"epoch":1,"closed":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := &serveFakeClient{runs: []RunStartPayload{servePayload("1-1", 1), servePayload("2-1", 2)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handled := 0
	loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: c.runs[0].PolicyDigest, LedgerPath: path,
		Run: func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
			handled++
			return RunResult{}, nil
		},
		Clean: func(context.Context, RunStartPayload) (string, error) { cancel(); return "absent", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.Serve(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled after fresh run, got %v", err)
	}
	if c.calls.Load() != 2 || c.leases.Load() != 1 || handled != 1 {
		t.Fatalf("closed replay blocked service or ran again: claims=%d leases=%d runs=%d", c.calls.Load(), c.leases.Load(), handled)
	}
}

type finishFakeClient struct {
	serveFakeClient
	stopErr    error
	cleanupErr error
	onCleanup  func()
	stops      int
	cleanups   int
}

func (c *finishFakeClient) Stop(context.Context, RunStopRequest) (RunStopResponse, error) {
	c.stops++
	return RunStopResponse{ProtocolVersion: RunProtocolVersion, OK: c.stopErr == nil}, c.stopErr
}

func (c *finishFakeClient) Cleanup(context.Context, RunCleanupRequest) (RunCleanupResponse, error) {
	c.cleanups++
	if c.onCleanup != nil {
		c.onCleanup()
	}
	return RunCleanupResponse{ProtocolVersion: RunProtocolVersion, OK: c.cleanupErr == nil}, c.cleanupErr
}

func TestLoopFinalSaveFailureFences(t *testing.T) {
	testLoopFinishFailureFences(t, "final_save")
}

func TestLoopReportFailureFences(t *testing.T) {
	for _, stage := range []string{"stop", "cleanup"} {
		t.Run(stage, func(t *testing.T) { testLoopFinishFailureFences(t, stage) })
	}
}

func testLoopFinishFailureFences(t *testing.T, stage string) {
	t.Helper()
	for _, entry := range []string{"serve", "run_one"} {
		t.Run(entry, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.json")
			c := &finishFakeClient{serveFakeClient: serveFakeClient{runs: []RunStartPayload{servePayload("1-1", 1), servePayload("2-1", 2)}}}
			c.runs[0].MCP.Token = "synthetic-payload-secret"
			reportErr := errors.New("synthetic report failure")
			switch stage {
			case "stop":
				c.stopErr = reportErr
			case "cleanup":
				c.cleanupErr = reportErr
			case "final_save":
				c.onCleanup = func() {
					// Keep the unresolved ledger and force the final atomic rename to hit a directory.
					if err := os.Rename(path, path+".unresolved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			runs, cleans, ordinaryErrors := 0, 0, 0
			loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: c.runs[0].PolicyDigest, LedgerPath: path,
				LeaseInterval: time.Hour,
				Run: func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
					runs++
					return RunResult{}, nil
				},
				Clean: func(context.Context, RunStartPayload) (string, error) {
					cleans++
					return "absent", nil
				},
				OnRunError: func(error) { ordinaryErrors++ },
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if entry == "serve" {
				err = loop.Serve(ctx)
			} else {
				err = loop.RunOne(ctx, c.runs[0])
			}
			if stage == "final_save" {
				var renameErr *os.LinkError
				if !errors.As(err, &renameErr) || renameErr.Op != "rename" {
					t.Errorf("want actual rename failure in error chain, got %v", err)
				}
				if !errors.Is(err, ErrCleanupFenced) {
					t.Errorf("want cleanup fence on final save failure, got %v", err)
				}
				if ordinaryErrors != 0 {
					t.Errorf("final save failure treated as ordinary run error: %d", ordinaryErrors)
				}
			} else if entry == "serve" {
				if !errors.Is(err, ErrCleanupFenced) {
					t.Errorf("want cleanup fence after report failure, got %v", err)
				}
			} else if !errors.Is(err, reportErr) {
				t.Errorf("want report failure, got %v", err)
			}
			if err != nil && strings.Contains(err.Error(), c.runs[0].MCP.Token) {
				t.Error("payload token leaked")
			}
			if len(loop.records) != 1 || loop.records["1:1"].Closed {
				t.Error("failed finish left memory closed or started another run")
			}
			ledgerPath := path
			if stage == "final_save" {
				ledgerPath += ".unresolved"
			}
			b, err := os.ReadFile(ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			var records map[string]loopRecord
			if err := json.Unmarshal(b, &records); err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || records["1:1"].Closed {
				t.Error("failed finish changed persisted unresolved record")
			}
			claims := int64(0)
			if entry == "serve" {
				claims = 1
			}
			wantCleanups := 1
			if stage == "stop" {
				wantCleanups = 0
			}
			assertSideEffects := func() {
				t.Helper()
				if c.calls.Load() != claims || c.leases.Load() != 1 || runs != 1 || cleans != 1 || c.stops != 1 || c.cleanups != wantCleanups {
					t.Errorf("finish failure reached client/runtime again: claims=%d leases=%d runs=%d cleans=%d stops=%d cleanups=%d", c.calls.Load(), c.leases.Load(), runs, cleans, c.stops, c.cleanups)
				}
			}
			assertSideEffects()
			for _, retry := range []string{"serve", "run_one"} {
				if retry == "serve" {
					err = loop.Serve(ctx)
				} else {
					err = loop.RunOne(ctx, c.runs[1])
				}
				if !errors.Is(err, ErrCleanupFenced) {
					t.Errorf("same Loop %s retry not fenced: %v", retry, err)
				}
				assertSideEffects()
			}
		})
	}
}

func TestLoopContinuesAfterRunError(t *testing.T) {
	c := &serveFakeClient{runs: []RunStartPayload{servePayload("1-1", 1), servePayload("2-1", 2)}}
	var handled atomic.Int64
	loop, err := NewLoop(LoopOptions{Client: c, PolicyDigest: "sha256:" + strings.Repeat("3", 64),
		LedgerPath: filepath.Join(t.TempDir(), "ledger.json"),
		Run: func(_ context.Context, p RunStartPayload, _ func(string, string) error) (RunResult, error) {
			handled.Add(1)
			if p.SessionID == 1 {
				return RunResult{}, errors.New("first run exploded")
			}
			return RunResult{ExitCode: 0}, nil
		},
		Clean:      func(context.Context, RunStartPayload) (string, error) { return "container=absent network=absent", nil },
		OnRunError: func(error) {}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = loop.Serve(ctx)
	if handled.Load() != 2 {
		t.Fatalf("executor stopped after run error, handled=%d", handled.Load())
	}
}
