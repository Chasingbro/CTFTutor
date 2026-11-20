// Command ctftutor-connector 是 Windows 用户态连接器：主动长轮询平台领取命令。
//
// 已实现：pair（本机确认后兑换短期配对码，token 用 DPAPI 保存）与 serve
// （心跳 + 控制通道长轮询 + 发现请求处理 + 运行领取与生命周期）。serve 不认识的
// 命令不 ack，明确返回「尚未实现」而不是假装执行。
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
)

const connectorVersion = "0.1.0-u2"

// serveRetryBackoff 是命令处理失败后的退避：不 ack 失败命令（平台会重投），
// 但连续失败不能变成忙等。
const serveRetryBackoff = 5 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `用法:
  ctftutor-connector pair  -platform <平台地址> [-code <配对码>] [-token-file <路径>] [-allow-plaintext-loopback]
  ctftutor-connector serve -platform <平台地址> [-token-file <路径>] [-heartbeat 5s] [-poll 25s]
  ctftutor-connector version

配对: 平台 owner 先生成短时配对码；本命令先在终端显示部署指纹与账户，输入 yes 后才兑换。
设备 token 以 Windows DPAPI 加密保存，令牌正文不打印、不进日志。
serve 维持心跳与控制长轮询，并领取平台派给本机的运行授权；不执行网页下发的命令或路径。
`)
}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		usage(errOut)
		return 2
	}
	switch args[0] {
	case "pair":
		return runPair(args[1:], in, out, errOut)
	case "serve":
		return runServe(args[1:], out, errOut)
	case "version", "-v", "--version":
		fmt.Fprintf(out, "ctftutor-connector %s (protocol %d, %s/%s)\n",
			connectorVersion, connector.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "--help":
		usage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "未知子命令: %s\n", args[0])
		usage(errOut)
		return 2
	}
}

// normalizeInputCode 与平台一致地去掉分隔符与空白并转大写。
func normalizeInputCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		switch r {
		case '-', ' ', '\t', '\r', '\n':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

type pairClient interface {
	PairingPreview(ctx context.Context, code string) (*connector.PairingPreview, error)
	RedeemPairing(ctx context.Context, req connector.PairRedeemRequest) (*connector.PairRedeemResponse, error)
}

type pairRequest struct {
	platform  string
	code      string
	tokenPath string
	label     string
	hostname  string
}

// confirmPairing 显示部署指纹与账户，只有明确输入 yes 才算确认。
// 不接受回车、y 或参数默认值——静默配对被拒绝。
func confirmPairing(in *bufio.Reader, out io.Writer, pv *connector.PairingPreview) (bool, error) {
	if pv == nil {
		return false, errors.New("平台未返回配对信息")
	}
	fmt.Fprintf(out, "部署指纹: %s\n账户: %s\n有效期至: %s\n",
		pv.DeploymentFingerprint, pv.OwnerUsername, pv.ExpiresAt.Format(time.RFC3339))
	fmt.Fprint(out, "确认以上指纹与本机平台一致，请输入 yes 继续: ")
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.EqualFold(strings.TrimSpace(line), "yes"), nil
}

// pairWith 是可测试的配对主流程：预览 → 本机确认 → 兑换 → DPAPI 保存。
func pairWith(ctx context.Context, c pairClient, req pairRequest, in *bufio.Reader, out io.Writer) error {
	preview, err := c.PairingPreview(ctx, req.code)
	if err != nil {
		return err
	}
	ok, err := confirmPairing(in, out, preview)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("已取消：未在本机确认部署指纹与账户")
	}
	resp, err := c.RedeemPairing(ctx, connector.PairRedeemRequest{
		ProtocolVersion:       connector.ProtocolVersion,
		Code:                  req.code,
		DeploymentFingerprint: preview.DeploymentFingerprint,
		Label:                 req.label,
		Hostname:              req.hostname,
		OS:                    runtime.GOOS,
		Version:               connectorVersion,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(resp.ConnectorToken) == "" {
		return errors.New("平台未返回设备令牌")
	}
	if err := connector.SaveTokenFile(req.tokenPath, resp.ConnectorToken); err != nil {
		return fmt.Errorf("保存设备令牌失败（未写入明文）: %w", err)
	}
	fmt.Fprintf(out, "已配对连接器 #%d（账户 %s）\ntoken 已保存: %s\n下一步: ctftutor-connector serve -platform %s\n",
		resp.ConnectorID, resp.OwnerUsername, req.tokenPath, req.platform)
	return nil
}

func runPair(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		platform       string
		code           string
		tokenFile      string
		label          string
		allowPlaintext bool
	)
	fs.StringVar(&platform, "platform", "", "平台地址，例如 https://127.0.0.1:9787")
	fs.StringVar(&code, "code", "", "平台生成的短时配对码；留空则交互输入")
	fs.StringVar(&tokenFile, "token-file", "", "设备 token 保存路径；默认在 %LOCALAPPDATA%\\CTFTutor\\connector")
	fs.StringVar(&label, "label", "", "设备显示名；默认取主机名")
	fs.BoolVar(&allowPlaintext, "allow-plaintext-loopback", false, "允许对回环地址使用明文 http（仅本机调试）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(platform) == "" {
		fmt.Fprintln(errOut, "-platform 必填")
		return 2
	}
	client, err := connector.NewClient(connector.ClientOptions{
		BaseURL:                platform,
		AllowPlaintextLoopback: allowPlaintext,
	})
	if err != nil {
		fmt.Fprintf(errOut, "平台地址不可用: %v\n", err)
		return 2
	}
	reader := bufio.NewReader(in)
	code = normalizeInputCode(code)
	if code == "" {
		fmt.Fprint(out, "配对码: ")
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintf(errOut, "读取配对码失败: %v\n", err)
			return 1
		}
		code = normalizeInputCode(line)
	}
	if code == "" {
		fmt.Fprintln(errOut, "配对码不能为空")
		return 1
	}
	path := strings.TrimSpace(tokenFile)
	if path == "" {
		p, err := connector.DefaultTokenPath()
		if err != nil {
			fmt.Fprintf(errOut, "无法确定 token 路径: %v\n", err)
			return 1
		}
		path = p
	}
	hostname, _ := os.Hostname()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err = pairWith(ctx, client, pairRequest{
		platform: platform, code: code, tokenPath: path, label: label, hostname: hostname,
	}, reader, out)
	if err != nil {
		if errors.Is(err, connector.ErrCrossHostRedirect) {
			fmt.Fprintf(errOut, "配对失败: 平台发生了跨主机重定向，已拒绝携带凭据: %v\n", err)
			return 1
		}
		fmt.Fprintf(errOut, "配对失败: %v\n", err)
		return 1
	}
	return 0
}

// serveClient 是 serveLoop 需要的平台能力；测试用假实现代替真实 HTTP。
type serveClient interface {
	Heartbeat(ctx context.Context) (*connector.HeartbeatResponse, error)
	Control(ctx context.Context, afterID int64, wait time.Duration) (*connector.ControlResponse, error)
	Ack(ctx context.Context, ids []int64) error
}

// commandHandler 处理一条控制命令。返回错误表示未完成：不 ack，交给平台重投。
type commandHandler interface {
	Handle(ctx context.Context, cmd connector.Command) error
}

// serveLoop 同时维持心跳与控制长轮询：长轮询等待期间心跳不被阻塞。
// retry 是命令处理失败后的退避——失败命令不 ack，但也不能立刻重领造成空转。
func serveLoop(ctx context.Context, c serveClient, h commandHandler, heartbeat, poll, retry time.Duration, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, err := c.Heartbeat(ctx); err != nil {
		return err
	}
	var ackCursor atomic.Int64
	pollErr := make(chan error, 1)
	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			resp, err := c.Control(ctx, ackCursor.Load(), poll)
			if err != nil {
				select {
				case pollErr <- err:
				default:
				}
				return
			}
			ids := make([]int64, 0, len(resp.Commands))
			var handleErr error
			for _, cmd := range resp.Commands {
				if herr := h.Handle(ctx, cmd); herr != nil {
					handleErr = herr
					fmt.Fprintf(out, "命令 %d (%s) 未完成，等待平台重投: %v\n", cmd.ID, cmd.Kind, herr)
					break
				}
				ids = append(ids, cmd.ID)
			}
			if len(ids) > 0 {
				if err := c.Ack(ctx, ids); err != nil {
					select {
					case pollErr <- err:
					default:
					}
					return
				}
				ackCursor.Store(ids[len(ids)-1])
			}
			if handleErr != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(retry):
				}
			}
		}
	}()
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-pollErr:
			return err
		case <-ticker.C:
			if _, err := c.Heartbeat(ctx); err != nil {
				return err
			}
		}
	}
}

func runServe(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		platform       string
		tokenFile      string
		allowPlaintext bool
	)
	heartbeat := 5 * time.Second
	poll := connector.MaxControlWait
	fs.StringVar(&platform, "platform", "", "平台地址，例如 https://127.0.0.1:9787")
	fs.StringVar(&tokenFile, "token-file", "", "设备 token 路径；默认在 %LOCALAPPDATA%\\CTFTutor\\connector")
	fs.BoolVar(&allowPlaintext, "allow-plaintext-loopback", false, "允许对回环地址使用明文 http（仅本机调试）")
	fs.DurationVar(&heartbeat, "heartbeat", 5*time.Second, "心跳间隔")
	fs.DurationVar(&poll, "poll", connector.MaxControlWait, "控制通道单次长轮询上限（≤25s）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(platform) == "" {
		fmt.Fprintln(errOut, "-platform 必填")
		return 2
	}
	if heartbeat <= 0 || poll <= 0 {
		fmt.Fprintln(errOut, "-heartbeat 与 -poll 必须为正")
		return 2
	}
	path := strings.TrimSpace(tokenFile)
	if path == "" {
		p, err := connector.DefaultTokenPath()
		if err != nil {
			fmt.Fprintf(errOut, "无法确定 token 路径: %v\n", err)
			return 1
		}
		path = p
	}
	token, err := connector.LoadTokenFile(path)
	if err != nil {
		fmt.Fprintf(errOut, "读取设备令牌失败（先运行 pair）: %v\n", err)
		return 1
	}
	client, err := connector.NewClient(connector.ClientOptions{
		BaseURL:                platform,
		Token:                  token,
		AllowPlaintextLoopback: allowPlaintext,
	})
	if err != nil {
		fmt.Fprintf(errOut, "平台地址不可用: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	handler, err := connector.NewCommandHandler(connector.CommandHandlerOptions{
		Discover: func() ([]connector.DiscoveredInstall, error) {
			return connector.DiscoverClients(connector.DefaultDiscoveryEnv())
		},
		Report: client.ReportDiscovery,
		Log:    out,
	})
	if err != nil {
		fmt.Fprintf(errOut, "命令处理未就绪: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "已连接平台，设备令牌 %s（仅提示末 4 位）\n", client.TokenHint())
	// 运行循环与心跳/控制长轮询并发：心跳阻塞长轮询时仍能领取运行授权。
	runLoop, err := connector.NewRunLoop(connector.RunLoopOptions{Client: client, Log: out})
	if err != nil {
		fmt.Fprintf(errOut, "运行循环未就绪: %v\n", err)
		return 1
	}
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	loopErr := make(chan error, 1)
	go func() {
		err := runLoop.Run(loopCtx)
		if err != nil {
			// 运行循环致命失败（令牌撤销/协议不兼容）时一并结束控制通道。
			stopLoop()
		}
		loopErr <- err
	}()
	serveErr := serveLoop(ctx, client, handler, heartbeat, poll, serveRetryBackoff, out)
	stopLoop()
	if err := <-loopErr; serveErr == nil && err != nil {
		serveErr = err
	}
	if serveErr != nil {
		if connector.IsConnectorRevoked(serveErr) {
			fmt.Fprintf(errOut, "设备令牌已失效或连接器已撤销，请重新配对: %v\n", serveErr)
		} else {
			fmt.Fprintf(errOut, "连接器已停止: %v\n", serveErr)
		}
		return 1
	}
	return 0
}
