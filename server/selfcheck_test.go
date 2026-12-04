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
	urlUserinfo := "test-url-secret"
	keyValue := "test-key-value"
	bearerValue := "test-bearer-value"
	skToken := "sk-" + strings.Repeat("a", 12)
	sentinels := []struct {
		name  string
		value string
	}{
		{"url userinfo", urlUserinfo},
		{"key/value", keyValue},
		{"bearer", bearerValue},
		{"sk token", skToken},
	}
	errText := "url=postgres://user:" + urlUserinfo + "@host/db api_key=" + keyValue +
		" Bearer " + bearerValue + " " + skToken
	r.Fail("loop", errors.New(errText))
	got := r.Snapshot()[0]
	if got.Status != selfCheckError {
		t.Fatalf("status=%s want error", got.Status)
	}
	for _, s := range sentinels {
		if strings.Contains(got.LastError, s.value) {
			t.Fatalf("%s sentinel survived redaction in last_error", s.name)
		}
	}
	r.Beat("loop")
	r.Degrade("loop", "partial failure")
	if got = r.Snapshot()[0]; got.Status != selfCheckDegraded || got.Detail != "partial failure" {
		t.Fatalf("degrade: %+v", got)
	}

	r.Register(selfCheckSpec{Key: "mcp", Label: "MCP 发现", Kind: selfCheckOneShot})
	r.Complete("mcp", "api_key="+keyValue)
	r.Register(selfCheckSpec{Key: "archive", Label: "任务归档", Kind: selfCheckResident})
	r.Disable("archive", skToken)
	for _, svc := range r.Snapshot() {
		for _, s := range sentinels {
			if strings.Contains(svc.Detail, s.value) {
				t.Fatalf("%s sentinel survived redaction in detail of %s", s.name, svc.Key)
			}
		}
	}
}

func TestSelfCheckTaskArchiveWorkerDisablesWithoutDatabase(t *testing.T) {
	s := &Server{selfCheck: newSelfCheckRegistry()}
	s.startTaskArchiveWorker()

	var got *selfCheckService
	for _, svc := range s.selfCheck.Snapshot() {
		if svc.Key == "task_archive" {
			svc := svc
			got = &svc
		}
	}
	if got == nil {
		t.Fatal("task_archive 未注册")
	}
	if got.Status != selfCheckDisabled || got.Detail != "数据库未连接" {
		t.Fatalf("task_archive: status=%s detail=%q", got.Status, got.Detail)
	}
}

func TestSelfCheckBackgroundLoopsRegister(t *testing.T) {
	s, _ := newCTFTestServer(t)
	deadline := time.Now().Add(2 * time.Second)
	want := map[string]bool{
		"scheduler": false, "evaluation": false, "review_reminder": false,
		"vpn_lifecycle": false, "task_archive": false, "mcp_discovery": false,
	}
	for time.Now().Before(deadline) {
		for _, svc := range s.selfCheck.Snapshot() {
			if _, ok := want[svc.Key]; ok {
				want[svc.Key] = true
			}
		}
		all := true
		for _, ok := range want {
			all = all && ok
		}
		if all {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("missing background services: %+v", want)
}

// selfCheckHistorySecret 只用于断言历史失败字段同样走脱敏，不依赖 API 测试的共享常量。
const selfCheckHistorySecret = "selfcheck-history-passphrase"

func TestSelfCheckFailureHistorySurvivesBeat(t *testing.T) {
	now := time.Unix(2000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "evaluation", Label: "评测循环", Kind: selfCheckInterval, Interval: 5 * time.Second})

	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed api_key="+selfCheckHistorySecret))
	svc := r.Snapshot()[0]
	if svc.Status != selfCheckError {
		t.Fatalf("status=%s want error", svc.Status)
	}
	if svc.FailureCount != 1 || svc.LastFailureAt == "" {
		t.Fatalf("first failure history: %+v", svc)
	}
	if svc.LastFailure == "" || strings.Contains(svc.LastFailure, selfCheckHistorySecret) {
		t.Fatalf("last_failure 未记录或未脱敏: %q", svc.LastFailure)
	}

	now = now.Add(5 * time.Second)
	r.Fail("evaluation", errors.New("tick failed again"))
	if svc = r.Snapshot()[0]; svc.FailureCount != 2 || svc.LastFailure != "tick failed again" {
		t.Fatalf("second failure history: %+v", svc)
	}

	now = now.Add(5 * time.Second)
	r.Beat("evaluation")
	svc = r.Snapshot()[0]
	if svc.Status != selfCheckOK || svc.LastError != "" {
		t.Fatalf("beat must clear active error: %+v", svc)
	}
	if svc.FailureCount != 2 || svc.LastFailure != "tick failed again" || svc.LastFailureAt == "" {
		t.Fatalf("beat must keep failure history: %+v", svc)
	}
}

func TestSelfCheckDegradeDoesNotCountAsFailure(t *testing.T) {
	now := time.Unix(3000, 0)
	r := newSelfCheckRegistry()
	r.now = func() time.Time { return now }
	r.Register(selfCheckSpec{Key: "review_reminder", Label: "复习提醒", Kind: selfCheckInterval, Interval: 30 * time.Second})

	now = now.Add(30 * time.Second)
	r.Degrade("review_reminder", "notifier 未配置")
	svc := r.Snapshot()[0]
	if svc.Status != selfCheckDegraded {
		t.Fatalf("status=%s want degraded", svc.Status)
	}
	if svc.FailureCount != 0 || svc.LastFailure != "" || svc.LastFailureAt != "" {
		t.Fatalf("degrade 不应计入失败历史: %+v", svc)
	}
}
