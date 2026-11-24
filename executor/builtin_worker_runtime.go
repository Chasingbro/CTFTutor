package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// builtin_worker 真实运行入口（计划 2026-11-23 U6）。三门禁缺一不可：
//   1. 策略已登记（Policy.Enabled + 镜像/网络登记）；
//   2. 部署清单就绪（镜像按 sha256 固定、worker 二进制固定路径、运行网络登记）；
//   3. 运行前授权（设备凭据在启动时装载，本次运行载荷必须带 MCP 与模型两个能力）。
// 清单与能力都来自受信配置；题面、guest 帧和运行载荷都无法覆盖其中任何一项。

// builtinWorkerBinaryPath 是镜像内 worker 二进制的唯一约定路径；清单只能登记它，
// 容器镜像与 VM 基础盘都装在同一位置。
const builtinWorkerBinaryPath = "/opt/ctftutor/ctftutor-worker"

// vmBuiltinWorkerWorkdir 是 VM 内置 worker 的固定工作目录；容器路径用 /workspace
// tmpfs，VM 复用镜像内的同一位置。
const vmBuiltinWorkerWorkdir = "/workspace"

// vmBuiltinWorkerPath 是 VM 内置 worker 的固定 PATH：guest 的 shell 工具靠它找到
// 镜像内工具链，env -i 后必须显式给出，且不来自题面或运行载荷。
const vmBuiltinWorkerPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// BuiltinWorkerManifest 是一次真实 builtin_worker 运行的环境清单。
type BuiltinWorkerManifest struct {
	Version      string      `json:"version" yaml:"version"`
	Image        ImagePolicy `json:"image" yaml:"image"`
	WorkerBinary string      `json:"worker_binary" yaml:"worker_binary"`
	Network      string      `json:"network" yaml:"network"`
	Slots        int         `json:"slots" yaml:"slots"`
}

func LoadBuiltinWorkerManifest(path string) (*BuiltinWorkerManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPolicyInvalid, err)
	}
	return ParseBuiltinWorkerManifest(data)
}

// ParseBuiltinWorkerManifest 与策略一样拒绝未知字段和多余文档，避免清单悄悄多出
// 未校验参数。
func ParseBuiltinWorkerManifest(data []byte) (*BuiltinWorkerManifest, error) {
	var m BuiltinWorkerManifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPolicyInvalid, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: 清单必须是单个文档", ErrPolicyInvalid)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *BuiltinWorkerManifest) Validate() error {
	if m == nil {
		return fmt.Errorf("%w: 空 builtin 清单", ErrPolicyInvalid)
	}
	if m.Version == "" {
		return fmt.Errorf("%w: builtin 清单缺少版本", ErrPolicyInvalid)
	}
	if m.Image.ID == "" || !digestPattern.MatchString(m.Image.Digest) {
		return fmt.Errorf("%w: builtin 镜像必须按 ID + sha256 摘要登记", ErrPolicyInvalid)
	}
	if !validWorkerBinary(m.WorkerBinary) || m.WorkerBinary != builtinWorkerBinaryPath {
		return fmt.Errorf("%w: builtin worker 二进制必须是 %s", ErrPolicyInvalid, builtinWorkerBinaryPath)
	}
	if !clientNamePattern.MatchString(m.Network) {
		return fmt.Errorf("%w: builtin 网络名 %q 未登记", ErrPolicyInvalid, m.Network)
	}
	if m.Slots < 1 || m.Slots > workerMaxSlots {
		return fmt.Errorf("%w: builtin slots 必须在 1..%d 之间", ErrPolicyInvalid, workerMaxSlots)
	}
	return nil
}

// CheckBuiltinManifest 校验清单与策略登记一致：镜像 ID→摘要、网络名、后端启用。
// 策略是登记的唯一来源，清单不能自带未登记的镜像或网络。
func (p *Policy) CheckBuiltinManifest(backend string, m BuiltinWorkerManifest) error {
	if p == nil || !ValidBackend(backend) || !p.Enabled(backend) {
		return fmt.Errorf("%w: 后端 %q 未启用", ErrBackendInvalid, backend)
	}
	image, err := p.resolveImage(m.Image.ID)
	if err != nil || image.ID != m.Image.ID || image.Digest != m.Image.Digest {
		return fmt.Errorf("%w: builtin 镜像与策略登记不一致", ErrRequestRejected)
	}
	if _, err := p.resolveNetwork(m.Network); err != nil {
		return fmt.Errorf("%w: builtin 网络未登记", ErrRequestRejected)
	}
	return nil
}

// builtinStdioPairs 与容器路径的 BuiltinWorkerEnv.stdioPairs 同序同值：容器走
// docker --env，VM 走固定命令前缀。两者靠测试锁住，避免四个 env 名漂移。
func builtinStdioPairs(session, epoch int64, slots int) [len(builtinWorkerStdioEnvNames)][2]string {
	return [len(builtinWorkerStdioEnvNames)][2]string{
		{builtinWorkerStdioEnvNames[0], builtinWorkerStdioTransport},
		{builtinWorkerStdioEnvNames[1], strconv.FormatInt(session, 10)},
		{builtinWorkerStdioEnvNames[2], strconv.FormatInt(epoch, 10)},
		{builtinWorkerStdioEnvNames[3], strconv.Itoa(slots)},
	}
}

// effectiveBuiltinSlots 取 manifest 槽位与运行 worker_limit 的较小值：worker_limit>0
// 时 guest 并发不得超运行声明（容器/VM 两路径共用，服务端 claim 另校验）。
func effectiveBuiltinSlots(manifestSlots, workerLimit int) int {
	if workerLimit > 0 && workerLimit < manifestSlots {
		return workerLimit
	}
	return manifestSlots
}

// BuiltinContainerRuntime 是容器后端的 builtin_worker 运行时。它只消费
// ContainerWorker 已建的 builtin 路径：固定二进制、stdio env 与 Ready 钩子。
type BuiltinContainerRuntime struct {
	policy   *Policy
	base     string
	manifest BuiltinWorkerManifest
	mu       sync.Mutex
	// evidence 只保存真实清理证据；rejected 只保存 Prepare 之前被拒绝的运行，
	// 两者都绑定 run_id，不能让一次拒绝借用另一轮的成功证据。
	evidence map[string]string
	rejected map[string]string
}

func NewBuiltinContainerRuntime(p *Policy, base string, m BuiltinWorkerManifest) (*BuiltinContainerRuntime, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := p.CheckBuiltinManifest(BackendContainer, m); err != nil {
		return nil, err
	}
	if _, err := NewClient(base, "origin-validation-only"); err != nil {
		return nil, err
	}
	return &BuiltinContainerRuntime{policy: p, base: base, manifest: m, evidence: map[string]string{}, rejected: map[string]string{}}, nil
}

// RunReady 在容器创建前完成三门禁中的运行期部分：载荷必须声明 builtin_worker 与
// 两个能力，镜像/网络必须与清单一致；Ready 只在 guest 握手通过后由 ContainerWorker
// 调用一次。
func (r *BuiltinContainerRuntime) RunReady(ctx context.Context, p RunStartPayload, emit func(string, string) error, ready func() error) (result RunResult, err error) {
	result.ExitCode = -1
	cfg, resources, err := r.workerConfig(p, ready)
	if err != nil {
		r.markRejected(p)
		return result, err
	}
	worker, err := NewContainerWorker(cfg, p.RunID, resources)
	if err != nil {
		r.markRejected(p)
		return result, err
	}
	worker.Ready = ready
	run, err := worker.Run(ctx, WorkerInput{Prompt: p.Prompt}, emit, nil)
	r.mu.Lock()
	r.evidence[p.RunID] = run.Evidence
	r.mu.Unlock()
	return RunResult{ExitCode: run.ExitCode}, err
}

func (r *BuiltinContainerRuntime) workerConfig(p RunStartPayload, ready func() error) (ContainerWorkerConfig, Resources, error) {
	var empty ContainerWorkerConfig
	if ready == nil {
		return empty, Resources{}, errors.New("builtin run readiness hook required")
	}
	if err := p.Validate(); err != nil {
		return empty, Resources{}, err
	}
	if p.Backend != BackendContainer || p.RuntimeKind != KindBuiltinWorker {
		return empty, Resources{}, fmt.Errorf("%w: builtin 容器运行类型 %q", ErrRequestRejected, p.RuntimeKind)
	}
	if p.PolicyDigest != r.policy.Digest() || !p.Deadline.After(time.Now()) {
		return empty, Resources{}, fmt.Errorf("%w: 策略摘要或期限过期", ErrRequestRejected)
	}
	if p.MCP == nil || p.Model == nil {
		return empty, Resources{}, fmt.Errorf("%w: builtin 运行缺少本次 MCP/模型能力", ErrRequestRejected)
	}
	spec, err := r.policy.resolveSpec(Request{RunID: p.RunID, Backend: p.Backend, Image: p.Image, Disk: p.Disk, Network: p.Network, Workspace: p.Workspace, Resources: Resources{VCPUs: p.Resources.VCPUs, MemoryBytes: p.Resources.MemoryBytes, DiskBytes: p.Resources.DiskBytes, ArtifactBytes: p.Resources.ArtifactBytes}})
	if err != nil {
		return empty, Resources{}, err
	}
	if spec.ImageDigest != r.manifest.Image.Digest || spec.Network != r.manifest.Network {
		return empty, Resources{}, fmt.Errorf("%w: 运行镜像/网络与 builtin 清单不一致", ErrRequestRejected)
	}
	env := BuiltinWorkerEnv{
		BaseURL:    r.base,
		MCPToken:   p.MCP.Token,
		ModelToken: p.Model.Token,
		SessionID:  p.SessionID,
		Epoch:      p.Epoch,
		Slots:      effectiveBuiltinSlots(r.manifest.Slots, p.WorkerLimit),
	}
	if err := env.Validate(); err != nil {
		return empty, Resources{}, err
	}
	return ContainerWorkerConfig{
		Image:        spec.ImageDigest,
		RuntimeKind:  WorkerRuntimeBuiltin,
		WorkerBinary: r.manifest.WorkerBinary,
		WorkerEnv:    &env,
	}, spec.Resources, nil
}

// markRejected 只为规范 run_id（session-epoch）登记 no-op 证据，避免把载荷里的
// 任意字符串写进清理证据。
func (r *BuiltinContainerRuntime) markRejected(p RunStartPayload) {
	if p.RunID != runIdentity(p.SessionID, p.Epoch) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rejected[p.RunID] = builtinContainerNoopEvidence(p.RunID)
}

func builtinContainerNoopEvidence(runID string) string {
	return "kind=" + WorkerRuntimeBuiltin + " container=none network=none run_id=" + runID
}

// Clean 只接受两种可证实的结论：真实清理成功，或运行在 Prepare 之前被同一次
// claim 拒绝。cleanup=unconfirmed 必须熔断，不能当成功证据。
func (r *BuiltinContainerRuntime) Clean(_ context.Context, p RunStartPayload) (string, error) {
	want := "kind=" + WorkerRuntimeBuiltin + " container=absent network=absent"
	r.mu.Lock()
	defer r.mu.Unlock()
	if evidence := r.evidence[p.RunID]; evidence == want {
		return evidence, nil
	}
	if noop := r.rejected[p.RunID]; noop != "" {
		return noop, nil
	}
	return "", errors.New("builtin container cleanup evidence unavailable")
}

// vmBuiltinSpec 是 VM 后端的 builtin 运行参数；镜像/网络/二进制都来自部署清单。
type vmBuiltinSpec struct {
	binary      string
	imageDigest string
	network     string
	slots       int
}

// NewVMBuiltinRuntime 复用 U10 的差分盘、seed、Ed25519 host pin 与 SSH 长驻 stdio，
// 只把 guest 内的程序换成镜像自带 worker。网络走 configureNetwork（forwardPort=0）：
// 模型/MCP 帧经 executor SSH 管道回平台，guest 没有 3425 出口。
func NewVMBuiltinRuntime(p *Policy, base string, network VMNetwork, m BuiltinWorkerManifest) (*VMRuntime, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := p.CheckBuiltinManifest(BackendLinuxVM, m); err != nil {
		return nil, err
	}
	v, err := newVMRuntime(p, base, network)
	if err != nil {
		return nil, err
	}
	v.builtin = &vmBuiltinSpec{binary: m.WorkerBinary, imageDigest: m.Image.Digest, network: m.Network, slots: m.Slots}
	return v, nil
}

// runBuiltinWorkerSession 组装本次运行的转发器（能力留在 executor 侧）并把固定
// 命令交给 SSH stdio 会话；ready 只在 guest 握手通过后上报。
func (v *VMRuntime) runBuiltinWorkerSession(prepCtx, ctx context.Context, p RunStartPayload, seed *vmSeedSensitive, emit func(string, string) error, ready func() error, dial func(context.Context, string, string) (net.Conn, error)) (WorkerResult, error) {
	if v.builtin == nil || p.MCP == nil || p.Model == nil {
		return WorkerResult{ExitCode: -1}, fmt.Errorf("%w: builtin VM 运行缺少清单或能力", ErrRequestRejected)
	}
	relay, err := NewPlatformRelay(PlatformRelayConfig{BaseURL: v.base, MCPToken: p.MCP.Token, ModelToken: p.Model.Token, Epoch: p.Epoch})
	if err != nil {
		return WorkerResult{ExitCode: -1}, err
	}
	slots := effectiveBuiltinSlots(v.builtin.slots, p.WorkerLimit)
	command := vmBuiltinWorkerCommand(v.builtin.binary, p.SessionID, p.Epoch, slots)
	forwarder := &WorkerForwarder{
		Relay: relay,
		Identity: WorkerIdentity{
			SessionID:   p.SessionID,
			Epoch:       p.Epoch,
			Slots:       slots,
			RuntimeKind: KindBuiltinWorker,
		},
		Deadline: p.Deadline,
		Emit:     emit,
		OnReady:  func(WorkerHello) error { return ready() },
	}
	return runVMSSHBuiltinWorkerContexts(prepCtx, ctx, v.workerAddress(), p.RunID, seed, command, v.builtin.binary, forwarder, dial)
}
