package server

import (
	"context"
	"fmt"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/platform/ctf2adapt"
)

// adapterKeyFor 决定账号走哪个适配器。空 platform 列按 ctf2 兜底：
// D2 存量行早于 adapter_id 列存在，不能因为放宽约束就把它们判成未知平台。
func (s *Server) adapterKeyFor(a db.PlatformAccount) string {
	if a.Platform == "" {
		return "ctf2"
	}
	return a.Platform
}

// ctf2ClientFor 是 ctf2 专用路径：凭据解析与 typed 客户端构造沿用 D2 原逻辑。
func (s *Server) ctf2ClientFor(accountID int64) (platform.PlatformClient, db.PlatformAccount, error) {
	c, a, err := s.platformClient(accountID)
	if err != nil {
		return nil, a, err
	}
	return ctf2adapt.New(c), a, nil
}

// withPlatformGateway 只给 ctf2 的 typed 客户端包外层网关；
// spec.Client 在 execOp 内部已过网关，再包一次会让熔断阈值减半、流水翻倍。
func (s *Server) withPlatformGateway(ctx context.Context, accountID int64, op string,
	cli platform.PlatformClient, fn func() error) error {
	if cli.AdapterKey() == "ctf2" {
		return s.platformGateway().Do(ctx, accountID, op, fn)
	}
	return fn()
}

// platformClientFor 是出站数据路径的唯一入口：按账号所属 adapter 分派。
func (s *Server) platformClientFor(accountID int64) (platform.PlatformClient, db.PlatformAccount, error) {
	a, err := s.m.pg.PlatformAccountByID(accountID)
	if err != nil {
		return nil, a, err
	}
	if a.Status == "disabled" {
		return nil, a, errPlatformDisabled
	}
	key := s.adapterKeyFor(a)
	if key == "ctf2" {
		return s.ctf2ClientFor(accountID)
	}
	// arena 与 ctf2 同属 typed client 专线：平台语义（比赛/题单/attempt）由
	// platform/arena 直接实现，不走 spec 适配器查找，因此没有 platform_adapters 行。
	if key == arena.AdapterKey {
		return s.arenaClientForAccount(accountID)
	}
	ad, err := s.m.pg.PlatformAdapterByKey(key)
	if err != nil {
		return nil, a, fmt.Errorf("适配器 %s 不可用: %w", key, err)
	}
	creds, err := s.credsForAccount(a)
	if err != nil {
		return nil, a, err
	}
	// 账号级 base_url 覆盖（KTD1）：空串时 specClientForAdapter 沿用模板地址来源。
	cli, err := s.specClientForAdapter(ad, creds, a.BaseURL, a.ID)
	return cli, a, err
}
