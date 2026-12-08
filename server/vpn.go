package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/vpn"
	"github.com/Chasingbro/ctftutor/probe"
)

// ---------- VPN sidecar 生命周期管理器（计划书 §5 / §8 P1） ----------
//
// 每个平台账号一条 vpn_connections，对应一个独立 netns 的 sidecar 容器：
// 容器内跑 WireGuard + SOCKS5 出口，后端经 socks5://127.0.0.1:<hostPort> 注入
// 平台客户端。VPN 只是「路径」，不是「许可」——ScopeGuard 三道闸门一律不变，
// 连接级 allowed_cidrs 决定隧道能承载哪些网段，任务级精确主机决定能不能打。
//
// P1 范围：手动 start/stop + wireguard + 启动前网段重叠裁决 + SOCKS 就绪等待。
// refcount/idle 自动回收、健康重连、OpenVPN、host 兜底、probe/traffic 选路在 P2/P3。

const (
	vpnSidecarImageDefault = "ctftutor-vpn-sidecar:latest"
	vpnSocksContainerPort  = "1080"
	vpnStartTimeout        = 45 * time.Second
)

type vpnSupervisor struct {
	mu         sync.Mutex
	pg         *db.DB
	secretsDir string // 后端读写配置的目录（宿主栈=宿主路径；容器栈=容器内路径）
	hostDir    string // docker -v 挂载源前缀（daemon 在宿主上解释）；空则与 secretsDir 相同
	network    string // 非空=容器栈：sidecar 加入该 docker 网络，SOCKS 用容器 IP（仅隔离桥内可达）
	image      string

	// 生命周期自动化状态（P2-d）。lifeMu 独立于 mu：tick 调用 Start/Stop 时会拿 mu，
	// 若 tick 持有 mu 再调 Start 会死锁，故状态映射用单独的锁。
	lifeMu        sync.Mutex
	idle          map[int64]time.Time // refcount 归零的起始时刻（idle 回收计时）
	backoff       map[int64]*vpnRetry // 断线重连退避状态
	idleThreshold time.Duration       // refcount=0 持续多久后自动 stop
	onStarted     func(ctx context.Context, conn db.VPNConnection)
}

// vpnRetry 是单连接的断线重连退避状态（指数退避，上限 vpnBackoffMax）。
type vpnRetry struct {
	failures  int
	nextRetry time.Time
}

// vpnSup 懒初始化管理器，照搬 cliSup 模式。secrets 目录与镜像名可用环境变量覆盖，
// 便于 Docker 栈把 host 侧路径传进来（sidecar 的 -v 由 daemon 在 host 上解释）。
//
// docker-out-of-docker 路径错配：后端在 app 容器内把配置写到 secretsDir（容器内路径），
// 但 sidecar 的 -v 源由宿主 daemon 解释，必须是宿主路径。CTF_VPN_SECRETS_HOST_DIR
// 显式给出宿主侧前缀（start.sh 把同一宿主目录挂到 app 容器的相同路径）；宿主栈两者一致，留空即可。
func (s *Server) vpnSup() *vpnSupervisor {
	s.vpnMu.Lock()
	defer s.vpnMu.Unlock()
	if s.vpnSupVal == nil {
		base := strings.TrimSpace(os.Getenv("CTF_VPN_SECRETS_DIR"))
		if base == "" {
			base = filepath.Join(s.keyDir, "secrets", "vpn")
		}
		img := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
		if img == "" {
			img = vpnSidecarImageDefault
		}
		host := strings.TrimSpace(os.Getenv("CTF_VPN_SECRETS_HOST_DIR"))
		netwk := strings.TrimSpace(os.Getenv("CTF_VPN_DOCKER_NETWORK"))
		idle := vpnIdleThresholdDefault
		if v := strings.TrimSpace(os.Getenv("CTF_VPN_IDLE_SECONDS")); v != "" {
			if n, e := strconv.Atoi(v); e == nil && n > 0 {
				idle = time.Duration(n) * time.Second
			}
		}
		s.vpnSupVal = &vpnSupervisor{
			pg: s.m.pg, secretsDir: base, hostDir: host, network: netwk, image: img,
			idle: map[int64]time.Time{}, backoff: map[int64]*vpnRetry{}, idleThreshold: idle,
			onStarted: func(ctx context.Context, conn db.VPNConnection) {
				s.ReattachBenchmarkContainersForVPN(ctx, conn.ID, conn.AccountID)
			},
		}
	}
	return s.vpnSupVal
}

func vpnContainerName(id int64) string { return fmt.Sprintf("ctftutor-vpn-%d", id) }

func (sup *vpnSupervisor) configDir(id int64) string {
	return filepath.Join(sup.secretsDir, strconv.FormatInt(id, 10))
}

// mountSource 是 sidecar `-v` 的宿主侧源路径。hostDir 非空时用它（容器栈），
// 否则与 configDir 一致（宿主栈）。文件名部分始终取连接 id，两侧目录结构相同。
func (sup *vpnSupervisor) mountSource(id int64) string {
	if sup.hostDir != "" {
		return filepath.Join(sup.hostDir, strconv.FormatInt(id, 10))
	}
	return sup.configDir(id)
}

// resolveConfig 把 config_ref 解成连接 secrets 目录内的绝对路径。
// config_ref 只允许是裸文件名：拒绝绝对路径、分隔符与 ..，杜绝越目录读取。
func (sup *vpnSupervisor) resolveConfig(conn db.VPNConnection) (string, error) {
	ref := strings.TrimSpace(conn.ConfigRef)
	if ref == "" {
		return "", errors.New("config_ref 为空")
	}
	if filepath.IsAbs(ref) || strings.ContainsAny(ref, "/\\") || strings.Contains(ref, "..") {
		return "", fmt.Errorf("config_ref 必须是连接目录内的文件名，不能含路径分隔符或 ..")
	}
	return filepath.Join(sup.configDir(conn.ID), ref), nil
}

// vpnStartCheck 是启动前的 fail-closed 裁决（纯逻辑 + 一次文件存在性检查）：
// kind 限定、配置文件可读、连接级白名单非空且合法、与活动连接网段两两不重叠。
// 重叠即拒绝——同一主机必须唯一映射到一条连接，否则选路歧义（设计 §5）。
func vpnStartCheck(conn db.VPNConnection, active []db.VPNConnection, configPath string) error {
	if conn.Kind == "host" {
		return errors.New("host 模式走宿主兜底路径（startHostLocked），不经 sidecar 启动检查")
	}
	if !vpnKindSupported(conn.Kind) {
		return fmt.Errorf("仅支持 wireguard/openvpn/host 连接（kind=%q）", conn.Kind)
	}
	if strings.TrimSpace(conn.ConfigRef) == "" {
		return errors.New("缺少 VPN 配置文件引用 config_ref")
	}
	if len(conn.AllowedCIDRs) == 0 {
		return errors.New("allowed_cidrs 不能为空：连接级白名单必须显式登记网段")
	}
	if err := vpn.ValidCIDRs(conn.AllowedCIDRs); err != nil {
		return err
	}
	if _, err := os.Stat(configPath); err != nil {
		return fmt.Errorf("VPN 配置文件不可读: %w", err)
	}
	for _, a := range active {
		if a.ID == conn.ID {
			continue
		}
		if a.Kind == "host" {
			return fmt.Errorf("宿主模式连接 %d 活跃中，独占期间禁止启动 sidecar 连接", a.ID)
		}
		if vpn.Overlap(conn.AllowedCIDRs, a.AllowedCIDRs) {
			return fmt.Errorf("网段与活动连接 %d 重叠，拒绝启动（同一主机必须唯一映射到一条连接）", a.ID)
		}
	}
	return nil
}

// docker 经 CLI 操作 sidecar。Go exec 直构 argv（不经 shell），unix 设备/挂载路径
// 不会被 MSYS 改写；CombinedOutput 便于把 daemon 报错原样回传（不含凭据正文）。
func (sup *vpnSupervisor) docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// parseDockerPort 从 `docker port <name> 1080` 输出取 host 端口。
// 输出形如 "127.0.0.1:32768"（可能多行 tcp/udp），取第一个可解析的端口。
func parseDockerPort(out string) (string, error) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.LastIndex(line, ":")
		if i < 0 || i == len(line)-1 {
			continue
		}
		p := line[i+1:]
		if _, err := strconv.Atoi(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("无法从 docker port 输出解析端口: %q", strings.TrimSpace(out))
}

// socksEndpoint 按栈模式求 SOCKS 出口地址：
//   - 容器栈（network 非空）：取 sidecar 在该网络上的容器 IP，socks5://<ip>:1080。
//   - 宿主栈：取 docker port 发布的宿主回环端口，socks5://127.0.0.1:<port>。
func (sup *vpnSupervisor) socksEndpoint(ctx context.Context, name string) (string, error) {
	if sup.network != "" {
		out, err := sup.docker(ctx, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
		if err != nil {
			return "", fmt.Errorf("读取 sidecar 容器 IP 失败: %v", err)
		}
		ip := strings.TrimSpace(out)
		if ip == "" {
			return "", fmt.Errorf("sidecar 在网络 %s 上无 IP", sup.network)
		}
		return "socks5://" + ip + ":" + vpnSocksContainerPort, nil
	}
	portOut, err := sup.docker(ctx, "port", name, vpnSocksContainerPort)
	if err != nil {
		return "", fmt.Errorf("读取 SOCKS 端口失败: %v", err)
	}
	hostPort, err := parseDockerPort(portOut)
	if err != nil {
		return "", err
	}
	return "socks5://127.0.0.1:" + hostPort, nil
}

// waitTunnelReady 轮询确认容器内隧道网卡（tun0/wg0）与 sockd 均已就绪。
func (sup *vpnSupervisor) waitTunnelReady(ctx context.Context, name, kind string, timeout time.Duration) error {
	iface := "wg0"
	proc := ""
	if kind == "openvpn" {
		iface = "tun0"
		proc = " && pidof openvpn >/dev/null 2>&1"
	}
	checkCmd := fmt.Sprintf("ip link show %s >/dev/null 2>&1%s && pidof sockd >/dev/null 2>&1", iface, proc)
	deadline := time.Now().Add(timeout)
	for {
		if _, err := sup.docker(ctx, "exec", name, "sh", "-c", checkCmd); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待容器 %s 网卡 %s 与 sockd 就绪超时", name, iface)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// waitSocksReady 轮询 SOCKS 出口 TCP 可连，直到就绪或超时。
func waitSocksReady(ctx context.Context, socksAddr string, timeout time.Duration) error {
	u, err := url.Parse(socksAddr)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		d := net.Dialer{Timeout: 2 * time.Second}
		c, err := d.DialContext(ctx, "tcp", u.Host)
		if err == nil {
			_ = c.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待 SOCKS %s 超时: %w", u.Host, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Start 拉起 sidecar：裁决 → docker run（NET_ADMIN + /dev/net/tun + 只读 secrets 挂载
// + 仅回环发布 SOCKS）→ 取 host 端口 → 等就绪 → 置 running。任一步失败都落 error/degraded
// 状态并保留容器名供排障，绝不把未就绪的连接标成 running。
func (sup *vpnSupervisor) Start(ctx context.Context, conn db.VPNConnection) (db.VPNConnection, error) {
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if conn.Status == db.VPNStateRunning || conn.Status == db.VPNStateStarting {
		return conn, fmt.Errorf("连接已处于 %s 状态", conn.Status)
	}
	active, err := sup.pg.ListActiveVPNConnections()
	if err != nil {
		return conn, err
	}
	// 启动前先核对其他标记为 running/degraded 的 sidecar 容器真实存活态：
	// 若旧容器已被移除或退出（幽灵状态），先自动落回 stopped，避免误报「网段与活动连接重叠」。
	if conn.Kind != "host" {
		live := make([]db.VPNConnection, 0, len(active))
		for _, a := range active {
			if a.ID == conn.ID {
				live = append(live, a)
				continue
			}
			if a.Kind != "host" && sup.Health(ctx, a) == db.VPNStateError {
				_ = sup.pg.SetVPNConnectionStatus(a.ID, db.VPNStateStopped, "", "", "")
				continue
			}
			live = append(live, a)
		}
		active = live
	}
	if conn.Kind == "host" {
		return sup.startHostLocked(ctx, conn, active)
	}
	cfgPath, err := sup.resolveConfig(conn)
	if err != nil {
		return conn, err
	}
	if err := vpnStartCheck(conn, active, cfgPath); err != nil {
		return conn, err
	}

	name := vpnContainerName(conn.ID)
	_, _ = sup.docker(ctx, "rm", "-f", name) // 清理同名残留，幂等

	if err := sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateStarting, "", name, ""); err != nil {
		return conn, err
	}
	args := []string{
		"run", "-d", "--name", name,
		"--cap-add", "NET_ADMIN",
		"--device", "/dev/net/tun",
		"-v", sup.mountSource(conn.ID) + ":/vpn:ro",
		"-e", "VPN_KIND=" + conn.Kind,
		"-e", "VPN_CONFIG_FILE=" + filepath.Base(cfgPath),
		"-e", "VPN_ALLOWED_CIDRS=" + strings.Join(conn.AllowedCIDRs, ","),
		"-e", "VPN_ALLOW_DIRECT_EGRESS=1",
		"--restart", "no",
	}
	// 宿主栈：仅回环发布 SOCKS，后端经 127.0.0.1:<hostPort> 注入。
	// 容器栈：sidecar 加入隔离 docker 网络，不发布宿主端口，后端经容器 IP:1080 注入
	// （app 容器内的 127.0.0.1 是自身，够不到宿主回环；同网容器 IP 才可达）。
	if sup.network != "" {
		args = append(args, "--network", sup.network)
	} else {
		args = append(args, "-p", "127.0.0.1::"+vpnSocksContainerPort)
	}
	args = append(args, sup.image)
	if out, err := sup.docker(ctx, args...); err != nil {
		_ = sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateError, "", name, "docker_run_failed")
		return conn, fmt.Errorf("启动 sidecar 失败: %v: %s", err, strings.TrimSpace(out))
	}
	socksAddr, err := sup.socksEndpoint(ctx, name)
	if err != nil {
		_ = sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateError, "", name, "socks_endpoint_failed")
		return conn, err
	}
	if err := waitSocksReady(ctx, socksAddr, vpnStartTimeout); err != nil {
		_ = sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateDegraded, socksAddr, name, "socks_not_ready")
		return conn, fmt.Errorf("SOCKS 出口未就绪: %w", err)
	}
	// Windows Docker Desktop 的端口转发会在容器内 sockd/tun0 真正就绪前提前 accept TCP；
	// 必须同步等待容器内隧道网卡与 sockd 进程均就绪，避免刚启动完立刻体检命中 degraded。
	if err := sup.waitTunnelReady(ctx, name, conn.Kind, vpnStartTimeout); err != nil {
		_ = sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateDegraded, socksAddr, name, "tunnel_not_ready")
		return conn, fmt.Errorf("VPN 隧道未就绪: %w", err)
	}
	if err := sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateRunning, socksAddr, name, ""); err != nil {
		return conn, err
	}
	conn.Status = db.VPNStateRunning
	conn.SocksAddr = socksAddr
	conn.ContainerName = name
	if sup.onStarted != nil {
		go sup.onStarted(context.Background(), conn)
	}
	return conn, nil
}

// Stop 强制移除 sidecar 并置 stopped（清空出口地址与容器名）。幂等。
// host 模式无容器：只注销登记状态，绝不触碰用户自管的专有客户端。
func (sup *vpnSupervisor) Stop(ctx context.Context, conn db.VPNConnection) error {
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if conn.Kind != "host" {
		name := conn.ContainerName
		if name == "" {
			name = vpnContainerName(conn.ID)
		}
		_, _ = sup.docker(ctx, "rm", "-f", name)
	}
	return sup.pg.SetVPNConnectionStatus(conn.ID, db.VPNStateStopped, "", "", "")
}

// Health 轻量探活：容器在跑 + SOCKS 可连 → running；容器在跑但 SOCKS 不通 → degraded；
// 容器不在 → error。P1 不做自动重连，只回报状态供 API/前端展示。
func (sup *vpnSupervisor) Health(ctx context.Context, conn db.VPNConnection) string {
	if conn.Kind == "host" {
		return sup.hostHealth(ctx, conn)
	}
	if conn.ContainerName == "" {
		return db.VPNStateStopped
	}
	out, err := sup.docker(ctx, "inspect", "-f", "{{.State.Running}}", conn.ContainerName)
	if err != nil || strings.TrimSpace(out) != "true" {
		return db.VPNStateError
	}
	if conn.SocksAddr != "" {
		if u, e := url.Parse(conn.SocksAddr); e == nil {
			d := net.Dialer{Timeout: 3 * time.Second}
			c, e := d.DialContext(ctx, "tcp", u.Host)
			if e != nil {
				return db.VPNStateDegraded
			}
			_ = c.Close()
		}
	}
	return db.VPNStateRunning
}

// errVPNNotRunning 区分「绑定了 VPN 但出口没起来」与其余构造失败，
// 账号探活据此给出 vpn_not_running 而不是笼统的 transport_error。
var errVPNNotRunning = errors.New("VPN 连接不可用")

// vpnClientForAccount 返回账号绑定的 VPN 出口 http.Client（注入平台客户端）。
//   - 无连接 → (nil, nil)：保持存量直连行为，未绑定 VPN 的账号不受影响。
//   - 有连接但未 running → 报错：绝不静默直连一个本应走 VPN 的目标（设计 §5 fail-closed）。
//   - running → SOCKS5 客户端（复刻 spec.New 的 60s 超时 + 反 SSRF 重定向策略）。
func (s *Server) vpnClientForAccount(accountID int64) (*http.Client, error) {
	if s.m == nil || s.m.pg == nil {
		return nil, nil // 无 manager（部分构造的测试 Server）不可能有 VPN 绑定
	}
	conn, err := s.m.pg.VPNConnectionByAccount(accountID)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if conn.Status != db.VPNStateRunning {
		return nil, fmt.Errorf("%w（状态 %s）；请先启动连接或解除账号绑定", errVPNNotRunning, conn.Status)
	}
	if conn.Kind == "host" {
		return nil, nil // 宿主路由承载：直连即经用户自管客户端的隧道，无 SOCKS 出口
	}
	if strings.TrimSpace(conn.SocksAddr) == "" {
		return nil, errors.New("VPN 连接缺少 SOCKS 出口地址")
	}
	return vpn.HTTPClient(conn.SocksAddr)
}

// vpnRouteForHost 为 traffic 录制代理按 host 选 VPN 出口（设计 §4.1 选路层）：
// 命中某活跃连接登记网段 → 该连接 SOCKS URL；未命中 → nil（回退全局/直连）。
// IP 字面量直接匹配；域名经系统 DNS 解析后匹配——VPN 专属 split-horizon DNS 需
// sidecar DNS 路径（设计 §7 盘点项），此处 best-effort。是否允许出站仍由 scopeAddon
// 独立判定，VPN 不绕过闸门。活跃连接网段两两不交（激活仲裁），故 host→连接映射唯一。
func (s *Server) vpnRouteForHost(host string) *url.URL {
	if s.m == nil || s.m.pg == nil {
		return nil
	}
	conns, err := s.m.pg.ListActiveVPNConnections()
	if err != nil {
		return nil
	}
	ips := []string{host}
	if net.ParseIP(host) == nil {
		addrs, e := net.LookupIP(host)
		if e != nil {
			return nil
		}
		ips = ips[:0]
		for _, a := range addrs {
			ips = append(ips, a.String())
		}
	}
	for _, c := range conns {
		if strings.TrimSpace(c.SocksAddr) == "" {
			continue
		}
		for _, ip := range ips {
			if vpn.MatchHost(ip, c.AllowedCIDRs) {
				if u, e := url.Parse(c.SocksAddr); e == nil {
					return u
				}
			}
		}
	}
	return nil
}

// probeDialer 给 port_open 提供 per-host 拨号器（设计 §8 P2-a）：命中活跃 VPN 网段
// → 该连接 SOCKS 出口；未命中 → 直连。命中但出口构造失败 → 报错（fail-closed，绝不
// 静默直连一个本应走 VPN 的目标）。AllowedTarget 许可判定在 probe 内、拨号之前执行，
// 不受本注入影响——VPN 只是路径。
func (s *Server) probeDialer() probe.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, _, err := net.SplitHostPort(addr); err == nil {
			if u := s.vpnRouteForHost(host); u != nil {
				dial, e := vpn.SOCKSDialer(u.String())
				if e != nil {
					return nil, e
				}
				return dial(ctx, network, addr)
			}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

// predicateProxyEnv 在存在活跃 VPN 连接时，给 predicate 子进程注入录制代理环境
// （HTTP(S)_PROXY/ALL_PROXY + CA 信任，与 agent/worker.go proxyEnv 同一套变量），
// 使其网络命令与 agent 流量走同一录制代理出口（按 host 选 VPN）与 scopeAddon 闸门。
// 无活跃 VPN 或录制代理未开 → nil：predicate 环境保持现状（只 PATH），回滚逐字节一致。
func (s *Server) predicateProxyEnv() []string {
	if s.m == nil || s.m.pg == nil {
		return nil
	}
	conns, err := s.m.pg.ListActiveVPNConnections()
	if err != nil || len(conns) == 0 {
		return nil
	}
	addr := s.m.ProxyAddr()
	if addr == "" {
		return nil
	}
	proxy := "http://" + addr
	env := []string{
		"HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy,
		"http_proxy=" + proxy, "https_proxy=" + proxy,
		"ALL_PROXY=" + proxy, "all_proxy=" + proxy,
		"NODE_USE_ENV_PROXY=1",
	}
	if ca := s.m.ProxyCACert(); ca != "" {
		env = append(env,
			"SSL_CERT_FILE="+ca, "CURL_CA_BUNDLE="+ca,
			"REQUESTS_CA_BUNDLE="+ca, "GIT_SSL_CAINFO="+ca,
			"NODE_EXTRA_CA_CERTS="+ca,
		)
	}
	return env
}
