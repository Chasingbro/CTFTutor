package main

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
)

// serveLoop 的 ack 语义（计划 2026-11-20 U3）：处理成功才 ack，失败不 ack 等平台重投。

type fakeServeClient struct {
	mu       sync.Mutex
	batches  [][]connector.Command
	polls    int
	acks     [][]int64
	cursors  []int64
	cancel   context.CancelFunc
	done     chan struct{}
	ackBlock bool
}

func (f *fakeServeClient) Heartbeat(context.Context) (*connector.HeartbeatResponse, error) {
	return &connector.HeartbeatResponse{ProtocolVersion: connector.ProtocolVersion}, nil
}

func (f *fakeServeClient) Control(ctx context.Context, afterID int64, wait time.Duration) (*connector.ControlResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursors = append(f.cursors, afterID)
	f.polls++
	if f.polls > len(f.batches) {
		// 没有更多命令：结束循环，避免测试悬挂。
		if f.cancel != nil {
			f.cancel()
		}
		close(f.done)
		<-ctx.Done()
		return &connector.ControlResponse{ProtocolVersion: connector.ProtocolVersion, TimedOut: true}, nil
	}
	return &connector.ControlResponse{
		ProtocolVersion: connector.ProtocolVersion,
		Commands:        f.batches[f.polls-1],
	}, nil
}

func (f *fakeServeClient) Ack(_ context.Context, ids []int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ackBlock {
		return errors.New("ack 失败")
	}
	f.acks = append(f.acks, append([]int64(nil), ids...))
	return nil
}

type fakeHandler struct {
	failOn int64
	seen   []int64
}

func (h *fakeHandler) Handle(_ context.Context, cmd connector.Command) error {
	h.seen = append(h.seen, cmd.ID)
	if cmd.ID == h.failOn {
		return errors.New("处理失败")
	}
	return nil
}

func runServeLoopForTest(t *testing.T, client *fakeServeClient, handler commandHandler) (string, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	client.cancel = cancel
	client.done = make(chan struct{})
	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveLoop(ctx, client, handler, time.Hour, time.Millisecond, time.Millisecond, &out)
	}()
	select {
	case err := <-errCh:
		cancel()
		return out.String(), err
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("serveLoop did not finish")
		return "", nil
	}
}

func TestServeLoopAcksHandledCommands(t *testing.T) {
	client := &fakeServeClient{batches: [][]connector.Command{{
		{ID: 11, Kind: connector.DiscoveryCommandKind},
		{ID: 12, Kind: "notice"},
	}}}
	handler := &fakeHandler{}
	if _, err := runServeLoopForTest(t, client, handler); err != nil {
		t.Fatalf("serveLoop: %v", err)
	}
	if len(handler.seen) != 2 {
		t.Fatalf("handled = %v", handler.seen)
	}
	if len(client.acks) != 1 || len(client.acks[0]) != 2 || client.acks[0][1] != 12 {
		t.Fatalf("acks = %v", client.acks)
	}
	// 游标推进到最后一条 ack 的命令。
	if len(client.cursors) < 2 || client.cursors[1] != 12 {
		t.Fatalf("cursor not advanced: %v", client.cursors)
	}
}

func TestServeLoopDoesNotAckFailedCommand(t *testing.T) {
	client := &fakeServeClient{batches: [][]connector.Command{{
		{ID: 21, Kind: connector.DiscoveryCommandKind},
		{ID: 22, Kind: connector.DiscoveryCommandKind},
	}}}
	handler := &fakeHandler{failOn: 21}
	out, err := runServeLoopForTest(t, client, handler)
	if err != nil {
		t.Fatalf("serveLoop: %v", err)
	}
	if len(client.acks) != 0 {
		t.Fatalf("failed command was acked: %v", client.acks)
	}
	// 失败后不再处理同批次后续命令，避免越过失败点推进游标。
	if len(handler.seen) != 1 || handler.seen[0] != 21 {
		t.Fatalf("handled = %v", handler.seen)
	}
	if !bytes.Contains([]byte(out), []byte("等待平台重投")) {
		t.Fatalf("failure not reported to the operator: %q", out)
	}
}

func TestServeLoopSurfacesAckFailure(t *testing.T) {
	client := &fakeServeClient{
		batches:  [][]connector.Command{{{ID: 31, Kind: "notice"}}},
		ackBlock: true,
	}
	if _, err := runServeLoopForTest(t, client, &fakeHandler{}); err == nil {
		t.Fatal("ack failure must stop the loop with an error")
	}
}
