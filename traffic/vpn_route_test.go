package traffic

import (
	"net/url"
	"testing"
)

// VPN 选路优先于全局上游；未命中回退全局/直连；resolver 可热清除。
// scopeAddon 闸门不在本测试范围（独立判定，VPN 不改许可）。
func TestUpstreamForVPNRoutePriority(t *testing.T) {
	tr := &Traffic{}
	vpnURL, _ := url.Parse("socks5://10.99.0.3:1080")
	globalURL, _ := url.Parse("http://127.0.0.1:7897")

	// 无 resolver、无全局 → 直连（nil）。
	if got := tr.upstreamFor("10.99.0.5"); got != nil {
		t.Fatalf("no resolver/no global = %v, want nil", got)
	}

	// 有全局、无 resolver → 全局。
	if err := tr.SetUpstreamProxy(globalURL.String()); err != nil {
		t.Fatal(err)
	}
	if got := tr.upstreamFor("10.99.0.5"); got == nil || got.String() != globalURL.String() {
		t.Fatalf("global fallback = %v, want %v", got, globalURL)
	}

	// resolver 命中 → VPN SOCKS 优先于全局。
	tr.SetVPNRouteResolver(func(host string) *url.URL {
		if host == "10.99.0.5" {
			return vpnURL
		}
		return nil
	})
	if got := tr.upstreamFor("10.99.0.5"); got == nil || got.String() != vpnURL.String() {
		t.Fatalf("VPN match = %v, want %v", got, vpnURL)
	}
	// resolver 未命中 → 回退全局。
	if got := tr.upstreamFor("8.8.8.8"); got == nil || got.String() != globalURL.String() {
		t.Fatalf("VPN miss fallback = %v, want global %v", got, globalURL)
	}

	// 清除 resolver → 回退全局；再清全局 → 直连。
	tr.SetVPNRouteResolver(nil)
	if got := tr.upstreamFor("10.99.0.5"); got == nil || got.String() != globalURL.String() {
		t.Fatalf("after resolver clear = %v, want global", got)
	}
	_ = tr.SetUpstreamProxy("")
	if got := tr.upstreamFor("10.99.0.5"); got != nil {
		t.Fatalf("after all clear = %v, want nil", got)
	}
}
