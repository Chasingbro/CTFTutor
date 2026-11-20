package connector

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 每次运行的会话 MCP 中继：回环监听、随机本机密钥、固定上游、session 一致性。

func TestMCPRelayForwardsOnlyToFixedUpstream(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotEpoch, gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotEpoch = r.Header.Get("X-CTF-Run-Epoch")
		gotBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer upstream.Close()

	relay, err := NewMCPRelay(MCPRelayOptions{
		PlatformURL: upstream.URL + "/mcp", PlatformToken: "platform-session-token",
		SessionID: 7, Epoch: 2,
	})
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	defer relay.Close()

	addr, ok := relay.Addr().(interface{ String() string })
	if !ok || !strings.HasPrefix(addr.String(), "127.0.0.1:") {
		t.Fatalf("中继必须只监听回环: %v", relay.Addr())
	}
	if len(relay.Key()) < relayLocalKeyLen {
		t.Fatalf("本机密钥过短: %d", len(relay.Key()))
	}
	other, err := NewMCPRelay(MCPRelayOptions{
		PlatformURL: upstream.URL + "/mcp", PlatformToken: "platform-session-token",
		SessionID: 7, Epoch: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.Key() == relay.Key() {
		t.Fatal("每运行的本机密钥必须随机")
	}

	req, _ := http.NewRequest("POST", relay.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+relay.Key())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("relay call: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("转发响应 = %d %s", resp.StatusCode, body)
	}
	mu.Lock()
	auth, epoch, forwarded := gotAuth, gotEpoch, gotBody
	mu.Unlock()
	if auth != "Bearer platform-session-token" {
		t.Fatalf("上游应收到平台会话令牌，而不是本机密钥: %q", auth)
	}
	if epoch != "2" {
		t.Fatalf("上游应收到 epoch 头: %q", epoch)
	}
	if strings.Contains(auth, relay.Key()) {
		t.Fatal("本机密钥不得转发到平台")
	}
	if !strings.Contains(forwarded, "tools/list") {
		t.Fatalf("正文未原样转发: %s", forwarded)
	}
}

func TestMCPRelayRejectsForeignCallers(t *testing.T) {
	upstreamHits := 0
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
	}))
	defer upstream.Close()
	relay, err := NewMCPRelay(MCPRelayOptions{PlatformURL: upstream.URL + "/mcp", PlatformToken: "t", SessionID: 3, Epoch: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()

	post := func(body, key string) (*http.Response, error) {
		req, _ := http.NewRequest("POST", relay.URL(), strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		return http.DefaultClient.Do(req)
	}

	if resp, err := post(`{}`, "wrong-key-wrong-key-wrong-key-wrong!"); err != nil || resp.StatusCode != 401 {
		t.Fatalf("错误密钥应 401: %v %v", resp, err)
	}
	if resp, err := post(`{}`, ""); err != nil || resp.StatusCode != 401 {
		t.Fatalf("缺密钥应 401: %v %v", resp, err)
	}
	req, _ := http.NewRequest("GET", relay.URL(), nil)
	req.Header.Set("Authorization", "Bearer "+relay.Key())
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 405 {
		t.Fatalf("GET 应 405: %v %v", resp, err)
	}
	other, _ := http.NewRequest("POST", strings.Replace(relay.URL(), "/mcp", "/other", 1), strings.NewReader(`{}`))
	other.Header.Set("Authorization", "Bearer "+relay.Key())
	if resp, err := http.DefaultClient.Do(other); err != nil || resp.StatusCode != 404 {
		t.Fatalf("其他路径应 404: %v %v", resp, err)
	}
	// 跨 session / 跨 epoch 的请求一律拒绝。
	if resp, err := post(`{"session_id":9}`, relay.Key()); err != nil || resp.StatusCode != 403 {
		t.Fatalf("跨 session 应 403: %v %v", resp, err)
	}
	if resp, err := post(`{"epoch":5}`, relay.Key()); err != nil || resp.StatusCode != 403 {
		t.Fatalf("跨 epoch 应 403: %v %v", resp, err)
	}
	if resp, err := post(`{"params":{"session_id":9}}`, relay.Key()); err != nil || resp.StatusCode != 403 {
		t.Fatalf("params 跨 session 应 403: %v %v", resp, err)
	}
	// 外部 Host 头（DNS rebinding）拒绝。
	hostReq, _ := http.NewRequest("POST", relay.URL(), strings.NewReader(`{}`))
	hostReq.Host = "evil.example.com"
	hostReq.Header.Set("Authorization", "Bearer "+relay.Key())
	if resp, err := http.DefaultClient.Do(hostReq); err != nil || resp.StatusCode != 403 {
		t.Fatalf("外部 Host 应 403: %v %v", resp, err)
	}
	// 本会话且无 session 字段的请求放行到上游。
	if resp, err := post(`{"jsonrpc":"2.0"}`, relay.Key()); err != nil || resp.StatusCode != 200 {
		t.Fatalf("本会话请求应放行: %v %v", resp, err)
	}
	mu.Lock()
	hits := upstreamHits
	mu.Unlock()
	if hits != 1 {
		t.Fatalf("被拒请求不应到达上游: hits=%d", hits)
	}
}

func TestMCPRelayValidatesOptions(t *testing.T) {
	if _, err := NewMCPRelay(MCPRelayOptions{PlatformURL: "ftp://x/mcp", SessionID: 1, Epoch: 1}); err == nil {
		t.Fatal("非 http(s) 上游应被拒")
	}
	if _, err := NewMCPRelay(MCPRelayOptions{PlatformURL: "http://u:p@127.0.0.1/mcp", SessionID: 1, Epoch: 1}); err == nil {
		t.Fatal("内嵌凭据的上游应被拒")
	}
	if _, err := NewMCPRelay(MCPRelayOptions{PlatformURL: "http://127.0.0.1/mcp", SessionID: 1, Epoch: 1, LocalKey: "short"}); err == nil {
		t.Fatal("过短的本机密钥应被拒")
	}
	if _, err := NewMCPRelay(MCPRelayOptions{PlatformURL: "http://127.0.0.1/mcp"}); err == nil {
		t.Fatal("缺 session/epoch 应被拒")
	}
}

// 协议对象只暴露非秘密字段，String 打码令牌。
func TestRunMCPPayloadDoesNotExposeToken(t *testing.T) {
	p := RunMCPPayload{URL: "http://x/mcp", Token: "secret-token-value"}
	if strings.Contains(p.String(), "secret-token-value") {
		t.Fatalf("String 必须打码: %s", p.String())
	}
	raw, _ := json.Marshal(RunStartPayload{SessionID: 1, Epoch: 1, Argv: []string{"x"}})
	if !strings.Contains(string(raw), "session_id") {
		t.Fatalf("载荷字段名变化: %s", raw)
	}
}
