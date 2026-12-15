package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDistillHandoverBrief_SkipsBelowThreshold(t *testing.T) {
	called := 0
	distill := func(ctx context.Context, prompt string) (string, error) {
		called++
		return "should-not-be-used", nil
	}

	// depth == 0 即使上下文超阈值也跳过
	long := strings.Repeat("a", handoverDistillThresholdBytes+100)
	if brief, used := DistillHandoverBrief(context.Background(), 0, long, distill); brief != "" || used {
		t.Fatalf("depth=0 should skip, got brief=%q used=%v", brief, used)
	}
	// depth >= 1 但上下文未超阈值也跳过
	short := strings.Repeat("b", handoverDistillThresholdBytes)
	if brief, used := DistillHandoverBrief(context.Background(), 2, short, distill); brief != "" || used {
		t.Fatalf("below threshold should skip, got brief=%q used=%v", brief, used)
	}
	if called != 0 {
		t.Fatalf("LLM should never be called when skipped, called=%d", called)
	}
}

func TestDistillHandoverBrief_UsesLLMAndCapsLength(t *testing.T) {
	called := 0
	longOut := strings.Repeat("中", 2000) // 6000 bytes
	distill := func(ctx context.Context, prompt string) (string, error) {
		called++
		if !strings.Contains(prompt, "前序上下文") {
			t.Errorf("prompt missing context marker")
		}
		return longOut, nil
	}
	raw := strings.Repeat("x", handoverDistillThresholdBytes+1)

	brief, used := DistillHandoverBrief(context.Background(), 1, raw, distill)
	if !used || called != 1 {
		t.Fatalf("expected LLM used once, used=%v called=%d", used, called)
	}
	if len(brief) > handoverBriefMaxBytes {
		t.Fatalf("brief length %d exceeds cap %d", len(brief), handoverBriefMaxBytes)
	}
	if !utf8.ValidString(brief) {
		t.Fatalf("brief truncation broke UTF-8 encoding")
	}
	if brief == "" {
		t.Fatalf("brief should not be empty")
	}
}

func TestDistillHandoverBrief_FallsBackOnError(t *testing.T) {
	distill := func(ctx context.Context, prompt string) (string, error) {
		return "", errors.New("llm timeout")
	}
	var sb strings.Builder
	sb.WriteString("flag=flag{test_cred_token}\n")
	sb.WriteString("port 8080 open\n")
	sb.WriteString("死路: 重试默认口令 failed\n")
	sb.WriteString("flag=flag{test_cred_token}\n") // 重复行
	for i := 0; i < 200; i++ {
		sb.WriteString("noise line filler filler filler filler filler\n")
	}
	raw := sb.String()
	if len(raw) <= handoverDistillThresholdBytes {
		t.Fatalf("test setup error: raw length %d must exceed threshold", len(raw))
	}

	brief, used := DistillHandoverBrief(context.Background(), 3, raw, distill)
	if used {
		t.Fatalf("fallback must report usedLLM=false")
	}
	if brief == "" || len(brief) > handoverBriefMaxBytes {
		t.Fatalf("fallback brief invalid: len=%d", len(brief))
	}
	for _, want := range []string{"flag=flag{test_cred_token}", "port 8080 open", "死路"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("fallback missing key line %q in %q", want, brief)
		}
	}
	if strings.Count(brief, "flag=flag{test_cred_token}") != 1 {
		t.Fatalf("fallback should dedupe repeated lines")
	}
}

func TestDistillHandoverBrief_FallsBackWhenNilOrEmpty(t *testing.T) {
	raw := strings.Repeat("flag line\n", 500)
	brief, used := DistillHandoverBrief(context.Background(), 2, raw, nil)
	if used || brief == "" || len(brief) > handoverBriefMaxBytes {
		t.Fatalf("nil distill fallback invalid: used=%v len=%d", used, len(brief))
	}
	empty := func(ctx context.Context, prompt string) (string, error) { return "   ", nil }
	brief, used = DistillHandoverBrief(context.Background(), 2, raw, empty)
	if used || brief == "" {
		t.Fatalf("empty LLM output should fallback: used=%v brief=%q", used, brief)
	}
}

func TestRetryBenchmarkClose(t *testing.T) {
	orig := closeRetryBaseDelay
	closeRetryBaseDelay = 5 * time.Millisecond
	defer func() { closeRetryBaseDelay = orig }()

	calls := 0
	err := retryBenchmarkClose(context.Background(), 3, func(ctx context.Context) error {
		calls++
		if calls < 3 {
			return context.DeadlineExceeded
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected nil after 3rd attempt, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}

	calls = 0
	lastErr := errors.New("close boom")
	err = retryBenchmarkClose(context.Background(), 3, func(ctx context.Context) error {
		calls++
		return lastErr
	})
	if !errors.Is(err, lastErr) {
		t.Fatalf("expected last error %v, got %v", lastErr, err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls on all-fail, got %d", calls)
	}
}

func TestDetectBenchmarkIdleStall(t *testing.T) {
	threshold := 30 * time.Second

	if stalled, _ := DetectBenchmarkIdleStall(1, 0, 5, time.Minute, threshold); stalled {
		t.Fatalf("active running intent should not be stalled")
	}
	if stalled, _ := DetectBenchmarkIdleStall(0, 2, 5, time.Minute, threshold); stalled {
		t.Fatalf("open intents should not be stalled")
	}
	if stalled, _ := DetectBenchmarkIdleStall(0, 0, 0, time.Minute, threshold); stalled {
		t.Fatalf("all solved should not be stalled")
	}
	if stalled, _ := DetectBenchmarkIdleStall(0, 0, 5, 10*time.Second, threshold); stalled {
		t.Fatalf("idle duration below threshold should not be stalled")
	}
	stalled, reason := DetectBenchmarkIdleStall(0, 0, 5, time.Minute, threshold)
	if !stalled {
		t.Fatalf("expected idle stall when no active/open intents and unsolved challenges remain")
	}
	if reason == "" {
		t.Fatalf("expected non-empty reason")
	}
}
