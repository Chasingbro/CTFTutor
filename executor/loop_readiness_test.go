package executor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type readinessClient struct {
	serveFakeClient
	requests chan RunLeaseRequest
}

func (c *readinessClient) Lease(_ context.Context, r RunLeaseRequest) (RunLeaseResponse, error) {
	c.requests <- r
	return RunLeaseResponse{ProtocolVersion: RunProtocolVersion, Valid: true}, nil
}

type readinessRun func(context.Context, RunStartPayload, func(string, string) error, func() error) (RunResult, error)

func setReadinessRun(o *LoopOptions, run readinessRun) {
	o.RunReady = run
}

func readinessOptions(t *testing.T, c *readinessClient) LoopOptions {
	t.Helper()
	return LoopOptions{Client: c, PolicyDigest: servePayload("1-1", 1).PolicyDigest,
		LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), LeaseInterval: 2 * time.Millisecond,
		Clean: func(context.Context, RunStartPayload) (string, error) { return "fixture-absent", nil },
	}
}

func nextReadinessLease(t *testing.T, c *readinessClient, session int64, ref string) {
	t.Helper()
	select {
	case r := <-c.requests:
		if r.ProtocolVersion != RunProtocolVersion || r.SessionID != session || r.Epoch != 1 || r.InstanceRef != ref {
			t.Errorf("unexpected lease: session=%d epoch=%d ref=%q; want session=%d ref=%q", r.SessionID, r.Epoch, r.InstanceRef, session, ref)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lease not renewed")
	}
}

// A heartbeat can snapshot preparation just before ready; no other run reference is allowed.
func waitReadinessReference(t *testing.T, c *readinessClient, session int64, ref string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case r := <-c.requests:
			if r.SessionID != session || r.Epoch != 1 || r.ProtocolVersion != RunProtocolVersion || (r.InstanceRef != "" && r.InstanceRef != ref) {
				t.Fatal("readiness lease identity mismatch")
			}
			if r.InstanceRef == ref {
				return
			}
		case <-timer.C:
			t.Fatal("ready reference not published")
		}
	}
}

func startReadinessRun(t *testing.T, l *Loop, ctx context.Context, p RunStartPayload) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- l.RunOne(ctx, p) }()
	return done
}

func finishReadinessRun(t *testing.T, done <-chan error, want error) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("run error=%v; want %v", err, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not finish")
	}
}

func TestLoopReadinessPreparationAndReady(t *testing.T) {
	c := &readinessClient{requests: make(chan RunLeaseRequest, 128)}
	o := readinessOptions(t, c)
	readyCh := make(chan func() error, 1)
	release := make(chan struct{})
	setReadinessRun(&o, func(ctx context.Context, _ RunStartPayload, _ func(string, string) error, ready func() error) (RunResult, error) {
		readyCh <- ready
		select {
		case <-release:
		case <-ctx.Done():
		}
		return RunResult{}, nil
	})
	l, err := NewLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := servePayload("1-1", 1)
	p.Backend = BackendLinuxVM
	p.Disk = "fixture-disk"
	done := startReadinessRun(t, l, ctx, p)
	ready := <-readyCh
	for i := 0; i < 4; i++ {
		nextReadinessLease(t, c, 1, "")
	}
	if err := ready(); err != nil {
		t.Fatal(err)
	}
	waitReadinessReference(t, c, 1, "1-1")
	for i := 0; i < 2; i++ {
		nextReadinessLease(t, c, 1, "1-1")
	}
	if err := ready(); err == nil {
		t.Error("duplicate readiness accepted")
	}
	close(release)
	finishReadinessRun(t, done, nil)
	if err := ready(); err == nil {
		t.Error("finished readiness accepted")
	}
}

func TestLoopReadinessCanceledCallbackCannotAffectNextRun(t *testing.T) {
	c := &readinessClient{requests: make(chan RunLeaseRequest, 128)}
	o := readinessOptions(t, c)
	readyCh := make(chan func() error, 1)
	setReadinessRun(&o, func(ctx context.Context, _ RunStartPayload, _ func(string, string) error, ready func() error) (RunResult, error) {
		readyCh <- ready
		<-ctx.Done()
		return RunResult{}, ctx.Err()
	})
	l, err := NewLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	p := servePayload("1-1", 1)
	p.Backend = BackendLinuxVM
	p.Disk = "fixture-disk"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := startReadinessRun(t, l, ctx, p)
	stale := <-readyCh
	for i := 0; i < 4; i++ {
		nextReadinessLease(t, c, 1, "")
	}
	cancel()
	if err := stale(); err == nil {
		t.Error("canceled readiness accepted")
	}
	finishReadinessRun(t, done, context.Canceled)
	for len(c.requests) > 0 {
		nextReadinessLease(t, c, 1, "")
	}
	p = servePayload("2-1", 2)
	p.Backend = BackendLinuxVM
	p.Disk = "fixture-disk"
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	done = startReadinessRun(t, l, ctx2, p)
	ready := <-readyCh
	if err := stale(); err == nil {
		t.Error("stale readiness accepted during next run")
	}
	for i := 0; i < 4; i++ {
		nextReadinessLease(t, c, 2, "")
	}
	if err := ready(); err != nil {
		t.Fatal(err)
	}
	waitReadinessReference(t, c, 2, "2-1")
	cancel2()
	finishReadinessRun(t, done, context.Canceled)
}

func TestLoopReadinessLegacyContainer(t *testing.T) {
	c := &readinessClient{requests: make(chan RunLeaseRequest, 128)}
	o := readinessOptions(t, c)
	release := make(chan struct{})
	o.Run = func(ctx context.Context, _ RunStartPayload, _ func(string, string) error) (RunResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return RunResult{}, nil
	}
	l, err := NewLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := startReadinessRun(t, l, ctx, servePayload("1-1", 1))
	nextReadinessLease(t, c, 1, "")
	nextReadinessLease(t, c, 1, "1-1")
	close(release)
	finishReadinessRun(t, done, nil)
}

func TestLoopReadinessCallbackSelection(t *testing.T) {
	c := &readinessClient{requests: make(chan RunLeaseRequest, 128)}
	o := readinessOptions(t, c)
	if _, err := NewLoop(o); err == nil {
		t.Fatal("missing runtime accepted")
	}
	setReadinessRun(&o, func(context.Context, RunStartPayload, func(string, string) error, func() error) (RunResult, error) {
		return RunResult{}, nil
	})
	o.Run = func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
		return RunResult{}, nil
	}
	if _, err := NewLoop(o); err == nil {
		t.Error("ambiguous runtime callbacks accepted")
	}
	o = readinessOptions(t, c)
	o.Run = func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error) {
		t.Error("legacy VM runtime called")
		return RunResult{}, nil
	}
	l, err := NewLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	p := servePayload("1-1", 1)
	p.Backend = BackendLinuxVM
	p.Disk = "fixture-disk"
	if err := l.RunOne(context.Background(), p); err == nil {
		t.Error("legacy VM runtime accepted")
	}
	if len(c.requests) != 0 {
		t.Error("legacy VM rejection reached lease client")
	}
}
