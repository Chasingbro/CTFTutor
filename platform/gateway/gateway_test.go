package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

type fakeRec struct{ runs []RunRecord }

func (f *fakeRec) RecordRun(_ context.Context, r RunRecord) { f.runs = append(f.runs, r) }

func TestRecordsRunsAndOpensCircuit(t *testing.T) {
	rec := &fakeRec{}
	now := time.Now()
	g := New(rec, func() time.Time { return now })
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_ = g.Do(ctx, 1, "op", func() error {
			return &ctf2.APIError{HTTPStatus: 503, Code: "upstream", Retryable: true}
		})
	}
	if len(rec.runs) != 3 {
		t.Fatalf("runs=%d", len(rec.runs))
	}
	if rec.runs[0].ErrorCode != "upstream" || rec.runs[0].HTTPStatus != 503 {
		t.Fatalf("run record wrong: %+v", rec.runs[0])
	}
	err := g.Do(ctx, 1, "op", func() error {
		t.Fatal("circuit open must not call fn")
		return nil
	})
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("want ErrCircuitOpen, got %v", err)
	}
	if len(rec.runs) != 3 {
		t.Fatalf("circuit-open must not record a run, got %d", len(rec.runs))
	}
	// 60 秒后半开，允许一次
	now = now.Add(61 * time.Second)
	called := false
	_ = g.Do(ctx, 1, "op", func() error { called = true; return nil })
	if !called {
		t.Fatal("half-open should allow one call")
	}
	// 其他账号不受影响
	called = false
	_ = g.Do(ctx, 2, "op", func() error { called = true; return nil })
	if !called {
		t.Fatal("other account must not be circuit-broken")
	}
}

func TestSuccessResetsFailureStreak(t *testing.T) {
	rec := &fakeRec{}
	now := time.Now()
	g := New(rec, func() time.Time { return now })
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_ = g.Do(ctx, 1, "op", func() error { return &ctf2.APIError{HTTPStatus: 500} })
	}
	_ = g.Do(ctx, 1, "op", func() error { return nil })
	// 再失败一次不应触发熔断（前摇已清零）
	err := g.Do(ctx, 1, "op", func() error { return &ctf2.APIError{HTTPStatus: 500} })
	if errors.Is(err, ErrCircuitOpen) {
		t.Fatal("success must reset the failure streak")
	}
}

// statusErrStub 实现 StatusError，模拟非 ctf2 平台（如 agenthub）的 5xx。
type statusErrStub struct{ status int }

func (e *statusErrStub) Error() string     { return "stub" }
func (e *statusErrStub) HTTPStatus() int   { return e.status }
func (e *statusErrStub) ErrCode() string   { return "stub_err" }
func (e *statusErrStub) IsRetryable() bool { return e.status >= 500 }
func (e *statusErrStub) RetryAfterMs() int { return 0 }

func TestStatusErrorCountsWithCircuit(t *testing.T) {
	rec := &fakeRec{}
	now := time.Now()
	g := New(rec, func() time.Time { return now })
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_ = g.Do(ctx, 7, "op", func() error { return &statusErrStub{status: 502} })
	}
	r := rec.runs[len(rec.runs)-1]
	if r.HTTPStatus != 502 || r.ErrorCode != "stub_err" || !r.Retryable {
		t.Fatalf("StatusError not recorded: %+v", r)
	}
	err := g.Do(ctx, 7, "op", func() error {
		t.Fatal("StatusError streak must open the circuit")
		return nil
	})
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("want ErrCircuitOpen, got %v", err)
	}
	// 4xx 不计入熔断
	for i := 0; i < 5; i++ {
		_ = g.Do(ctx, 8, "op", func() error { return &statusErrStub{status: 401} })
	}
	if errors.Is(g.Do(ctx, 8, "op", func() error { return nil }), ErrCircuitOpen) {
		t.Fatal("4xx must not open the circuit")
	}
}
