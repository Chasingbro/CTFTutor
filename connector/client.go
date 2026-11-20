package connector

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MaxControlWait 是控制通道长轮询的服务端上限，也作为客户端 wait 的钳制值。
const MaxControlWait = 25 * time.Second

const (
	// httpTimeout 覆盖一次最长长轮询 + 传输开销；单次调用另有更短的 ctx 超时。
	httpTimeout = MaxControlWait + 15*time.Second
	maxBodySize = 4 << 20
)

// PlatformError 是平台返回的非 2xx 响应；只保留状态码、错误码与消息，不含请求头。
type PlatformError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *PlatformError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("平台返回 %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("平台返回 %d: %s", e.StatusCode, e.Message)
}

// IsConnectorRevoked 判断错误是否是「设备已被撤销/令牌失效」，供 serve 给出可定位退出原因。
func IsConnectorRevoked(err error) bool {
	var pe *PlatformError
	if !errors.As(err, &pe) {
		return false
	}
	return pe.Code == "connector_revoked" || pe.Code == "connector_token_invalid" ||
		pe.StatusCode == http.StatusUnauthorized || pe.StatusCode == http.StatusNotFound
}

// ClientOptions 是连接器客户端配置。BaseURL 只接受 https，或显式确认的回环 http。
type ClientOptions struct {
	BaseURL                string
	Token                  string
	AllowPlaintextLoopback bool
	HTTPClient             *http.Client
}

// Client 通过主动 HTTP 轮询访问平台，不监听本机端口。
type Client struct {
	base  *url.URL
	token string
	http  *http.Client
}

// ValidateBaseURL 拒绝非回环明文 HTTP、内嵌凭据、query/fragment 与非 http(s) scheme。
func ValidateBaseURL(raw string, allowPlaintextLoopback bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("平台地址需要 scheme 与 host")
	}
	if u.User != nil {
		return nil, errors.New("平台地址不能内嵌凭据")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("平台地址不能带 query 或 fragment")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("%w: %s", ErrPlaintextNonLoopback, u.Host)
		}
		if !allowPlaintextLoopback {
			return nil, errors.New("回环地址使用 http 必须显式确认（-allow-plaintext-loopback）")
		}
	default:
		return nil, errors.New("平台地址仅支持 http/https")
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewClient 校验地址并构造带重定向守卫的客户端；TLS 校验始终开启。
func NewClient(opts ClientOptions) (*Client, error) {
	base, err := ValidateBaseURL(opts.BaseURL, opts.AllowPlaintextLoopback)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: httpTimeout}
	if opts.HTTPClient != nil {
		// 复制一份，避免改写调用方共享的 client。
		copied := *opts.HTTPClient
		if copied.Timeout == 0 {
			copied.Timeout = httpTimeout
		}
		hc = &copied
	}
	if tr, ok := hc.Transport.(*http.Transport); ok && tr != nil && tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		return nil, ErrInsecureTLS
	}
	origin := base
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("重定向次数过多")
		}
		if !strings.EqualFold(req.URL.Host, origin.Host) {
			return ErrCrossHostRedirect
		}
		// 只允许同 host，且不允许从 https 降级到明文 http。
		if strings.EqualFold(origin.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("拒绝从 https 降级到 http 的重定向")
		}
		return nil
	}
	if hc.Transport == nil {
		hc.Transport = defaultTransport()
	}
	return &Client{base: base, token: strings.TrimSpace(opts.Token), http: hc}, nil
}

func defaultTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return tr
}

// TokenHint 只用于日志定位，避免把整枚 token 打进终端。
func (c *Client) TokenHint() string {
	if len(c.token) > 4 {
		return c.token[len(c.token)-4:]
	}
	if c.token == "" {
		return ""
	}
	return "****"
}

func (c *Client) endpoint(path string) string {
	return strings.TrimSuffix(c.base.String(), "/") + path
}

func (c *Client) post(ctx context.Context, path string, in, out any, timeout time.Duration) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CTF-Connector-Protocol", strconv.Itoa(ProtocolVersion))
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return decodePlatformError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("解析平台响应失败: %w", err)
	}
	return nil
}

func decodePlatformError(status int, data []byte) error {
	var body ErrorResponse
	_ = json.Unmarshal(data, &body)
	msg := strings.TrimSpace(body.Error)
	if msg == "" {
		msg = strings.TrimSpace(string(data))
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return &PlatformError{StatusCode: status, Code: body.Code, Message: msg}
}

// PairingPreview 在兑换前取账户与部署指纹；不消耗配对码。
func (c *Client) PairingPreview(ctx context.Context, code string) (*PairingPreview, error) {
	var out PairingPreview
	err := c.post(ctx, "/api/agenthub/connector/pair/preview",
		PairingPreviewRequest{ProtocolVersion: ProtocolVersion, Code: code}, &out, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// RedeemPairing 兑换配对码（单次），返回携带一次性长期 token 的响应。
func (c *Client) RedeemPairing(ctx context.Context, req PairRedeemRequest) (*PairRedeemResponse, error) {
	if req.ProtocolVersion == 0 {
		req.ProtocolVersion = ProtocolVersion
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var out PairRedeemResponse
	if err := c.post(ctx, "/api/agenthub/connector/pair", req, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Heartbeat(ctx context.Context) (*HeartbeatResponse, error) {
	var out HeartbeatResponse
	err := c.post(ctx, "/api/agenthub/connector/heartbeat",
		HeartbeatRequest{ProtocolVersion: ProtocolVersion}, &out, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Control 长轮询领取命令；wait 被钳制在 [0, MaxControlWait]。
func (c *Client) Control(ctx context.Context, afterID int64, wait time.Duration) (*ControlResponse, error) {
	if wait < 0 {
		wait = 0
	}
	if wait > MaxControlWait {
		wait = MaxControlWait
	}
	var out ControlResponse
	err := c.post(ctx, "/api/agenthub/connector/control",
		ControlRequest{ProtocolVersion: ProtocolVersion, AfterID: afterID, WaitMS: int(wait / time.Millisecond)},
		&out, wait+10*time.Second)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Ack(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	req := AckRequest{ProtocolVersion: ProtocolVersion, CommandIDs: ids}
	if err := req.Validate(); err != nil {
		return err
	}
	return c.post(ctx, "/api/agenthub/connector/ack", req, nil, 10*time.Second)
}
