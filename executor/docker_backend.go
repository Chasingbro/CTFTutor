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
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Docker 后端只负责单次运行容器的生命周期：创建、启动、停止、回收受限制品引用
// 和销毁。它不接触数据库、裁决数据或平台凭据，也不接受自由命令；所有 docker
// 调用都是固定 argv，容器名、标签与网络只能来自登记策略与本次 Spec。

const (
	dockerLabelExecutor = "ctftutor.executor"
	dockerLabelRunID    = "ctftutor.run_id"
	dockerLabelBackend  = "ctftutor.backend"
	dockerBackendDocker = "docker"

	// 容器内工作区固定，宿主侧只挂载本次运行工作区；根文件系统只读，其余可写
	// 位置只有 tmpfs 与工作区。
	containerWorkDir     = "/workspace"
	containerWorkSubdir  = "work"
	containerArtifactDir = "artifacts"
	containerRunMarker   = "run.json"
	containerUser        = "10001:10001"
	containerPidsLimit   = "256"
	containerTmpfsTmp    = "/tmp:rw,noexec,nosuid,nodev,size=64m"
	containerTmpfsRun    = "/run:rw,noexec,nosuid,nodev,size=16m"
	containerStopGrace   = "10"

	defaultDockerBinary = "docker"
	maxRunIDLength      = 128
	maxContainerBase    = 40
)

// dockerReservedNetworks 是既有业务/宿主网络前缀，任何情况下都不能被后端引用，
// 即使策略文件写错也不放宽。
var dockerReservedNetworks = []string{
	"ctftutor_default",
	"ctftutor-net",
	"artex_",
	"gzctf-",
	"p3y-box-",
	"agentrange-",
	"host",
	"bridge",
	"none",
}

// DockerRunner 是唯一接触 docker CLI 的缝；测试注入假 CLI，生产实现只传结构化
// argv，不经过 shell 或字符串拼接。
type DockerRunner interface {
	Run(ctx context.Context, args []string) (stdout, stderr string, err error)
}

type execDockerRunner struct {
	binary string
}

func (e execDockerRunner) Run(ctx context.Context, args []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, e.binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

type dockerInstance struct {
	name          string
	runID         string
	workspace     string
	artifactBytes int64
	destroyed     bool
	evidence      string
}

type DockerBackend struct {
	root     string
	networks map[string]string // 网络名 → 策略模式
	images   map[string]bool   // 登记摘要
	limits   Resources
	runner   DockerRunner
	now      func() time.Time

	mu   sync.Mutex
	live map[string]*dockerInstance
}

type DockerOption func(*DockerBackend)

func WithDockerRunner(r DockerRunner) DockerOption {
	return func(b *DockerBackend) { b.runner = r }
}

func WithDockerClock(now func() time.Time) DockerOption {
	return func(b *DockerBackend) {
		if now != nil {
			b.now = now
		}
	}
}

// NewDockerBackend 把策略里的工作区根、网络与镜像摘要固化为后端唯一的来源；
// 策略登记了业务/宿主网络时整体拒绝装载，而不是运行时逐次放过。
func NewDockerBackend(p *Policy, opts ...DockerOption) (*DockerBackend, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !p.Enabled(BackendContainer) {
		return nil, fmt.Errorf("%w: 策略未启用 container 后端", ErrPolicyInvalid)
	}
	b := &DockerBackend{
		root:     filepath.Clean(p.WorkspaceRoot),
		networks: map[string]string{},
		images:   map[string]bool{},
		limits:   p.Limits,
		runner:   execDockerRunner{binary: defaultDockerBinary},
		now:      time.Now,
		live:     map[string]*dockerInstance{},
	}
	for _, network := range p.Networks {
		if reservedNetwork(network.Name) {
			return nil, fmt.Errorf("%w: 网络 %q 属于既有业务或宿主网络", ErrPolicyInvalid, network.Name)
		}
		b.networks[network.Name] = network.Mode
	}
	for _, image := range p.Images {
		b.images[image.Digest] = true
	}
	for _, opt := range opts {
		opt(b)
	}
	if b.runner == nil {
		return nil, fmt.Errorf("%w: 缺少 docker 执行器", ErrPolicyInvalid)
	}
	return b, nil
}

func reservedNetwork(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range dockerReservedNetworks {
		if lower == prefix || strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

var _ Backend = (*DockerBackend)(nil)

// Prepare 创建单运行容器并写独立工作区；任一步失败都自行回收本次工作区，
// 不把半成品留给调用方。
func (b *DockerBackend) Prepare(ctx context.Context, spec Spec) (string, error) {
	if err := b.validateSpec(spec); err != nil {
		return "", err
	}
	workspace, err := b.workspacePath(spec.Workspace)
	if err != nil {
		return "", err
	}
	name := containerName(spec.RunID)
	if err := b.checkNetwork(ctx, spec.Network); err != nil {
		return "", err
	}
	created, err := b.prepareWorkspace(workspace, spec)
	if err != nil {
		return "", err
	}
	discard := func() { // Prepare 失败时只清掉本次新建的工作区
		if created {
			_ = os.RemoveAll(workspace)
		}
	}

	labels, exists, err := b.inspectLabels(ctx, name)
	if err != nil {
		discard()
		return "", err
	}
	if exists {
		if labels[dockerLabelExecutor] != "1" || labels[dockerLabelRunID] != spec.RunID {
			discard()
			return "", fmt.Errorf("%w: 容器名 %q 已被非本次运行的容器占用", ErrRequestRejected, name)
		}
		b.remember(&dockerInstance{name: name, runID: spec.RunID, workspace: workspace, artifactBytes: spec.Resources.ArtifactBytes})
		return name, nil
	}

	if _, err := b.command(ctx, "docker create", b.createArgs(name, spec, workspace)...); err != nil {
		discard()
		return "", err
	}
	b.remember(&dockerInstance{name: name, runID: spec.RunID, workspace: workspace, artifactBytes: spec.Resources.ArtifactBytes})
	return name, nil
}

func (b *DockerBackend) validateSpec(spec Spec) error {
	if spec.Backend != BackendContainer {
		return fmt.Errorf("%w: 后端 %q 不是 container", ErrRequestRejected, spec.Backend)
	}
	if err := validRunID(spec.RunID); err != nil {
		return err
	}
	if strings.TrimSpace(spec.DiskPath) != "" {
		return fmt.Errorf("%w: container 运行不能挂载登记磁盘", ErrRequestRejected)
	}
	if !digestPattern.MatchString(spec.ImageDigest) || !b.images[spec.ImageDigest] {
		return fmt.Errorf("%w: 镜像 %q 未按摘要登记", ErrRequestRejected, spec.ImageDigest)
	}
	if _, ok := b.networks[spec.Network]; !ok || reservedNetwork(spec.Network) {
		return fmt.Errorf("%w: 网络 %q 未登记", ErrRequestRejected, spec.Network)
	}
	if err := b.checkResources(spec.Resources); err != nil {
		return err
	}
	return nil
}

func (b *DockerBackend) checkResources(r Resources) error {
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
func (b *DockerBackend) workspacePath(raw string) (string, error) {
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

func validRunID(runID string) error {
	if strings.TrimSpace(runID) == "" || len(runID) > maxRunIDLength {
		return fmt.Errorf("%w: 运行标识为空或过长", ErrRequestRejected)
	}
	for _, r := range runID {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: 运行标识含控制字符", ErrRequestRejected)
		}
	}
	return nil
}

// containerName 只由本次 RunID 派生并附摘要后缀，避免不同运行标识清洗后撞名。
func containerName(runID string) string {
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
	if len(safe) > maxContainerBase {
		safe = safe[:maxContainerBase]
	}
	if safe == "" {
		safe = "run"
	}
	sum := sha256.Sum256([]byte(runID))
	return "ctftutor-exec-" + safe + "-" + hex.EncodeToString(sum[:6])
}

func (b *DockerBackend) prepareWorkspace(workspace string, spec Spec) (bool, error) {
	info, err := os.Stat(workspace)
	switch {
	case err == nil && !info.IsDir():
		return false, fmt.Errorf("%w: 工作区不是目录", ErrRequestRejected)
	case err == nil:
		marker, err := readRunMarker(filepath.Join(workspace, containerRunMarker))
		if err != nil {
			return false, fmt.Errorf("%w: 工作区缺少本次运行标记", ErrRequestRejected)
		}
		if marker.RunID != spec.RunID {
			return false, fmt.Errorf("%w: 工作区属于其他运行 %q", ErrRequestRejected, marker.RunID)
		}
		for _, dir := range []string{containerWorkSubdir, containerArtifactDir} {
			if err := ensureRunDir(filepath.Join(workspace, dir)); err != nil {
				return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
			}
		}
		return false, nil
	case !errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}

	for _, dir := range []string{containerWorkSubdir, containerArtifactDir} {
		if err := ensureRunDir(filepath.Join(workspace, dir)); err != nil {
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
	if err := os.WriteFile(filepath.Join(workspace, containerRunMarker), data, 0o600); err != nil {
		_ = os.RemoveAll(workspace)
		return false, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}
	return true, nil
}

// ensureRunDir 让容器内固定非 root uid 能写本次运行目录；宿主侧可写范围只限
// 登记根下的这一份工作区，根文件系统仍是只读。
func ensureRunDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.Chmod(dir, 0o777)
}

type runMarker struct {
	RunID     string    `json:"run_id"`
	Image     string    `json:"image"`
	Network   string    `json:"network"`
	CreatedAt time.Time `json:"created_at"`
}

func readRunMarker(path string) (runMarker, error) {
	var marker runMarker
	data, err := os.ReadFile(path)
	if err != nil {
		return marker, err
	}
	if err := json.Unmarshal(data, &marker); err != nil {
		return marker, err
	}
	return marker, nil
}

// createArgs 是容器参数唯一来源：硬化项写死，只注入已校验的资源、网络、标签
// 与本次工作区；不允许特权模式、管理 socket 或任何额外挂载。
func (b *DockerBackend) createArgs(name string, spec Spec, workspace string) []string {
	args := []string{
		"create",
		"--name", name,
		"--label", dockerLabelExecutor + "=1",
		"--label", dockerLabelRunID + "=" + spec.RunID,
		"--label", dockerLabelBackend + "=" + dockerBackendDocker,
		"--network", spec.Network,
		"--pull", "never",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges=true",
		"--pids-limit", containerPidsLimit,
		"--memory", strconv.FormatInt(spec.Resources.MemoryBytes, 10) + "b",
		"--cpus", strconv.Itoa(spec.Resources.VCPUs),
		"--read-only",
		"--tmpfs", containerTmpfsTmp,
		"--tmpfs", containerTmpfsRun,
		"--user", containerUser,
		"--workdir", containerWorkDir,
		"--init",
		"--mount", "type=bind,source=" + filepath.ToSlash(workspace) + ",target=" + containerWorkDir,
	}
	return append(args, spec.ImageDigest)
}

func (b *DockerBackend) checkNetwork(ctx context.Context, name string) error {
	if _, ok := b.networks[name]; !ok || reservedNetwork(name) {
		return fmt.Errorf("%w: 网络 %q 未登记", ErrRequestRejected, name)
	}
	out, stderr, err := b.runner.Run(ctx, []string{"network", "inspect", "--format", "{{.Internal}}", name})
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: docker network inspect 超时: %v", ErrBackendFailed, ctx.Err())
		}
		if dockerNotFound(stderr) {
			return fmt.Errorf("%w: 网络 %q 不存在", ErrBackendFailed, name)
		}
		return fmt.Errorf("%w: docker network inspect 失败: %v: %s", ErrBackendFailed, err, sanitizeStderr(stderr))
	}
	if b.networks[name] == "internal" && strings.TrimSpace(out) != "true" {
		return fmt.Errorf("%w: 网络 %q 未按 internal 强制执行", ErrBackendFailed, name)
	}
	return nil
}

func (b *DockerBackend) remember(inst *dockerInstance) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live[inst.name] = inst
}

func (b *DockerBackend) instance(ref string) (*dockerInstance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	inst, ok := b.live[ref]
	if !ok {
		return nil, fmt.Errorf("%w: 未知实例引用 %q", ErrRequestRejected, ref)
	}
	if inst.destroyed {
		return nil, fmt.Errorf("%w: 实例 %q 已销毁", ErrRequestRejected, ref)
	}
	return inst, nil
}

// verifyLabels 是所有破坏性操作的前置门：标签必须同时证明本项目与本次运行。
func (b *DockerBackend) verifyLabels(ctx context.Context, inst *dockerInstance) error {
	labels, exists, err := b.inspectLabels(ctx, inst.name)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: 容器 %q 不存在", ErrBackendFailed, inst.name)
	}
	if labels[dockerLabelExecutor] != "1" || labels[dockerLabelRunID] != inst.runID {
		return fmt.Errorf("%w: 容器 %q 标签不属于本次运行", ErrRequestRejected, inst.name)
	}
	return nil
}

func (b *DockerBackend) Start(ctx context.Context, ref string) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	if err := b.verifyLabels(ctx, inst); err != nil {
		return err
	}
	if _, err := b.command(ctx, "docker start", "start", inst.name); err != nil {
		return err
	}
	return nil
}

func (b *DockerBackend) Stop(ctx context.Context, ref string) error {
	inst, err := b.instance(ref)
	if err != nil {
		return err
	}
	if err := b.verifyLabels(ctx, inst); err != nil {
		return err
	}
	if _, err := b.command(ctx, "docker stop", "stop", "--time", containerStopGrace, inst.name); err != nil {
		return err
	}
	return nil
}

func (b *DockerBackend) Status(ctx context.Context, ref string) (string, error) {
	inst, err := b.instance(ref)
	if err != nil {
		return "", err
	}
	if err := b.verifyLabels(ctx, inst); err != nil {
		return "", err
	}
	out, stderr, err := b.runner.Run(ctx, []string{"inspect", "--format", "{{.State.Status}}", inst.name})
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: docker inspect 超时: %v", ErrBackendFailed, ctx.Err())
		}
		return "", fmt.Errorf("%w: docker inspect 失败: %v: %s", ErrBackendFailed, err, sanitizeStderr(stderr))
	}
	return strings.TrimSpace(out), nil
}

// Collect 只回传工作区内的相对名字与内容摘要；宿主路径、绝对路径和符号链接
// 都不会越过这条边界。
func (b *DockerBackend) Collect(ctx context.Context, ref string) ([]ArtifactRef, error) {
	inst, err := b.instance(ref)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: 回收制品超时: %v", ErrBackendFailed, err)
	}
	root := filepath.Join(inst.workspace, containerArtifactDir)
	refs := []ArtifactRef{}
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%w: 制品只允许普通文件: %s", ErrRequestRejected, filepath.Base(p))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return fmt.Errorf("%w: 制品名非法: %q", ErrRequestRejected, name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if total > inst.artifactBytes {
			return fmt.Errorf("%w: 制品超过 %d 字节预算", ErrRequestRejected, inst.artifactBytes)
		}
		digest, err := fileDigest(p)
		if err != nil {
			return err
		}
		refs = append(refs, ArtifactRef{Name: name, Digest: digest})
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []ArtifactRef{}, nil
		}
		if errors.Is(err, ErrRequestRejected) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: 回收制品失败: %v", ErrBackendFailed, err)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs, nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil)), nil
}

// Destroy 可重复调用：第一次按标签核验后删除容器与本次工作区并固化证据，
// 之后直接返回同一份证据，不再触碰 docker。
func (b *DockerBackend) Destroy(ctx context.Context, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return b.destroyUntracked(ctx)
	}
	b.mu.Lock()
	inst, ok := b.live[ref]
	b.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("%w: 未知实例引用 %q，拒绝删除", ErrRequestRejected, ref)
	}
	if inst.destroyed {
		return inst.evidence, nil
	}

	labels, exists, err := b.inspectLabels(ctx, inst.name)
	if err != nil {
		return "", err
	}
	containerState := "absent"
	if exists {
		if labels[dockerLabelExecutor] != "1" || labels[dockerLabelRunID] != inst.runID {
			return "", fmt.Errorf("%w: 容器 %q 标签不属于本次运行，拒绝删除", ErrRequestRejected, inst.name)
		}
		if _, err := b.command(ctx, "docker rm", "rm", "--force", inst.name); err != nil {
			return "", err
		}
		containerState = "removed"
	}

	relWS, err := filepath.Rel(b.root, inst.workspace)
	if err != nil || relWS == "." || strings.HasPrefix(relWS, "..") {
		return "", fmt.Errorf("%w: 工作区不在登记根内，拒绝删除", ErrCleanupFailed)
	}
	if err := os.RemoveAll(inst.workspace); err != nil {
		return "", fmt.Errorf("%w: 删除工作区失败: %v", ErrCleanupFailed, err)
	}

	evidence := fmt.Sprintf("container=%s container_state=%s workspace=%s workspace_state=removed label_run_id=%s",
		inst.name, containerState, filepath.ToSlash(relWS), inst.runID)
	b.mu.Lock()
	inst.destroyed = true
	inst.evidence = evidence
	b.mu.Unlock()
	return evidence, nil
}

// destroyUntracked 只用于 Prepare 失败后的空引用清理：Prepare 自身已回收本次
// 工作区，这里核验不存在任何未被在册实例覆盖的本项目容器。
func (b *DockerBackend) destroyUntracked(ctx context.Context) (string, error) {
	out, err := b.command(ctx, "docker ps", "ps", "--all", "--format", "{{.Names}}",
		"--filter", "label="+dockerLabelExecutor+"=1",
		"--filter", "label="+dockerLabelBackend+"="+dockerBackendDocker)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	known := make(map[string]bool, len(b.live))
	for name := range b.live {
		known[name] = true
	}
	b.mu.Unlock()
	residue := 0
	for _, name := range strings.Fields(out) {
		if !known[name] {
			residue++
		}
	}
	if residue > 0 {
		return "", fmt.Errorf("%w: 仍有 %d 个未登记容器", ErrCleanupFailed, residue)
	}
	return "container=none workspace=none residue=0", nil
}

func (b *DockerBackend) inspectLabels(ctx context.Context, name string) (map[string]string, bool, error) {
	out, stderr, err := b.runner.Run(ctx, []string{"inspect", "--format", "{{json .Config.Labels}}", name})
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, fmt.Errorf("%w: docker inspect 超时: %v", ErrBackendFailed, ctx.Err())
		}
		if dockerNotFound(stderr) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("%w: docker inspect 失败: %v: %s", ErrBackendFailed, err, sanitizeStderr(stderr))
	}
	labels := map[string]string{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &labels); err != nil {
		return nil, false, fmt.Errorf("%w: 无法解析容器标签: %v", ErrBackendFailed, err)
	}
	return labels, true, nil
}

// command 只接受固定步骤名与结构化 argv；超时与失败都落到可定位的
// ErrBackendFailed，绝不静默成功。
func (b *DockerBackend) command(ctx context.Context, step string, args ...string) (string, error) {
	out, stderr, err := b.runner.Run(ctx, args)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("%w: %s 超时: %v", ErrBackendFailed, step, ctxErr)
		}
		if detail := sanitizeStderr(stderr); detail != "" {
			return "", fmt.Errorf("%w: %s 失败: %v: %s", ErrBackendFailed, step, err, detail)
		}
		return "", fmt.Errorf("%w: %s 失败: %v", ErrBackendFailed, step, err)
	}
	return strings.TrimSpace(out), nil
}

func dockerNotFound(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "no such object") || strings.Contains(lower, "no such container") ||
		strings.Contains(lower, "no such network") || strings.Contains(lower, "not found")
}

func sanitizeStderr(stderr string) string {
	clean := strings.Join(strings.Fields(stderr), " ")
	if len(clean) > 300 {
		clean = clean[:300]
	}
	return clean
}

func firstLine(out string) string {
	if idx := strings.IndexByte(out, '\n'); idx >= 0 {
		return strings.TrimSpace(out[:idx])
	}
	return strings.TrimSpace(out)
}
