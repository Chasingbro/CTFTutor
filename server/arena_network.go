package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
)

// ---------- Arena 网络双通道（Task 8） ----------
//
// access 下发的两种出口各有不同的落地方式，但共用一张登记表与一条收回链：
//
//	SOCKS5   —— 平台直接给出口，不建本地 sidecar：把带凭据的出口 URL 写进
//	            secrets 下的 gitignored 文件，容器 env 注 ALL_PROXY 即可出站。
//	WireGuard —— 平台给参数，本地建 sidecar（复用 vpnSupervisor）：私钥只写进
//	            secrets/vpn/<connID>/ 的临时配置文件，容器以
//	            --network container:<sidecar> 共享 netns。
//
// 凭据纪律：SSH 式的「正文不进库」在这里同样成立——表里只有端点与文件名，
// 私钥/口令只存在于 secrets 文件与容器进程环境里，不进日志、事件流与 API 响应。
//
// 收回：Task 6 收口链（closeArenaAttemptChain）是唯一路径，本文件不提供
// 独立的后台回收或用户手动停止入口。

const (
	arenaSocksSecretFile     = "socks5-exit.url"
	arenaWireGuardConfigFile = "wg0.conf"
	arenaChannelSecretsDir   = "arena"
	arenaTeardownTimeout     = 30 * time.Second
)

// arenaNetwork 是「这个 attempt 的容器该怎么出站」的运行期视图。
type arenaNetwork struct {
	// ProxyURL 是带凭据的 SOCKS5 出口 URL；空表示没有 SOCKS5 通道。
	// 只用于注入容器环境，不得落库、不得写日志。
	ProxyURL string
	// Sidecar 是 WireGuard sidecar 容器名；非空时容器必须共享它的 netns。
	Sidecar string
}

// Kind 返回给 API 回显的通道类型（不含任何凭据与地址凭证明细）。
func (n arenaNetwork) Kind() string {
	switch {
	case n.Sidecar != "":
		return db.ArenaChannelWireGuard
	case n.ProxyURL != "":
		return db.ArenaChannelSocks5
	default:
		return ""
	}
}

// arenaSecretsDir 是单个 attempt 放临时凭据文件的目录：与 VPN secrets 同一棵
// 树下（同受 .gitignore 与 docker-out-of-docker 路径映射约束），按 attempt 分目录。
func (s *Server) arenaSecretsDir(attemptID int64) string {
	return filepath.Join(s.vpnSup().secretsDir, arenaChannelSecretsDir, strconv.FormatInt(attemptID, 10))
}

func arenaChannelLabel(attemptID int64) string {
	return fmt.Sprintf("arena-attempt-%d", attemptID)
}

// arenaSocksProxyURL 把平台下发的 SOCKS5 端点拼成出口 URL（用户名/口令按 URL
// 规则转义，含特殊字符的口令不会破坏 URL 结构）。
// 平台只给口令不给用户名时不做静默丢弃：宁可报错让调用方补齐，也不把凭据吞掉。
func arenaSocksProxyURL(ep platform.SOCKS5Endpoint) (string, error) {
	host := strings.TrimSpace(ep.Host)
	if host == "" || ep.Port <= 0 || ep.Port > 65535 {
		return "", errors.New("arena access: SOCKS5 端点缺少 host 或端口不合法")
	}
	user := strings.TrimSpace(ep.Username)
	if user == "" && ep.Password != "" {
		return "", errors.New("arena access: SOCKS5 下发了口令但缺少用户名，拒绝静默丢弃凭据")
	}
	u := url.URL{Scheme: "socks5", Host: net.JoinHostPort(host, strconv.Itoa(ep.Port))}
	if user != "" {
		u.User = url.UserPassword(user, ep.Password)
	}
	return u.String(), nil
}

// arenaWireGuardFieldOK 只放行「token 形态」的配置字段：WireGuard 配置是逐行
// 解析的文本，平台下发的值里出现空白/换行就等于允许注入额外配置行。
func arenaWireGuardFieldOK(v string) bool {
	if v == "" {
		return false
	}
	for _, r := range v {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// arenaValidateWireGuard 校验 access 下发的 WireGuard 参数是否足以建隧道。
func arenaValidateWireGuard(wg platform.WireGuardConfig) error {
	if !arenaWireGuardFieldOK(strings.TrimSpace(wg.Endpoint)) {
		return errors.New("arena access: WireGuard endpoint 缺失或含空白")
	}
	if !arenaWireGuardFieldOK(strings.TrimSpace(wg.PublicKey)) {
		return errors.New("arena access: WireGuard public_key 缺失或含空白")
	}
	if !arenaWireGuardFieldOK(strings.TrimSpace(wg.PrivateKey)) {
		return errors.New("arena access: WireGuard private_key 缺失或含空白")
	}
	return nil
}

// arenaWireGuardCIDRs 推导 sidecar 的承载网段（连接级白名单）。
//
// access 不声明靶场网段，只能用客户端隧道地址推算：带前缀的地址取该网段
// （10.99.0.3/24 → 10.99.0.0/24）；单机地址（/32、/128）无从推导远端网段，
// 按地址族退到它所在的私有大块（10/8、172.16/12、192.168/16、fd00::/8）——
// 取到 /8 是保守的选择：sidecar 只把这些网段送进隧道，隧道封装端点另行放行，
// 不会把公网流量卷进来。公开地址的单机地址直接拒绝，不猜一个公网大段。
func arenaWireGuardCIDRs(wg platform.WireGuardConfig) ([]string, error) {
	addr := strings.TrimSpace(wg.Address)
	ip, ipnet, err := net.ParseCIDR(addr)
	if err != nil {
		return nil, fmt.Errorf("arena access: WireGuard address 不是合法 CIDR: %q", addr)
	}
	if ones, bits := ipnet.Mask.Size(); ones < bits {
		return []string{ipnet.String()}, nil
	}
	v4 := ip.To4()
	if v4 == nil {
		if ip.IsPrivate() {
			return []string{"fd00::/8"}, nil
		}
		return nil, fmt.Errorf("arena access: WireGuard 地址 %q 是单机 IPv6 且不在 ULA 内，无法推导承载网段", addr)
	}
	switch {
	case v4[0] == 10:
		return []string{"10.0.0.0/8"}, nil
	case v4[0] == 172 && v4[1] >= 16 && v4[1] < 32:
		return []string{"172.16.0.0/12"}, nil
	case v4[0] == 192 && v4[1] == 168:
		return []string{"192.168.0.0/16"}, nil
	}
	return nil, fmt.Errorf("arena access: WireGuard 地址 %q 是单机公网地址，无法推导承载网段", addr)
}

// arenaWireGuardConfig 生成 sidecar 读取的 wg 配置。AllowedIPs 只是初值
// （sidecar 会用 VPN_ALLOWED_CIDRS 覆盖），这里仍写推导出的网段保持一致。
func arenaWireGuardConfig(wg platform.WireGuardConfig, cidrs []string) string {
	var b strings.Builder
	b.WriteString("[Interface]\n")
	fmt.Fprintf(&b, "PrivateKey = %s\n", strings.TrimSpace(wg.PrivateKey))
	fmt.Fprintf(&b, "Address = %s\n", strings.TrimSpace(wg.Address))
	b.WriteString("[Peer]\n")
	fmt.Fprintf(&b, "PublicKey = %s\n", strings.TrimSpace(wg.PublicKey))
	fmt.Fprintf(&b, "Endpoint = %s\n", strings.TrimSpace(wg.Endpoint))
	fmt.Fprintf(&b, "AllowedIPs = %s\n", strings.Join(cidrs, ","))
	b.WriteString("PersistentKeepalive = 25\n")
	return b.String()
}

// prepareArenaSocksChannel 登记 SOCKS5 出口：不建 sidecar，只把出口 URL 写进
// attempt 的 secrets 目录并登记一行（端点可见、凭据只在文件里）。
func (s *Server) prepareArenaSocksChannel(att db.ArenaAttempt, ep platform.SOCKS5Endpoint) error {
	proxyURL, err := arenaSocksProxyURL(ep)
	if err != nil {
		return err
	}
	dir := s.arenaSecretsDir(att.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建 Arena 通道目录失败: %w", err)
	}
	path := filepath.Join(dir, arenaSocksSecretFile)
	if err := os.WriteFile(path, []byte(proxyURL+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入 SOCKS5 出口文件失败: %w", err)
	}
	endpoint := net.JoinHostPort(strings.TrimSpace(ep.Host), strconv.Itoa(ep.Port))
	_, err = s.m.pg.UpsertArenaChannel(att.ID, db.ArenaChannelSocks5, endpoint, arenaSocksSecretFile, 0)
	return err
}

// registerArenaWireGuardChannel 建（或复用）attempt 专属的 WireGuard 连接行，并把
// 通道登记与它一起落库：两行必须同进同退，收口链才能凭其中任一找到另一方。
//
// 复用规则：已登记的通道行优先；通道登记缺失时按 arena_attempt_id 找残留连接行
// （上次在「建行」与「登记」之间失败/退出留下的），把它认领回来；都没有才新建。
// 这样重复准备不会撞 attempt 唯一索引，失败后的重试也从残留上恢复而不是再建一条。
func (s *Server) registerArenaWireGuardChannel(att db.ArenaAttempt, endpoint string, cidrs []string) (int64, error) {
	label := arenaChannelLabel(att.ID)
	ch, err := s.m.pg.ArenaChannelByKind(att.ID, db.ArenaChannelWireGuard)
	switch {
	case err == nil && ch.VPNConnectionID > 0:
		if uerr := s.m.pg.UpdateVPNConnection(ch.VPNConnectionID, "wireguard", label, arenaWireGuardConfigFile, cidrs); uerr != nil {
			return 0, uerr
		}
		if _, uerr := s.m.pg.UpsertArenaChannel(att.ID, db.ArenaChannelWireGuard, endpoint, "", ch.VPNConnectionID); uerr != nil {
			return 0, uerr
		}
		return ch.VPNConnectionID, nil
	case err != nil && !errors.Is(err, db.ErrNotFound):
		return 0, err
	}

	residual, rerr := s.m.pg.ListVPNConnectionsByArenaAttempt(att.ID)
	if rerr != nil {
		return 0, fmt.Errorf("查找 Arena sidecar 残留失败: %w", rerr)
	}
	var connID int64
	for _, conn := range residual {
		connID = conn.ID
		if uerr := s.m.pg.UpdateVPNConnection(connID, "wireguard", label, arenaWireGuardConfigFile, cidrs); uerr != nil {
			return 0, uerr
		}
		break
	}
	if connID == 0 {
		connID, err = s.m.pg.CreateArenaVPNConnection(att.AccountID, att.ID, label, arenaWireGuardConfigFile, cidrs)
		if err != nil {
			return 0, fmt.Errorf("登记 Arena WireGuard 通道失败: %w", err)
		}
	}
	// 连接行一落地就登记通道：之后任一步失败，close 都能枚举到这条记录并把它清掉。
	if _, uerr := s.m.pg.UpsertArenaChannel(att.ID, db.ArenaChannelWireGuard, endpoint, "", connID); uerr != nil {
		return 0, uerr
	}
	return connID, nil
}

// prepareArenaWireGuardChannel 建/复用 attempt 专属的 WireGuard sidecar：
// 私钥写进 vpnSupervisor 的连接目录（gitignored、0600），配置引用只留文件名，
// 然后走 vpnSupervisor.Start 的通用启动路径（裁决、就绪等待、状态落库都不变）。
// 登记先于配置与启动（见 registerArenaWireGuardChannel）：启动失败只留下可回收的行。
func (s *Server) prepareArenaWireGuardChannel(ctx context.Context, att db.ArenaAttempt, wg platform.WireGuardConfig) error {
	if err := arenaValidateWireGuard(wg); err != nil {
		return err
	}
	cidrs, err := arenaWireGuardCIDRs(wg)
	if err != nil {
		return err
	}
	connID, err := s.registerArenaWireGuardChannel(att, strings.TrimSpace(wg.Endpoint), cidrs)
	if err != nil {
		return err
	}

	cfgDir := s.vpnSup().configDir(connID)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return fmt.Errorf("创建 WireGuard 配置目录失败: %w", err)
	}
	cfgPath := filepath.Join(cfgDir, arenaWireGuardConfigFile)
	if err := os.WriteFile(cfgPath, []byte(arenaWireGuardConfig(wg, cidrs)), 0o600); err != nil {
		return fmt.Errorf("写入 WireGuard 配置失败: %w", err)
	}

	conn, err := s.m.pg.VPNConnectionByID(connID)
	if err != nil {
		return err
	}
	if conn.Status != db.VPNStateRunning {
		if _, err := s.vpnSup().Start(ctx, conn); err != nil {
			return fmt.Errorf("启动 Arena WireGuard sidecar 失败: %w", err)
		}
	}
	return nil
}

// prepareArenaNetwork 按平台 access 实际下发的通道准备出站：两种都下发时都登记，
// 容器侧优先共享 WireGuard netns（SOCKS5 出口是更弱的一层）。没有任何通道时
// 返回空视图（容器直连），不视为错误。
//
// 准备与 close 互斥（attempt 级跨实例锁），并在锁内复核 attempt 仍 active：
// close 收回授权之后，在途的准备不能再建出带凭据的通道。
func (s *Server) prepareArenaNetwork(ctx context.Context, att db.ArenaAttempt, acc platform.AttemptAccess) (arenaNetwork, error) {
	if s.m == nil || s.m.pg == nil {
		return s.prepareArenaNetworkLocked(ctx, att, acc)
	}
	release, err := s.m.pg.LockArenaAttempt(ctx, att.ID)
	if err != nil {
		return arenaNetwork{}, err
	}
	defer release()
	return s.prepareArenaNetworkLocked(ctx, att, acc)
}

// prepareArenaNetworkLocked 是准备通道的本体；调用方必须已持有 attempt 级锁
// （interactive start 与 closeArenaAttemptChain 都整段持锁）。
func (s *Server) prepareArenaNetworkLocked(ctx context.Context, att db.ArenaAttempt, acc platform.AttemptAccess) (arenaNetwork, error) {
	if s.m != nil && s.m.pg != nil {
		cur, err := s.m.pg.GetAttempt(att.ID)
		if err != nil {
			return arenaNetwork{}, fmt.Errorf("复核 attempt #%d 状态失败: %w", att.ID, err)
		}
		if cur.Status != db.ArenaAttemptActive {
			return arenaNetwork{}, fmt.Errorf("%w：拒绝为 attempt #%d 准备网络通道", db.ErrArenaAttemptClosed, att.ID)
		}
	}
	wg := acc.WireGuard
	if wg != nil && strings.TrimSpace(wg.Endpoint) != "" && strings.TrimSpace(wg.PrivateKey) != "" {
		if err := s.prepareArenaWireGuardChannel(ctx, att, *wg); err != nil {
			return arenaNetwork{}, err
		}
	}
	for _, ep := range acc.SOCKS5 {
		if strings.TrimSpace(ep.Host) == "" && ep.Port <= 0 {
			continue
		}
		if err := s.prepareArenaSocksChannel(att, ep); err != nil {
			return arenaNetwork{}, err
		}
		break // 只登记第一个可用端点：多出口的选路属平台侧语义，这里不做猜测
	}
	return s.arenaNetworkForAttempt(att.ID)
}

// arenaNetworkForAttempt 读回 attempt 已登记的通道，构造容器出站视图。
// WireGuard 通道要求 sidecar 仍 running：给容器挂一个已消失的 netns 只会得到一个
// 静默断网的容器，宁可在这里失败。
func (s *Server) arenaNetworkForAttempt(attemptID int64) (arenaNetwork, error) {
	var out arenaNetwork
	if s.m == nil || s.m.pg == nil || attemptID <= 0 {
		return out, nil
	}
	chans, err := s.m.pg.ArenaChannels(attemptID)
	if err != nil {
		return out, err
	}
	for _, c := range chans {
		switch c.Kind {
		case db.ArenaChannelWireGuard:
			if c.VPNConnectionID <= 0 {
				continue
			}
			conn, cerr := s.m.pg.VPNConnectionByID(c.VPNConnectionID)
			if cerr != nil {
				return out, fmt.Errorf("读取 Arena WireGuard 通道失败: %w", cerr)
			}
			if conn.Status != db.VPNStateRunning {
				return out, fmt.Errorf("Arena WireGuard 通道未就绪（状态 %s），请重新准备通道", conn.Status)
			}
			out.Sidecar = conn.ContainerName
			if out.Sidecar == "" {
				out.Sidecar = vpnContainerName(conn.ID)
			}
		case db.ArenaChannelSocks5:
			if c.SecretRef == "" {
				continue
			}
			b, rerr := os.ReadFile(filepath.Join(s.arenaSecretsDir(attemptID), c.SecretRef))
			if rerr != nil {
				return out, fmt.Errorf("读取 SOCKS5 出口文件失败: %w", rerr)
			}
			out.ProxyURL = strings.TrimSpace(string(b))
		}
	}
	return out, nil
}

// arenaNetworkForTask 按任务题卡的 arena 段解析出站通道；未绑定 attempt 的任务
// 返回空视图（零改动）。供本地工具/worker 容器启动时注入网络。
func (s *Server) arenaNetworkForTask(ctx context.Context, taskID int64) (arenaNetwork, error) {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return arenaNetwork{}, nil
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Arena == nil || card.Arena.AttemptDBID <= 0 {
		return arenaNetwork{}, nil
	}
	return s.arenaNetworkForAttempt(card.Arena.AttemptDBID)
}

// arenaTaskPlatformHost 返回 arena 绑定任务的平台 API 主机名。SOCKS5 通道把
// ALL_PROXY 注进容器后，平台 API 必须留在 NO_PROXY 里直连——求解面/模型客户端
// 自己也是显式直连的（platform/solver 构造时 Proxy:nil），这里让 shell 侧一致。
func (s *Server) arenaTaskPlatformHost(taskID int64) string {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return ""
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Arena == nil || card.Arena.AttemptDBID <= 0 {
		return ""
	}
	att, err := s.m.pg.GetAttempt(card.Arena.AttemptDBID)
	if err != nil {
		return ""
	}
	acct, err := s.m.pg.PlatformAccountByID(att.AccountID)
	if err != nil {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(acct.BaseURL))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Hostname())
}

// arenaNoProxy 组装 SOCKS5 通道下必须直连的主机：平台 API 与回环，去重保序。
func arenaNoProxy(hosts ...string) string {
	seen := map[string]bool{}
	out := []string{}
	for _, h := range append(hosts, "127.0.0.1", "localhost", "::1") {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return strings.Join(out, ",")
}

// arenaChannelTeardownError 表示本地状态已收口、但容器/通道拆除没做完：
// 通道登记与容器标签保留在库里/daemon 里，重复 close（或 Task 6 的待清理重试）
// 会再拆一次。
type arenaChannelTeardownError struct{ cause error }

func (e *arenaChannelTeardownError) Error() string {
	return "attempt 本地残留拆除未完成: " + e.cause.Error() + "（登记保留，重复关闭会重试）"
}

func (e *arenaChannelTeardownError) Unwrap() error { return e.cause }

// arenaDockerRun 是收口链与 interactive stop 共用的 docker 调用缝：测试注入停止
// 失败或观察副作用，验证收口不会在容器还在跑的时候宣称清理成功、终态 stop 不触
// 达 docker。
var arenaDockerRun = runDockerCLI

// isNoSuchContainer 判断 docker 输出是不是「容器本就不存在」——幂等收口把它当成功。
// docker rm 打印 No such container，docker inspect 打印 No such object，两者都收。
func isNoSuchContainer(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "no such container") || strings.Contains(low, "no such object")
}

// removeArenaContainer 强删一个容器，nil 表示「确认它已不在」。docker CLI 不存在
// （本机没有 docker）时没有容器可删，按成功处理；其余任何失败都必须冒泡。
func removeArenaContainer(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	out, err := arenaDockerRun(ctx, "rm", "-f", name)
	if err == nil || isNoSuchContainer(out) || errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	return fmt.Errorf("移除容器 %s 失败: %v: %s", name, err, strings.TrimSpace(out))
}

// teardownArenaChannels 拆除一个 attempt 的全部通道：停 sidecar、删配置与出口
// 文件、删通道登记。每步按「已消失即成功」处理，整条链幂等。
// 任一步失败都保留对应登记，让下一次收口重试而不是留下无主的容器或文件。
// 除通道登记外还按 arena_attempt_id 补查连接行：登记缺失的残留（建行与登记之间
// 退出/写失败）同样要停掉、删配置、注销。
func (s *Server) teardownArenaChannels(ctx context.Context, attemptID int64) error {
	if s.m == nil || s.m.pg == nil || attemptID <= 0 {
		return nil
	}
	chans, err := s.m.pg.ArenaChannels(attemptID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, arenaTeardownTimeout)
	defer cancel()
	var errs []error
	torn := map[int64]bool{}
	for _, c := range chans {
		if c.Kind == db.ArenaChannelWireGuard && c.VPNConnectionID > 0 {
			torn[c.VPNConnectionID] = true
			if terr := s.teardownArenaSidecar(ctx, c.VPNConnectionID); terr != nil {
				errs = append(errs, terr)
				continue
			}
		}
		if derr := s.m.pg.DeleteArenaChannel(c.ID); derr != nil {
			errs = append(errs, fmt.Errorf("注销通道登记失败: %w", derr))
		}
	}
	residual, rerr := s.m.pg.ListVPNConnectionsByArenaAttempt(attemptID)
	switch {
	case rerr != nil:
		errs = append(errs, fmt.Errorf("补查 Arena sidecar 残留失败: %w", rerr))
	default:
		for _, conn := range residual {
			if torn[conn.ID] {
				continue
			}
			if terr := s.teardownArenaSidecar(ctx, conn.ID); terr != nil {
				errs = append(errs, terr)
			}
		}
	}
	if rerr := os.RemoveAll(s.arenaSecretsDir(attemptID)); rerr != nil {
		errs = append(errs, fmt.Errorf("删除通道凭据目录失败: %w", rerr))
	}
	return errors.Join(errs...)
}

// teardownArenaSidecar 停掉并注销一条 Arena WireGuard 连接。容器移除错误必须
// 冒泡：vpnSupervisor.Stop 忽略 docker rm 的失败后只回报数据库结果，把它当
// 「容器已删」会继续删配置与登记，丢掉重试依据。顺序也因此是「先确认容器消失，
// 再动配置与行」。
func (s *Server) teardownArenaSidecar(ctx context.Context, connID int64) error {
	sup := s.vpnSup()
	conn, err := s.m.pg.VPNConnectionByID(connID)
	if errors.Is(err, db.ErrNotFound) {
		// 登记已不在：容器按约定名与配置目录仍清理一次，但不留重试依据。
		if rerr := removeArenaContainer(ctx, vpnContainerName(connID)); rerr != nil {
			return rerr
		}
		_ = os.RemoveAll(sup.configDir(connID))
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 Arena sidecar #%d 登记失败: %w", connID, err)
	}
	if conn.Kind != "host" {
		name := conn.ContainerName
		if name == "" {
			name = vpnContainerName(conn.ID)
		}
		if rerr := removeArenaContainer(ctx, name); rerr != nil {
			return rerr
		}
	}
	// 容器已确认消失：Stop 只负责把状态落回 stopped（它自己的 rm 允许失败）。
	if serr := sup.Stop(ctx, conn); serr != nil {
		return fmt.Errorf("停止 Arena sidecar #%d 失败: %w", conn.ID, serr)
	}
	if derr := os.RemoveAll(sup.configDir(conn.ID)); derr != nil {
		return fmt.Errorf("删除 sidecar 配置目录失败: %w", derr)
	}
	if derr := s.m.pg.DeleteVPNConnection(conn.ID); derr != nil {
		return fmt.Errorf("注销 sidecar 登记失败: %w", derr)
	}
	return nil
}

// stopArenaAttemptContainers 移除该 attempt 下所有本地容器：interactive worker 与
// 评测工具容器（bench-worker）都带 attempt 标签。
// 主路径按 attempt 标签定位（任务行被删也照样能清），另按绑定任务名兜底覆盖未打
// 标签的旧容器——任务已软删除时容器名不变，兜底枚举必须包含软删行；任何一次移除
// 失败都返回错误——收口链据此留待重试，不能宣称已清理。
func (s *Server) stopArenaAttemptContainers(ctx context.Context, attemptID int64) error {
	if s.m == nil || s.m.pg == nil || attemptID <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := arenaDockerRun(ctx, "ps", "-aq",
		"--filter", "label="+arenaAttemptLabelKey+"="+strconv.FormatInt(attemptID, 10))
	var errs []error
	switch {
	case err == nil:
		for _, id := range strings.Fields(out) {
			if rerr := removeArenaContainer(ctx, id); rerr != nil {
				errs = append(errs, rerr)
			}
		}
	case errors.Is(err, exec.ErrNotFound):
		// 本机没有 docker：不存在由本进程创建的容器。
	default:
		errs = append(errs, fmt.Errorf("按标签定位 attempt 容器失败: %v: %s", err, strings.TrimSpace(out)))
	}
	taskIDs, terr := s.m.pg.TasksBoundToArenaAttemptIncludingDeleted(attemptID)
	if terr != nil {
		errs = append(errs, fmt.Errorf("查询 attempt 绑定任务失败: %w", terr))
	} else {
		for _, taskID := range taskIDs {
			if rerr := removeArenaContainer(ctx, arenaInteractiveContainerName(taskID)); rerr != nil {
				errs = append(errs, rerr)
			}
			if rerr := removeArenaContainer(ctx, benchmarkWorkerContainerName(taskID)); rerr != nil {
				errs = append(errs, rerr)
			}
		}
	}
	return errors.Join(errs...)
}

// closeArenaAttemptChain 是 attempt 收回的唯一入口（Task 6 收口链的一部分）：
// 先落本地终态与平台声明范围收回（CloseAttempt，幂等），再拆网络通道与本地
// interactive 容器。通道拆除失败不回滚终态——授权已经收回，残留的只是容器与
// 文件，重复 close 会补拆，不会让平台声明地址复活。
//
// 终态先落、销毁再持锁：closeLocal 是事务内的一次写入（授权收回不是尽力而为），
// 之后的容器/通道销毁才与在途 start 串行化——销毁必须等在途 start 落地，否则
// 它建出的容器与出口会绕过这次收回留在原地。锁只包住销毁，不包平台/终态写入，
// 收口链与调用方（批次行锁）因此不会出现「行锁等 advisory lock」的反向等待。
func (s *Server) closeArenaAttemptChain(ctx context.Context, attemptID int64) (int64, error) {
	closeLocal := s.m.pg.CloseAttempt
	if s.arenaCloseAttempt != nil {
		closeLocal = s.arenaCloseAttempt
	}
	revoked, err := closeLocal(attemptID)
	if err != nil {
		return revoked, err
	}
	var release func()
	if s.m != nil && s.m.pg != nil {
		r, lerr := s.m.pg.LockArenaAttempt(ctx, attemptID)
		if lerr != nil {
			return revoked, lerr
		}
		release = r
	}
	if release != nil {
		defer release()
	}
	var errs []error
	if cerr := s.stopArenaAttemptContainers(ctx, attemptID); cerr != nil {
		errs = append(errs, cerr)
	}
	if terr := s.teardownArenaChannels(ctx, attemptID); terr != nil {
		errs = append(errs, terr)
	}
	if len(errs) > 0 {
		return revoked, &arenaChannelTeardownError{cause: errors.Join(errs...)}
	}
	return revoked, nil
}
