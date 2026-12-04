// Package traffic provides the task egress proxy.
package traffic

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

type Traffic struct {
	dir   string
	addr  string
	proxy *mproxy.Proxy
	// scopeGuard 是服务层注入的出站白名单判定（计划书 §9.2）。nil = 不限制。
	scopeGuard atomic.Pointer[func(host string) bool]
	// pass is the set of hosts whose MITM interception failed for a proxy/protocol
	// reason; connections to them are tunneled transparently (fail-open) so the
	// request still reaches the target — unrecorded — instead of being killed.
	pass sync.Map // hostname(string) -> struct{}
	// upstream is the global egress proxy every proxied request is forwarded
	// through (nil = dial targets directly). Both the intercepted and the
	// transparent-passthrough paths honor it (go-mitmproxy's getUpstreamConn),
	// so no host escapes it. Hot-swappable at runtime via SetUpstreamProxy.
	upstream atomic.Pointer[url.URL]
	// vpnRoute resolves a target host to a VPN connection's SOCKS egress. nil result
	// (or nil resolver) falls back to the global upstream / direct dial. Set by the
	// service layer (SetVPNRouteResolver); matching policy lives there. VPN is path,
	// not permission: scopeAddon still gates allowance independently and unchanged.
	vpnRoute atomic.Pointer[func(host string) *url.URL]
}

// OpenProxy builds only the egress proxy: CA, ScopeGuard hook, upstream routing
// and fail-open passthrough. It intentionally does not open the legacy SQLite
// index or create the _index/_blobs tree, so a production start writes no
// capture store.
func OpenProxy(dir, addr string) (*Traffic, error) {
	for _, d := range []string{dir, filepath.Join(dir, "_ca")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	t := &Traffic{dir: dir, addr: addr}

	p, err := mproxy.NewProxy(&mproxy.Options{
		Addr:        addr,
		SslInsecure: true,
		CaRootPath:  filepath.Join(dir, "_ca"),
	})
	if err != nil {
		return nil, err
	}
	// Upstream selection. By default (no global egress proxy set) targets are
	// dialed DIRECTLY: go-mitmproxy's own default upstream uses
	// http.ProxyFromEnvironment, so an HTTP_PROXY/HTTPS_PROXY in the environment
	// (a VPN/system proxy) would make it forward target requests through that
	// external proxy — which can't reach the target → 502. Returning nil forces
	// a direct dial. When a global egress proxy IS configured (SetUpstreamProxy),
	// every proxied request — intercepted AND transparently tunneled — is
	// forwarded through it instead, so no host leaks the real source IP.
	p.SetUpstreamProxy(func(req *http.Request) (*url.URL, error) {
		return t.upstreamFor(hostOnly(req.Host)), nil
	})
	// Fail-open: MITM every host by default, EXCEPT ones a prior request proved we
	// can't intercept without breaking (see maybePassthrough). Those are tunneled
	// transparently so the request still reaches the target instead of being killed.
	p.SetShouldInterceptRule(func(req *http.Request) bool {
		_, tunnel := t.pass.Load(hostOnly(req.Host))
		return !tunnel
	})
	// HTTP 抓包已退役：不再注册记录 addon。保留 fail-open 透传回调，避免
	// MITM 协议故障从「改隧道直连」退化成「请求失败」。
	p.AddAddon(&passthroughAddon{t: t})
	// ScopeGuard（计划书 §9.2）：服务层通过 SetScopeGuard 注入「该主机是否允许
	// 出站」的判定，与探针层的 probe.AllowedTarget 共用同一套白名单语义。默认
	// nil = 不额外限制，保持原有 CTF 出站行为完全不变。
	p.AddAddon(&scopeAddon{t: t})
	t.proxy = p
	return t, nil
}

// hostOnly strips an optional :port, so passthrough keys match whether the host
// arrives as "example.com:443" (CONNECT) or "example.com" (request URL).
func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

// ProxyAddr returns the address workers should set as HTTP(S)_PROXY. A bare
// ":port" means "bind all interfaces" (legacy default), so map it to loopback.
func (t *Traffic) ProxyAddr() string {
	if strings.HasPrefix(t.addr, ":") {
		return "http://127.0.0.1" + t.addr
	}
	return "http://" + t.addr
}

// SetUpstreamProxy points every proxied request at a global egress proxy
// (http/https/socks5, optional user:pass in the URL). An empty raw string clears
// it, restoring direct dialing. The change is atomic and takes effect on the next
// connection — no restart, no proxy rebuild. go-mitmproxy dials all three schemes
// itself, so socks5 works uniformly here regardless of the target tool.
func (t *Traffic) SetUpstreamProxy(raw string) error {
	if strings.TrimSpace(raw) == "" {
		t.upstream.Store(nil)
		return nil
	}
	u, err := ValidateProxyURL(raw)
	if err != nil {
		return err
	}
	t.upstream.Store(u)
	return nil
}

// SetVPNRouteResolver installs a per-host VPN egress resolver (nil clears it).
// The resolver returns the matching connection's SOCKS URL for a host, or nil to
// fall back to the global upstream / direct dial. Matching policy (CIDR match,
// DNS handling) lives in the service layer; traffic only honors the result.
// scopeAddon is untouched — VPN changes the path, never the allowance.
func (t *Traffic) SetVPNRouteResolver(fn func(host string) *url.URL) {
	if fn == nil {
		t.vpnRoute.Store(nil)
		return
	}
	t.vpnRoute.Store(&fn)
}

// upstreamFor picks the egress proxy for a host: VPN connection SOCKS if the
// resolver matches, otherwise the global upstream (nil = direct). Extracted from
// the SetUpstreamProxy closure so the routing decision is unit-testable.
func (t *Traffic) upstreamFor(host string) *url.URL {
	if f := t.vpnRoute.Load(); f != nil {
		if u := (*f)(host); u != nil {
			return u
		}
	}
	return t.upstream.Load()
}

// ValidateProxyURL parses and checks a proxy URL (http/https/socks5, optional
// user:pass), returning the parsed URL. Exposed so callers can validate a global
// proxy before persisting it even when the traffic proxy itself is disabled.
func ValidateProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("解析代理地址 %q: %w", raw, err)
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	case "":
		return nil, fmt.Errorf("代理 %q 缺少协议(用 http://、https:// 或 socks5://)", raw)
	default:
		return nil, fmt.Errorf("不支持的代理协议 %q(用 http、https 或 socks5)", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("代理 %q 缺少主机地址", raw)
	}
	return u, nil
}

// CACertPath returns the PEM CA cert clients must trust to verify HTTPS through
// the MITM proxy (go-mitmproxy writes it here on first start).
func (t *Traffic) CACertPath() string {
	return filepath.Join(t.dir, "_ca", "mitmproxy-ca-cert.pem")
}

// Start runs the proxy (blocking); run in a goroutine.
func (t *Traffic) Start() error { return t.proxy.Start() }

// SetScopeGuard 注入出站白名单判定。nil 清除限制（默认）。
func (t *Traffic) SetScopeGuard(fn func(host string) bool) {
	if fn == nil {
		t.scopeGuard.Store(nil)
		return
	}
	t.scopeGuard.Store(&fn)
}

// scopeAddon 在请求进入 MITM 后、真正发出前做一次白名单校验（计划书 §9.2）。
// 越界目标返回一个本地生成的 403 响应并写日志，请求不会到达目标。
type scopeAddon struct {
	mproxy.BaseAddon
	t *Traffic
}

func (a *scopeAddon) Request(f *mproxy.Flow) {
	fn := a.t.scopeGuard.Load()
	if fn == nil || f == nil || f.Request == nil || f.Request.URL == nil {
		return
	}
	host := f.Request.URL.Hostname()
	if host == "" || (*fn)(host) {
		return
	}
	log.Printf("[scope] 拒绝越界出站请求: %s", host)
	f.Response = &mproxy.Response{
		StatusCode: 403,
		Header:     http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}},
		Body:       []byte("scope guard: 目标不在本任务的 task_scope 授权范围内"),
	}
}

// passthroughAddon keeps the recording-era fail-open behavior without recording:
// a host whose MITM handshake failed for a proxy/protocol reason is tunneled
// transparently next time, so the request still reaches the target.
type passthroughAddon struct {
	mproxy.BaseAddon
	t *Traffic
}

// RequestError fires when a request through an established MITM tunnel fails. If
// the failure looks proxy/protocol-caused (h2 quirks, HEAD-with-body, protocol
// errors) — not a plain target-unreachable error — we flag the host for
// transparent passthrough so future requests to it succeed instead of dying.
func (a *passthroughAddon) RequestError(f *mproxy.Flow, err error) { a.t.maybePassthrough(f, err) }

// maybePassthrough marks a host to be tunneled transparently on the next
// connection, but only for errors the proxy itself caused — a target that is
// simply down/filtered would fail without us too, and must stay MITM'd.
func (t *Traffic) maybePassthrough(f *mproxy.Flow, err error) {
	if err == nil || f == nil || f.Request == nil || f.Request.URL == nil || !proxyCausedErr(err) {
		return
	}
	host := f.Request.URL.Hostname()
	if host == "" {
		return
	}
	if _, loaded := t.pass.LoadOrStore(host, struct{}{}); !loaded {
		log.Printf("[traffic] 与 %s 的 MITM 出错，改为透传（该 host 后续直连目标、不再记录，但请求照常）：%v", host, err)
	}
}

// proxyCausedErr reports whether err indicates the interception layer (not the
// target) is at fault — HTTP/2 handling, HEAD-with-body, or a protocol violation.
func proxyCausedErr(err error) bool {
	s := strings.ToLower(err.Error())
	for _, p := range []string{"head request", "http2", "http/2", "protocol error", "protocol_error", "malformed"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
