// Package vpn 提供平台网关 VPN 连接层的出口原语：经 sidecar SOCKS5 拨号的
// http.Client，以及连接级网段白名单的仲裁/匹配纯函数。
// 设计稿 docs/plans/2026-11-18-platform-vpn-gateway.md（已拍板 B 容器 sidecar）。
//
// 合规边界：本包只改变「怎么到达」（路径），不改变「是否允许」（许可）。
// probe.AllowedTarget 与 traffic scopeAddon 的判定仍在各自调用方、在拨号之前执行。
package vpn

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/proxy"
)

// SOCKSDialer 返回经 socks5 出口拨号的 DialContext。addr 形如 socks5://host:port
// （可带 user:pass）。域名目标由 SOCKS 服务端解析（x/net/proxy 以 ATYP domain
// 发送主机名），因此 VPN 内 DNS 自动生效，无需本机预解析。
func SOCKSDialer(socksAddr string) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	u, err := url.Parse(socksAddr)
	if err != nil {
		return nil, fmt.Errorf("解析 VPN 出口地址失败: %w", err)
	}
	if u.Scheme != "socks5" && u.Scheme != "socks5h" {
		return nil, fmt.Errorf("VPN 出口必须是 socks5://，得到 %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("VPN 出口地址缺少 host:port")
	}
	var auth *proxy.Auth
	if u.User != nil {
		pw, _ := u.User.Password()
		auth = &proxy.Auth{User: u.User.Username(), Password: pw}
	}
	d, err := proxy.SOCKS5("tcp", u.Host, auth, proxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("构造 SOCKS5 dialer 失败: %w", err)
	}
	if cd, ok := d.(proxy.ContextDialer); ok {
		return cd.DialContext, nil
	}
	return func(_ context.Context, network, addr string) (net.Conn, error) {
		return d.Dial(network, addr)
	}, nil
}

// HTTPClient 构造经 SOCKS 出口的 http.Client，复刻 spec.New 在 hc=nil 时的
// 60s 超时 + 反 SSRF redirect 策略（重定向不跟随，避免 base_url 校验被 302 绕到内网）。
// 注入方必须用本函数而非裸 http.Client，以保持与直连路径一致的安全策略。
func HTTPClient(socksAddr string) (*http.Client, error) {
	dial, err := SOCKSDialer(socksAddr)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:           dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:   60 * time.Second,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}
