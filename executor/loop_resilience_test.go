package executor

import (
	"context"
	"errors"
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
