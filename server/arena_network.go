package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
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

// prepareArenaWireGuardChannel 建/复用 attempt 专属的 WireGuard sidecar：
// 私钥写进 vpnSupervisor 的连接目录（gitignored、0600），配置引用只留文件名，
// 然后走 vpnSupervisor.Start 的通用启动路径（裁决、就绪等待、状态落库都不变）。
func (s *Server) prepareArenaWireGuardChannel(ctx context.Context, att db.ArenaAttempt, wg platform.WireGuardConfig) error {
	if err := arenaValidateWireGuard(wg); err != nil {
		return err
	}
	cidrs, err := arenaWireGuardCIDRs(wg)
	if err != nil {
		return err
	}
	label := arenaChannelLabel(att.ID)
	ch, err := s.m.pg.ArenaChannelByKind(att.ID, db.ArenaChannelWireGuard)
	var connID int64
	switch {
	case err == nil && ch.VPNConnectionID > 0:
		connID = ch.VPNConnectionID
		if uerr := s.m.pg.UpdateVPNConnection(connID, "wireguard", label, arenaWireGuardConfigFile, cidrs); uerr != nil {
			return uerr
		}
	case errors.Is(err, db.ErrNotFound):
		connID, err = s.m.pg.CreateArenaVPNConnection(att.AccountID, att.ID, label, arenaWireGuardConfigFile, cidrs)
		if err != nil {
			return fmt.Errorf("登记 Arena WireGuard 通道失败: %w", err)
		}
	default:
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
	_, err = s.m.pg.UpsertArenaChannel(att.ID, db.ArenaChannelWireGuard, strings.TrimSpace(wg.Endpoint), "", connID)
	return err
}

// prepareArenaNetwork 按平台 access 实际下发的通道准备出站：两种都下发时都登记，
// 容器侧优先共享 WireGuard netns（SOCKS5 出口是更弱的一层）。没有任何通道时
// 返回空视图（容器直连），不视为错误。
func (s *Server) prepareArenaNetwork(ctx context.Context, att db.ArenaAttempt, acc platform.AttemptAccess) (arenaNetwork, error) {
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

// arenaChannelTeardownError 表示本地状态已收口、但通道拆除没做完：
// 通道登记保留在库里，重复 close（或 Task 6 的待清理重试）会再拆一次。
type arenaChannelTeardownError struct{ cause error }

func (e *arenaChannelTeardownError) Error() string {
	return "attempt 通道拆除未完成: " + e.cause.Error() + "（登记保留，重复关闭会重试）"
}

func (e *arenaChannelTeardownError) Unwrap() error { return e.cause }

// teardownArenaChannels 拆除一个 attempt 的全部通道：停 sidecar、删配置与出口
// 文件、删通道登记。每步按「已消失即成功」处理，整条链幂等。
// 任一步失败都保留对应登记，让下一次收口重试而不是留下无主的容器或文件。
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
	sup := s.vpnSup()
	var errs []error
	for _, c := range chans {
		switch c.Kind {
		case db.ArenaChannelWireGuard:
			if c.VPNConnectionID > 0 {
				conn, cerr := s.m.pg.VPNConnectionByID(c.VPNConnectionID)
				switch {
				case cerr == nil:
					if serr := sup.Stop(ctx, conn); serr != nil {
						errs = append(errs, fmt.Errorf("停止 sidecar #%d 失败: %w", conn.ID, serr))
						continue
					}
					if derr := os.RemoveAll(sup.configDir(conn.ID)); derr != nil {
						errs = append(errs, fmt.Errorf("删除 sidecar 配置目录失败: %w", derr))
						continue
					}
					if derr := s.m.pg.DeleteVPNConnection(conn.ID); derr != nil {
						errs = append(errs, fmt.Errorf("注销 sidecar 登记失败: %w", derr))
						continue
					}
				case errors.Is(cerr, db.ErrNotFound):
					// 登记已不在：容器/配置可能残留，仍按幂等清理一次。
					_ = sup.Stop(ctx, db.VPNConnection{ID: c.VPNConnectionID, Kind: db.ArenaChannelWireGuard})
					_ = os.RemoveAll(sup.configDir(c.VPNConnectionID))
				default:
					errs = append(errs, fmt.Errorf("读取 sidecar 登记失败: %w", cerr))
					continue
				}
			}
		}
		if derr := s.m.pg.DeleteArenaChannel(c.ID); derr != nil {
			errs = append(errs, fmt.Errorf("注销通道登记失败: %w", derr))
		}
	}
	if rerr := os.RemoveAll(s.arenaSecretsDir(attemptID)); rerr != nil {
		errs = append(errs, fmt.Errorf("删除通道凭据目录失败: %w", rerr))
	}
	return errors.Join(errs...)
}

// stopArenaInteractiveContainers 移除该 attempt 下所有本地 interactive worker
// 容器。容器名按任务编号确定，任务已删也照样能清（题卡快照可能已不在）。
func (s *Server) stopArenaInteractiveContainers(attemptID int64) {
	if s.m == nil || s.m.pg == nil || attemptID <= 0 {
		return
	}
	taskIDs, err := s.m.pg.TasksBoundToArenaAttempt(attemptID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, taskID := range taskIDs {
		_, _ = runDockerCLI(ctx, "rm", "-f", arenaInteractiveContainerName(taskID))
	}
}

// closeArenaAttemptChain 是 attempt 收回的唯一入口（Task 6 收口链的一部分）：
// 先落本地终态与平台声明范围收回（CloseAttempt，幂等），再拆网络通道与本地
// interactive 容器。通道拆除失败不回滚终态——授权已经收回，残留的只是容器与
// 文件，重复 close 会补拆，不会让平台声明地址复活。
func (s *Server) closeArenaAttemptChain(ctx context.Context, attemptID int64) (int64, error) {
	closeLocal := s.m.pg.CloseAttempt
	if s.arenaCloseAttempt != nil {
		closeLocal = s.arenaCloseAttempt
	}
	revoked, err := closeLocal(attemptID)
	if err != nil {
		return revoked, err
	}
	s.stopArenaInteractiveContainers(attemptID)
	if terr := s.teardownArenaChannels(ctx, attemptID); terr != nil {
		return revoked, &arenaChannelTeardownError{cause: terr}
	}
	return revoked, nil
}
