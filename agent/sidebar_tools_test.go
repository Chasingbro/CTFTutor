package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type sidebarStaticResolver struct {
	addrs map[string][]string
	err   error
}

func (r sidebarStaticResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if r.err != nil {
		return nil, r.err
	}
	ips, ok := r.addrs[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, s := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out, nil
}

var errSidebarTestDial = errors.New("test dial")

type sidebarRecordingDialer struct {
	calls []string
	err   error
}

func (d *sidebarRecordingDialer) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
	d.calls = append(d.calls, addr)
	if d.err != nil {
		return nil, d.err
	}
	return nil, errSidebarTestDial
}

type sidebarFakeTransport struct {
	status      int
	contentType string
	body        string
	calls       int
}

func (rt *sidebarFakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls++
	return &http.Response{
		StatusCode: rt.status,
		Header:     http.Header{"Content-Type": []string{rt.contentType}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}, nil
}

// sidebarErrorTransport 模拟连接/TLS 等底层失败；http.Client 会把返回值包进
// *url.Error，从而复现「原始 URL 带 query」的泄漏路径。
type sidebarErrorTransport struct{ err error }

func (t sidebarErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

// sidebarRedirectTransport 永远返回 302，用于触发 CheckRedirect 的重定向上限错误。
type sidebarRedirectTransport struct{ location string }

func (t sidebarRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{t.location}},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}, nil
}

func sidebarTestPublicResolver() sidebarStaticResolver {
	return sidebarStaticResolver{addrs: map[string][]string{
		"example.com":     {"93.184.216.34"},
		"public.example":  {"93.184.216.34"},
		"private.example": {"10.0.0.5"},
		"rebind.example":  {"93.184.216.34", "192.168.0.10"},
	}}
}

func TestSidebarValidateFetchURL(t *testing.T) {
	allowed := []string{
		"https://example.com/a",
		"http://example.com:8080/path?q=1",
		"https://8.8.8.8/x",
	}
	for _, raw := range allowed {
		if _, err := SidebarValidateFetchURL(raw); err != nil {
			t.Fatalf("%q 应允许: %v", raw, err)
		}
	}
	blocked := []string{
		"",
		"ftp://example.com/file",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"gopher://example.com/",
		"https://user:pass@example.com/",
		"https://@example.com/",
		"http://127.0.0.1/",
		"http://127.1.2.3/",
		"http://[::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://10.1.2.3/",
		"http://172.16.0.1/",
		"http://172.31.255.1/",
		"http://192.168.1.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://0.0.0.0/",
		"http://localhost:8080/",
		"http://api.localhost/",
		"http://box.local/",
		"http://metadata.google.internal/",
	}
	for _, raw := range blocked {
		if _, err := SidebarValidateFetchURL(raw); !errors.Is(err, ErrSidebarURLBlocked) {
			t.Fatalf("%q 应拒绝，got %v", raw, err)
		}
	}
}

func TestSidebarValidateIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.255.255.254", "::1", "0.0.0.0", "::",
		"10.0.0.1", "10.255.255.255", "172.16.0.1", "172.31.255.255",
		"192.168.0.1", "169.254.1.1", "169.254.169.254",
		"fe80::1", "fc00::1", "fd12:3456::1", "::ffff:10.0.0.1", "::ffff:127.0.0.1",
		"100.64.0.1", "224.0.0.1", "255.255.255.255",
	}
	for _, s := range blocked {
		if err := sidebarValidateIP(net.ParseIP(s)); !errors.Is(err, ErrSidebarURLBlocked) {
			t.Fatalf("%s 应拒绝，got %v", s, err)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if err := sidebarValidateIP(net.ParseIP(s)); err != nil {
			t.Fatalf("%s 应允许，got %v", s, err)
		}
	}
	if err := sidebarValidateIP(nil); err == nil {
		t.Fatal("nil IP 应拒绝")
	}
}

func TestSidebarValidatingDialContext(t *testing.T) {
	resolver := sidebarTestPublicResolver()
	dialer := &sidebarRecordingDialer{}
	dial := sidebarValidatingDialContext(resolver, dialer)

	_, err := dial(context.Background(), "tcp", "public.example:443")
	if !errors.Is(err, errSidebarTestDial) {
		t.Fatalf("公开地址应交给底层 dialer，got %v", err)
	}
	if len(dialer.calls) != 1 || dialer.calls[0] != "93.184.216.34:443" {
		t.Fatalf("dialer 应收到解析后的 IP，got %v", dialer.calls)
	}

	dialer.calls = nil
	_, err = dial(context.Background(), "tcp", "private.example:443")
	if !errors.Is(err, ErrSidebarURLBlocked) || len(dialer.calls) != 0 {
		t.Fatalf("私网域名必须拒绝且不建连: err=%v calls=%v", err, dialer.calls)
	}

	dialer.calls = nil
	_, err = dial(context.Background(), "tcp", "rebind.example:443")
	if !errors.Is(err, ErrSidebarURLBlocked) || len(dialer.calls) != 0 {
		t.Fatalf("混合解析结果必须整体拒绝: err=%v calls=%v", err, dialer.calls)
	}

	dialer.calls = nil
	_, err = dial(context.Background(), "tcp", "127.0.0.1:80")
	if !errors.Is(err, ErrSidebarURLBlocked) || len(dialer.calls) != 0 {
		t.Fatalf("字面回环地址必须拒绝: err=%v calls=%v", err, dialer.calls)
	}
}

func TestSidebarCheckRedirectRevalidates(t *testing.T) {
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), &sidebarFakeTransport{})
	via := []*http.Request{{}}

	cases := []struct {
		url     string
		via     []*http.Request
		wantErr error
	}{
		{"https://public.example/a", via, nil},
		{"http://127.0.0.1/", via, ErrSidebarURLBlocked},
		{"https://private.example/", via, ErrSidebarURLBlocked},
		{"https://rebind.example/", via, ErrSidebarURLBlocked},
		{"https://user@public.example/", via, ErrSidebarURLBlocked},
		{"https://public.example/a", []*http.Request{{}, {}, {}, {}}, ErrSidebarTooManyRedirects},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(http.MethodGet, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = f.checkRedirect(req, tc.via)
		if tc.wantErr == nil {
			if err != nil {
				t.Fatalf("%s 应允许重定向, got %v", tc.url, err)
			}
			continue
		}
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s err = %v, want %v", tc.url, err, tc.wantErr)
		}
	}
}

func TestSidebarFetchPublicHTML(t *testing.T) {
	rt := &sidebarFakeTransport{
		status:      200,
		contentType: "text/html; charset=utf-8",
		body:        `<html><head><title> 示例标题 </title><script>evil()</script></head><body>Hello   <b>world</b></body></html>`,
	}
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt)
	res, err := f.Fetch(context.Background(), "https://example.com/a?token=leak")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.Status != 200 || res.Title != "示例标题" {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(res.Text, "Hello world") {
		t.Fatalf("正文提取失败: %q", res.Text)
	}
	if strings.Contains(res.Text, "evil") {
		t.Fatalf("script 内容不应进入正文: %q", res.Text)
	}
	if strings.Contains(res.FinalURL, "token=leak") {
		t.Fatalf("FinalURL 未脱敏: %s", res.FinalURL)
	}
}

func TestSidebarFetchLoginWall(t *testing.T) {
	rt := &sidebarFakeTransport{status: 403, contentType: "text/html", body: "forbidden"}
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt)
	res, err := f.Fetch(context.Background(), "https://example.com/private")
	if err != nil {
		t.Fatalf("403 不应作为基础设施错误: %v", err)
	}
	if !res.LoginWall || !strings.Contains(res.Text, "登录墙") {
		t.Fatalf("应返回登录墙提示: %+v", res)
	}

	rt2 := &sidebarFakeTransport{status: 200, contentType: "text/html", body: "<html><body>Please log in to continue</body></html>"}
	f2 := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt2)
	res2, err := f2.Fetch(context.Background(), "https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if !res2.LoginWall {
		t.Fatalf("登录页应被识别: %+v", res2)
	}
}

func TestSidebarFetchTruncatesAndRejectsBinary(t *testing.T) {
	budget := DefaultSidebarToolBudget()
	budget.FetchMaxBytes = 64
	body := strings.Repeat("a", 500)
	f := newSidebarTestFetcher(budget, sidebarTestPublicResolver(), &sidebarFakeTransport{
		status: 200, contentType: "text/plain", body: body,
	})
	res, err := f.Fetch(context.Background(), "https://example.com/big")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Text) > 64 {
		t.Fatalf("响应应截断到 64 字节: truncated=%v len=%d", res.Truncated, len(res.Text))
	}

	f2 := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), &sidebarFakeTransport{
		status: 200, contentType: "application/octet-stream", body: "bin",
	})
	if _, err := f2.Fetch(context.Background(), "https://example.com/bin"); !errors.Is(err, ErrSidebarUnsupportedContent) {
		t.Fatalf("二进制内容应拒绝，got %v", err)
	}
}

func TestSidebarFetchPrivateDNSNeverConnects(t *testing.T) {
	rt := &sidebarFakeTransport{status: 200, contentType: "text/plain", body: "secret"}
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt)
	if _, err := f.Fetch(context.Background(), "https://private.example/"); !errors.Is(err, ErrSidebarURLBlocked) {
		t.Fatalf("私网解析应拒绝，got %v", err)
	}
	if rt.calls != 0 {
		t.Fatalf("拒绝后不应发起 HTTP 请求: calls=%d", rt.calls)
	}
}

func TestSidebarSafeFetchErrorRedactsURL(t *testing.T) {
	const secretURL = "https://example.com/reset?token=SECRETQUERY123"
	cases := []struct {
		name    string
		err     error
		wantErr error
	}{
		{"连接失败", &url.Error{Op: "Get", URL: secretURL, Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}, ErrSidebarFetchConnect},
		{"TLS 失败", &url.Error{Op: "Get", URL: secretURL, Err: &tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}}, ErrSidebarFetchTLS},
		{"重定向上限", &url.Error{Op: "Get", URL: secretURL, Err: fmt.Errorf("%w: 4 hops", ErrSidebarTooManyRedirects)}, ErrSidebarTooManyRedirects},
		{"重定向被阻断", &url.Error{Op: "Get", URL: secretURL, Err: fmt.Errorf("%w: ip", ErrSidebarURLBlocked)}, ErrSidebarURLBlocked},
		{"超时", &url.Error{Op: "Get", URL: secretURL, Err: context.DeadlineExceeded}, context.DeadlineExceeded},
		{"其他失败", &url.Error{Op: "Get", URL: secretURL, Err: errors.New("boom")}, ErrSidebarFetchFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sidebarSafeFetchError(tc.err, secretURL)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("分类错误: %v, want %v", got, tc.wantErr)
			}
			msg := got.Error()
			if strings.Contains(msg, "SECRETQUERY123") {
				t.Fatalf("敏感 query 泄漏: %q", msg)
			}
			if !strings.Contains(msg, "https://example.com/reset") {
				t.Fatalf("应保留脱敏 URL 供排障: %q", msg)
			}
		})
	}
	if sidebarSafeFetchError(nil, secretURL) != nil {
		t.Fatal("nil 错误应返回 nil")
	}
}

func TestSidebarFetchRedirectFailureRedactsQuery(t *testing.T) {
	rt := sidebarRedirectTransport{location: "https://example.com/next?token=SECRETQUERY123"}
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt)
	_, err := f.Fetch(context.Background(), "https://example.com/start?token=SECRETQUERY123")
	if !errors.Is(err, ErrSidebarTooManyRedirects) {
		t.Fatalf("应命重定向上限，got %v", err)
	}
	if strings.Contains(err.Error(), "SECRETQUERY123") {
		t.Fatalf("重定向失败泄漏 query: %q", err.Error())
	}
}

func TestSidebarFetchConnectFailureRedactsQuery(t *testing.T) {
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), sidebarErrorTransport{
		err: &net.OpError{Op: "dial", Err: errors.New("connection refused")},
	})
	_, err := f.Fetch(context.Background(), "https://example.com/a?token=SECRETQUERY123")
	if !errors.Is(err, ErrSidebarFetchConnect) {
		t.Fatalf("连接失败分类错误: %v", err)
	}
	if strings.Contains(err.Error(), "SECRETQUERY123") {
		t.Fatalf("连接失败泄漏 query: %q", err.Error())
	}
}

func TestSidebarToolboxSchemasOnlyExposeConfiguredTools(t *testing.T) {
	if got := (*SidebarToolbox)(nil).Schemas(); got != nil {
		t.Fatalf("nil toolbox 不应有 schema: %v", got)
	}
	tb := &SidebarToolbox{Search: &sidebarFakeSearch{}}
	schemas := tb.Schemas()
	if len(schemas) != 1 || schemas[0].Name != "search_web" {
		t.Fatalf("只配置搜索时 schema = %v", schemas)
	}
	full := &SidebarToolbox{Fetch: NewSidebarFetcher(DefaultSidebarToolBudget()), Search: &sidebarFakeSearch{}, Python: nil}
	names := map[string]bool{}
	for _, s := range full.Schemas() {
		names[s.Name] = true
	}
	if !names["fetch_url"] || !names["search_web"] || names["run_python"] {
		t.Fatalf("schema 集合错误: %v", names)
	}
}

func TestSidebarBudgetNormalizesToDefaults(t *testing.T) {
	got := SidebarToolBudget{MaxToolCalls: -3}.normalized()
	want := DefaultSidebarToolBudget()
	if got.MaxToolCalls != want.MaxToolCalls || got.FetchMaxBytes != want.FetchMaxBytes ||
		got.MaxDuration != want.MaxDuration || got.FetchMaxRedirects != want.FetchMaxRedirects {
		t.Fatalf("负值应回落到默认预算: %+v", got)
	}
	if (SidebarToolBudget{FetchMaxBytes: 1}).normalized().FetchMaxBytes != 1 {
		t.Fatal("合法值不应被覆盖")
	}
}

func TestSidebarRedactURL(t *testing.T) {
	got := SidebarRedactURL("https://user:pass@example.com:8443/path?token=abc#frag")
	if got != "https://example.com:8443/path" {
		t.Fatalf("脱敏结果 = %q", got)
	}
	if SidebarRedactURL("://bad") != "" {
		t.Fatal("非法 URL 应返回空串")
	}
}

func TestSidebarToolEventInputRedacted(t *testing.T) {
	fetch := SidebarToolEventInput("fetch_url", map[string]any{"url": "https://example.com/p?token=secret#f"})
	if fetch["url"] != "https://example.com/p" {
		t.Fatalf("fetch 日志未脱敏: %v", fetch)
	}
	py := SidebarToolEventInput("run_python", map[string]any{"code": "print('x')\nsecret"})
	if len(py) != 1 || py["codeChars"] == nil {
		t.Fatalf("python 日志不应包含源码: %v", py)
	}
	unknown := SidebarToolEventInput("bash", map[string]any{"command": "id"})
	if len(unknown) != 0 {
		t.Fatalf("未知工具不应记录参数: %v", unknown)
	}
}

func TestSidebarRedactText(t *testing.T) {
	raw := "Authorization: Bearer abcdefghijklmnop password=hunter2 " + "api_key=" + "APIKEYEXAMPLE0123456789"
	got := SidebarRedactText(raw)
	for _, secret := range []string{"abcdefghijklmnop", "hunter2", "APIKEYEXAMPLE0123456789"} {
		if strings.Contains(got, secret) {
			t.Fatalf("未脱敏 %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("应出现脱敏占位符: %q", got)
	}
}

func TestSidebarFetchRedactsSecretsInBody(t *testing.T) {
	rt := &sidebarFakeTransport{
		status: 200, contentType: "text/plain",
		body: "config password=hunter2 and " + "api_key=" + "APIKEYEXAMPLE0123456789",
	}
	f := newSidebarTestFetcher(DefaultSidebarToolBudget(), sidebarTestPublicResolver(), rt)
	res, err := f.Fetch(context.Background(), "https://example.com/config")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Text, "hunter2") || strings.Contains(res.Text, "APIKEYEXAMPLE0123456789") {
		t.Fatalf("正文中的疑似凭据未脱敏: %q", res.Text)
	}
}
