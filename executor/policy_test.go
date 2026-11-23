package executor

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const testImageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testDiskDigest = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// policyDoc 构造一份合法策略文档；用例只改需要变红的那一项。
func policyDoc(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	root := t.TempDir()
	doc := map[string]any{
		"version":        "2026-11-20.1",
		"backends":       []any{"container", "linux_vm"},
		"workspace_root": filepath.Join(root, "workspaces"),
		"limits": map[string]any{
			"vcpus":          4,
			"memory_bytes":   int64(8 << 30),
			"disk_bytes":     int64(40 << 30),
			"artifact_bytes": int64(256 << 20),
		},
		"images": []any{map[string]any{"id": "worker", "digest": testImageDigest}},
		"disks": []any{map[string]any{
			"id":          "ubuntu",
			"path":        filepath.Join(root, "base", "ubuntu.vhdx"),
			"digest":      testDiskDigest,
			"secure_boot": true,
		}},
		"networks": []any{map[string]any{"name": "run-internal", "mode": "internal"}},
	}
	if mutate != nil {
		mutate(doc)
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func loadPolicy(t *testing.T, mutate func(map[string]any)) *Policy {
	t.Helper()
	p, err := ParsePolicy(policyDoc(t, mutate))
	if err != nil {
		t.Fatalf("解析策略失败: %v", err)
	}
	return p
}

func TestDiskSecureBootPolicyIsExplicit(t *testing.T) {
	for _, value := range []any{nil, "false", "yes", 0, []any{false}, map[string]any{"on": true}} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			_, err := ParsePolicy(policyDoc(t, func(doc map[string]any) {
				disk := doc["disks"].([]any)[0].(map[string]any)
				if value == nil {
					delete(disk, "secure_boot")
				} else {
					disk["secure_boot"] = value
				}
			}))
			if !errors.Is(err, ErrPolicyInvalid) {
				t.Fatalf("want invalid firmware policy, got %v", err)
			}
		})
	}
}

func TestResolveDiskFirmwareBinding(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		p := loadPolicy(t, func(doc map[string]any) { doc["disks"].([]any)[0].(map[string]any)["secure_boot"] = enabled })
		req := Request{RunID: "firmware", Backend: BackendLinuxVM, Image: "worker", Disk: "ubuntu", Network: "run-internal", Workspace: "firmware", Resources: p.Limits}
		spec, err := p.resolveSpec(req)
		if err != nil || spec.SecureBoot == nil || *spec.SecureBoot != enabled || spec.DiskDigest != testDiskDigest {
			t.Fatalf("firmware/digest not propagated: %+v %v", spec, err)
		}
		p.Disks[0].SecureBoot = nil
		if _, err := p.resolveSpec(req); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("missing firmware accepted: %v", err)
		}
		req.Backend, req.Disk = BackendContainer, ""
		if spec, err := p.resolveSpec(req); err != nil || spec.SecureBoot != nil {
			t.Fatalf("container affected: %+v %v", spec, err)
		}
	}
}

func TestParsePolicyAcceptsRegisteredResources(t *testing.T) {
	p := loadPolicy(t, nil)
	if p.Version != "2026-11-20.1" {
		t.Fatalf("version = %q", p.Version)
	}
	if !p.Enabled(BackendContainer) || !p.Enabled(BackendLinuxVM) {
		t.Fatalf("登记的后端应同时启用 container 与 linux_vm")
	}
	if !strings.HasPrefix(p.Digest(), "sha256:") || len(p.Digest()) != len("sha256:")+64 {
		t.Fatalf("digest = %q", p.Digest())
	}
}

// 缺省并发必须收敛到 1（同一时刻一个运行），显式登记时保留原值。
func TestParsePolicyDefaultsConcurrencyToOne(t *testing.T) {
	if p := loadPolicy(t, nil); p.Concurrency != 1 {
		t.Fatalf("缺省 concurrency = %d, want 1", p.Concurrency)
	}
	if p := loadPolicy(t, func(doc map[string]any) { doc["concurrency"] = 4 }); p.Concurrency != 4 {
		t.Fatalf("显式 concurrency = %d, want 4", p.Concurrency)
	}
}

// 回归：仓库内的部署策略必须能被执行器装载。任何一侧再漂移（多出未知字段、
// 缺必需字段）都会在这里立刻失败，而不是等到部署时才暴露。
func TestDeployPoliciesLoad(t *testing.T) {
	for _, rel := range []string{
		"../deploy/executor/docker-policy.yml",
		"../deploy/executor/vm/policy.yml",
	} {
		p, err := LoadPolicy(rel)
		if err != nil {
			t.Fatalf("%s 装载失败: %v", rel, err)
		}
		if p.Concurrency < 1 || p.Concurrency > 8 {
			t.Fatalf("%s concurrency = %d, 超出 1..8", rel, p.Concurrency)
		}
	}
}

func TestParsePolicyDigestChangesWithContent(t *testing.T) {
	base := policyDoc(t, nil)
	p1, err := ParsePolicy(base)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := ParsePolicy(base)
	if err != nil {
		t.Fatal(err)
	}
	if p1.Digest() != p2.Digest() {
		t.Fatalf("同一份策略必须得到同一摘要: %q vs %q", p1.Digest(), p2.Digest())
	}
	p3, err := ParsePolicy(policyDoc(t, func(doc map[string]any) { doc["version"] = "2026-11-20.2" }))
	if err != nil {
		t.Fatal(err)
	}
	if p3.Digest() == p1.Digest() {
		t.Fatalf("策略变更必须改变摘要")
	}
}

func TestParsePolicyRejectsInvalidPolicy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"缺少版本", func(doc map[string]any) { doc["version"] = " " }},
		{"未登记字段", func(doc map[string]any) { doc["docker_socket"] = "/var/run/docker.sock" }},
		{"工作区根非绝对路径", func(doc map[string]any) { doc["workspace_root"] = "relative/workspaces" }},
		{"后端名称非白名单", func(doc map[string]any) { doc["backends"] = []any{"container", "windows_connector"} }},
		{"后端列表为空", func(doc map[string]any) { doc["backends"] = []any{} }},
		{"资源上限为零", func(doc map[string]any) {
			doc["limits"] = map[string]any{"vcpus": 0, "memory_bytes": int64(8 << 30), "disk_bytes": int64(40 << 30), "artifact_bytes": int64(256 << 20)}
		}},
		{"镜像未按摘要登记", func(doc map[string]any) {
			doc["images"] = []any{map[string]any{"id": "worker", "digest": "sha256:latest"}}
		}},
		{"镜像 ID 重复", func(doc map[string]any) {
			doc["images"] = []any{
				map[string]any{"id": "worker", "digest": testImageDigest},
				map[string]any{"id": "worker", "digest": strings.Replace(testImageDigest, "0", "1", 1)},
			}
		}},
		{"VHDX 路径非绝对", func(doc map[string]any) {
			doc["disks"] = []any{map[string]any{"id": "ubuntu", "path": "base/ubuntu.vhdx", "digest": testDiskDigest}}
		}},
		{"并发为零", func(doc map[string]any) { doc["concurrency"] = 0 }},
		{"并发超上限", func(doc map[string]any) { doc["concurrency"] = 9 }},
		{"磁盘缺摘要", func(doc map[string]any) {
			delete(doc["disks"].([]any)[0].(map[string]any), "digest")
		}},
		{"磁盘摘要不是 sha256", func(doc map[string]any) {
			doc["disks"].([]any)[0].(map[string]any)["digest"] = "md5:deadbeef"
		}},
		{"磁盘摘要长度不对", func(doc map[string]any) {
			doc["disks"].([]any)[0].(map[string]any)["digest"] = "sha256:abc"
		}},
		{"网络策略缺名称", func(doc map[string]any) {
			doc["networks"] = []any{map[string]any{"mode": "internal"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParsePolicy(policyDoc(t, tc.mutate))
			if !errors.Is(err, ErrPolicyInvalid) {
				t.Fatalf("err = %v, want ErrPolicyInvalid (policy=%+v)", err, p)
			}
		})
	}
}

func TestResolveWorkspaceStaysInsideRegisteredRoot(t *testing.T) {
	p := loadPolicy(t, nil)
	got, err := p.resolveWorkspace("run-1/ws")
	if err != nil {
		t.Fatalf("合法工作区被拒: %v", err)
	}
	if !strings.HasPrefix(got, p.WorkspaceRoot+string(filepath.Separator)) {
		t.Fatalf("工作区 %q 未落在登记根 %q 内", got, p.WorkspaceRoot)
	}

	rejected := []string{
		"",
		"  ",
		"/etc/shadow",
		"../escape",
		"run/../../escape",
		`..\escape`,
		"C:/Windows/System32",
		`C:\Windows\System32`,
		"run\x00/ws",
	}
	for _, name := range rejected {
		if _, err := p.resolveWorkspace(name); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("工作区 %q 应被拒, err = %v", name, err)
		}
	}
}

func TestResolveImageRequiresRegisteredIDOrDigest(t *testing.T) {
	p := loadPolicy(t, nil)
	for _, ref := range []string{"worker", testImageDigest} {
		img, err := p.resolveImage(ref)
		if err != nil {
			t.Fatalf("%q 应解析成功: %v", ref, err)
		}
		if img.Digest != testImageDigest {
			t.Fatalf("解析到未固定摘要的镜像: %+v", img)
		}
	}
	for _, ref := range []string{"", "worker:latest", "sha256:deadbeef"} {
		if _, err := p.resolveImage(ref); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("镜像 %q 应被拒, err = %v", ref, err)
		}
	}
}

func TestResolveDiskAndNetworkRequireRegistration(t *testing.T) {
	p := loadPolicy(t, nil)
	disk, err := p.resolveDisk("ubuntu")
	if err != nil || !filepath.IsAbs(disk.Path) {
		t.Fatalf("登记磁盘应可解析: %+v err=%v", disk, err)
	}
	if _, err := p.resolveDisk("../../etc/passwd"); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("未登记磁盘路径应被拒: %v", err)
	}
	if _, err := p.resolveNetwork("run-internal"); err != nil {
		t.Fatalf("登记网络应可解析: %v", err)
	}
	for _, name := range []string{"", "host", "bridge"} {
		if _, err := p.resolveNetwork(name); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("网络 %q 应被拒, err = %v", name, err)
		}
	}
}

func TestCheckResourcesEnforcesPositiveValuesWithinLimit(t *testing.T) {
	p := loadPolicy(t, nil)
	ok := Resources{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20}
	if err := p.checkResources(ok); err != nil {
		t.Fatalf("上限内资源应通过: %v", err)
	}
	over := []Resources{
		{VCPUs: 5, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20},
		{VCPUs: 2, MemoryBytes: 9 << 30, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20},
		{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 41 << 30, ArtifactBytes: 64 << 20},
		{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, ArtifactBytes: 257 << 20},
		{VCPUs: 0, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20},
		{VCPUs: 2, MemoryBytes: -1, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20},
	}
	for _, r := range over {
		if err := p.checkResources(r); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("资源 %+v 应被拒, err = %v", r, err)
		}
	}
}

func TestValidBackendOnlyAllowsContainerAndLinuxVM(t *testing.T) {
	for _, name := range []string{BackendContainer, BackendLinuxVM} {
		if !ValidBackend(name) {
			t.Fatalf("%q 应被允许", name)
		}
	}
	for _, name := range []string{"", "server_local", "windows_connector", "docker", "hyperv"} {
		if ValidBackend(name) {
			t.Fatalf("%q 必须被拒", name)
		}
	}
}
