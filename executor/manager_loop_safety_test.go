package executor

import (
	"context"
	"errors"
	"testing"
)

func TestManagerCanceledBeforePrepareDoesNotSpawn(t *testing.T) {
	b := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: b})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := m.Prepare(ctx, testRequest(nil))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	prepare, start, _, _ := b.calls()
	if prepare != 0 || start != 0 {
		t.Fatalf("canceled request spawned: prepare=%d start=%d", prepare, start)
	}
}

func TestManagerCanceledBeforeStartDoesNotSpawn(t *testing.T) {
	b := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: b})
	req := testRequest(nil)
	if _, err := m.Prepare(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Start(ctx, req.RunID); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	_, start, _, _ := b.calls()
	if start != 0 {
		t.Fatalf("canceled start spawned %d times", start)
	}
}

func TestManagerStopFailureFusesUntilCleanup(t *testing.T) {
	b := &fakeBackend{stopErr: errors.New("stop unavailable")}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: b})
	req := testRequest(nil)
	if _, err := m.Prepare(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), req.RunID); err != nil {
		t.Fatal(err)
	}
	view, err := m.Stop(context.Background(), req.RunID)
	if err == nil || view.State != StateCleanupFailed {
		t.Fatalf("stop failure must fuse: state=%s err=%v", view.State, err)
	}
	other := testRequest(func(r *Request) { r.RunID = "run-2"; r.Workspace = "run-2" })
	if _, err := m.Prepare(context.Background(), other); !errors.Is(err, ErrBackendBlocked) {
		t.Fatalf("backend did not fuse: %v", err)
	}
	if _, err := m.Destroy(context.Background(), req.RunID); err != nil {
		t.Fatal(err)
	}
}

func TestManagerDestroyStillCleansAfterStopFailure(t *testing.T) {
	b := &fakeBackend{stopErr: errors.New("stop unavailable"), destroyErr: errors.New("destroy unavailable")}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: b})
	req := testRequest(nil)
	if _, err := m.Prepare(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	view, err := m.Destroy(context.Background(), req.RunID)
	if err == nil || view.State != StateCleanupFailed {
		t.Fatalf("must remain fused: state=%s err=%v", view.State, err)
	}
	_, _, stop, destroy := b.calls()
	if stop != 1 || destroy != 1 {
		t.Fatalf("cleanup not attempted: stop=%d destroy=%d", stop, destroy)
	}
}
