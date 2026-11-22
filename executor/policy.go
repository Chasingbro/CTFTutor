// Package executor 是受信执行器管理器：唯一允许接触 Docker/Hyper-V 控制接口的
// 进程边界。它只接受登记标识（策略里的镜像摘要、VHDX、网络名、相对工作区），
// 不接受自由 shell、任意宿主路径、数据库凭据或裁决数据。
package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	BackendContainer = "container"
	BackendLinuxVM   = "linux_vm"
)

var (
	ErrPolicyInvalid      = errors.New("executor policy invalid")
	ErrRequestRejected    = errors.New("executor request rejected")
	ErrBackendInvalid     = errors.New("executor backend not allowed")
	ErrBackendUnavailable = errors.New("executor backend unavailable")
	ErrBackendBlocked     = errors.New("executor backend blocked by cleanup failure")
	ErrUnknownInstance    = errors.New("unknown executor instance")
	ErrInstanceConflict   = errors.New("executor instance request conflicts")
	ErrStateTransition    = errors.New("invalid executor state transition")
	ErrCleanupFailed      = errors.New("executor cleanup failed")
	ErrBackendFailed      = errors.New("executor backend call failed")
)

// ValidBackend 只承认两个隔离后端；server_local/windows_connector 不是隔离执行器。
func ValidBackend(name string) bool {
	return name == BackendContainer || name == BackendLinuxVM
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Resources 是单次运行的硬上限，不是实测用量。字段与 db.ExecutionResources
// 的 JSON 值保持一致，便于 U6 映射，但不导入 db（管理器不碰数据库）。
type Resources struct {
	VCPUs         int   `json:"vcpus" yaml:"vcpus"`
	MemoryBytes   int64 `json:"memory_bytes" yaml:"memory_bytes"`
	DiskBytes     int64 `json:"disk_bytes" yaml:"disk_bytes"`
	ArtifactBytes int64 `json:"artifact_bytes" yaml:"artifact_bytes"`
}

type ImagePolicy struct {
	ID     string `json:"id" yaml:"id"`
	Digest string `json:"digest" yaml:"digest"`
}

type DiskPolicy struct {
	ID         string `json:"id" yaml:"id"`
	Path       string `json:"path" yaml:"path"`
	Digest     string `json:"digest" yaml:"digest"`
	SecureBoot *bool  `json:"secure_boot" yaml:"secure_boot"`
}

func (d *DiskPolicy) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("disk policy must be a mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		switch key {
		case "id", "path", "digest":
		case "secure_boot":
			if value.Tag != "!!bool" {
				return errors.New("secure_boot must be an explicit boolean")
			}
		default:
			return fmt.Errorf("unknown disk policy field %q", key)
		}
	}
	type plain DiskPolicy
	return node.Decode((*plain)(d))
}

type NetworkPolicy struct {
	Name string `json:"name" yaml:"name"`
	Mode string `json:"mode" yaml:"mode"`
}

// Policy 是版本化策略文件的内存形态，也是宿主路径、镜像/VHDX、网络与资源
// 上限的唯一来源。表内路径不做存在性检查：策略校验是纯函数。
type Policy struct {
	Version       string          `json:"version" yaml:"version"`
	Backends      []string        `json:"backends" yaml:"backends"`
	WorkspaceRoot string          `json:"workspace_root" yaml:"workspace_root"`
	Concurrency   int             `json:"concurrency" yaml:"concurrency"`
	Limits        Resources       `json:"limits" yaml:"limits"`
	Images        []ImagePolicy   `json:"images" yaml:"images"`
	Disks         []DiskPolicy    `json:"disks" yaml:"disks"`
	Networks      []NetworkPolicy `json:"networks" yaml:"networks"`

	digest string
}

// LoadPolicy 读取并校验版本化策略文件。
func LoadPolicy(path string) (*Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPolicyInvalid, err)
	}
	return ParsePolicy(data)
}

// ParsePolicy 拒绝未知字段和多余文档，避免策略里悄悄塞进未校验参数。
func ParsePolicy(data []byte) (*Policy, error) {
	// 并发缺省收敛到 1；显式写 0 会被解码覆盖，再由 Validate 拒绝。
	p := Policy{Concurrency: 1}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPolicyInvalid, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: 策略必须是单个文档", ErrPolicyInvalid)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	p.digest = "sha256:" + hex.EncodeToString(sum[:])
	return &p, nil
}

// Digest 是策略文件内容的摘要，供账本与验收引用，不可由请求伪造。
func (p *Policy) Digest() string { return p.digest }

func (p *Policy) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: 空策略", ErrPolicyInvalid)
	}
	if strings.TrimSpace(p.Version) == "" {
		return fmt.Errorf("%w: 缺少版本", ErrPolicyInvalid)
	}
	if len(p.Backends) == 0 {
		return fmt.Errorf("%w: 未登记任何后端", ErrPolicyInvalid)
	}
	seenBackend := map[string]bool{}
	for _, name := range p.Backends {
		if !ValidBackend(name) {
			return fmt.Errorf("%w: 后端 %q 不在白名单内", ErrPolicyInvalid, name)
		}
		if seenBackend[name] {
			return fmt.Errorf("%w: 后端 %q 重复登记", ErrPolicyInvalid, name)
		}
		seenBackend[name] = true
	}
	if p.Concurrency < 1 || p.Concurrency > 8 {
		return fmt.Errorf("%w: 并发上限必须在 1..8 之间", ErrPolicyInvalid)
	}
	if !filepath.IsAbs(p.WorkspaceRoot) {
		return fmt.Errorf("%w: 工作区根必须是绝对路径", ErrPolicyInvalid)
	}
	if p.Limits.VCPUs <= 0 || p.Limits.MemoryBytes <= 0 || p.Limits.DiskBytes <= 0 || p.Limits.ArtifactBytes <= 0 {
		return fmt.Errorf("%w: 资源上限必须为正", ErrPolicyInvalid)
	}
	seenID := map[string]bool{}
	for _, img := range p.Images {
		if strings.TrimSpace(img.ID) == "" || !digestPattern.MatchString(img.Digest) {
			return fmt.Errorf("%w: 镜像 %q 必须按 sha256 摘要登记", ErrPolicyInvalid, img.ID)
		}
		if seenID[img.ID] {
			return fmt.Errorf("%w: 镜像 ID %q 重复登记", ErrPolicyInvalid, img.ID)
		}
		seenID[img.ID] = true
	}
	seenDisk := map[string]bool{}
	for _, disk := range p.Disks {
		if strings.TrimSpace(disk.ID) == "" || !filepath.IsAbs(disk.Path) || !digestPattern.MatchString(disk.Digest) {
			return fmt.Errorf("%w: 磁盘 %q 必须登记绝对 VHDX 路径与 sha256 摘要", ErrPolicyInvalid, disk.ID)
		}
		if disk.SecureBoot == nil {
			return fmt.Errorf("%w: 磁盘 %q 必须显式登记 secure_boot", ErrPolicyInvalid, disk.ID)
		}
		if seenDisk[disk.ID] || seenDisk[disk.Path] {
			return fmt.Errorf("%w: 磁盘 %q 重复登记", ErrPolicyInvalid, disk.ID)
		}
		seenDisk[disk.ID] = true
		seenDisk[disk.Path] = true
	}
	seenNetwork := map[string]bool{}
	for _, net := range p.Networks {
		if strings.TrimSpace(net.Name) == "" || strings.TrimSpace(net.Mode) == "" {
			return fmt.Errorf("%w: 网络策略必须登记名称与模式", ErrPolicyInvalid)
		}
		if seenNetwork[net.Name] {
			return fmt.Errorf("%w: 网络策略 %q 重复登记", ErrPolicyInvalid, net.Name)
		}
		seenNetwork[net.Name] = true
	}
	return nil
}

// Enabled 表示策略允许该后端；管理器只按策略放行，不按请求。
func (p *Policy) Enabled(backend string) bool {
	for _, name := range p.Backends {
		if name == backend {
			return true
		}
	}
	return false
}

func (p *Policy) resolveImage(ref string) (ImagePolicy, error) {
	ref = strings.TrimSpace(ref)
	for _, img := range p.Images {
		if ref == img.ID || ref == img.Digest {
			return img, nil
		}
	}
	return ImagePolicy{}, fmt.Errorf("%w: 镜像 %q 未按 ID 或摘要登记", ErrRequestRejected, ref)
}

func (p *Policy) resolveDisk(ref string) (DiskPolicy, error) {
	ref = strings.TrimSpace(ref)
	for _, disk := range p.Disks {
		if ref == disk.ID || ref == disk.Path {
			return disk, nil
		}
	}
	return DiskPolicy{}, fmt.Errorf("%w: VHDX %q 未登记", ErrRequestRejected, ref)
}

func (p *Policy) resolveNetwork(name string) (NetworkPolicy, error) {
	name = strings.TrimSpace(name)
	for _, net := range p.Networks {
		if name == net.Name {
			return net, nil
		}
	}
	return NetworkPolicy{}, fmt.Errorf("%w: 网络策略 %q 未登记", ErrRequestRejected, name)
}

// resolveWorkspace 只接受相对名字，并强制落在登记根内；绝对路径、盘符、
// NUL 与 .. 一律拒绝，避免请求把宿主目录带进运行环境。
func (p *Policy) resolveWorkspace(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "\x00:") || filepath.IsAbs(name) {
		return "", fmt.Errorf("%w: 工作区必须是登记根下的相对路径", ErrRequestRejected)
	}
	clean := path.Clean(strings.ReplaceAll(name, `\`, "/"))
	// Windows 上 filepath.IsAbs("/etc/shadow") 为 false，这里按清理后的
	// 根相对形式再判一次，跨平台一致。
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: 工作区不允许路径穿越", ErrRequestRejected)
	}
	full := filepath.Join(p.WorkspaceRoot, filepath.FromSlash(clean))
	rel, err := filepath.Rel(p.WorkspaceRoot, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: 工作区逃出登记根", ErrRequestRejected)
	}
	return full, nil
}

func (p *Policy) checkResources(r Resources) error {
	if r.VCPUs <= 0 || r.MemoryBytes <= 0 || r.DiskBytes <= 0 || r.ArtifactBytes <= 0 {
		return fmt.Errorf("%w: 资源必须为正", ErrRequestRejected)
	}
	if r.VCPUs > p.Limits.VCPUs || r.MemoryBytes > p.Limits.MemoryBytes ||
		r.DiskBytes > p.Limits.DiskBytes || r.ArtifactBytes > p.Limits.ArtifactBytes {
		return fmt.Errorf("%w: 资源超过策略上限", ErrRequestRejected)
	}
	return nil
}

// resolveSpec 把登记标识解析成发给后端的唯一一份具体参数。
func (p *Policy) resolveSpec(req Request) (Spec, error) {
	if !ValidBackend(req.Backend) || !p.Enabled(req.Backend) {
		return Spec{}, fmt.Errorf("%w: %q", ErrBackendInvalid, req.Backend)
	}
	switch req.Backend {
	case BackendContainer:
		if strings.TrimSpace(req.Disk) != "" {
			return Spec{}, fmt.Errorf("%w: container 运行不能挂载登记磁盘", ErrRequestRejected)
		}
	case BackendLinuxVM:
		if strings.TrimSpace(req.Disk) == "" {
			return Spec{}, fmt.Errorf("%w: linux_vm 运行必须登记磁盘", ErrRequestRejected)
		}
	}
	image, err := p.resolveImage(req.Image)
	if err != nil {
		return Spec{}, err
	}
	spec := Spec{
		RunID:       req.RunID,
		Backend:     req.Backend,
		ImageDigest: image.Digest,
		Resources:   req.Resources,
	}
	if req.Backend == BackendLinuxVM {
		disk, err := p.resolveDisk(req.Disk)
		if err != nil {
			return Spec{}, err
		}
		if disk.SecureBoot == nil {
			return Spec{}, fmt.Errorf("%w: 磁盘缺少明确固件策略", ErrRequestRejected)
		}
		enabled := *disk.SecureBoot
		spec.SecureBoot = &enabled
		spec.DiskDigest = disk.Digest
		spec.DiskPath = disk.Path
	}
	network, err := p.resolveNetwork(req.Network)
	if err != nil {
		return Spec{}, err
	}
	spec.Network = network.Name
	spec.NetworkMode = network.Mode
	workspace, err := p.resolveWorkspace(req.Workspace)
	if err != nil {
		return Spec{}, err
	}
	spec.Workspace = workspace
	if err := p.checkResources(req.Resources); err != nil {
		return Spec{}, err
	}
	return spec, nil
}
