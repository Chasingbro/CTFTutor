package server

import (
	"fmt"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform"
	"github.com/Autumn-27/artex/platform/ctf2"
	"github.com/Autumn-27/artex/platform/ctf2adapt"
)

// adapterKeyFor 决定账号走哪个适配器。空 platform 列按 ctf2 兜底：
// D2 存量行早于 adapter_id 列存在，不能因为放宽约束就把它们判成未知平台。
func (s *Server) adapterKeyFor(a db.PlatformAccount) string {
	if a.Platform == "" {
		return "ctf2"
	}
	return a.Platform
}

// clientForAdapterKey 按 adapter key 包装客户端。P0 只有 ctf2；
// P1 的 Task 13 在此接上 spec.Client 并替换形参。
func (s *Server) clientForAdapterKey(key string, c *ctf2.Client) (platform.PlatformClient, error) {
	if key == "" {
		key = "ctf2"
	}
	if key != "ctf2" {
		return nil, fmt.Errorf("%w: 适配器 %s 尚未启用", platform.ErrCapabilityUnsupported, key)
	}
	if c == nil {
		return nil, fmt.Errorf("%w: ctf2 客户端未就绪", platform.ErrCapabilityUnsupported)
	}
	return ctf2adapt.New(c), nil
}

// platformClientFor 是 s.platformClient 的中立化版本：同一套凭据解析，
// 出站数据路径一律走它；同时返回账号供调用方做适配器能力判定。
func (s *Server) platformClientFor(accountID int64) (platform.PlatformClient, db.PlatformAccount, error) {
	c, a, err := s.platformClient(accountID)
	if err != nil {
		return nil, a, err
	}
	cli, err := s.clientForAdapterKey(s.adapterKeyFor(a), c)
	return cli, a, err
}
