package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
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

// 每次运行的会话 MCP 中继（计划 2026-11-20 U5 / KTD1 / KTD6）。
//
// 客户端进程只连本机回环中继，中继把 JSON-RPC 原样转发到平台固定的受限工具端点：
//   - 只监听 127.0.0.1，端口随机；不写任何路由表；
//   - 每运行一枚随机本机密钥，只放在本次运行的 MCP 配置里，不进 argv；
//   - 目标地址在构造时固定，运行期不接受请求带 URL 或改目标；
//   - 请求必须是本会话（session_id/epoch 一致），跨 session 一律拒绝；
//   - 平台会话令牌只存在中继内存，转发时才加到上游请求上。

const (
	relayPath         = "/mcp"
	relayMaxBodyBytes = 8 << 20
	relayLocalKeyLen  = 32
)

var ErrRelayKeyTooShort = errors.New("中继本机密钥至少 32 字符")

// MCPRelayOptions 是一次运行的中继配置。LocalKey 为空时随机生成。
type MCPRelayOptions struct {
	PlatformURL   string
	PlatformToken string
	SessionID     int64
	Epoch         int64
	LocalKey      string
	MaxBodyBytes  int64
}

// MCPRelay 是回环 MCP 代理。Close 幂等。
type MCPRelay struct {
	upstream *url.URL
	token    string
	session  int64
	epoch    int64
	key      string
	maxBody  int64
	ln       net.Listener
	srv      *http.Server
	client   *http.Client
}

// NewMCPRelay 校验上游地址并开始监听 127.0.0.1。上游必须是 http(s) 且不带凭据/query。
func NewMCPRelay(opts MCPRelayOptions) (*MCPRelay, error) {
	upstream, err := url.Parse(strings.TrimSpace(opts.PlatformURL))
	if err != nil || upstream.Scheme == "" || upstream.Host == "" {
		return nil, errors.New("平台 MCP 端点需要 scheme 与 host")
	}
	if upstream.Scheme != "http" && upstream.Scheme != "https" {
		return nil, errors.New("平台 MCP 端点仅支持 http/https")
	}
	if upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
		return nil, errors.New("平台 MCP 端点不能内嵌凭据或 query")
	}
	if opts.SessionID <= 0 || opts.Epoch <= 0 {
		return nil, errors.New("中继需要 session_id 与 epoch")
	}
	key := strings.TrimSpace(opts.LocalKey)
	if key == "" {
		buf := make([]byte, relayLocalKeyLen)
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		key = hex.EncodeToString(buf)
	} else if len(key) < relayLocalKeyLen {
		return nil, ErrRelayKeyTooShort
	}
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = relayMaxBodyBytes
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &MCPRelay{
		upstream: upstream, token: opts.PlatformToken, session: opts.SessionID, epoch: opts.Epoch,
		key: key, maxBody: maxBody, ln: ln,
		client: &http.Client{Timeout: 120 * time.Second},
	}
	r.srv = &http.Server{Handler: http.HandlerFunc(r.handle), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = r.srv.Serve(ln) }()
	return r, nil
}

// URL 是客户端应写入 MCP 配置的地址；key 通过 Authorization 头传入。
func (r *MCPRelay) URL() string {
	return "http://" + r.ln.Addr().String() + relayPath
}

// Key 只用于写本次运行的 MCP 配置，不写日志。
func (r *MCPRelay) Key() string { return r.key }

// Addr 便于测试断言只监听回环地址。
func (r *MCPRelay) Addr() net.Addr { return r.ln.Addr() }

func (r *MCPRelay) Close() error {
	if r == nil || r.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return r.srv.Shutdown(ctx)
}

func (r *MCPRelay) handle(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeRelayErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	if req.URL.Path != relayPath {
		writeRelayErr(w, http.StatusNotFound, "路径不存在")
		return
	}
	// Host 头必须是回环：挡住把回环服务暴露给外部域名的 DNS rebinding 场景。
	if !relayHostLoopback(req.Host) {
		writeRelayErr(w, http.StatusForbidden, "只接受回环访问")
		return
	}
	if !r.authOK(req.Header.Get("Authorization")) {
		writeRelayErr(w, http.StatusUnauthorized, "中继密钥无效")
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, r.maxBody+1))
	if err != nil {
		writeRelayErr(w, http.StatusBadRequest, "读取请求失败")
		return
	}
	if int64(len(body)) > r.maxBody {
		writeRelayErr(w, http.StatusRequestEntityTooLarge, "请求体超出上限")
		return
	}
	if !r.sessionMatches(body) {
		writeRelayErr(w, http.StatusForbidden, "会话不匹配")
		return
	}
	upReq, err := http.NewRequestWithContext(req.Context(), http.MethodPost, r.upstream.String(), bytes.NewReader(body))
	if err != nil {
		writeRelayErr(w, http.StatusBadGateway, "构造上游请求失败")
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+r.token)
	upReq.Header.Set("X-CTF-Run-Session", strconv.FormatInt(r.session, 10))
	upReq.Header.Set("X-CTF-Run-Epoch", strconv.FormatInt(r.epoch, 10))
	resp, err := r.client.Do(upReq)
	if err != nil {
		writeRelayErr(w, http.StatusBadGateway, "平台工具端点不可达")
		return
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, r.maxBody))
	if err != nil {
		writeRelayErr(w, http.StatusBadGateway, "读取上游响应失败")
		return
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

// authOK 用常量时间比较本机密钥，避免逐字节时序差分。
func (r *MCPRelay) authOK(header string) bool {
	h := strings.TrimSpace(header)
	if !strings.HasPrefix(h, "Bearer ") {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	return subtle.ConstantTimeCompare([]byte(got), []byte(r.key)) == 1
}

// sessionMatches 拒绝携带其它 session/epoch 的请求。只检查顶层与 params 两处：
// 平台以令牌定身份，这里只挡住「借本机中继访问别的会话」的显式尝试。
func (r *MCPRelay) sessionMatches(body []byte) bool {
	var probe struct {
		SessionID json.RawMessage `json:"session_id"`
		Session   json.RawMessage `json:"sessionId"`
		Epoch     json.RawMessage `json:"epoch"`
		Params    json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		// 非 JSON 体交给平台判定；中继不做协议翻译。
		return true
	}
	if !relayIDMatches(probe.SessionID, r.session) || !relayIDMatches(probe.Session, r.session) {
		return false
	}
	if !relayIDMatches(probe.Epoch, r.epoch) {
		return false
	}
	if len(probe.Params) > 0 {
		var params struct {
			SessionID json.RawMessage `json:"session_id"`
			Epoch     json.RawMessage `json:"epoch"`
		}
		if json.Unmarshal(probe.Params, &params) == nil {
			if !relayIDMatches(params.SessionID, r.session) || !relayIDMatches(params.Epoch, r.epoch) {
				return false
			}
		}
	}
	return true
}

// relayIDMatches 在字段缺省（null/空）时放行；出现时必须与本次运行一致。
func relayIDMatches(raw json.RawMessage, want int64) bool {
	if len(raw) == 0 {
		return true
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	switch t := v.(type) {
	case nil:
		return true
	case float64:
		return int64(t) == want
	case string:
		if strings.TrimSpace(t) == "" {
			return true
		}
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return err == nil && n == want
	default:
		return false
	}
}

func writeRelayErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprintf("本机中继: %s", msg)})
}

// relayHostLoopback 判断 Host 头（可能带端口）是否是回环地址。
func relayHostLoopback(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return isLoopbackHost(host)
}
