package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// VMNetwork is trusted deployment input, never supplied by a task or worker.
type VMNetwork struct{ HostIPv4, GuestIPv4, GuestMAC string }

type VMRuntime struct {
	policy       *Policy
	base, source string
	network      VMNetwork
	backend      *HyperVBackend
	mu           sync.Mutex
	evidence     map[string]string
	claimed      map[string]struct{} // Consumed identities cannot start again; cleanup evidence is independent.
	// noop records session/epoch identities whose run ended without Prepare
	// returning a ref, keyed by identity and bound to the exact claim's run_id.
	// Only these may close with the fixed no-op evidence.
	noop          map[string]string
	active        bool
	cleanupBudget time.Duration
	// client 只在 NewVMClientRuntime 构造时非空；fixture 运行保持 U10 行为。
	client *vmClientSpec
	// sshAddr 只允许 package 测试替换为本地假 SSH 地址；生产由受信网络派生。
	sshAddr string
	// newSeed 只允许 package 测试注入与假 SSH 服务同源的运行身份。
	newSeed func(vmSeedInput) (*vmSeedSensitive, error)
	// OnStage receives lifecycle metadata only, never payload or seed contents.
	OnStage func(stage string, elapsed time.Duration, err error)
}

func (v *VMRuntime) stage(stage string, start time.Time, err error) {
	if v.OnStage != nil {
		// Observers must not interrupt lifecycle cleanup or expose panic values.
		defer func() { recover() }()
		v.OnStage(stage, time.Since(start), err)
	}
}

func NewVMRuntime(p *Policy, base, fixture string, network VMNetwork) (*VMRuntime, error) {
	if _, err := NewClient(base, "origin-validation-only"); err != nil {
		return nil, err
	}
	host, e1 := netip.ParseAddr(network.HostIPv4)
	guest, e2 := netip.ParseAddr(network.GuestIPv4)
	mac, e3 := net.ParseMAC(network.GuestMAC)
	if e1 != nil || e2 != nil || e3 != nil || !host.Is4() || !guest.Is4() || !host.IsPrivate() || !guest.IsPrivate() || host == guest || netip.PrefixFrom(host, 29).Masked() != netip.PrefixFrom(guest, 29).Masked() || len(mac) != 6 || mac[0]&1 != 0 || p == nil || p.Concurrency != 1 {
		return nil, ErrRequestRejected
	}
	for _, ip := range []netip.Addr{host, guest} {
		b := ip.As4()
		if b[3]%8 == 0 || b[3]%8 == 7 {
			return nil, ErrRequestRejected
		}
	}
	source, err := os.ReadFile(fixture)
	if err != nil || len(source) == 0 || len(source) > 256<<10 {
		return nil, errors.New("trusted VM fixture unavailable")
	}
	backend, err := NewHyperVBackend(p)
	if err != nil {
		return nil, err
	}
	network.GuestMAC = strings.ToUpper(strings.ReplaceAll(mac.String(), ":", ""))
	return &VMRuntime{policy: p, base: base, source: string(source), network: network, backend: backend, evidence: map[string]string{}}, nil
}

func (v *VMRuntime) RunReady(ctx context.Context, p RunStartPayload, emit func(string, string) error, ready func() error) (result RunResult, err error) {
	result.ExitCode = -1
	if err = ctx.Err(); err != nil {
		v.markUntouched(p)
		return
	}
	if err = p.Validate(); err != nil {
		v.markUntouched(p)
		return
	}
	identity := runIdentity(p.SessionID, p.Epoch)
	if p.Backend != BackendLinuxVM || p.PolicyDigest != v.policy.Digest() || p.RunID != identity || !p.Deadline.After(time.Now()) || ready == nil {
		// Nothing reached the backend, so this identity may still close.
		v.markUntouched(p)
		return result, ErrRequestRejected
	}
	// 客户端路径把 kind 绑在受信配置上：载荷声明的 kind 不符时在创建 VM 前拒绝。
	if v.client != nil && p.RuntimeKind != v.client.kind {
		v.markUntouched(p)
		return result, ErrRequestRejected
	}
	v.mu.Lock()
	if v.claimed == nil {
		v.claimed = make(map[string]struct{})
	}
	if _, exists := v.claimed[p.RunID]; exists {
		v.mu.Unlock()
		return result, ErrRequestRejected
	}
	if v.active {
		v.mu.Unlock()
		return result, ErrRequestRejected
	}
	v.claimed[p.RunID] = struct{}{}
	delete(v.noop, identity)
	v.active = true
	v.mu.Unlock()
	entered := false
	defer func() {
		v.mu.Lock()
		v.active = false
		if !entered {
			if v.noop == nil {
				v.noop = make(map[string]string)
			}
			v.noop[identity] = p.RunID
		}
		v.mu.Unlock()
	}()
	ctx, deadlineCancel := context.WithDeadline(ctx, p.Deadline)
	defer deadlineCancel()
	spec, e := v.policy.resolveSpec(Request{RunID: p.RunID, Backend: p.Backend, Image: p.Image, Disk: p.Disk, Network: p.Network, Workspace: p.Workspace, Resources: Resources{VCPUs: p.Resources.VCPUs, MemoryBytes: p.Resources.MemoryBytes, DiskBytes: p.Resources.DiskBytes, ArtifactBytes: p.Resources.ArtifactBytes}})
	if e != nil {
		return result, e
	}
	mcp, e := NewSessionMCP(v.base, p)
	if e != nil {
		return result, e
	}
	seedInput := vmSeedInput{RunID: p.RunID, GuestIPv4Prefix: v.network.GuestIPv4 + "/29", InterfaceMAC: v.network.GuestMAC, FixtureSource: v.source, ClientBundleDir: v.client != nil}
	seed, e := newVMSeed(seedInput)
	if v.newSeed != nil {
		seed, e = v.newSeed(seedInput)
	}
	if e != nil {
		return result, e
	}
	defer seed.destroy()
	stageStart := time.Now()
	ref, e := v.backend.Prepare(ctx, spec)
	// A non-empty ref means the backend owns something even when creation failed
	// partway; that run keeps the real Destroy evidence path.
	if ref != "" {
		entered = true
	}
	if ref == "" {
		v.stage("prepare", stageStart, e)
		return result, e
	}
	defer func() {
		budget := v.cleanupBudget
		if budget <= 0 {
			budget = 2 * time.Minute
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		start := time.Now()
		stopErr := v.backend.Stop(cleanupCtx, ref)
		v.stage("stop", start, stopErr)
		cancel()
		collectCtx, collectCancel := context.WithTimeout(context.Background(), budget)
		_, collectErr := v.backend.Collect(collectCtx, ref)
		collectCancel()
		destroyCtx, destroyCancel := context.WithTimeout(context.Background(), budget)
		defer destroyCancel()
		start = time.Now()
		evidence, cleanErr := v.backend.Destroy(destroyCtx, ref)
		v.stage("destroy", start, cleanErr)
		if cleanErr != nil || evidence == "" {
			err = errors.Join(err, ErrCleanupFailed)
			return
		}
		v.mu.Lock()
		if v.evidence == nil {
			v.evidence = make(map[string]string)
		}
		v.evidence[p.RunID] = evidence
		v.mu.Unlock()
		// Actual absence is stronger than a failed graceful-stop attempt.
		_ = stopErr
		_ = collectErr
	}()
	v.stage("prepare", stageStart, e)
	if e != nil {
		return result, e
	}
	if e = v.backend.attachSeed(ctx, ref, seed); e != nil {
		return result, e
	}
	if e = v.backend.configureNetworkWithModelForward(ctx, ref, spec.Network, v.network, v.clientForwardPort()); e != nil {
		return result, e
	}
	stageStart = time.Now()
	e = v.backend.Start(ctx, ref)
	v.stage("start", stageStart, e)
	if e != nil {
		return result, e
	}
	workerCtx, cancel := context.WithDeadline(ctx, p.Deadline)
	defer cancel()
	stageStart = time.Now()
	signaled := false
	var emitMu sync.Mutex
	workerEmit := func(stream, text string) error {
		emitMu.Lock()
		defer emitMu.Unlock()
		if !signaled {
			if e := ready(); e != nil {
				return e
			}
			signaled = true
			v.stage("ready", stageStart, nil)
		}
		return emit(stream, text)
	}
	bootTimeout := 2 * time.Minute
	if v.client != nil {
		// 固定客户端包约 200 MB，上传/解包在慢盘或负载高时会超过 2 分钟。
		bootTimeout = 8 * time.Minute
	}
	bootCtx, bootCancel := context.WithTimeout(workerCtx, bootTimeout)
	defer bootCancel()
	// Guest 启动后先注入受信 bundle：上传或解包失败直接结束本轮，defer 里的
	// Stop/Collect/Destroy 负责销毁实例，不留下可复用的半成品 VM。
	if v.client != nil {
		uploadStart := time.Now()
		e = v.uploadClientBundle(bootCtx, v.workerAddress(), p.RunID, seed)
		v.stage("upload", uploadStart, e)
		if e != nil {
			return result, e
		}
	}
	command, input := v.clientWorkerInput(p)
	for {
		worker, runErr := runVMSSHWorkerCommandContexts(bootCtx, workerCtx, v.workerAddress(), p.RunID, seed, command, input, workerEmit, mcp.Call, (&net.Dialer{Timeout: 10 * time.Second}).DialContext)
		result.ExitCode = worker.ExitCode
		var preSpawn *vmSSHPreSpawnError
		if runErr == nil || !errors.As(runErr, &preSpawn) {
			v.stage("run", stageStart, runErr)
			return result, runErr
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-bootCtx.Done():
			timer.Stop()
			return result, bootCtx.Err()
		case <-timer.C:
		}
	}
}

func runIdentity(session, epoch int64) string { return fmt.Sprintf("%d-%d", session, epoch) }

// vmNoopEvidence states only that this runtime never created an object for the
// identity; it must not borrow the VM-absence wording of a real Destroy.
func vmNoopEvidence(session, epoch int64) string {
	return fmt.Sprintf("vm=none diff_disk=none workspace=none residue=0 session=%d epoch=%d run_id=%s backend=%s",
		session, epoch, runIdentity(session, epoch), BackendLinuxVM)
}

// markUntouched records a claim that was rejected before Prepare, so its ledger
// record can close instead of fencing the executor. A run that owns, owned or
// still holds the backend for the same identity keeps its own outcome.
func (v *VMRuntime) markUntouched(p RunStartPayload) {
	identity := runIdentity(p.SessionID, p.Epoch)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active {
		return
	}
	if _, ok := v.claimed[p.RunID]; ok {
		return
	}
	if _, ok := v.claimed[identity]; ok {
		return
	}
	if v.evidence[identity] != "" {
		return
	}
	if v.noop == nil {
		v.noop = make(map[string]string)
	}
	v.noop[identity] = p.RunID
}

// Clean closes one finished run. Real Destroy evidence is bound to the canonical
// session/epoch run_id, so a claim carrying a different run_id never inherits it;
// an untouched identity closes with the fixed no-op evidence bound to that same
// session/epoch and to the exact claim that was rejected.
func (v *VMRuntime) Clean(_ context.Context, p RunStartPayload) (string, error) {
	identity := runIdentity(p.SessionID, p.Epoch)
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.RunID == identity {
		if evidence := v.evidence[p.RunID]; evidence != "" {
			return evidence, nil
		}
	}
	if claimed, ok := v.noop[identity]; ok && claimed == p.RunID {
		return vmNoopEvidence(p.SessionID, p.Epoch), nil
	}
	return "", ErrCleanupFailed
}

// MarshalText keeps the JSON string envelope without converting whole seed buffers to strings.
type vmSeedText []byte

func (s vmSeedText) MarshalText() ([]byte, error) { return s, nil }

func (b *HyperVBackend) attachSeed(ctx context.Context, ref string, seed *vmSeedSensitive) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	runner, ok := b.runner.(powerShellStdinRunner)
	if !ok {
		return ErrBackendUnavailable
	}
	data, err := json.Marshal(map[string]vmSeedText{"user_data": seed.userData, "meta_data": seed.metaData, "network_config": seed.networkConfig})
	if err != nil {
		return ErrRequestRejected
	}
	defer clear(data)
	if len(data) > 2<<20 {
		return ErrRequestRejected
	}
	out, _, err := runner.RunStdin(ctx, []string{"mount-run-vm-seed.ps1", "-VMName", inst.name, "-RunID", inst.runID, "-Workspace", inst.workspace, "-WorkspaceRoot", b.root}, data)
	if err != nil || parseKeyValues(out)["seed"] != "attached" || parseKeyValues(out)["run_id"] != inst.runID {
		return errors.New("VM seed attachment failed")
	}
	return nil
}
func (b *HyperVBackend) configureNetwork(ctx context.Context, ref, network string, n VMNetwork) error {
	return b.configureNetworkWithModelForward(ctx, ref, network, n, 0)
}

// configureNetworkWithModelForward 只额外开放制定端口（本轮仅 3425）的
// guest→宿主 stateful 规则；0 保持 U10 的三条 ACL。
func (b *HyperVBackend) configureNetworkWithModelForward(ctx context.Context, ref, network string, n VMNetwork, forwardPort int) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	args := []string{"set-run-vm-network.ps1", "-VMName", inst.name, "-RunID", inst.runID, "-SwitchName", network, "-HostIPv4", n.HostIPv4, "-GuestIPv4", n.GuestIPv4, "-GuestMAC", n.GuestMAC}
	if forwardPort != 0 {
		args = append(args, "-ModelForwardPort", strconv.Itoa(forwardPort))
	}
	out, errOut, err := b.runner.Run(ctx, args)
	kv := parseKeyValues(out)
	if err != nil || kv["vm_name"] != inst.name || kv["run_id"] != inst.runID || kv["network_state"] != "configured" {
		// 仅带固定脚本输出，便于定位 ACL 回读失败；不包含任务/凭据内容。
		return errors.New("VM network configuration failed: " + strings.TrimSpace(errOut))
	}
	return nil
}
