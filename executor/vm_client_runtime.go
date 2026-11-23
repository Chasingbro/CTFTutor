package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// VM 内真实客户端（claude/pi）路径的固定落点。guest 只按这些常量执行：bundle
// 上传目标、解包目录、wrapper 路径、只读配置目录、运行 HOME 与模型出口都不是
// 运行期参数，题面文字与 worker 帧无法改写其中任何一项。
const (
	vmClientBundlePath  = "/home/worker/client.tar.gz"
	vmClientRoot        = "/home/worker/client"
	vmClientWrapperPath = vmClientRoot + "/client-wrapper.mjs"
	vmClientConfigPath  = vmClientRoot + "/config"
	vmClientHome        = "/home/worker/run"
	vmClientPath        = vmClientRoot + "/bin:/usr/local/bin:/usr/bin:/bin"

	// vmClientBundleMax 同时限制宿主侧读取与 guest 侧 stdin 写入；Claude+pi
	// 固定包约 820 MB，留出 tar 头与配置余量。
	vmClientBundleMax = 1 << 30

	// vmModelForwardPort 是本轮唯一开放的 guest→宿主端口；ACL、wrapper env 与
	// 受信配置校验共用这一个值。
	vmModelForwardPort = 3425
)

var (
	errVMClientBundleInvalid = errors.New("VM client bundle invalid")
	errVMClientUploadFailed  = errors.New("VM client bundle upload failed")
	errVMClientUnpackFailed  = errors.New("VM client bundle unpack failed")
)

// 就绪检查、上传与解包只允许这三条固定命令；路径全部来自上面的常量。解包前先建
// 运行 HOME，让 wrapper 起来时 cwd 已存在。
var (
	vmClientReadyCommand   = "cat " + vmReadyPath
	vmClientUploadCommand  = "cat > " + vmClientBundlePath
	vmClientExtractCommand = "mkdir -p " + vmClientHome + " " + vmClientRoot + " && tar --no-same-owner -xzf " + vmClientBundlePath + " -C " + vmClientRoot
)

// VMClientRuntimeConfig 是部署侧受信配置。它不读任务内容、不读宿主客户端目录，
// 也不接受运行载荷覆盖；缺一项就在创建 VM 之前失败。
type VMClientRuntimeConfig struct {
	Kind            string
	BundlePath      string
	WrapperPath     string
	ClientConfigDir string
	ModelEndpoint   string
}

// vmClientSpec 是校验后的不可变副本；bundle 只在内存中，交给 SSH 上传后不再变化。
type vmClientSpec struct {
	kind    string
	command string
	bundle  []byte
}

// vmClientWorkerCommand 是客户端路径唯一的命令构造入口：固定 env 前缀、固定
// 解释器与脚本路径，端点必须已通过 validModelEndpoint 且端口为固定中继口。
func vmClientWorkerCommand(kind, endpoint string) (string, error) {
	switch kind {
	case WorkerRuntimeClaude, WorkerRuntimePi:
	default:
		return "", errors.New("VM client runtime kind rejected")
	}
	if !validModelEndpoint(endpoint) || !strings.HasSuffix(endpoint, ":"+strconv.Itoa(vmModelForwardPort)) {
		return "", errors.New("VM model endpoint rejected")
	}
	return "env -i HOME=" + vmClientHome + " PATH=" + vmClientPath + " " + clientConfigEnv + "=" + vmClientConfigPath + " " + modelEndpointEnv + "=" + endpoint + " node " + vmClientWrapperPath, nil
}

// NewVMClientRuntime 在 U10 VM 运行时之上只增加受信客户端路径：bundle 必须存在、
// 结构完整，wrapper 与配置源必须存在，模型出口固定为 guest→宿主的一条中继。
func NewVMClientRuntime(p *Policy, base, fixture string, network VMNetwork, cfg VMClientRuntimeConfig) (*VMRuntime, error) {
	if p == nil {
		return nil, ErrRequestRejected
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !p.Enabled(BackendLinuxVM) {
		return nil, errors.New("linux_vm backend not enabled")
	}
	kind, err := normalizeWorkerRuntime(cfg.Kind)
	if err != nil || kind == WorkerRuntimeFixture {
		return nil, errors.New("VM client runtime requires claude or pi")
	}
	if !filepath.IsAbs(cfg.BundlePath) || !filepath.IsAbs(cfg.WrapperPath) || !filepath.IsAbs(cfg.ClientConfigDir) {
		return nil, errors.New("VM client runtime requires absolute trusted paths")
	}
	if info, e := os.Stat(cfg.WrapperPath); e != nil || !info.Mode().IsRegular() {
		return nil, errors.New("VM client wrapper must be a regular file")
	}
	// 配置源在宿主上只用于证明部署输入齐备；guest 只会收到 bundle 里的副本。
	if info, e := os.Stat(cfg.ClientConfigDir); e != nil || !info.IsDir() {
		return nil, errors.New("VM client config directory must exist")
	}
	if info, e := os.Stat(cfg.BundlePath); e != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > vmClientBundleMax {
		return nil, errors.New("VM client bundle unavailable")
	}
	bundle, e := os.ReadFile(cfg.BundlePath)
	if e != nil || len(bundle) == 0 || len(bundle) > vmClientBundleMax {
		return nil, errors.New("VM client bundle unavailable")
	}
	if e := inspectVMClientBundle(bundle); e != nil {
		return nil, e
	}
	endpoint := "http://" + network.HostIPv4 + ":" + strconv.Itoa(vmModelForwardPort)
	if cfg.ModelEndpoint != "" && cfg.ModelEndpoint != endpoint {
		return nil, errors.New("VM model endpoint rejected")
	}
	command, e := vmClientWorkerCommand(kind, endpoint)
	if e != nil {
		return nil, e
	}
	v, e := NewVMRuntime(p, base, fixture, network)
	if e != nil {
		return nil, e
	}
	v.client = &vmClientSpec{kind: kind, command: command, bundle: bundle}
	return v, nil
}

// inspectVMClientBundle 只接受 `client-wrapper.mjs` 加 `config/` 成员的安全 tar.gz：
// 解包路径不允许绝对路径、`..` 或控制字符，解压总量也不得超过读取上限。
func inspectVMClientBundle(bundle []byte) error {
	reader, err := gzip.NewReader(bytes.NewReader(bundle))
	if err != nil {
		return errVMClientBundleInvalid
	}
	defer reader.Close()
	archive := tar.NewReader(reader)
	wrapper, config := false, false
	var total int64
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errVMClientBundleInvalid
		}
		name := strings.TrimPrefix(header.Name, "./")
		if name == "" || name == "." {
			if header.Typeflag != tar.TypeDir {
				return errVMClientBundleInvalid
			}
			continue
		}
		if !clientBundleMemberOK(name) || header.Size < 0 {
			return errVMClientBundleInvalid
		}
		total += header.Size
		if total > 4*vmClientBundleMax {
			return errVMClientBundleInvalid
		}
		switch {
		case name == "client-wrapper.mjs" && header.Typeflag == tar.TypeReg:
			wrapper = true
		case strings.HasPrefix(name, "config/") && (header.Typeflag == tar.TypeReg || header.Typeflag == tar.TypeDir):
			config = true
		}
	}
	if !wrapper || !config {
		return errVMClientBundleInvalid
	}
	return nil
}

func clientBundleMemberOK(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
		return false
	}
	// tar 目录成员通常带尾斜杠；只对目录归一化尾部，路径主体仍须与 Clean 完全一致。
	clean := path.Clean(name)
	if strings.HasSuffix(name, "/") && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") {
		name = clean
	}
	if clean != name || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// uploadClientBundle 在 guest 启动后上传并解包；只有未就绪（dial、握手或 readiness
// 标记不匹配）才重试，内容或解包失败立即结束本轮，交给 RunReady 的清理路径销毁实例。
func (v *VMRuntime) uploadClientBundle(prepCtx context.Context, address, runID string, seed *vmSeedSensitive) error {
	for {
		err := uploadVMClientBundle(prepCtx, address, runID, seed, v.client.bundle)
		if err == nil {
			return nil
		}
		var preSpawn *vmSSHPreSpawnError
		if !errors.As(err, &preSpawn) {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-prepCtx.Done():
			timer.Stop()
			return errors.Join(err, prepCtx.Err())
		case <-timer.C:
		}
	}
}

// clientWorkerInput 把受信 kind 盖到启动帧上，载荷里的值不参与。
func (v *VMRuntime) clientWorkerInput(p RunStartPayload) (command string, input WorkerInput) {
	if v.client == nil {
		return vmFixtureWorkerCommand, WorkerInput{Prompt: p.Prompt}
	}
	return v.client.command, WorkerInput{Prompt: p.Prompt, RuntimeKind: v.client.kind}
}

// clientForwardPort 只在客户端路径开放固定中继；fixture 运行保持 U10 的三条规则。
func (v *VMRuntime) clientForwardPort() int {
	if v.client == nil {
		return 0
	}
	return vmModelForwardPort
}

// workerAddress 由受信网络配置派生（端口固定 22）；包内测试可注入本地假地址。
func (v *VMRuntime) workerAddress() string {
	if v.sshAddr != "" {
		return v.sshAddr
	}
	return net.JoinHostPort(v.network.GuestIPv4, "22")
}
