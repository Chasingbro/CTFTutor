package server

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSelfCheckRegistryLifecycle(t *testing.T) {
	now := time.Unix(1000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "scheduler", Label: "触发器调度", Kind: selfCheckInterval, Interval: 5 * time.Second})

	svc := r.Snapshot()[0]
	if svc.Status != selfCheckStarting {
		t.Fatalf("status=%s want starting", svc.Status)
	}

	now = now.Add(5 * time.Second)
	r.Beat("scheduler")
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckOK || svc.LastBeat == "" {
		t.Fatalf("after beat: %+v", svc)
	}

	now = now.Add(16 * time.Second)
	if svc = r.Snapshot()[0]; svc.Status != selfCheckStale {
		t.Fatalf("status=%s want stale", svc.Status)
	}

	r.Fail("scheduler", errors.New("tick failed"))
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckError || svc.LastError != "tick failed" {
		t.Fatalf("after fail: %+v", svc)
	}

	r.Beat("scheduler")
	if svc = r.Snapshot()[0]; svc.Status != selfCheckOK || svc.LastError != "" {
		t.Fatalf("beat must clear error: %+v", svc)
	}
}

func TestSelfCheckRegistryTerminalStates(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "mcp", Label: "MCP 发现", Kind: selfCheckOneShot})
	r.Complete("mcp", "3/3")
	if got := r.Snapshot()[0]; got.Status != selfCheckCompleted || got.Detail != "3/3" {
		t.Fatalf("complete: %+v", got)
	}
	r.Register(selfCheckSpec{Key: "archive", Label: "任务归档", Kind: selfCheckResident})
	r.Disable("archive", "recovery incomplete")
	if got := r.Snapshot()[0]; got.Status != selfCheckDisabled || got.Detail != "recovery incomplete" {
		t.Fatalf("disable: %+v", got)
	}
}

func TestSelfCheckRedactionAndDegrade(t *testing.T) {
	r := newSelfCheckRegistry()
	r.Register(selfCheckSpec{Key: "loop", Label: "循环", Kind: selfCheckInterval, Interval: time.Second})
	errText := "url=postgres://user:" + "test-url-secret" + "@host/db api_key=" + "test-key-value" + " Bearer test-bearer-value"
	r.Fail("loop", errors.New(errText))
	got := r.Snapshot()[0]
	if got.Status != selfCheckError || strings.Contains(got.LastError, "test-url-secret") || strings.Contains(got.LastError, "test-bearer-value") {
		t.Fatalf("error not redacted: %+v", got)
	}
	r.Beat("loop")
	r.Degrade("loop", "partial failure")
	if got = r.Snapshot()[0]; got.Status != selfCheckDegraded || got.Detail != "partial failure" {
		t.Fatalf("degrade: %+v", got)
	}
}
