package vpn

import (
	"fmt"
	"net"
)

// Overlap 报告两个连接级网段白名单是否有交集（激活期冲突检查，设计稿 §7）。
// 两 CIDR 相交当且仅当其一包含另一的网络地址。非法 CIDR 条目跳过（登记时已校验）。
// 仲裁规则：活跃连接的网段必须两两不交，保证 traffic 按 host 选路时映射唯一。
func Overlap(a, b []string) bool {
	for _, x := range a {
		_, nx, err := net.ParseCIDR(x)
		if err != nil {
			continue
		}
		for _, y := range b {
			_, ny, err := net.ParseCIDR(y)
			if err != nil {
				continue
			}
			if nx.Contains(ny.IP) || ny.Contains(nx.IP) {
				return true
			}
		}
	}
	return false
}

// MatchHost 报告 IP 字面量 host 是否命中任一登记网段。
// 域名 host 返回 false——域名需经 VPN DNS 解析后再匹配，该路径在 P2 盘点
// （设计稿 §7）；P1 的平台 API 选路按账号绑定，不依赖本函数。
func MatchHost(host string, cidrs []string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			continue
		}
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidCIDRs 校验网段列表全部可解析，返回第一个非法条目（登记入口用）。
func ValidCIDRs(cidrs []string) error {
	for _, c := range cidrs {
		if _, _, err := net.ParseCIDR(c); err != nil {
			return fmt.Errorf("非法 CIDR %q: %w", c, err)
		}
	}
	return nil
}
