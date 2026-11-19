package probe

import (
	"context"
	"net"
	"testing"
)

// port_open 命中授权目标时使用注入的 dialer（而非直连）。回环恒放行，无需 scope。
func TestPortOpenUsesInjectedDialer(t *testing.T) {
	var gotAddr string
	called := false
	dial := func(_ context.Context, network, addr string) (net.Conn, error) {
		called = true
		gotAddr = addr
		if network != "tcp" {
			t.Errorf("network = %q, want tcp", network)
		}
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	p := Probe{ID: "p1", Type: TypePortOpen, Spec: map[string]any{"host": "127.0.0.1", "port": 8080}}
	ctx := WithDialer(context.Background(), dial)
	res, err := Run(ctx, p, t.TempDir())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !called {
		t.Fatal("注入的 dialer 未被调用")
	}
	if gotAddr != "127.0.0.1:8080" {
		t.Fatalf("dial addr = %q, want 127.0.0.1:8080", gotAddr)
	}
	if !res.Pass {
		t.Fatalf("res.Pass = false, want true (observed=%q error=%q)", res.Observed, res.Error)
	}
}

// 未授权目标必须在拨号之前被 AllowedTarget 拒绝——注入的 dialer 绝不能被调用。
// 这是「VPN 不是 ScopeGuard 旁路」的探针层负例（设计 §4 / §9）。
func TestPortOpenRejectsUnauthorizedBeforeDial(t *testing.T) {
	called := false
	dial := func(_ context.Context, _, _ string) (net.Conn, error) {
		called = true
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	// 空 scope：只放行回环。10.99.0.5 非回环 → 拒绝。
	p := Probe{ID: "p2", Type: TypePortOpen, Spec: map[string]any{
		"host": "10.99.0.5", "port": 8080, "scope": []any{},
	}}
	ctx := WithDialer(context.Background(), dial)
	res, _ := Run(ctx, p, t.TempDir())
	if called {
		t.Fatal("未授权目标竟触发了 dialer——许可判定被绕过")
	}
	if res.Pass {
		t.Fatal("未授权目标 res.Pass = true, want false")
	}
}

// 无注入 dialer 时 port_open 走直连（存量行为）：真实回环监听可连通。
func TestPortOpenDirectLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	p := Probe{ID: "p3", Type: TypePortOpen, Spec: map[string]any{"host": "127.0.0.1", "port": port}}
	res, err := Run(context.Background(), p, t.TempDir())
	if err != nil || !res.Pass {
		t.Fatalf("direct loopback: pass=%v err=%v observed=%q", res.Pass, err, res.Observed)
	}
}

func TestWithDialerNil(t *testing.T) {
	ctx := WithDialer(context.Background(), nil)
	if dialerFrom(ctx) != nil {
		t.Fatal("WithDialer(nil) 不应注入 dialer")
	}
}

func TestWithProxyEnvRoundTrip(t *testing.T) {
	if proxyEnvFrom(context.Background()) != nil {
		t.Fatal("基础 ctx 不应有代理环境")
	}
	if proxyEnvFrom(WithProxyEnv(context.Background(), nil)) != nil {
		t.Fatal("WithProxyEnv(nil) 不应注入")
	}
	env := []string{"ALL_PROXY=socks5://10.99.0.3:1080", "HTTPS_PROXY=http://127.0.0.1:8788"}
	got := proxyEnvFrom(WithProxyEnv(context.Background(), env))
	if len(got) != len(env) {
		t.Fatalf("proxyEnv len = %d, want %d", len(got), len(env))
	}
	for i := range env {
		if got[i] != env[i] {
			t.Fatalf("proxyEnv[%d] = %q, want %q", i, got[i], env[i])
		}
	}
}
