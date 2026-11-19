package server

import (
	"testing"
	"time"
)

func TestVPNBackoffDelay(t *testing.T) {
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{0, vpnBackoffBase}, // <1 归一到 1
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 40 * time.Second},
		{5, 80 * time.Second},
		{6, 160 * time.Second},
		{7, vpnBackoffMax}, // 320s 超上限 → 5min
		{100, vpnBackoffMax},
	}
	for _, c := range cases {
		if got := vpnBackoffDelay(c.failures); got != c.want {
			t.Fatalf("vpnBackoffDelay(%d) = %v, want %v", c.failures, got, c.want)
		}
	}
}

func TestVPNShouldReclaim(t *testing.T) {
	th := 10 * time.Minute
	if vpnShouldReclaim(1, 20*time.Minute, th) {
		t.Fatal("refcount>0 must never reclaim")
	}
	if vpnShouldReclaim(0, 9*time.Minute, th) {
		t.Fatal("idle below threshold must not reclaim")
	}
	if !vpnShouldReclaim(0, 10*time.Minute, th) {
		t.Fatal("idle at threshold must reclaim")
	}
	if !vpnShouldReclaim(0, 20*time.Minute, th) {
		t.Fatal("idle above threshold must reclaim")
	}
}

func TestParseHandshakeTimestamp(t *testing.T) {
	// 多 peer 取最大值。
	out := "pubkeyA\t1700000000\npubkeyB\t1700000500\npubkeyC\t1700000100\n"
	if got := parseHandshakeTimestamp(out); got != 1700000500 {
		t.Fatalf("multi-peer max = %d, want 1700000500", got)
	}
	// 单 peer。
	if got := parseHandshakeTimestamp("pubkeyA\t1700000000\n"); got != 1700000000 {
		t.Fatalf("single peer = %d", got)
	}
	// 空输出 / 非法字段 → 0（不据此降级）。
	if got := parseHandshakeTimestamp(""); got != 0 {
		t.Fatalf("empty = %d, want 0", got)
	}
	if got := parseHandshakeTimestamp("pubkeyA\tnot-a-number\n"); got != 0 {
		t.Fatalf("invalid ts = %d, want 0", got)
	}
	if got := parseHandshakeTimestamp("onlyonefield\n"); got != 0 {
		t.Fatalf("one field = %d, want 0", got)
	}
}
