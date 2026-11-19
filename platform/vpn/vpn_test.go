package vpn

import (
	"net/http"
	"testing"
	"time"
)

func TestSOCKSDialerValidation(t *testing.T) {
	for _, bad := range []string{"http://127.0.0.1:1080", "socks4://127.0.0.1:1080", "://x", "socks5://"} {
		if _, err := SOCKSDialer(bad); err == nil {
			t.Fatalf("SOCKSDialer(%q) 应报错", bad)
		}
	}
	d, err := SOCKSDialer("socks5://127.0.0.1:1080")
	if err != nil || d == nil {
		t.Fatalf("SOCKSDialer(socks5) 应成功: %v", err)
	}
	if _, err := SOCKSDialer("socks5://user:pass@10.0.0.1:1080"); err != nil {
		t.Fatalf("带认证的 socks5 应成功: %v", err)
	}
}

// TestHTTPClientPolicy 注入的 client 必须复刻 spec.New 的 60s 超时 + 反 SSRF redirect。
func TestHTTPClientPolicy(t *testing.T) {
	hc, err := HTTPClient("socks5://127.0.0.1:1080")
	if err != nil {
		t.Fatalf("HTTPClient: %v", err)
	}
	if hc.Timeout != 60*time.Second {
		t.Fatalf("超时必须 60s，得到 %v", hc.Timeout)
	}
	if hc.CheckRedirect == nil {
		t.Fatal("必须设置 CheckRedirect（反 SSRF）")
	}
	if err := hc.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect 必须返回 ErrUseLastResponse，得到 %v", err)
	}
	if hc.Transport == nil {
		t.Fatal("必须设置经 SOCKS 的 Transport")
	}
}

func TestOverlap(t *testing.T) {
	cases := []struct {
		a, b []string
		want bool
	}{
		{[]string{"10.99.0.0/24"}, []string{"10.99.0.0/24"}, true},   // 完全相同
		{[]string{"10.99.0.0/16"}, []string{"10.99.1.0/24"}, true},   // 包含
		{[]string{"10.99.1.0/24"}, []string{"10.99.0.0/16"}, true},   // 被包含
		{[]string{"10.99.0.0/24"}, []string{"10.99.1.0/24"}, false},  // 不交
		{[]string{"10.99.0.0/24"}, []string{"192.168.0.0/16"}, false},
		{nil, []string{"10.99.0.0/24"}, false},
		{[]string{"bad"}, []string{"10.99.0.0/24"}, false}, // 非法条目跳过
	}
	for _, c := range cases {
		if got := Overlap(c.a, c.b); got != c.want {
			t.Fatalf("Overlap(%v,%v)=%v，期望 %v", c.a, c.b, got, c.want)
		}
	}
}

func TestMatchHost(t *testing.T) {
	cidrs := []string{"10.99.0.0/24"}
	if !MatchHost("10.99.0.5", cidrs) {
		t.Fatal("10.99.0.5 应命中 10.99.0.0/24")
	}
	if MatchHost("10.99.1.5", cidrs) {
		t.Fatal("10.99.1.5 不应命中 10.99.0.0/24")
	}
	if MatchHost("example.com", cidrs) {
		t.Fatal("域名 host 在 P1 返回 false（P2 经 VPN DNS 解析）")
	}
}

func TestValidCIDRs(t *testing.T) {
	if err := ValidCIDRs([]string{"10.99.0.0/24", "192.168.1.0/24"}); err != nil {
		t.Fatalf("合法网段应通过: %v", err)
	}
	if err := ValidCIDRs([]string{"10.99.0.0/24", "not-a-cidr"}); err == nil {
		t.Fatal("非法网段应报错")
	}
}