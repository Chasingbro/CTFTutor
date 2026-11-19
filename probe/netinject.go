package probe

import (
	"context"
	"net"
)

// 本文件给探针引擎加可选的网络注入点（设计稿 §2.2 / §8 P2）。VPN 只改「怎么到达」
// （路径），不改「是否允许」（许可）：port_open 的 AllowedTarget 判定仍在拨号之前、
// 逻辑不动；predicate 的代理环境仅在存在活跃 VPN 时注入，无 VPN 时逐字节保持现状。

// DialFunc 与 net.Dialer.DialContext 同签名。port_open 在 AllowedTarget 通过后用它
// 拨号；nil 表示直连（存量行为）。注入方（server）按 host 选 VPN SOCKS 出口。
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type dialKey struct{}

// WithDialer 把 per-host 拨号器注入 ctx，供 port_open 使用。fn=nil 时原样返回 ctx。
func WithDialer(ctx context.Context, fn DialFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, dialKey{}, fn)
}

func dialerFrom(ctx context.Context) DialFunc {
	fn, _ := ctx.Value(dialKey{}).(DialFunc)
	return fn
}

type proxyEnvKey struct{}

// WithProxyEnv 给 predicate 子进程追加代理环境（HTTP(S)_PROXY/ALL_PROXY + CA 信任）。
// 仅在存在活跃 VPN 连接时由 server 注入；空列表原样返回 ctx，predicate 环境不变。
func WithProxyEnv(ctx context.Context, env []string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, proxyEnvKey{}, env)
}

func proxyEnvFrom(ctx context.Context) []string {
	v, _ := ctx.Value(proxyEnvKey{}).([]string)
	return v
}
