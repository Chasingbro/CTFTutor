package server

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/vpn"
)

// ---------- host 兜底模式（设计稿 §3 D / §8 P3） ----------
//
// kind='host' 是「外部管理」连接：用户手动启动专有 VPN 客户端，后端只登记网段、
// 做可达性探针与状态读取，不控制客户端启停、不拉 sidecar、不逆向协议。
// 激活（start）= 登记生效：独占裁决 + 可达性探针通过才置 running；流量经宿主路由
// 承载（vpnClientForAccount 返回直连客户端），ScopeGuard 三处闸门不动。
// split-tunnel 是登记声明：客户端强制全局路由（split_tunnel=false）必须显式确认
// （confirm_global_route=true）才允许登记——后端无法替用户校验客户端路由表。

// vpnHostProbeTarget 校验可达性探针目标：必须是登记网段内的 IP:port 字面量。
// 拒绝域名——探针要确定性裁决，域名解析可能落到网段外（split-horizon DNS 不可信）。
func vpnHostProbeTarget(target string, cidrs []string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return fmt.Errorf("probe_target 必须是 host:port 形式: %w", err)
	}
	if net.ParseIP(host) == nil {
		return fmt.Errorf("probe_target 的 host 必须是登记网段内的 IP 字面量（不接受域名）")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("probe_target 端口无效: %q", port)
	}
	if !vpn.MatchHost(host, cidrs) {
		return fmt.Errorf("probe_target %s 不在登记网段内", host)
	}
	return nil
}

// vpnHostStartCheck 是 host 激活前的 fail-closed 裁决（纯逻辑）：
// 网段非空且合法、探针目标在网段内、独占——任何活跃连接（含其他 host）都拒绝。
func vpnHostStartCheck(conn db.VPNConnection, active []db.VPNConnection) error {
	if len(conn.AllowedCIDRs) == 0 {
		return fmt.Errorf("allowed_cidrs 不能为空：连接级白名单必须显式登记网段")
	}
	if err := vpn.ValidCIDRs(conn.AllowedCIDRs); err != nil {
		return err
	}
	if err := vpnHostProbeTarget(conn.ProbeTarget, conn.AllowedCIDRs); err != nil {
		return err
	}
	for _, a := range active {
		if a.ID == conn.ID {
			continue
		}
		return fmt.Errorf("host 连接独占：连接 %d（%s）仍活跃，宿主模式激活期间禁止其他 VPN 连接同时活跃", a.ID, a.Kind)
	}
	return nil
}

// startHostLocked 激活 host 连接（调用方已持 sup.mu）：裁决 → 可达性探针 → running。
// 探针失败置 error（host_probe_failed），不静默放行；不触 docker、不写配置文件。
func (sup *vpnSupervisor) startHostLocked(ctx context.Context, conn db.VPNConnection, active []db.VPNConnection) (db.VPNConnection, error) {
	if err := vpnHostStartCheck(conn, active); err != nil {
		return conn, err
	}
	if err := sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateStarting, "", "", ""); err != nil {
		return conn, err
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", conn.ProbeTarget)
	if err != nil {
		_ = sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateError, "", "", "host_probe_failed")
		return conn, fmt.Errorf("宿主 VPN 可达性探针失败（%s）: %w；请确认专有客户端已启动且登记网段正确", conn.ProbeTarget, err)
	}
	_ = c.Close()
	if err := sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateRunning, "", "", ""); err != nil {
		return conn, err
	}
	conn.Status = db.VPNStateRunning
	conn.SocksAddr = ""
	conn.ContainerName = ""
	return conn, nil
}

// hostHealth 对 running 的 host 连接做可达性探活：探针目标 TCP 可连 → running，否则 degraded。
func (sup *vpnSupervisor) hostHealth(ctx context.Context, conn db.VPNConnection) string {
	d := net.Dialer{Timeout: 3 * time.Second}
	c, err := d.DialContext(ctx, "tcp", conn.ProbeTarget)
	if err != nil {
		return db.VPNStateDegraded
	}
	_ = c.Close()
	return db.VPNStateRunning
}
