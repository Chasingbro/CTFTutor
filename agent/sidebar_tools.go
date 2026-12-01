package agent

// 侧边栏填表副驾的受限资料工具（P3）：公开搜索、独立 Fetch、无网络 Python。
//
// 硬边界：
//   - 不复用 third_party/norma/tool/webfetch.go；Fetch 自带 http.Client，
//     DialContext 在实际 TCP 建连前校验解析后的 IP，CheckRedirect 逐跳重检
//     URL 与解析 IP，保持 TLS 校验，不带 Cookie/Jar/平台凭据，不用代理。
//   - 搜索复用现有 agentcore web_search 后端（WebSearchProbe），只接收模型
//     给出的查询词，不自动拼接表单上下文；未配置时明确报告不可用。
//   - 工具的预算全部由服务端冻结，模型参数不参与资源决策。

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"golang.org/x/net/html"
)

// ---------- 预算 ----------

// SidebarToolBudget 是一轮运行的工具预算；零值字段一律回落到默认值，
// 永远不表示“不限制”。
type SidebarToolBudget struct {
	MaxToolCalls         int
	MaxDuration          time.Duration
	FetchTimeout         time.Duration
	FetchMaxBytes        int64
	FetchMaxRedirects    int
	SearchTimeout        time.Duration
	PythonTimeout        time.Duration
	PythonMaxOutputBytes int
}

// DefaultSidebarToolBudget 返回冻结默认预算（实施计划 §5）。
func DefaultSidebarToolBudget() SidebarToolBudget {
	return SidebarToolBudget{
		MaxToolCalls:         12,
		MaxDuration:          120 * time.Second,
		FetchTimeout:         15 * time.Second,
		FetchMaxBytes:        2 << 20,
		FetchMaxRedirects:    3,
		SearchTimeout:        15 * time.Second,
		PythonTimeout:        10 * time.Second,
		PythonMaxOutputBytes: 64 << 10,
	}
}

func (b SidebarToolBudget) normalized() SidebarToolBudget {
	d := DefaultSidebarToolBudget()
	if b.MaxToolCalls <= 0 {
		b.MaxToolCalls = d.MaxToolCalls
	}
	if b.MaxDuration <= 0 {
		b.MaxDuration = d.MaxDuration
	}
	if b.FetchTimeout <= 0 {
		b.FetchTimeout = d.FetchTimeout
	}
	if b.FetchMaxBytes <= 0 {
		b.FetchMaxBytes = d.FetchMaxBytes
	}
	if b.FetchMaxRedirects <= 0 {
		b.FetchMaxRedirects = d.FetchMaxRedirects
	}
	if b.SearchTimeout <= 0 {
		b.SearchTimeout = d.SearchTimeout
	}
	if b.PythonTimeout <= 0 {
		b.PythonTimeout = d.PythonTimeout
	}
	if b.PythonMaxOutputBytes <= 0 {
		b.PythonMaxOutputBytes = d.PythonMaxOutputBytes
	}
	return b
}

// ---------- 错误 ----------

var (
	ErrSidebarURLBlocked         = errors.New("sidebar: target url blocked")
	ErrSidebarTooManyRedirects   = errors.New("sidebar: too many redirects")
	ErrSidebarUnsupportedContent = errors.New("sidebar: unsupported content type")
	ErrSidebarSearchUnavailable  = errors.New("sidebar: public search unavailable")
	ErrSidebarToolBudgetExceeded = errors.New("sidebar: tool budget exceeded")

	// Fetch 失败类别：http.Client.Do 的 *url.Error 携带完整 URL（含 query），
	// 原始错误文本不得进入日志、事件或模型输入。
	ErrSidebarFetchTimeout = errors.New("sidebar: fetch timed out")
	ErrSidebarFetchTLS     = errors.New("sidebar: fetch tls failed")
	ErrSidebarFetchConnect = errors.New("sidebar: fetch connection failed")
	ErrSidebarFetchFailed  = errors.New("sidebar: fetch failed")
)

// sidebarSafeFetchError 把出站错误折叠成「安全类别 + 脱敏 URL」；原始错误文本
// （可能含 ?token=... 之类的 query）被整体丢弃。
func sidebarSafeFetchError(err error, rawURL string) error {
	if err == nil {
		return nil
	}
	redacted := SidebarRedactURL(rawURL)
	var uerr *url.Error
	if errors.As(err, &uerr) {
		if uerr.URL != "" {
			redacted = SidebarRedactURL(uerr.URL)
		}
	}
	switch {
	case errors.Is(err, ErrSidebarURLBlocked):
		return fmt.Errorf("%w: %s", ErrSidebarURLBlocked, redacted)
	case errors.Is(err, ErrSidebarTooManyRedirects):
		return fmt.Errorf("%w: %s", ErrSidebarTooManyRedirects, redacted)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %s", context.DeadlineExceeded, redacted)
	case uerr != nil && uerr.Timeout():
		return fmt.Errorf("%w: %s", ErrSidebarFetchTimeout, redacted)
	case sidebarIsTLSError(err):
		return fmt.Errorf("%w: %s", ErrSidebarFetchTLS, redacted)
	case sidebarIsNetworkError(err):
		return fmt.Errorf("%w: %s", ErrSidebarFetchConnect, redacted)
	default:
		return fmt.Errorf("%w: %s", ErrSidebarFetchFailed, redacted)
	}
}

func sidebarIsTLSError(err error) bool {
	var verifyErr *tls.CertificateVerificationError
	if errors.As(err, &verifyErr) {
		return true
	}
	var unknownAuthority x509.UnknownAuthorityError
	var unknownAuthorityPtr *x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) || errors.As(err, &unknownAuthorityPtr) {
		return true
	}
	var hostnameErr x509.HostnameError
	var hostnameErrPtr *x509.HostnameError
	if errors.As(err, &hostnameErr) || errors.As(err, &hostnameErrPtr) {
		return true
	}
	var invalidErr x509.CertificateInvalidError
	var invalidErrPtr *x509.CertificateInvalidError
	if errors.As(err, &invalidErr) || errors.As(err, &invalidErrPtr) {
		return true
	}
	var recordErr tls.RecordHeaderError
	var recordErrPtr *tls.RecordHeaderError
	if errors.As(err, &recordErr) || errors.As(err, &recordErrPtr) {
		return true
	}
	var alertErr tls.AlertError
	var alertErrPtr *tls.AlertError
	return errors.As(err, &alertErr) || errors.As(err, &alertErrPtr)
}

func sidebarIsNetworkError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

// ---------- 来源与工具接口 ----------

// SidebarSource 是后端登记的真实资料；URL 入库前已脱敏。
type SidebarSource struct {
	Kind     string
	Title    string
	URL      string
	Excerpt  string
	Location string
}

// SidebarPythonResult 是 agent 侧看到的沙箱结果。
type SidebarPythonResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Truncated bool
	TimedOut  bool
}

// SidebarPythonExecutor 由 server 用 executor 的一次性容器实现；不可用时
// 返回错误，调用方报告 blocked。
type SidebarPythonExecutor interface {
	RunPython(ctx context.Context, code string) (SidebarPythonResult, error)
}

// SidebarSearchHit 是一条公开搜索结果（元数据，不含正文）。
type SidebarSearchHit struct {
	Title       string
	URL         string
	Description string
}

// SidebarSearchProvider 抽象可控搜索后端；测试可注入 fake。
type SidebarSearchProvider interface {
	Search(ctx context.Context, query string, limit int) ([]SidebarSearchHit, error)
}

// SidebarToolbox 是注入侧边栏运行器的工具集合；字段为 nil 表示该工具不可用，
// 对应的 schema 也不会下发给模型。
type SidebarToolbox struct {
	Budget SidebarToolBudget
	Fetch  *SidebarFetcher
	Search SidebarSearchProvider
	Python SidebarPythonExecutor
}

// BudgetOr 返回生效预算。
func (tb *SidebarToolbox) BudgetOr() SidebarToolBudget {
	if tb == nil {
		return DefaultSidebarToolBudget()
	}
	return tb.Budget.normalized()
}

// Schemas 返回当前可用工具的定义。
func (tb *SidebarToolbox) Schemas() []llm.ToolSchema {
	if tb == nil {
		return nil
	}
	var out []llm.ToolSchema
	if tb.Fetch != nil {
		out = append(out, llm.ToolSchema{
			Name: "fetch_url",
			Description: "读取一个公开网页并返回正文摘要。只允许 http/https 公开地址；拒绝内网、回环、链路本地与元数据地址。" +
				"遇到登录墙时直接告知用户，不要反复尝试认证。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{"type": "string", "description": "完整公开 URL（http/https）"},
				},
				"required": []any{"url"},
			},
		})
	}
	if tb.Search != nil {
		out = append(out, llm.ToolSchema{
			Name: "search_web",
			Description: "公开网页搜索，返回标题/链接/摘要。查询词只能来自用户明确要查的内容，" +
				"不要把表单里的私密字段自动拼进查询。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "公开检索词"},
				},
				"required": []any{"query"},
			},
		})
	}
	if tb.Python != nil {
		out = append(out, llm.ToolSchema{
			Name: "run_python",
			Description: "在一次性无网络 Python 沙箱里做数据整理/计算（10 秒、1 CPU、256MiB、无网络、无宿主文件）。" +
				"只打印需要的结果；不要尝试访问网络或宿主机路径。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code": map[string]any{"type": "string", "description": "要执行的 Python 源码（最多 64KiB）"},
				},
				"required": []any{"code"},
			},
		})
	}
	return out
}

// ---------- 搜索后端（复用现有 web_search provider） ----------

// NewSidebarSearchProvider 用现有 web_search 配置构造受控搜索；未启用返回 nil。
func NewSidebarSearchProvider(opts WebSearchOpts) SidebarSearchProvider {
	if !opts.Enabled {
		return nil
	}
	return sidebarWebSearchProvider{cfg: actool.WebSearchConfig{
		Backend:         opts.Backend,
		BraveAPIKey:     opts.BraveKey,
		TavilyAPIKey:    opts.TavilyKey,
		DeepSeekBaseURL: opts.DeepSeekBaseURL,
		DeepSeekAPIKey:  opts.DeepSeekAPIKey,
		DeepSeekModel:   opts.DeepSeekModel,
		Proxy:           opts.Proxy,
	}}
}

type sidebarWebSearchProvider struct {
	cfg actool.WebSearchConfig
}

func (p sidebarWebSearchProvider) Search(ctx context.Context, query string, limit int) ([]SidebarSearchHit, error) {
	results, err := actool.WebSearchProbe(ctx, p.cfg, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SidebarSearchHit, 0, len(results))
	for _, r := range results {
		out = append(out, SidebarSearchHit{Title: r.Title, URL: r.URL, Description: r.Description})
	}
	return out, nil
}

// ---------- Fetch ----------

const (
	sidebarFetchMaxTextRunes = 16000
	sidebarFetchMaxURLRunes  = 4096
	sidebarLoginWallMessage  = "目标返回登录墙（HTTP 401/403）。不要反复尝试登录；请让用户粘贴正文或上传截图。"
)

var (
	sidebarBlockedCIDRs = mustSidebarCIDRs(
		"100.64.0.0/10", // CGNAT
		"192.0.0.0/24",  // IETF 协议分配
		"198.18.0.0/15", // 基准测试
		"240.0.0.0/4",   // 保留
		"64:ff9b::/96",  // NAT64 内嵌 IPv4
		"2002::/16",     // 6to4 内嵌 IPv4
	)
)

func mustSidebarCIDRs(raw ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic("sidebar: bad cidr " + s)
		}
		out = append(out, n)
	}
	return out
}

type sidebarIPResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

type sidebarDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// sideBarFetchResult 是给模型看的一次抓取结果。
type SidebarFetchResult struct {
	FinalURL  string
	Status    int
	Title     string
	Text      string
	Truncated bool
	LoginWall bool
}

// SidebarFetcher 是独立出站实现；构造后只读，可被同一轮运行复用。
type SidebarFetcher struct {
	budget   SidebarToolBudget
	resolver sidebarIPResolver
	client   *http.Client
}

// NewSidebarFetcher 构造生产用 Fetcher：禁用代理、无 Cookie Jar、TLS 校验开启。
func NewSidebarFetcher(b SidebarToolBudget) *SidebarFetcher {
	b = b.normalized()
	f := &SidebarFetcher{budget: b, resolver: net.DefaultResolver}
	base := &net.Dialer{Timeout: b.FetchTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           sidebarValidatingDialContext(net.DefaultResolver, base),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: b.FetchTimeout,
		DisableKeepAlives:     true,
	}
	f.client = &http.Client{Transport: tr, Timeout: b.FetchTimeout, Jar: nil}
	f.client.CheckRedirect = f.checkRedirect
	return f
}

// newSidebarTestFetcher 只供测试注入 resolver/transport；生产不暴露 localhost
// 例外或调试开关。
func newSidebarTestFetcher(b SidebarToolBudget, res sidebarIPResolver, rt http.RoundTripper) *SidebarFetcher {
	b = b.normalized()
	f := &SidebarFetcher{budget: b, resolver: res}
	f.client = &http.Client{Transport: rt, Timeout: b.FetchTimeout, Jar: nil}
	f.client.CheckRedirect = f.checkRedirect
	return f
}

func sidebarValidatingDialContext(res sidebarIPResolver, base sidebarDialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSidebarURLBlocked, err)
		}
		var target string
		if ip := net.ParseIP(host); ip != nil {
			if err := sidebarValidateIP(ip); err != nil {
				return nil, err
			}
			target = ip.String()
		} else {
			addrs, err := res.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("sidebar: dns lookup failed: %w", err)
			}
			if len(addrs) == 0 {
				return nil, fmt.Errorf("%w: no address for %s", ErrSidebarURLBlocked, host)
			}
			for _, a := range addrs {
				if err := sidebarValidateIP(a.IP); err != nil {
					return nil, err
				}
			}
			target = addrs[0].IP.String()
		}
		return base.DialContext(ctx, network, net.JoinHostPort(target, port))
	}
}

// sidebarValidateIP 是纯函数内核：拒绝回环、私网、链路本地、元数据、保留段与
// IPv4-mapped IPv6。
func sidebarValidateIP(ip net.IP) error {
	if ip == nil {
		return fmt.Errorf("%w: nil ip", ErrSidebarURLBlocked)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	blocked := ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast()
	if blocked {
		return fmt.Errorf("%w: %s", ErrSidebarURLBlocked, ip)
	}
	for _, n := range sidebarBlockedCIDRs {
		if n.Contains(ip) {
			return fmt.Errorf("%w: %s", ErrSidebarURLBlocked, ip)
		}
	}
	return nil
}

// SidebarValidateFetchURL 校验协议、userinfo、主机与字面 IP；域名解析在
// DialContext / 预检阶段完成。
func SidebarValidateFetchURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || utf8.RuneCountInString(raw) > sidebarFetchMaxURLRunes {
		return nil, fmt.Errorf("%w: empty or too long", ErrSidebarURLBlocked)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: parse: %v", ErrSidebarURLBlocked, err)
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q", ErrSidebarURLBlocked, u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: userinfo not allowed", ErrSidebarURLBlocked)
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: missing host", ErrSidebarURLBlocked)
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{".localhost", ".local", ".internal", ".home.arpa"} {
		if host == strings.TrimPrefix(suffix, ".") || strings.HasSuffix(host, suffix) {
			return nil, fmt.Errorf("%w: private hostname %q", ErrSidebarURLBlocked, host)
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := sidebarValidateIP(ip); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (f *SidebarFetcher) validateHost(ctx context.Context, host string) error {
	if ip := net.ParseIP(host); ip != nil {
		return sidebarValidateIP(ip)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := f.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("sidebar: dns lookup failed: %w", err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: no address for %s", ErrSidebarURLBlocked, host)
	}
	for _, a := range addrs {
		if err := sidebarValidateIP(a.IP); err != nil {
			return err
		}
	}
	return nil
}

func (f *SidebarFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > f.budget.FetchMaxRedirects {
		return fmt.Errorf("%w: %d hops", ErrSidebarTooManyRedirects, len(via))
	}
	u, err := SidebarValidateFetchURL(req.URL.String())
	if err != nil {
		return err
	}
	return f.validateHost(req.Context(), u.Hostname())
}

// Fetch 抓取一个公开页面。401/403/登录墙不重试，只返回明确提示。
func (f *SidebarFetcher) Fetch(ctx context.Context, rawURL string) (SidebarFetchResult, error) {
	var res SidebarFetchResult
	if f == nil || f.client == nil {
		return res, errors.New("sidebar: fetch client unavailable")
	}
	u, err := SidebarValidateFetchURL(rawURL)
	if err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(ctx, f.budget.FetchTimeout)
	defer cancel()
	if err := f.validateHost(ctx, u.Hostname()); err != nil {
		return res, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return res, sidebarSafeFetchError(err, u.String())
	}
	req.Header.Set("User-Agent", "CTFTutor-SidebarFetch/1.0 (+public-read-only)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,application/json;q=0.8")
	resp, err := f.client.Do(req)
	if err != nil {
		return res, sidebarSafeFetchError(err, u.String())
	}
	defer resp.Body.Close()

	res.Status = resp.StatusCode
	if resp.Request != nil && resp.Request.URL != nil {
		res.FinalURL = SidebarRedactURL(resp.Request.URL.String())
	} else {
		res.FinalURL = SidebarRedactURL(u.String())
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		res.LoginWall = true
		res.Text = sidebarLoginWallMessage
		return res, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return res, fmt.Errorf("sidebar: fetch HTTP %d", resp.StatusCode)
	}

	media := strings.TrimSpace(strings.ToLower(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if media == "" {
		media = "text/plain"
	}
	isHTML := media == "text/html" || media == "application/xhtml+xml"
	if !isHTML && !strings.HasPrefix(media, "text/") && media != "application/json" && media != "application/xml" {
		return res, fmt.Errorf("%w: %s", ErrSidebarUnsupportedContent, media)
	}

	body, truncated, err := sidebarReadLimited(resp.Body, f.budget.FetchMaxBytes)
	if err != nil {
		return res, err
	}
	var title, text string
	if isHTML {
		title, text = sidebarExtractHTML(body)
	} else {
		text = string(body)
	}
	text = sidebarNormalizeWhitespace(text)
	title = SidebarRedactText(title)
	text = SidebarRedactText(text)
	if sidebarLooksLikeLoginWall(title, text) {
		res.LoginWall = true
	}
	res.Title = sidebarClipRunes(strings.TrimSpace(title), 200)
	res.Text = sidebarClipRunes(text, sidebarFetchMaxTextRunes)
	res.Truncated = truncated || utf8.RuneCountInString(text) > sidebarFetchMaxTextRunes
	return res, nil
}

// ---------- 脱敏与文本处理 ----------

// SidebarRedactURL 去掉 userinfo、query 与 fragment，供入库与日志使用。
func SidebarRedactURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return sidebarClipRunes(u.String(), 512)
}

// sidebarSensitivePatterns 只做保守的凭据字面量脱敏：URL/正文/工具输出在进入
// 模型、来源摘录和活动日志前统一处理。
var sidebarSensitivePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}`),
	regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|password|passwd|secret)\b\s*[:=]\s*["']?[^\s"'<>]{6,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{5,}`),
}

// SidebarRedactText 把常见凭据形态替换为占位符；宁可多脱敏，不把疑似秘密
// 写进来源摘录或模型输入。
func SidebarRedactText(s string) string {
	for _, re := range sidebarSensitivePatterns {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasPrefix(strings.ToLower(m), "bearer") {
				return m[:len("bearer")] + " [redacted]"
			}
			if idx := strings.IndexAny(m, ":="); idx > 0 {
				return m[:idx+1] + " [redacted]"
			}
			return "[redacted]"
		})
	}
	return s
}

func sidebarReadLimited(r io.Reader, max int64) ([]byte, bool, error) {
	if max <= 0 {
		max = 2 << 20
	}
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > max {
		return data[:max], true, nil
	}
	return data, false, nil
}

func sidebarExtractHTML(body []byte) (title, text string) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return "", string(body)
	}
	var titleBuf, textBuf strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "template", "svg":
				return
			}
			if n.Data == "title" && titleBuf.Len() == 0 {
				if c := n.FirstChild; c != nil && c.Type == html.TextNode {
					titleBuf.WriteString(c.Data)
				}
			}
		}
		if n.Type == html.TextNode {
			textBuf.WriteString(n.Data)
			textBuf.WriteByte(' ')
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return strings.TrimSpace(titleBuf.String()), textBuf.String()
}

func sidebarNormalizeWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

func sidebarLooksLikeLoginWall(title, text string) bool {
	probe := strings.ToLower(title + " " + sidebarClipRunes(text, 4000))
	for _, marker := range []string{
		"please log in", "please login", "sign in to continue",
		"log in to continue", "login required", "请先登录", "请登录后", "登录后继续",
	} {
		if strings.Contains(probe, marker) {
			return true
		}
	}
	return false
}

func sidebarClipRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}

func sidebarTruncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// ---------- 限流事件日志 ----------

// SidebarToolEventInput 返回 tool_started 的脱敏输入摘要；工具日志禁止输出
// chain-of-thought、原始代码或任何秘密。
func SidebarToolEventInput(name string, input map[string]any) map[string]any {
	switch name {
	case "fetch_url":
		raw, _ := input["url"].(string)
		return map[string]any{"url": SidebarRedactURL(raw)}
	case "search_web":
		q, _ := input["query"].(string)
		return map[string]any{"query": sidebarClipRunes(SidebarRedactText(strings.TrimSpace(q)), 120)}
	case "run_python":
		code, _ := input["code"].(string)
		return map[string]any{"codeChars": utf8.RuneCountInString(code)}
	default:
		return map[string]any{}
	}
}

// sidebarToolStartedSummary 生成 tool_started/tool_finished 的单行脱敏摘要。
func sidebarToolStartedSummary(name string, input map[string]any) string {
	switch name {
	case "fetch_url":
		raw, _ := input["url"].(string)
		if u := SidebarRedactURL(raw); u != "" {
			return "fetch_url " + u
		}
		return "fetch_url"
	case "search_web":
		q, _ := input["query"].(string)
		return "search_web " + sidebarClipRunes(SidebarRedactText(strings.TrimSpace(q)), 120)
	case "run_python":
		code, _ := input["code"].(string)
		return fmt.Sprintf("run_python %d 字符代码", utf8.RuneCountInString(code))
	default:
		return sidebarClipRunes(name, 64)
	}
}

// sidebarToolInputMap 把模型参数解析成 map 便于生成脱敏摘要。
func sidebarToolInputMap(raw []byte) map[string]any {
	var m map[string]any
	if len(raw) == 0 {
		return map[string]any{}
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return map[string]any{}
	}
	return m
}
