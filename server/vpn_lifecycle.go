package server

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// ---------- VPN 生命周期自动化（设计稿 §5 / §8 P2-d） ----------
//
// 后台循环每 tick：按活跃提交派生 refcount → 自动 start（refcount>0 的 stopped 连接）
// → 健康判定（容器存活 + SOCKS 可连 + wg 握手新鲜度）→ 断线指数退避重连 → idle 回收
// （refcount=0 持续超阈值自动 stop）。事件复用 platform_runs（vpn_connect/vpn_stop/
// vpn_health），不新增审计表。无 vpn_connections 行时循环只做一次空查询，不触 docker，
// 与现状逐字节一致（§9 回滚）。许可闸门（ScopeGuard）不受本循环影响——它只管路径生命周期。

const (
	vpnLifecycleInterval    = 30 * time.Second
	vpnIdleThresholdDefault = 10 * time.Minute
	vpnBackoffBase          = 5 * time.Second
	vpnBackoffMax           = 5 * time.Minute
	vpnHandshakeFresh       = 3 * time.Minute
	vpnReconnectMaxFails    = 8 // 连续失败超过此数 → error，停止自动重连（需人工 start）
)

// vpnBackoffDelay 返回第 failures 次失败后的退避时长（5s 起指数翻倍，上限 5min）。
func vpnBackoffDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	d := vpnBackoffBase
	for i := 1; i < failures && d < vpnBackoffMax; i++ {
		d *= 2
	}
	if d > vpnBackoffMax {
		d = vpnBackoffMax
	}
	return d
}

// vpnShouldReclaim 报告是否应 idle 回收：refcount=0 且空闲时长达到阈值。
func vpnShouldReclaim(refcount int, idleFor, threshold time.Duration) bool {
	return refcount == 0 && idleFor >= threshold
}

// runVPNLifecycle 是后台循环入口，随 server 启动；ctx 取消即退出。
func (s *Server) runVPNLifecycle(ctx context.Context) {
	s.selfCheck.Register(selfCheckSpec{Key: "vpn_lifecycle", Label: "VPN 生命周期", Kind: selfCheckInterval, Interval: vpnLifecycleInterval})
	t := time.NewTicker(vpnLifecycleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.vpnSup().tick(ctx)
			s.selfCheck.Beat("vpn_lifecycle")
		}
	}
}

// tick 执行一轮生命周期裁决。不持有 sup.mu 跨 Start/Stop（它们各自拿 mu）。
func (sup *vpnSupervisor) tick(ctx context.Context) {
	if err := sup.pg.RecomputeVPNRefcounts(); err != nil {
		log.Printf("[vpn] 重算 refcount 失败: %v", err)
		return
	}
	conns, err := sup.pg.ListVPNConnections()
	if err != nil {
		log.Printf("[vpn] 读取连接失败: %v", err)
		return
	}
	now := time.Now()
	for _, c := range conns {
		if ctx.Err() != nil {
			return
		}
		sup.lifeMu.Lock()
		if c.Refcount > 0 {
			delete(sup.idle, c.ID)
		} else if _, ok := sup.idle[c.ID]; !ok {
			sup.idle[c.ID] = now
		}
		idleSince := sup.idle[c.ID]
		retry := sup.backoff[c.ID]
		sup.lifeMu.Unlock()

		switch c.Status {
		case db.VPNStateStopped:
			// host 是外部管理连接：不自动激活，须人工 start（显式确认语义）。
			if c.Refcount > 0 && c.Kind != "host" {
				sup.lifecycleStart(ctx, c)
			}
		case db.VPNStateRunning, db.VPNStateDegraded:
			if !idleSince.IsZero() && vpnShouldReclaim(c.Refcount, now.Sub(idleSince), sup.idleThreshold) {
				sup.lifecycleStop(ctx, c)
				continue
			}
			health := sup.healthWithHandshake(ctx, c)
			if health != c.Status {
				_ = sup.pg.SetVPNConnectionStatus(c.ID, health, c.SocksAddr, c.ContainerName, c.LastErrorCode)
				sup.recordRun(c.AccountID, "vpn_health", healthErrCode(health))
				c.Status = health // 同步本地副本：否则重连把过期 running 传给 Start 会被「已处于 running」拒绝
			}
			if health == db.VPNStateRunning {
				sup.resetBackoff(c.ID)
			} else if c.Kind != "host" {
				sup.maybeReconnect(ctx, c, retry, now) // host 降级只回报，不自动重连（客户端由用户自管）
			}
		case db.VPNStateError:
			if c.Kind != "host" {
				sup.maybeReconnect(ctx, c, retry, now)
			}
		}
	}
}

func healthErrCode(health string) string {
	if health == db.VPNStateRunning {
		return ""
	}
	return "health_" + health
}

// lifecycleStart 自动启动并记退避/事件。成功清零退避；失败递增退避，连续失败超限置 error。
func (sup *vpnSupervisor) lifecycleStart(ctx context.Context, c db.VPNConnection) {
	_, err := sup.Start(ctx, c)
	if err == nil {
		sup.resetBackoff(c.ID)
		sup.recordRun(c.AccountID, "vpn_connect", "")
		return
	}
	sup.lifeMu.Lock()
	r := sup.backoff[c.ID]
	if r == nil {
		r = &vpnRetry{}
		sup.backoff[c.ID] = r
	}
	r.failures++
	r.nextRetry = time.Now().Add(vpnBackoffDelay(r.failures))
	fails := r.failures
	sup.lifeMu.Unlock()
	sup.recordRun(c.AccountID, "vpn_connect", "start_failed")
	if fails >= vpnReconnectMaxFails {
		_ = sup.pg.SetVPNConnectionStatus(c.ID, db.VPNStateError, "", c.ContainerName, "reconnect_exhausted")
	}
	log.Printf("[vpn] 连接 %d 自动启动失败（第 %d 次）: %v", c.ID, fails, err)
}

// lifecycleStop idle 回收：拆隧道与 sidecar，保留登记，记 vpn_stop 事件。
func (sup *vpnSupervisor) lifecycleStop(ctx context.Context, c db.VPNConnection) {
	if err := sup.Stop(ctx, c); err != nil {
		sup.recordRun(c.AccountID, "vpn_stop", "stop_failed")
		return
	}
	sup.resetBackoff(c.ID)
	sup.lifeMu.Lock()
	delete(sup.idle, c.ID)
	sup.lifeMu.Unlock()
	sup.recordRun(c.AccountID, "vpn_stop", "")
}

// maybeReconnect 对 degraded/error 连接按退避尝试重连；未到 nextRetry 则跳过。
func (sup *vpnSupervisor) maybeReconnect(ctx context.Context, c db.VPNConnection, retry *vpnRetry, now time.Time) {
	if retry != nil && now.Before(retry.nextRetry) {
		return
	}
	if retry != nil && retry.failures >= vpnReconnectMaxFails {
		return // 已耗尽，等人工 start
	}
	sup.lifecycleStart(ctx, c)
}

func (sup *vpnSupervisor) resetBackoff(id int64) {
	sup.lifeMu.Lock()
	delete(sup.backoff, id)
	sup.lifeMu.Unlock()
}

func (sup *vpnSupervisor) recordRun(accountID int64, op, errCode string) {
	_ = sup.pg.InsertPlatformRun(accountID, op, 0, errCode, errCode != "", 0, 0)
}

// healthWithHandshake 在 Health（容器存活 + SOCKS 可连）基础上：
// - wireguard：追加握手新鲜度判定（超过 vpnHandshakeFresh → degraded）；
// - openvpn：验证容器内 tun0 网卡仍存在且 openvpn 进程存活，避免进程挂掉但 sockd 仍在监听的假绿。
func (sup *vpnSupervisor) healthWithHandshake(ctx context.Context, c db.VPNConnection) string {
	base := sup.Health(ctx, c)
	if base != db.VPNStateRunning || c.ContainerName == "" {
		return base
	}
	switch c.Kind {
	case "openvpn":
		if _, err := sup.docker(ctx, "exec", c.ContainerName, "sh", "-c", "ip link show tun0 >/dev/null 2>&1 && pidof openvpn >/dev/null 2>&1"); err != nil {
			return db.VPNStateDegraded
		}
		return db.VPNStateRunning
	case "wireguard":
		out, err := sup.docker(ctx, "exec", c.ContainerName, "wg", "show", "wg0", "latest-handshakes")
		if err != nil {
			return base
		}
		ts := parseHandshakeTimestamp(out)
		if ts <= 0 {
			return base // 无握手记录（刚启动）不据此降级
		}
		at := time.Unix(ts, 0)
		_ = sup.pg.SetVPNConnectionHandshake(c.ID, at)
		if time.Since(at) > vpnHandshakeFresh {
			return db.VPNStateDegraded
		}
		return db.VPNStateRunning
	default:
		return base
	}
}

// parseHandshakeTimestamp 从 `wg show wg0 latest-handshakes` 输出取最新 unix 时间戳。
// 输出形如 "<pubkey>\t<timestamp>\n"（可能多 peer），取最大值；解析失败返回 0。
func parseHandshakeTimestamp(out string) int64 {
	var best int64
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
		if err == nil && n > best {
			best = n
		}
	}
	return best
}
