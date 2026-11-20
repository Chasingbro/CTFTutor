// Hyper-V 后端：一次运行一台临时 Linux VM。它只负责 VM 生命周期与清理证据，
// 不裁决 flag、不接触数据库，也不接受自由命令；所有 PowerShell 调用都是固定
// 脚本名 + 显式参数对，没有 shell 字符串拼接，也没有 -Command。
//
// 真实 Hyper-V 操作全部下沉到 deploy/executor/vm/scripts/ 下的固定脚本：脚本
// 自己复核 VM 名称、Notes（ctftutor.executor / run_id / backend）和差分盘归属，
// 后端只解析脚本输出的结构化 key=value 证据。
package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrBackendDryRun 表示后端处于 dry-run：只打印计划，不执行任何脚本。
var ErrBackendDryRun = errors.New("executor backend dry-run")

const (
	vmScriptVhdDigest = "get-vhdx-digest.ps1"
	vmScriptNewRun    = "new-run-vm.ps1"
	vmScriptStartRun  = "start-run-vm.ps1"
	vmScriptStopRun   = "stop-run-vm.ps1"
	vmScriptRemoveRun = "remove-run-vm.ps1"
	vmScriptGetRun    = "get-run-vm.ps1"
	vmScriptCollect   = "collect-artifacts.ps1"

	vmNamePrefix = "ctftutor-vm-"
	// 差分盘与运行标记的位置固定在工作区内，脚本与后端各自复核一次归属。
	vmDiskSubdir     = "disk"
	vmArtifactSubdir = "artifacts"
	vmConfigSubdir   = "vm"
	vmDiffDiskName   = "diff.vhdx"
	vmDiffDiskRel    = vmDiskSubdir + "/" + vmDiffDiskName
	vmRunMarker      = "run.json"

	// vmStopGraceSeconds 是 guest 优雅关机的上限，超时后脚本改用 -TurnOff。
	vmStopGraceSeconds = 30
	// vmReadyTimeoutSeconds 是 Start-VM 后等待 guest heartbeat 的上限。
	vmReadyTimeoutSeconds = 120

	// hyperVScriptsDirEnv 允许部署把脚本目录指到只读位置；默认取仓库内相对路径。
	hyperVScriptsDirEnv = "CTF_EXECUTOR_VM_SCRIPTS"

	vmPowerShellBinary = "powershell.exe"
)

// hyperVReservedSwitches 是宿主与既有业务的交换机名，任何情况下都不登记。
var hyperVReservedSwitches = []string{"default switch", "defaultswitch", "default", "nat"}

func hyperVScriptAllowed(name string) bool {
	switch name {
	case vmScriptVhdDigest, vmScriptNewRun, vmScriptStartRun, vmScriptStopRun, vmScriptRemoveRun, vmScriptGetRun, vmScriptCollect:
		return true
	}
	return false
}

// reservedSwitch 在容器保留网络之外再挡掉 Hyper-V 的 Default Switch 一族。
func reservedSwitch(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, reserved := range hyperVReservedSwitches {
		if lower == reserved {
			return true
		}
	}
	return reservedNetwork(name)
}

// PowerShellRunner 是唯一接触 PowerShell 的缝；测试注入假实现，生产实现只传
// 结构化 argv。
type PowerShellRunner interface {
	Run(ctx context.Context, args []string) (stdout, stderr string, err error)
}

// execPowerShellRunner 用固定前缀调用仓库内脚本：argv 由 Go 的 exec 逐个传递，
// 不经过 shell，因此参数里的空格、引号都不会被解释。
type execPowerShellRunner struct {
	scriptDir string
}

func (e execPowerShellRunner) Run(ctx context.Context, args []string) (string, string, error) {
	if runtime.GOOS != "windows" {
		return "", "", fmt.Errorf("%w: Hyper-V 只支持 Windows 宿主", ErrBackendUnavailable)
	}
	if len(args) == 0 {
		return "", "", errors.New("缺少 PowerShell 脚本名")
	}
	script := args[0]
	if filepath.Base(script) != script || strings.ContainsAny(script, `/\`) || !hyperVScriptAllowed(script) {
		return "", "", fmt.Errorf("拒绝执行未登记脚本 %q", script)
	}
	argv := append([]string{
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-File", filepath.Join(e.scriptDir, script),
	}, args[1:]...)
	cmd := exec.CommandContext(ctx, vmPowerShellBinary, argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

type hyperVInstance struct {
	name          string
	runID         string
	workspace     string
	diffDisk      string
	artifactBytes int64
	planned       bool
	destroyed     bool
	evidence      string
}

// HyperVBackend 把策略里的工作区根、交换机、基础盘摘要、资源与并发上限固化为
// 唯一来源；它只持有可注入的 PowerShellRunner，不直接调用 Hyper-V cmdlet。
type HyperVBackend struct {
	root        string
	switches    map[string]string // 交换机名 → 策略模式
	disks       map[string]string // 绝对 VHDX 路径 → 登记摘要
	limits      Resources
	concurrency int
	scriptDir   string
	runner      PowerShellRunner
	now         func() time.Time
	dryRun      io.Writer

	mu   sync.Mutex
	live map[string]*hyperVInstance
}

type HyperVOption func(*HyperVBackend)

func WithHyperVPSRunner(r PowerShellRunner) HyperVOption {
	return func(b *HyperVBackend) { b.runner = r }
}

func WithHyperVClock(now func() time.Time) HyperVOption {
	return func(b *HyperVBackend) {
		if now != nil {
			b.now = now
		}
	}
}

func WithHyperVScripts(dir string) HyperVOption {
	return func(b *HyperVBackend) {
		if strings.TrimSpace(dir) != "" {
			b.scriptDir = dir
		}
	}
}

// WithHyperVDryRun 打开 dry-run：每个方法只把将要执行的脚本与结构化参数写到 w，
// 然后返回 ErrBackendDryRun，不调用 runner、不创建文件、不伪造清理证据。
func WithHyperVDryRun(w io.Writer) HyperVOption {
	return func(b *HyperVBackend) {
		if w == nil {
			w = io.Discard
		}
		b.dryRun = w
	}
}

// NewHyperVBackend 拒绝登记宿主/业务交换机、非 internal 交换机、没有基础盘以及
// 摘要仍是占位值的策略，避免运行时逐次放过。
func NewHyperVBackend(p *Policy, opts ...HyperVOption) (*HyperVBackend, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !p.Enabled(BackendLinuxVM) {
		return nil, fmt.Errorf("%w: 策略未启用 linux_vm 后端", ErrPolicyInvalid)
	}
	b := &HyperVBackend{
		root:        filepath.Clean(p.WorkspaceRoot),
		switches:    map[string]string{},
		disks:       map[string]string{},
		limits:      p.Limits,
		concurrency: p.Concurrency,
		scriptDir:   defaultHyperVScriptDir(),
		now:         time.Now,
		live:        map[string]*hyperVInstance{},
	}
	for _, network := range p.Networks {
		if reservedSwitch(network.Name) {
			return nil, fmt.Errorf("%w: 交换机 %q 属于宿主或既有业务网络", ErrPolicyInvalid, network.Name)
		}
		if network.Mode != "internal" {
			return nil, fmt.Errorf("%w: 交换机 %q 必须是 internal 模式", ErrPolicyInvalid, network.Name)
		}
		b.switches[network.Name] = network.Mode
	}
	if len(p.Disks) == 0 {
		return nil, fmt.Errorf("%w: 未登记任何基础 VHDX", ErrPolicyInvalid)
	}
	placeholder := "sha256:" + strings.Repeat("0", 64)
	for _, disk := range p.Disks {
		if disk.Digest == placeholder {
			return nil, fmt.Errorf("%w: 基础 VHDX %q 的摘要仍是占位值", ErrPolicyInvalid, disk.ID)
		}
		b.disks[filepath.Clean(disk.Path)] = disk.Digest
	}
	for _, opt := range opts {
		opt(b)
	}
	if b.runner == nil {
		b.runner = execPowerShellRunner{scriptDir: b.scriptDir}
	}
	return b, nil
}

func defaultHyperVScriptDir() string {
	if dir := strings.TrimSpace(os.Getenv(hyperVScriptsDirEnv)); dir != "" {
		return dir
	}
	return filepath.Join("deploy", "executor", "vm", "scripts")
}

var _ Backend = (*HyperVBackend)(nil)

// Prepare 为本次运行准备工作区与差分盘 VM；失败自行回收本次新建的工作区，
// 不把半成品留给调用方。
func (b *HyperVBackend) Prepare(ctx context.Context, spec Spec) (string, error) {
	if err := b.validateSpec(spec); err != nil {
		return "", err
	}
	workspace, err := b.workspacePath(spec.Workspace)
	if err != nil {
		return "", err
	}
	diffDisk := filepath.Join(workspace, vmDiskSubdir, vmDiffDiskName)
	if rel, err := filepath.Rel(workspace, diffDisk); err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: 差分盘逃出本次运行工作区", ErrRequestRejected)
	}
	name := hyperVName(spec.RunID)

	if b.dryRun != nil {
		b.call(ctx, vmScriptVhdDigest, "-LiteralPath", spec.DiskPath)
		b.call(ctx, vmScriptGetRun, "-VMName", name, "-RunID", spec.RunID)
		b.call(ctx, b.newRunArgs(name, spec, workspace, diffDisk)...)
		b.remember(&hyperVInstance{name: name, runID: spec.RunID, workspace: workspace, diffDisk: diffDisk, artifactBytes: spec.Resources.ArtifactBytes, planned: true})
		return name, b.dryRunError("prepare")
	}

	if existing, ok := b.liveInstance(name); ok && !existing.destroyed {
		if existing.runID != spec.RunID || existing.workspace != workspace {
			return "", fmt.Errorf("%w: VM %q 已用于其他运行参数", ErrInstanceConflict, name)
		}
		return name, nil
	}
	if err := b.checkConcurrency(); err != nil {
		return "", err
	}

	created, err := b.prepareWorkspace(workspace, spec)
	if err != nil {
		return "", err
	}
	discard := func() {
		if created {
			_ = os.RemoveAll(workspace)
		}
	}

	digest, err := b.verifyBaseDisk(ctx, spec.DiskPath)
	if err != nil {
		discard()
		return "", err
	}
	state, err := b.inspectVM(ctx, name, spec.RunID)
	if err != nil {
		discard()
		return "", err
	}
	if state.exists {
		if !state.notesMatch(spec.RunID) {
			discard()
			return "", fmt.Errorf("%w: VM 名 %q 已被非本次运行的 VM 占用", ErrRequestRejected, name)
		}
		b.remember(&hyperVInstance{name: name, runID: spec.RunID, workspace: workspace, diffDisk: diffDisk, artifactBytes: spec.Resources.ArtifactBytes})
		return name, nil
	}

	args := append(b.newRunArgs(name, spec, workspace, diffDisk), "-ExpectedBaseDigest", digest)
	if _, err := b.call(ctx, args...); err != nil {
		discard()
		return "", err
	}
	b.remember(&hyperVInstance{name: name, runID: spec.RunID, workspace: workspace, diffDisk: diffDisk, artifactBytes: spec.Resources.ArtifactBytes})
	return name, nil
}

func (b *HyperVBackend) newRunArgs(name string, spec Spec, workspace, diffDisk string) []string {
	return []string{
		vmScriptNewRun,
		"-VMName", name,
		"-RunID", spec.RunID,
		"-Workspace", workspace,
		"-WorkspaceRoot", b.root,
		"-BaseVhdPath", spec.DiskPath,
		"-DiffVhdPath", diffDisk,
		"-SwitchName", spec.Network,
		"-VCPUs", strconv.Itoa(spec.Resources.VCPUs),
		"-MemoryBytes", strconv.FormatInt(spec.Resources.MemoryBytes, 10),
	}
}

func (b *HyperVBackend) validateSpec(spec Spec) error {
	if spec.Backend != BackendLinuxVM {
		return fmt.Errorf("%w: 后端 %q 不是 linux_vm", ErrRequestRejected, spec.Backend)
	}
	if err := validRunID(spec.RunID); err != nil {
		return err
	}
	digest, ok := b.disks[filepath.Clean(spec.DiskPath)]
	if !ok {
		return fmt.Errorf("%w: VHDX %q 未登记", ErrRequestRejected, spec.DiskPath)
	}
	if !digestPattern.MatchString(digest) {
		return fmt.Errorf("%w: VHDX %q 未按 sha256 摘要登记", ErrRequestRejected, spec.DiskPath)
	}
	mode, ok := b.switches[spec.Network]
	if !ok || reservedSwitch(spec.Network) {
		return fmt.Errorf("%w: 交换机 %q 未登记", ErrRequestRejected, spec.Network)
	}
	if mode != "internal" {
		return fmt.Errorf("%w: 交换机 %q 不是 internal", ErrRequestRejected, spec.Network)
	}
	return b.checkResources(spec.Resources)
}

func (b *HyperVBackend) checkResources(r Resources) error {
	if r.VCPUs <= 0 || r.MemoryBytes <= 0 || r.DiskBytes <= 0 || r.ArtifactBytes <= 0 {
		return fmt.Errorf("%w: 资源必须为正", ErrRequestRejected)
	}
	if r.VCPUs > b.limits.VCPUs || r.MemoryBytes > b.limits.MemoryBytes ||
		r.DiskBytes > b.limits.DiskBytes || r.ArtifactBytes > b.limits.ArtifactBytes {
		return fmt.Errorf("%w: 资源超过策略上限", ErrRequestRejected)
	}
	return nil
}

// workspacePath 二次确认工作区落在登记根内：Spec 来自管理器，但后端不因此
// 信任任何宿主路径。
func (b *HyperVBackend) workspacePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" || !filepath.IsAbs(raw) {
		return "", fmt.Errorf("%w: 工作区必须是登记根下的绝对路径", ErrRequestRejected)
	}
	full := filepath.Clean(raw)
	rel, err := filepath.Rel(b.root, full)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: 工作区逃出登记根", ErrRequestRejected)
	}
	return full, nil
}

// hyperVName 只由本次 RunID 派生：VM 名、差分盘与工作区因此一一对应，
// 不同 RunID 即使清洗后同形也靠摘要区分。
func hyperVName(runID string) string {
	var base strings.Builder
	for _, r := range strings.ToLower(runID) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			base.WriteRune(r)
		default:
			base.WriteByte('-')
		}
	}
	safe := strings.Trim(base.String(), "-._")
	// 与容器名同长度上限，保证脚本里的名称正则只有一处定义。
	if len(safe) > maxContainerBase {
		safe = safe[:maxContainerBase]
	}
	if safe == "" {
		safe = "run"
	}
	sum := sha256.Sum256([]byte(runID))
	return vmNamePrefix + safe + "-" + hex.EncodeToString(sum[:6])
}

func (b *HyperVBackend) prepareWorkspace(workspace string, spec Spec) (bool, error) {
	dirs := []string{vmDiskSubdir, vmArtifactSubdir, vmConfigSubdir}
	info, err := os.Stat(workspace)
	switch {
	case err == nil && !info.IsDir():
		return false, fmt.Errorf("%w: 工作区不是目录", ErrRequestRejected)
	case err == nil:
		marker, err := readRunMarker(filepath.Join(workspace, vmRunMarker))
		if err != nil {
			return false, fmt.Errorf("%w: 工作区缺少本次运行标记", ErrRequestRejected)
		}
		if marker.RunID != spec.RunID {
			return false, fmt.Errorf("%w: 工作区属于其他运行 %q", ErrRequestRejected, marker.RunID)
		}
		for _, dir := range dirs {
			if err := os.MkdirAll(filepath.Join(workspace, dir), 0o750); err != nil {
				return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
			}
		}
		return false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(workspace, dir), 0o750); err != nil {
			_ = os.RemoveAll(workspace)
			return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
		}
	}
	marker := runMarker{
		RunID:     spec.RunID,
		Image:     spec.ImageDigest,
		Network:   spec.Network,
		CreatedAt: b.now().UTC(),
	}
	data, err := json.Marshal(marker)
	if err != nil {
		_ = os.RemoveAll(workspace)
		return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}
	if err := os.WriteFile(filepath.Join(workspace, vmRunMarker), data, 0o600); err != nil {
		_ = os.RemoveAll(workspace)
		return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}
	return true, nil
}

type vmInspection struct {
	exists        bool
	state         string
	notesExecutor string
	notesRunID    string
	notesBackend  string
}

func (s vmInspection) notesMatch(runID string) bool {
	return s.notesExecutor == "1" && s.notesRunID == runID && s.notesBackend == BackendLinuxVM
}

func (b *HyperVBackend) inspectVM(ctx context.Context, name, runID string) (vmInspection, error) {
	out, err := b.call(ctx, vmScriptGetRun, "-VMName", name, "-RunID", runID)
	if err != nil {
		return vmInspection{}, err
	}
	kv := parseKeyValues(out)
	if kv["vm_name"] != name {
		return vmInspection{}, fmt.Errorf("%w: get-run-vm 返回的名称 %q 与请求不符", ErrBackendFailed, kv["vm_name"])
	}
	return vmInspection{
		exists:        kv["exists"] == "true",
		state:         kv["vm_state"],
		notesExecutor: kv["notes_executor"],
		notesRunID:    kv["notes_run_id"],
		notesBackend:  kv["notes_backend"],
	}, nil
}

// verifyBaseDisk 要求基础盘实际指纹与策略登记一致：登记过期或盘被替换时宁可
// 拒绝启动，也不从错误的基础镜像创建差分盘。
func (b *HyperVBackend) verifyBaseDisk(ctx context.Context, basePath string) (string, error) {
	want, ok := b.disks[filepath.Clean(basePath)]
	if !ok {
		return "", fmt.Errorf("%w: VHDX %q 未登记", ErrRequestRejected, basePath)
	}
	out, err := b.call(ctx, vmScriptVhdDigest, "-LiteralPath", basePath)
	if err != nil {
		return "", err
	}
	kv := parseKeyValues(out)
	if kv["exists"] != "true" {
		return "", fmt.Errorf("%w: 基础 VHDX 不存在: %s", ErrRequestRejected, basePath)
	}
	actual := strings.TrimSpace(kv["digest"])
	if actual != want {
		return "", fmt.Errorf("%w: 基础 VHDX 摘要与策略登记不符（实际 %s）", ErrRequestRejected, actual)
	}
	return want, nil
}

func (b *HyperVBackend) checkConcurrency() error {
	b.mu.Lock()
	active := 0
	for _, inst := range b.live {
		if !inst.destroyed && !inst.planned {
			active++
		}
	}
	b.mu.Unlock()
	if b.concurrency > 0 && active >= b.concurrency {
		return fmt.Errorf("%w: 已有 %d 台运行中的 VM，达到并发上限 %d", ErrRequestRejected, active, b.concurrency)
	}
	return nil
}

func (b *HyperVBackend) remember(inst *hyperVInstance) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live[inst.name] = inst
}

func (b *HyperVBackend) liveInstance(ref string) (*hyperVInstance, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	inst, ok := b.live[ref]
	return inst, ok
}

func (b *HyperVBackend) instance(ref string) (*hyperVInstance, error) {
	inst, ok := b.liveInstance(ref)
	if !ok {
		return nil, fmt.Errorf("%w: 未知实例引用 %q", ErrRequestRejected, ref)
	}
	if inst.destroyed {
		return nil, fmt.Errorf("%w: 实例 %q 已销毁", ErrRequestRejected, ref)
	}
	return inst, nil
}

// verifyOwnership 是所有破坏性操作的前置门：Notes 必须同时证明本项目与本次运行；
// VM 不存在时返回 exists=false，由调用方决定是否幂等处理。
func (b *HyperVBackend) verifyOwnership(ctx context.Context, inst *hyperVInstance) (vmInspection, error) {
	state, err := b.inspectVM(ctx, inst.name, inst.runID)
	if err != nil {
		return vmInspection{}, err
	}
	if state.exists && !state.notesMatch(inst.runID) {
		return vmInspection{}, fmt.Errorf("%w: VM %q 的 Notes 不属于本次运行", ErrRequestRejected, inst.name)
	}
	return state, nil
}

func (b *HyperVBackend) Start(ctx context.Context, ref string) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	startArgs := []string{
		vmScriptStartRun,
		"-VMName", inst.name,
		"-RunID", inst.runID,
		"-ReadyTimeoutSeconds", strconv.Itoa(vmReadyTimeoutSeconds),
	}
	if b.dryRun != nil {
		b.call(ctx, startArgs...)
		return b.dryRunError("start-run-vm")
	}
	state, err := b.verifyOwnership(ctx, inst)
	if err != nil {
		return err
	}
	if !state.exists {
		return fmt.Errorf("%w: VM %q 不存在", ErrBackendFailed, inst.name)
	}
	_, err = b.call(ctx, startArgs...)
	return err
}

func (b *HyperVBackend) Stop(ctx context.Context, ref string) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	stopArgs := []string{
		vmScriptStopRun,
		"-VMName", inst.name,
		"-RunID", inst.runID,
		"-GraceSeconds", strconv.Itoa(vmStopGraceSeconds),
	}
	if b.dryRun != nil {
		b.call(ctx, stopArgs...)
		return b.dryRunError("stop-run-vm")
	}
	state, err := b.verifyOwnership(ctx, inst)
	if err != nil {
		return err
	}
	if !state.exists {
		// VM 已不存在：停止是幂等的，不把已停止当作失败。
		return nil
	}
	_, err = b.call(ctx, stopArgs...)
	return err
}

func (b *HyperVBackend) Status(ctx context.Context, ref string) (string, error) {
	inst, err := b.instance(ref)
	if err != nil {
		return "", err
	}
	if b.dryRun != nil {
		b.call(ctx, vmScriptGetRun, "-VMName", inst.name, "-RunID", inst.runID)
		return "", b.dryRunError("get-run-vm")
	}
	state, err := b.verifyOwnership(ctx, inst)
	if err != nil {
		return "", err
	}
	if !state.exists {
		return "absent", nil
	}
	return state.state, nil
}

// Collect 只回传工作区内的相对名与 sha256 摘要；宿主路径与绝对路径都不会越过
// 这条边界。
func (b *HyperVBackend) Collect(ctx context.Context, ref string) ([]ArtifactRef, error) {
	inst, err := b.instance(ref)
	if err != nil {
		return nil, err
	}
	collectArgs := []string{
		vmScriptCollect,
		"-VMName", inst.name,
		"-RunID", inst.runID,
		"-ArtifactDir", filepath.Join(inst.workspace, vmArtifactSubdir),
		"-WorkspaceRoot", b.root,
		"-MaxBytes", strconv.FormatInt(inst.artifactBytes, 10),
	}
	if b.dryRun != nil {
		b.call(ctx, collectArgs...)
		return nil, b.dryRunError("collect-artifacts")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: 回收制品超时: %v", ErrBackendFailed, err)
	}
	out, err := b.call(ctx, collectArgs...)
	if err != nil {
		return nil, err
	}
	return parseArtifacts(out, inst.artifactBytes)
}

func parseArtifacts(out string, budget int64) ([]ArtifactRef, error) {
	refs := []ArtifactRef{}
	seen := map[string]bool{}
	var total int64
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "artifact=") {
			continue
		}
		fields := strings.Fields(line)
		name := strings.TrimPrefix(fields[0], "artifact=")
		digest := ""
		var size int64
		for _, field := range fields[1:] {
			switch {
			case strings.HasPrefix(field, "sha256="):
				digest = "sha256:" + strings.TrimPrefix(field, "sha256=")
			case strings.HasPrefix(field, "bytes="):
				value, err := strconv.ParseInt(strings.TrimPrefix(field, "bytes="), 10, 64)
				if err != nil {
					return nil, fmt.Errorf("%w: 制品大小无法解析: %q", ErrBackendFailed, line)
				}
				size = value
			}
		}
		if !artifactNameOK(name) {
			return nil, fmt.Errorf("%w: 制品名非法: %q", ErrRequestRejected, name)
		}
		if !digestPattern.MatchString(digest) {
			return nil, fmt.Errorf("%w: 制品摘要不是 sha256: %q", ErrRequestRejected, line)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: 制品名重复: %q", ErrRequestRejected, name)
		}
		seen[name] = true
		total += size
		if total > budget {
			return nil, fmt.Errorf("%w: 制品超过 %d 字节预算", ErrRequestRejected, budget)
		}
		refs = append(refs, ArtifactRef{Name: name, Digest: digest})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs, nil
}

// artifactNameOK 只接受制品目录内的根相对 POSIX 名字。
func artifactNameOK(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/") {
		return false
	}
	clean := path.Clean(name)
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

// Destroy 可重复调用：第一次按 Notes 核验后停止、删除 VM 与差分盘并固化证据，
// 之后直接返回同一份证据，不再触碰脚本。
func (b *HyperVBackend) Destroy(ctx context.Context, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		if b.dryRun != nil {
			b.call(ctx, vmScriptGetRun, "-ListOwned")
			return "", b.dryRunError("list-owned-vm")
		}
		return b.destroyResidue(ctx)
	}
	b.mu.Lock()
	inst, ok := b.live[ref]
	b.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("%w: 未知实例引用 %q，拒绝删除", ErrRequestRejected, ref)
	}
	removeArgs := []string{
		vmScriptRemoveRun,
		"-VMName", inst.name,
		"-RunID", inst.runID,
		"-Workspace", inst.workspace,
		"-WorkspaceRoot", b.root,
		"-DiffVhdPath", inst.diffDisk,
		"-GraceSeconds", strconv.Itoa(vmStopGraceSeconds),
	}
	if b.dryRun != nil {
		b.call(ctx, vmScriptGetRun, "-VMName", inst.name, "-RunID", inst.runID)
		b.call(ctx, removeArgs...)
		return "", b.dryRunError("remove-run-vm")
	}
	if inst.destroyed {
		return inst.evidence, nil
	}
	if _, err := b.verifyOwnership(ctx, inst); err != nil {
		return "", err
	}
	out, err := b.call(ctx, removeArgs...)
	if err != nil {
		return "", err
	}
	kv := parseKeyValues(out)
	if kv["vm_name"] != inst.name || kv["run_id"] != inst.runID {
		return "", fmt.Errorf("%w: 删除脚本返回的身份不符", ErrCleanupFailed)
	}
	if kv["vm_state"] != "absent" || kv["diff_disk_state"] != "absent" {
		return "", fmt.Errorf("%w: 删除脚本未确认 VM 与差分盘均不存在", ErrCleanupFailed)
	}
	// 删除脚本的自证之外，后端自己再确认一次 VM 与差分盘都不存在。
	state, err := b.inspectVM(ctx, inst.name, inst.runID)
	if err != nil {
		return "", err
	}
	if state.exists {
		return "", fmt.Errorf("%w: VM %q 仍存在", ErrCleanupFailed, inst.name)
	}
	if _, err := os.Stat(inst.diffDisk); !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: 差分盘仍存在", ErrCleanupFailed)
	}
	relWS, err := filepath.Rel(b.root, inst.workspace)
	if err != nil || relWS == "." || strings.HasPrefix(relWS, "..") {
		return "", fmt.Errorf("%w: 工作区不在登记根内，拒绝删除", ErrCleanupFailed)
	}
	if err := os.RemoveAll(inst.workspace); err != nil {
		return "", fmt.Errorf("%w: 删除工作区失败: %v", ErrCleanupFailed, err)
	}
	if _, err := os.Stat(inst.workspace); !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: 工作区仍存在", ErrCleanupFailed)
	}

	evidence := fmt.Sprintf("vm=%s run_id=%s vm_state=absent diff_disk=%s diff_disk_state=absent workspace=%s workspace_state=removed backend=%s",
		inst.name, inst.runID, vmDiffDiskRel, filepath.ToSlash(relWS), BackendLinuxVM)
	b.mu.Lock()
	inst.destroyed = true
	inst.evidence = evidence
	b.mu.Unlock()
	return evidence, nil
}

// destroyResidue 只用于 Prepare 失败后的空引用清理：本次工作区已自行回收，这里
// 核验没有任何未被在册实例覆盖的本执行器 VM。
func (b *HyperVBackend) destroyResidue(ctx context.Context) (string, error) {
	out, err := b.call(ctx, vmScriptGetRun, "-ListOwned")
	if err != nil {
		return "", err
	}
	known := map[string]bool{}
	b.mu.Lock()
	for name, inst := range b.live {
		if !inst.destroyed {
			known[name] = true
		}
	}
	b.mu.Unlock()
	residue := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "vm=") {
			continue
		}
		name := strings.TrimPrefix(strings.Fields(line)[0], "vm=")
		if !known[name] {
			residue++
		}
	}
	if residue > 0 {
		return "", fmt.Errorf("%w: 仍有 %d 台未登记 VM", ErrCleanupFailed, residue)
	}
	return "vm=none diff_disk=none residue=0 backend=" + BackendLinuxVM, nil
}

// call 只接受固定脚本名与结构化参数对；dry-run 只打印计划，其余情况把失败
// 一律落到可定位的 ErrBackendFailed。
func (b *HyperVBackend) call(ctx context.Context, args ...string) (string, error) {
	step := args[0]
	if b.dryRun != nil {
		b.planArgs(step, args[1:]...)
		return "", b.dryRunError(step)
	}
	out, stderr, err := b.runner.Run(ctx, args)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("%w: %s 超时: %v", ErrBackendFailed, step, ctxErr)
		}
		if errors.Is(err, ErrBackendUnavailable) {
			return "", fmt.Errorf("%w: %s: %w", ErrBackendFailed, step, err)
		}
		if detail := sanitizeStderr(stderr); detail != "" {
			return "", fmt.Errorf("%w: %s 失败: %v: %s", ErrBackendFailed, step, err, detail)
		}
		return "", fmt.Errorf("%w: %s 失败: %v", ErrBackendFailed, step, err)
	}
	return out, nil
}

func (b *HyperVBackend) planArgs(script string, args ...string) {
	var sb strings.Builder
	sb.WriteString("dry-run script=")
	sb.WriteString(script)
	for i := 0; i < len(args); i += 2 {
		if i+1 < len(args) {
			sb.WriteString(" " + args[i] + "=" + args[i+1])
			continue
		}
		sb.WriteString(" " + args[i])
	}
	fmt.Fprintln(b.dryRun, sb.String())
}

// dryRunError 同时包装 ErrBackendUnavailable：管理器据此落 blocked，而不是走
// 「创建失败后清理」路径把 dry-run 变成 cleanup_failed。
func (b *HyperVBackend) dryRunError(step string) error {
	return fmt.Errorf("%w: %s 未执行 (%w)", ErrBackendDryRun, step, ErrBackendUnavailable)
}

func parseKeyValues(out string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		values[strings.TrimSpace(line[:idx])] = strings.TrimSpace(line[idx+1:])
	}
	return values
}
