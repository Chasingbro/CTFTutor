package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testBaseDiskDigest 是策略里登记的基础 VHDX 指纹；假 PowerShell 按它回答
// get-vhdx-digest.ps1，测试通过替换它制造「摘要不符」。
const testBaseDiskDigest = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// hyperVNamePattern 与脚本内部的名称守卫一致：ctftutor-vm-<safe>-<12 hex>。
var hyperVNamePattern = regexp.MustCompile(`^ctftutor-vm-[a-z0-9][a-z0-9._-]{0,39}-[0-9a-f]{12}$`)

type fakeHyperVVM struct {
	state         string
	notesExecutor string
	notesRunID    string
	notesBackend  string
}

// fakePowerShell 是假 PowerShellRunner：只认识后端真正会调用的那几个脚本，
// 并按最小语义模拟 VM 记录、Notes 守卫与制品清单。任何未预置脚本都失败，
// 防止实现悄悄扩宽脚本调用面。
type fakePowerShell struct {
	mu         sync.Mutex
	calls      [][]string
	vms        map[string]*fakeHyperVVM
	baseDigest string
	hook       func(ctx context.Context, args []string) (out, errOut string, err error, handled bool)
}

func newFakePowerShell() *fakePowerShell {
	return &fakePowerShell{vms: map[string]*fakeHyperVVM{}, baseDigest: testBaseDiskDigest}
}

func (f *fakePowerShell) addVM(name, runID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms[name] = &fakeHyperVVM{state: "off", notesExecutor: "1", notesRunID: runID, notesBackend: BackendLinuxVM}
}

func (f *fakePowerShell) setNotes(name, runID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if vm, ok := f.vms[name]; ok {
		vm.notesRunID = runID
	}
}

func (f *fakePowerShell) hasVM(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.vms[name]
	return ok
}

func (f *fakePowerShell) vmState(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if vm, ok := f.vms[name]; ok {
		return vm.state
	}
	return "absent"
}

func (f *fakePowerShell) allCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakePowerShell) resetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func (f *fakePowerShell) callsFor(script string) [][]string {
	return callsWhere(f.allCalls(), func(args []string) bool {
		return len(args) > 0 && args[0] == script
	})
}

func (f *fakePowerShell) Run(ctx context.Context, args []string) (string, string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		if out, errOut, err, handled := hook(ctx, args); handled {
			return out, errOut, err
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) == 0 {
		return "", "", errors.New("missing script name")
	}
	fail := func(msg string) (string, string, error) {
		return "", msg, errors.New("exit status 4")
	}
	switch args[0] {
	case vmScriptVhdDigest:
		if argAfter(args, "-LiteralPath") == "" {
			return "", "missing -LiteralPath", errors.New("exit status 2")
		}
		return "exists=true\ndigest=" + f.baseDigest + "\n", "", nil
	case vmScriptNewRun:
		name, runID := argAfter(args, "-VMName"), argAfter(args, "-RunID")
		diff := argAfter(args, "-DiffVhdPath")
		if name == "" || runID == "" || diff == "" {
			return "", "missing required parameter", errors.New("exit status 2")
		}
		if existing, ok := f.vms[name]; ok {
			if existing.notesRunID != runID {
				return fail("refused: VM belongs to another run")
			}
			return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=%s\ndiff_disk_state=existing\n", name, runID, existing.state), "", nil
		}
		if err := os.MkdirAll(filepath.Dir(diff), 0o750); err != nil {
			return "", err.Error(), err
		}
		if err := os.WriteFile(diff, []byte("differencing"), 0o600); err != nil {
			return "", err.Error(), err
		}
		f.vms[name] = &fakeHyperVVM{state: "off", notesExecutor: "1", notesRunID: runID, notesBackend: BackendLinuxVM}
		return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=off\ndiff_disk_state=created\n", name, runID), "", nil
	case vmScriptGetRun:
		if hasFlag(args, "-ListOwned") {
			names := make([]string, 0, len(f.vms))
			for name := range f.vms {
				names = append(names, name)
			}
			sort.Strings(names)
			var b strings.Builder
			fmt.Fprintf(&b, "owned_vm_count=%d\n", len(names))
			for _, name := range names {
				fmt.Fprintf(&b, "vm=%s run_id=%s\n", name, f.vms[name].notesRunID)
			}
			return b.String(), "", nil
		}
		name := argAfter(args, "-VMName")
		vm, ok := f.vms[name]
		if !ok {
			return fmt.Sprintf("vm_name=%s\nexists=false\nvm_state=absent\n", name), "", nil
		}
		return fmt.Sprintf("vm_name=%s\nexists=true\nvm_state=%s\nnotes_executor=%s\nnotes_run_id=%s\nnotes_backend=%s\n",
			name, vm.state, vm.notesExecutor, vm.notesRunID, vm.notesBackend), "", nil
	case vmScriptStartRun:
		name, runID := argAfter(args, "-VMName"), argAfter(args, "-RunID")
		vm, ok := f.vms[name]
		if !ok {
			return fail("refused: VM does not exist")
		}
		if vm.notesExecutor != "1" || vm.notesRunID != runID || vm.notesBackend != BackendLinuxVM {
			return fail("refused: VM notes do not belong to this run")
		}
		vm.state = "running"
		return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=running\nheartbeat=ok\n", name, runID), "", nil
	case vmScriptStopRun:
		name, runID := argAfter(args, "-VMName"), argAfter(args, "-RunID")
		vm, ok := f.vms[name]
		if !ok {
			return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=absent\n", name, runID), "", nil
		}
		if vm.notesExecutor != "1" || vm.notesRunID != runID || vm.notesBackend != BackendLinuxVM {
			return fail("refused: VM notes do not belong to this run")
		}
		vm.state = "off"
		return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=off\n", name, runID), "", nil
	case vmScriptRemoveRun:
		name, runID := argAfter(args, "-VMName"), argAfter(args, "-RunID")
		diff := argAfter(args, "-DiffVhdPath")
		if vm, ok := f.vms[name]; ok {
			if vm.notesExecutor != "1" || vm.notesRunID != runID || vm.notesBackend != BackendLinuxVM {
				return fail("refused: VM notes do not belong to this run")
			}
			delete(f.vms, name)
		}
		if diff != "" {
			_ = os.Remove(diff)
		}
		return fmt.Sprintf("vm_name=%s\nrun_id=%s\nvm_state=absent\ndiff_disk_state=absent\nbackend=%s\n",
			name, runID, BackendLinuxVM), "", nil
	case vmScriptCollect:
		name, runID := argAfter(args, "-VMName"), argAfter(args, "-RunID")
		dir := argAfter(args, "-ArtifactDir")
		vm, ok := f.vms[name]
		if !ok {
			return fail("refused: VM does not exist")
		}
		if vm.notesExecutor != "1" || vm.notesRunID != runID || vm.notesBackend != BackendLinuxVM {
			return fail("refused: VM notes do not belong to this run")
		}
		maxBytes, _ := strconv.ParseInt(argAfter(args, "-MaxBytes"), 10, 64)
		var out strings.Builder
		var total int64
		var count int
		var walk func(string) error
		walk = func(current string) error {
			entries, err := os.ReadDir(current)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				full := filepath.Join(current, entry.Name())
				if entry.IsDir() {
					if err := walk(full); err != nil {
						return err
					}
					continue
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				total += info.Size()
				if maxBytes > 0 && total > maxBytes {
					return fmt.Errorf("artifact budget exceeded: %d > %d", total, maxBytes)
				}
				digest, err := fileDigest(full)
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(dir, full)
				if err != nil {
					return err
				}
				fmt.Fprintf(&out, "artifact=%s sha256=%s bytes=%d\n", filepath.ToSlash(rel), strings.TrimPrefix(digest, "sha256:"), info.Size())
				count++
			}
			return nil
		}
		if _, err := os.Stat(dir); err == nil {
			if err := walk(dir); err != nil {
				return "", err.Error(), errors.New("exit status 5")
			}
		}
		fmt.Fprintf(&out, "artifact_count=%d\nartifact_bytes=%d\n", count, total)
		return out.String(), "", nil
	}
	return "", "", fmt.Errorf("未预置的 PowerShell 调用: %v", args)
}

func boolPtr(v bool) *bool { return &v }

func TestHyperVPrepareRechecksExistingFirmware(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	b := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "recheck")
	if _, err := b.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptNewRun {
			return "", "refused: existing SecureBoot mismatch", errors.New("exit status 1"), true
		}
		return "", "", nil, false
	}
	if _, err := b.Prepare(context.Background(), spec); !errors.Is(err, ErrBackendFailed) {
		t.Fatalf("existing fixed-script refusal bypassed: %v", err)
	}
}

func TestHyperVFirmwarePolicyBinding(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		p := hyperVTestPolicy(t, func(p *Policy) { p.Disks[0].SecureBoot = boolPtr(enabled) })
		fake := newFakePowerShell()
		b := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "firmware")
		for _, change := range []func(*Spec){func(s *Spec) { s.SecureBoot = nil }, func(s *Spec) { s.SecureBoot = boolPtr(!enabled) }, func(s *Spec) { s.DiskDigest = testImageDigest }} {
			bad := spec
			change(&bad)
			if _, err := b.Prepare(context.Background(), bad); !errors.Is(err, ErrRequestRejected) {
				t.Fatalf("unbound spec accepted: %v", err)
			}
		}
		if len(fake.allCalls()) != 0 {
			t.Fatal("rejected spec reached runner")
		}
		// Existing VMs must also reach the fixed script's firmware check; the fake
		// only records delegation, it does not claim to verify actual firmware.
		fake.addVM(hyperVName(spec.RunID), spec.RunID)
		if _, err := b.Prepare(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		calls := fake.callsFor(vmScriptNewRun)
		want := "Off"
		if enabled {
			want = "On"
		}
		if len(calls) != 1 || argAfter(calls[0], "-SecureBoot") != want || argAfter(calls[0], "-ExpectedBaseDigest") != testBaseDiskDigest {
			t.Fatalf("missing bound firmware/digest argv: %v", calls)
		}
	}
	p := hyperVTestPolicy(t, func(p *Policy) { p.Disks[0].SecureBoot = nil })
	if _, err := NewHyperVBackend(p); !errors.Is(err, ErrPolicyInvalid) {
		t.Fatalf("missing firmware constructor accepted: %v", err)
	}
}

func hyperVTestPolicy(t *testing.T, mutate func(*Policy)) *Policy {
	t.Helper()
	root := t.TempDir()
	p := &Policy{
		Version:       "test.1",
		Backends:      []string{BackendLinuxVM},
		WorkspaceRoot: filepath.Join(root, "workspaces"),
		Concurrency:   1,
		Limits: Resources{
			VCPUs:         2,
			MemoryBytes:   4 << 30,
			DiskBytes:     40 << 30,
			ArtifactBytes: 64 << 20,
		},
		Images: []ImagePolicy{{ID: "worker", Digest: testImageDigest}},
		Disks: []DiskPolicy{{
			ID:         "linux-worker-base",
			Path:       filepath.Join(root, "images", "linux-worker-base.vhdx"),
			Digest:     testBaseDiskDigest,
			SecureBoot: boolPtr(true),
		}},
		Networks: []NetworkPolicy{{Name: "ctftutor-executor-vm-internal", Mode: "internal"}},
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func hyperVTestSpec(t *testing.T, p *Policy, runID string) Spec {
	t.Helper()
	ws, err := p.resolveWorkspace("ws-" + runID)
	if err != nil {
		t.Fatalf("构造工作区失败: %v", err)
	}
	return Spec{
		RunID:       runID,
		Backend:     BackendLinuxVM,
		ImageDigest: p.Images[0].Digest,
		DiskPath:    p.Disks[0].Path,
		DiskDigest:  p.Disks[0].Digest,
		SecureBoot:  p.Disks[0].SecureBoot,
		Network:     p.Networks[0].Name,
		Workspace:   ws,
		Resources: Resources{
			VCPUs:         1,
			MemoryBytes:   1 << 30,
			DiskBytes:     10 << 30,
			ArtifactBytes: 16 << 20,
		},
	}
}

func newTestHyperVBackend(t *testing.T, p *Policy, fake *fakePowerShell, opts ...HyperVOption) *HyperVBackend {
	t.Helper()
	all := append([]HyperVOption{WithHyperVPSRunner(fake), WithHyperVClock(func() time.Time {
		return time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	})}, opts...)
	backend, err := NewHyperVBackend(p, all...)
	if err != nil {
		t.Fatalf("NewHyperVBackend 失败: %v", err)
	}
	backend.freeBytes = func(context.Context, string) (int64, error) { return 1 << 60, nil }
	return backend
}

func assertNoFreeCommand(t *testing.T, calls [][]string) {
	t.Helper()
	for _, call := range calls {
		if filepath.Base(call[0]) != call[0] || strings.ContainsAny(call[0], `/\`) {
			t.Fatalf("脚本名必须是裸名，实际 %q", call[0])
		}
		for _, arg := range call {
			switch arg {
			case "-Command", "-EncodedCommand", "-c", "-File":
				t.Fatalf("后端不得把 PowerShell 自身参数当数据传: %v", call)
			}
		}
	}
}

// 场景：创建参数必须包含差分盘、internal 交换机、基础盘摘要与资源上限。
func TestHyperVBackendPrepareCreatesDifferencingVM(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-a")

	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	if ref != hyperVName(spec.RunID) {
		t.Fatalf("后端引用应是派生的 VM 名，实际 %q", ref)
	}
	if !hyperVNamePattern.MatchString(ref) {
		t.Fatalf("VM 名不符合 ctftutor-vm-<safe>-<hash>：%q", ref)
	}
	if !fake.hasVM(ref) {
		t.Fatalf("VM %q 未创建", ref)
	}

	created := fake.callsFor(vmScriptNewRun)
	if len(created) != 1 {
		t.Fatalf("期望一次 new-run-vm 调用，实际 %d", len(created))
	}
	call := created[0]
	wantDiff := filepath.Join(spec.Workspace, "disk", "diff.vhdx")
	if got := argAfter(call, "-DiffVhdPath"); got != wantDiff {
		t.Fatalf("差分盘路径不符\nwant %q\ngot  %q", wantDiff, got)
	}
	if got := argAfter(call, "-SwitchName"); got != spec.Network {
		t.Fatalf("交换机必须是登记名 %q，实际 %q", spec.Network, got)
	}
	if got := argAfter(call, "-BaseVhdPath"); got != spec.DiskPath {
		t.Fatalf("基础盘路径不符: %q", got)
	}
	if got := argAfter(call, "-ExpectedBaseDigest"); got != p.Disks[0].Digest {
		t.Fatalf("基础盘摘要不符: %q", got)
	}
	if got := argAfter(call, "-WorkspaceRoot"); got != p.WorkspaceRoot {
		t.Fatalf("工作区根不符: %q", got)
	}
	if got := argAfter(call, "-VCPUs"); got != strconv.Itoa(spec.Resources.VCPUs) {
		t.Fatalf("vCPU 不符: %q", got)
	}
	if got := argAfter(call, "-MemoryBytes"); got != strconv.FormatInt(spec.Resources.MemoryBytes, 10) {
		t.Fatalf("内存不符: %q", got)
	}
	if len(fake.callsFor(vmScriptVhdDigest)) != 1 {
		t.Fatalf("创建前必须核对基础盘摘要")
	}
	assertNoFreeCommand(t, fake.allCalls())

	data, err := os.ReadFile(filepath.Join(spec.Workspace, "run.json"))
	if err != nil {
		t.Fatalf("工作区缺少运行标记: %v", err)
	}
	var marker runMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		t.Fatalf("运行标记无法解析: %v", err)
	}
	if marker.RunID != spec.RunID {
		t.Fatalf("运行标记的 run_id 不符: %q", marker.RunID)
	}
	for _, dir := range []string{"disk", "artifacts"} {
		if _, err := os.Stat(filepath.Join(spec.Workspace, dir)); err != nil {
			t.Fatalf("工作区缺少 %s 目录: %v", dir, err)
		}
	}
}

// 场景：名称派生稳定、可与 RunID 一一对应，且不同 RunID 不撞名。
func TestHyperVBackendNameDerivedFromRunID(t *testing.T) {
	if first, second := hyperVName("run-a"), hyperVName("run-a"); first != second {
		t.Fatalf("同一 RunID 必须派生出稳定名称: %q vs %q", first, second)
	}
	if hyperVName("run-a") == hyperVName("run-b") {
		t.Fatal("不同 RunID 不得撞名")
	}
	// 清洗后同形但哈希不同的两个 RunID 必须仍然区分。
	if hyperVName("run/a") == hyperVName("run:a") {
		t.Fatal("清洗后同形的 RunID 必须靠摘要区分")
	}
	for _, runID := range []string{"run-a", "RUN A /../etc", "x", strings.Repeat("y", 200), "会话-1"} {
		name := hyperVName(runID)
		if !hyperVNamePattern.MatchString(name) {
			t.Fatalf("RunID %q 派生出的名称不符合脚本守卫: %q", runID, name)
		}
	}
}

// 场景：登记了宿主/业务/默认交换机，或交换机不是 internal，后端必须整体拒绝装载。
func TestHyperVBackendRejectsReservedSwitchPolicy(t *testing.T) {
	names := []string{"Default Switch", "defaultswitch", "host", "nat", "bridge", "ctftutor_default", "ctftutor-net", "artex_default", "gzctf-net", "p3y-box-net", "agentrange-net"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			p := hyperVTestPolicy(t, func(p *Policy) {
				p.Networks = []NetworkPolicy{{Name: name, Mode: "internal"}}
			})
			if _, err := NewHyperVBackend(p, WithHyperVPSRunner(newFakePowerShell())); err == nil {
				t.Fatalf("登记交换机 %q 时后端必须拒绝装载", name)
			}
		})
	}
	t.Run("非 internal 交换机", func(t *testing.T) {
		p := hyperVTestPolicy(t, func(p *Policy) {
			p.Networks = []NetworkPolicy{{Name: "ctftutor-executor-vm-external", Mode: "external"}}
		})
		if _, err := NewHyperVBackend(p, WithHyperVPSRunner(newFakePowerShell())); err == nil {
			t.Fatal("非 internal 交换机必须拒绝装载")
		}
	})
}

// 场景：Spec 里未登记的交换机（含 Default Switch/host）一律拒绝且零脚本调用。
func TestHyperVBackendRejectsUnregisteredSwitchSpec(t *testing.T) {
	for _, name := range []string{"not-registered", "Default Switch", "host"} {
		t.Run(name, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			fake := newFakePowerShell()
			backend := newTestHyperVBackend(t, p, fake)
			spec := hyperVTestSpec(t, p, "run-s")
			spec.Network = name
			if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
				t.Fatalf("应拒绝交换机 %q，实际 %v", name, err)
			}
			if len(fake.allCalls()) != 0 {
				t.Fatalf("被拒绝的请求不得调用脚本: %v", fake.allCalls())
			}
		})
	}
}

// 场景：基础盘摘要与策略不符、路径未登记或摘要仍是占位值时都必须拒绝。
func TestHyperVBackendRejectsUnregisteredDiskDigest(t *testing.T) {
	t.Run("实际摘要不符", func(t *testing.T) {
		p := hyperVTestPolicy(t, nil)
		fake := newFakePowerShell()
		fake.baseDigest = "sha256:" + strings.Repeat("9", 64)
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-h")
		_, err := backend.Prepare(context.Background(), spec)
		if !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("摘要不符必须拒绝，实际 %v", err)
		}
		if len(fake.callsFor(vmScriptNewRun)) != 0 {
			t.Fatal("摘要不符时不得创建 VM")
		}
		if _, statErr := os.Stat(spec.Workspace); !os.IsNotExist(statErr) {
			t.Fatalf("拒绝后不得留下工作区: %v", statErr)
		}
	})
	t.Run("未登记磁盘路径", func(t *testing.T) {
		p := hyperVTestPolicy(t, nil)
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-i")
		spec.DiskPath = filepath.Join(t.TempDir(), "other.vhdx")
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("未登记磁盘必须拒绝，实际 %v", err)
		}
		if len(fake.allCalls()) != 0 {
			t.Fatalf("未登记磁盘不得调用脚本: %v", fake.allCalls())
		}
	})
	t.Run("占位摘要", func(t *testing.T) {
		p := hyperVTestPolicy(t, func(p *Policy) {
			p.Disks[0].Digest = "sha256:" + strings.Repeat("0", 64)
		})
		if _, err := NewHyperVBackend(p, WithHyperVPSRunner(newFakePowerShell())); err == nil {
			t.Fatal("基础盘摘要仍是占位值时后端必须拒绝装载")
		}
	})
	t.Run("策略未登记磁盘", func(t *testing.T) {
		p := hyperVTestPolicy(t, func(p *Policy) { p.Disks = nil })
		if _, err := NewHyperVBackend(p, WithHyperVPSRunner(newFakePowerShell())); err == nil {
			t.Fatal("没有任何基础盘时后端必须拒绝装载")
		}
	})
}

// 场景：两次运行拥有不同 VM、差分盘和工作区，制品命名空间互不可见。
func TestHyperVBackendTwoRunsAreIsolated(t *testing.T) {
	p := hyperVTestPolicy(t, func(p *Policy) { p.Concurrency = 2 })
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)

	specA := hyperVTestSpec(t, p, "run-a")
	specB := hyperVTestSpec(t, p, "run-b")
	refA, err := backend.Prepare(context.Background(), specA)
	if err != nil {
		t.Fatalf("Prepare A 失败: %v", err)
	}
	refB, err := backend.Prepare(context.Background(), specB)
	if err != nil {
		t.Fatalf("Prepare B 失败: %v", err)
	}
	if refA == refB || specA.Workspace == specB.Workspace {
		t.Fatalf("两次运行不能共用 VM 或工作区: %q %q", refA, refB)
	}
	if filepath.Join(specA.Workspace, "disk", "diff.vhdx") == filepath.Join(specB.Workspace, "disk", "diff.vhdx") {
		t.Fatal("两次运行不能共用差分盘")
	}
	if err := os.WriteFile(filepath.Join(specA.Workspace, "artifacts", "a.txt"), []byte("A"), 0o600); err != nil {
		t.Fatal(err)
	}
	refsA, err := backend.Collect(context.Background(), refA)
	if err != nil {
		t.Fatalf("Collect A 失败: %v", err)
	}
	refsB, err := backend.Collect(context.Background(), refB)
	if err != nil {
		t.Fatalf("Collect B 失败: %v", err)
	}
	if len(refsA) != 1 || len(refsB) != 0 {
		t.Fatalf("制品命名空间未隔离: A=%v B=%v", refsA, refsB)
	}
}

// 场景：工作区逃出登记根、同前缀兄弟目录、外部运行标记都必须拒绝且零创建。
func TestHyperVBackendWorkspaceGuards(t *testing.T) {
	p := hyperVTestPolicy(t, nil)

	t.Run("路径穿越", func(t *testing.T) {
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-t")
		spec.Workspace = filepath.Join(p.WorkspaceRoot, "..", "escape")
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("应拒绝逃出登记根的工作区，实际 %v", err)
		}
		if len(fake.allCalls()) != 0 {
			t.Fatalf("拒绝路径时不得调用脚本: %v", fake.allCalls())
		}
	})

	t.Run("同前缀兄弟目录", func(t *testing.T) {
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-p")
		spec.Workspace = p.WorkspaceRoot + "-evil" + string(filepath.Separator) + "ws-run-p"
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("应拒绝同前缀兄弟目录，实际 %v", err)
		}
	})

	t.Run("登记的根本身", func(t *testing.T) {
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-r")
		spec.Workspace = p.WorkspaceRoot
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("工作区不能是登记根本身，实际 %v", err)
		}
	})

	t.Run("外部运行标记", func(t *testing.T) {
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-m")
		if err := os.MkdirAll(spec.Workspace, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.Workspace, "run.json"), []byte(`{"run_id":"other-run"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("工作区已有其他运行标记时必须拒绝，实际 %v", err)
		}
	})
}

// 场景：Start/Stop 前必须核对 Notes，且参数只引用本次 VM。
func TestHyperVBackendStartStopVerifyNotes(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-s")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Start(context.Background(), ref); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	start := fake.callsFor(vmScriptStartRun)
	if len(start) != 1 {
		t.Fatalf("期望一次 start-run-vm 调用，实际 %d", len(start))
	}
	if argAfter(start[0], "-VMName") != ref || argAfter(start[0], "-RunID") != spec.RunID {
		t.Fatalf("start 参数不符: %v", start[0])
	}
	if argAfter(start[0], "-ReadyTimeoutSeconds") == "" {
		t.Fatalf("start 必须显式传 readiness 超时: %v", start[0])
	}
	status, err := backend.Status(context.Background(), ref)
	if err != nil {
		t.Fatalf("Status 失败: %v", err)
	}
	if status != "running" {
		t.Fatalf("状态应为 running，实际 %q", status)
	}

	if err := backend.Stop(context.Background(), ref); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	stop := fake.callsFor(vmScriptStopRun)
	if len(stop) != 1 {
		t.Fatalf("期望一次 stop-run-vm 调用，实际 %d", len(stop))
	}
	if argAfter(stop[0], "-VMName") != ref || argAfter(stop[0], "-GraceSeconds") == "" {
		t.Fatalf("stop 参数不符: %v", stop[0])
	}
	if fake.vmState(ref) != "off" {
		t.Fatalf("停止后状态应为 off，实际 %q", fake.vmState(ref))
	}

	// Notes 被改成其他运行后，Start/Stop 必须拒绝且不再调用脚本。
	fake.setNotes(ref, "other-run")
	fake.resetCalls()
	if err := backend.Start(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("Notes 不符时必须拒绝启动，实际 %v", err)
	}
	if err := backend.Stop(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("Notes 不符时必须拒绝停止，实际 %v", err)
	}
	if len(fake.callsFor(vmScriptStartRun)) != 0 || len(fake.callsFor(vmScriptStopRun)) != 0 {
		t.Fatalf("Notes 不符时不得调用 start/stop: %v", fake.allCalls())
	}
}

// 场景：Notes 不属于本运行时绝不删除，VM 与工作区保持原状。
func TestHyperVBackendDestroyRefusesForeignNotes(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-f")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	fake.setNotes(ref, "other-run")
	fake.resetCalls()

	if _, err := backend.Destroy(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("Notes 不符时必须拒绝删除，实际 %v", err)
	}
	if len(fake.callsFor(vmScriptRemoveRun)) != 0 {
		t.Fatalf("不得调用删除脚本: %v", fake.allCalls())
	}
	if !fake.hasVM(ref) {
		t.Fatal("外部 Notes 的 VM 必须保持原状")
	}
	if _, err := os.Stat(spec.Workspace); err != nil {
		t.Fatalf("删除被拒时工作区不得被清掉: %v", err)
	}
}

// 场景：Destroy 幂等，证据含 VM/差分盘均不存在的可核验字段且不含宿主路径。
func TestHyperVBackendDestroyIdempotent(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-d")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Start(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	first, err := backend.Destroy(context.Background(), ref)
	if err != nil {
		t.Fatalf("Destroy 失败: %v", err)
	}
	for _, want := range []string{"vm=" + ref, "run_id=" + spec.RunID, "vm_state=absent", "diff_disk=disk/diff.vhdx", "diff_disk_state=absent"} {
		if !strings.Contains(first, want) {
			t.Fatalf("证据缺少 %q: %q", want, first)
		}
	}
	if strings.Contains(first, p.WorkspaceRoot) || strings.Contains(first, filepath.ToSlash(p.WorkspaceRoot)) {
		t.Fatalf("证据泄露宿主路径: %q", first)
	}
	if fake.hasVM(ref) {
		t.Fatal("VM 应已删除")
	}
	if _, err := os.Stat(filepath.Join(spec.Workspace, "disk", "diff.vhdx")); !os.IsNotExist(err) {
		t.Fatalf("差分盘应已删除: %v", err)
	}
	if _, err := os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Fatalf("工作区应已删除: %v", err)
	}
	remove := fake.callsFor(vmScriptRemoveRun)
	if len(remove) != 1 {
		t.Fatalf("期望一次删除，实际 %v", remove)
	}
	if argAfter(remove[0], "-DiffVhdPath") != filepath.Join(spec.Workspace, "disk", "diff.vhdx") {
		t.Fatalf("删除参数不符: %v", remove[0])
	}

	fake.resetCalls()
	second, err := backend.Destroy(context.Background(), ref)
	if err != nil {
		t.Fatalf("重复 Destroy 应幂等: %v", err)
	}
	if second != first {
		t.Fatalf("重复 Destroy 证据应稳定\nfirst  %q\nsecond %q", first, second)
	}
	if len(fake.allCalls()) != 0 {
		t.Fatalf("重复 Destroy 不应再调用脚本: %v", fake.allCalls())
	}
}

// 场景：Prepare 失败后的空引用清理必须盘点本执行器拥有的 VM 并如实报残留。
func TestHyperVBackendEmptyRefDestroyChecksResidue(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)

	evidence, err := backend.Destroy(context.Background(), "")
	if err != nil {
		t.Fatalf("无残留时应成功: %v", err)
	}
	if !strings.Contains(evidence, "residue=0") {
		t.Fatalf("证据应声明无残留: %q", evidence)
	}

	fake.addVM("ctftutor-vm-foreign-deadbeef", "other-run")
	if _, err := backend.Destroy(context.Background(), ""); !errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("存在未登记 VM 时必须报清理失败，实际 %v", err)
	}
}

// 场景：Collect 只回传工作区内的相对名与 sha256，不泄露宿主路径。
func TestHyperVBackendCollectReturnsRelativeDigests(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-g")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"notes/a.txt": "alpha", "b.bin": "bravo"}
	for name, content := range files {
		full := filepath.Join(spec.Workspace, "artifacts", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refs, err := backend.Collect(context.Background(), ref)
	if err != nil {
		t.Fatalf("Collect 失败: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("期望 2 个制品，实际 %v", refs)
	}
	if refs[0].Name != "b.bin" || refs[1].Name != "notes/a.txt" {
		t.Fatalf("制品名应为相对路径且排序: %v", refs)
	}
	for _, art := range refs {
		sum := sha256.Sum256([]byte(files[art.Name]))
		if want := "sha256:" + hex.EncodeToString(sum[:]); art.Digest != want {
			t.Fatalf("%s 摘要不符: want %s got %s", art.Name, want, art.Digest)
		}
		if strings.Contains(art.Name, p.WorkspaceRoot) || strings.ContainsAny(art.Name, `\`) || strings.HasPrefix(art.Name, "/") {
			t.Fatalf("制品名泄露宿主路径: %q", art.Name)
		}
	}
}

// 场景：制品名越界、摘要格式错误与超预算都必须拒绝，而不是静默截断。
func TestHyperVBackendCollectRejectsBadInventory(t *testing.T) {
	goodDigest := "sha256=" + strings.Repeat("a", 64)

	t.Run("越界制品名", func(t *testing.T) {
		p := hyperVTestPolicy(t, nil)
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-c1")
		ref, err := backend.Prepare(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
			if args[0] == vmScriptCollect {
				return "artifact=../escape " + goodDigest + " bytes=1\n", "", nil, true
			}
			return "", "", nil, false
		}
		if _, err := backend.Collect(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("越界制品名必须拒绝，实际 %v", err)
		}
	})

	t.Run("摘要格式错误", func(t *testing.T) {
		p := hyperVTestPolicy(t, nil)
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-c2")
		ref, err := backend.Prepare(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
			if args[0] == vmScriptCollect {
				return "artifact=a.txt sha256=notadigest bytes=1\n", "", nil, true
			}
			return "", "", nil, false
		}
		if _, err := backend.Collect(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("摘要格式错误必须拒绝，实际 %v", err)
		}
	})

	t.Run("超预算", func(t *testing.T) {
		p := hyperVTestPolicy(t, func(p *Policy) { p.Limits.ArtifactBytes = 16 })
		fake := newFakePowerShell()
		backend := newTestHyperVBackend(t, p, fake)
		spec := hyperVTestSpec(t, p, "run-c3")
		spec.Resources.ArtifactBytes = 16
		ref, err := backend.Prepare(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.Workspace, "artifacts", "big.bin"), []byte(strings.Repeat("x", 32)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Collect(context.Background(), ref); err == nil {
			t.Fatal("超预算必须报错")
		}
	})
}

// 场景：脚本失败与超时都能定位到脚本名与原因。
func TestHyperVVolumeFreeTargetDirectory(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows query contract")
	}
	// Run the production query with only its native API replaced. A root-based
	// query cannot return the target-volume sentinel, even on a single-volume host.
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "mounted ' ; $directory")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, "not-created", "run")
			prefix := `Add-Type 'public static class VMVolumeSpace { public static bool GetDiskFreeSpaceEx(string p, out ulong available, out ulong total, out ulong free) { available=12345; total=99999; free=54321; return p == System.Environment.GetEnvironmentVariable("CTF_VM_EXPECT_DIRECTORY") && System.Environment.GetEnvironmentVariable("CTF_VM_QUERY_FAIL") != "1"; } }'; `
			cmd := exec.Command(vmPowerShellBinary, "-NoProfile", "-NonInteractive", "-Command", prefix+vmVolumeFreeQuery)
			flag := "0"
			if fail {
				flag = "1"
			}
			cmd.Env = append(os.Environ(), "CTF_VM_SPACE_TARGET="+target, "CTF_VM_EXPECT_DIRECTORY="+dir+string(filepath.Separator), "CTF_VM_QUERY_FAIL="+flag)
			out, err := cmd.CombinedOutput()
			if fail {
				if err == nil {
					t.Fatal("native query failure accepted")
				}
				return
			}
			if err != nil || strings.TrimSpace(string(out)) != "12345" {
				t.Fatalf("queried drive root instead of nearest target directory: %s %v", out, err)
			}
		})
	}
}

func TestHyperVVolumeFreeHostQuery(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows read-only volume query")
	}
	free, err := queryVMVolumeFree(context.Background(), t.TempDir())
	if err != nil || free <= 0 {
		t.Fatalf("actual volume query failed: %v", err)
	}
	t.Logf("actual_available_bytes=%d", free)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := queryVMVolumeFree(ctx, t.TempDir()); err == nil {
		t.Fatal("canceled query accepted")
	}
}

func TestHyperVBackendActualVolumeHeadroom(t *testing.T) {
	for _, mode := range []string{"workspace-low", "base-low", "query-failed", "enough"} {
		t.Run(mode, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			fake := newFakePowerShell()
			b := newTestHyperVBackend(t, p, fake)
			spec := hyperVTestSpec(t, p, "space-1")
			var paths []string
			b.freeBytes = func(_ context.Context, path string) (int64, error) {
				paths = append(paths, path)
				if path != filepath.Join(spec.Workspace, vmDiskSubdir) && path != filepath.Dir(spec.DiskPath) {
					t.Error("query did not target actual disk directory", path)
				}
				if mode == "query-failed" {
					return 0, errors.New("unavailable")
				}
				if mode == "workspace-low" && path == filepath.Join(spec.Workspace, vmDiskSubdir) || mode == "base-low" && path == filepath.Dir(spec.DiskPath) {
					return 1, nil
				}
				return spec.Resources.DiskBytes + spec.Resources.ArtifactBytes, nil
			}
			_, err := b.Prepare(context.Background(), spec)
			if mode == "enough" {
				if err != nil || len(paths) != 2 {
					t.Fatalf("missing actual volume checks: %v paths=%v", err, paths)
				}
			} else if err == nil || len(fake.callsFor(vmScriptNewRun)) != 0 {
				t.Fatalf("unsafe creation without headroom: %v", err)
			}
		})
	}
}

func TestHyperVBackendCommandFailureLocatable(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-e")
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptNewRun {
			return "", "Access denied: Hyper-V management permission missing", errors.New("exit status 1"), true
		}
		return "", "", nil, false
	}
	ref, err := backend.Prepare(context.Background(), spec)
	if err == nil {
		t.Fatal("创建失败必须报错")
	}
	if !errors.Is(err, ErrBackendFailed) {
		t.Fatalf("错误应包装 ErrBackendFailed，实际 %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, vmScriptNewRun) || !strings.Contains(msg, "Access denied") {
		t.Fatalf("错误应可定位到脚本与原因，实际 %q", msg)
	}
	if ref != hyperVName(spec.RunID) {
		t.Fatal("partial create lost cleanup reference")
	}
	if _, statErr := os.Stat(filepath.Join(spec.Workspace, vmRunMarker)); statErr != nil {
		t.Fatalf("creation failure erased ownership: %v", statErr)
	}
	if _, err := backend.Destroy(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(spec.Workspace); !os.IsNotExist(statErr) {
		t.Fatalf("Destroy left workspace: %v", statErr)
	}
}

// 场景：脚本超时必须是可定位错误，且不留下工作区。
func TestHyperVBackendCommandTimeout(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "run-t2")
	fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptVhdDigest {
			<-ctx.Done()
			return "", "", ctx.Err(), true
		}
		return "", "", nil, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := backend.Prepare(ctx, spec)
	if err == nil {
		t.Fatal("超时必须报错")
	}
	if !errors.Is(err, ErrBackendFailed) || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("超时错误应可定位，实际 %v", err)
	}
	if _, statErr := os.Stat(spec.Workspace); !os.IsNotExist(statErr) {
		t.Fatalf("超时后不得留下工作区: %v", statErr)
	}
}

// 场景：并发上限来自策略；达到上限后新运行 blocked，销毁后可继续。
func TestHyperVBackendConcurrencyLimit(t *testing.T) {
	p := hyperVTestPolicy(t, func(p *Policy) { p.Concurrency = 1 })
	fake := newFakePowerShell()
	backend := newTestHyperVBackend(t, p, fake)

	specA := hyperVTestSpec(t, p, "run-a")
	refA, err := backend.Prepare(context.Background(), specA)
	if err != nil {
		t.Fatalf("Prepare A 失败: %v", err)
	}
	specB := hyperVTestSpec(t, p, "run-b")
	if _, err := backend.Prepare(context.Background(), specB); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("超过并发上限必须拒绝，实际 %v", err)
	}
	if len(fake.callsFor(vmScriptNewRun)) != 1 {
		t.Fatalf("被拒绝的运行不得创建 VM: %v", fake.allCalls())
	}
	if _, err := backend.Destroy(context.Background(), refA); err != nil {
		t.Fatalf("Destroy A 失败: %v", err)
	}
	if _, err := backend.Prepare(context.Background(), specB); err != nil {
		t.Fatalf("销毁后应能创建下一个运行: %v", err)
	}
}

// 场景：dry-run 只打印脚本与结构化参数，不调用真实 runner，也不创建文件。
func TestHyperVBackendDryRunPrintsPlan(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	var plan bytes.Buffer
	backend := newTestHyperVBackend(t, p, fake, WithHyperVDryRun(&plan))
	spec := hyperVTestSpec(t, p, "run-dry")

	ref, err := backend.Prepare(context.Background(), spec)
	if !errors.Is(err, ErrBackendDryRun) {
		t.Fatalf("dry-run 必须返回 ErrBackendDryRun，实际 %v", err)
	}
	if !errors.Is(err, ErrBackendUnavailable) {
		t.Fatalf("dry-run 必须同时可判为不可用，避免管理器误落 cleanup_failed: %v", err)
	}
	if len(fake.allCalls()) != 0 {
		t.Fatalf("dry-run 不得调用真实 runner: %v", fake.allCalls())
	}
	text := plan.String()
	for _, want := range []string{vmScriptVhdDigest, vmScriptGetRun, vmScriptNewRun,
		"-VMName=" + ref, "-DiffVhdPath=" + filepath.Join(spec.Workspace, "disk", "diff.vhdx"), "-SwitchName=" + spec.Network} {
		if !strings.Contains(text, want) {
			t.Fatalf("dry-run 输出缺少 %q:\n%s", want, text)
		}
	}
	if _, statErr := os.Stat(spec.Workspace); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run 不得创建工作区: %v", statErr)
	}

	plan.Reset()
	if err := backend.Start(context.Background(), ref); !errors.Is(err, ErrBackendDryRun) {
		t.Fatalf("dry-run Start 必须返回 ErrBackendDryRun，实际 %v", err)
	}
	if !strings.Contains(plan.String(), vmScriptStartRun) {
		t.Fatalf("dry-run Start 输出缺少脚本名:\n%s", plan.String())
	}
	plan.Reset()
	if _, err := backend.Destroy(context.Background(), ref); !errors.Is(err, ErrBackendDryRun) {
		t.Fatalf("dry-run Destroy 不得伪造清理证据，实际 %v", err)
	}
	if !strings.Contains(plan.String(), vmScriptRemoveRun) {
		t.Fatalf("dry-run Destroy 输出缺少脚本名:\n%s", plan.String())
	}
	if len(fake.allCalls()) != 0 {
		t.Fatalf("dry-run 全程不得调用真实 runner: %v", fake.allCalls())
	}
}

// spyBackend 只统计 Prepare 次数；用于证明 VM 后端不可用时不回退到容器。
type spyBackend struct {
	mu       sync.Mutex
	prepares int
}

func (s *spyBackend) Prepare(context.Context, Spec) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepares++
	return "spy", nil
}

func (s *spyBackend) Start(context.Context, string) error { return nil }
func (s *spyBackend) Stop(context.Context, string) error  { return nil }
func (s *spyBackend) Collect(context.Context, string) ([]ArtifactRef, error) {
	return nil, nil
}
func (s *spyBackend) Destroy(context.Context, string) (string, error) { return "spy", nil }
func (s *spyBackend) Status(context.Context, string) (string, error)  { return "spy", nil }

func (s *spyBackend) prepareCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prepares
}

// 场景：VM 后端不可用时管理器只报 blocked，绝不自动改用容器或宿主执行。
func TestHyperVBackendUnavailableBlocksWithoutFallback(t *testing.T) {
	p := hyperVTestPolicy(t, func(p *Policy) { p.Backends = []string{BackendContainer, BackendLinuxVM} })
	fake := newFakePowerShell()
	var plan bytes.Buffer
	hyperV := newTestHyperVBackend(t, p, fake, WithHyperVDryRun(&plan))
	container := &spyBackend{}
	manager, err := NewManager(p, map[string]Backend{
		BackendContainer: container,
		BackendLinuxVM:   hyperV,
	})
	if err != nil {
		t.Fatalf("NewManager 失败: %v", err)
	}
	spec := hyperVTestSpec(t, p, "run-nf")
	view, err := manager.Prepare(context.Background(), Request{
		RunID:     spec.RunID,
		Backend:   BackendLinuxVM,
		Image:     "worker",
		Disk:      "linux-worker-base",
		Network:   spec.Network,
		Workspace: "ws-" + spec.RunID,
		Resources: spec.Resources,
	})
	if err == nil {
		t.Fatal("不可用的 VM 后端必须报错")
	}
	if !errors.Is(err, ErrBackendUnavailable) {
		t.Fatalf("错误应可判为不可用，实际 %v", err)
	}
	if view.State != StateBlocked {
		t.Fatalf("状态应为 blocked，实际 %s", view.State)
	}
	if container.prepareCount() != 0 {
		t.Fatalf("不得回退到容器后端，实际调用 %d 次", container.prepareCount())
	}
	if len(fake.allCalls()) != 0 {
		t.Fatalf("拒绝后不得创建 VM: %v", fake.allCalls())
	}
}

// 真实 VM 生命周期只能显式开启；默认离线跑假 runner。无权限/无基础镜像时必须
// 明确 SKIP 并说明原因，不得假绿。
func TestHyperVBackendLiveSmoke(t *testing.T) {
	if os.Getenv("CTF_EXECUTOR_HYPERV_SMOKE") != "1" {
		t.Skip("未设置 CTF_EXECUTOR_HYPERV_SMOKE=1，跳过真实 Hyper-V smoke")
	}
	policyPath := strings.TrimSpace(os.Getenv("CTF_EXECUTOR_HYPERV_POLICY"))
	if policyPath == "" {
		policyPath = filepath.Join("..", "deploy", "executor", "vm", "policy.yml")
	}
	p, err := LoadPolicy(policyPath)
	if err != nil {
		t.Skipf("smoke 策略不可用，保持 blocked: %v", err)
	}
	backend, err := NewHyperVBackend(p)
	if err != nil {
		t.Skipf("VM 后端无法装载（基础镜像/摘要/网络未就绪），保持 blocked: %v", err)
	}
	runID := fmt.Sprintf("smoke-%d", time.Now().UnixNano())
	ws, err := p.resolveWorkspace(runID)
	if err != nil {
		t.Fatalf("解析 smoke 工作区失败: %v", err)
	}
	spec := Spec{
		RunID:       runID,
		Backend:     BackendLinuxVM,
		ImageDigest: p.Images[0].Digest,
		DiskPath:    p.Disks[0].Path,
		DiskDigest:  p.Disks[0].Digest,
		SecureBoot:  p.Disks[0].SecureBoot,
		Network:     p.Networks[0].Name,
		Workspace:   ws,
		Resources:   p.Limits,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	ref, err := backend.Prepare(ctx, spec)
	if err != nil {
		lower := strings.ToLower(err.Error())
		for _, hint := range []string{"access denied", "permission", "unauthorized", "not implemented", "无法", "管理员"} {
			if strings.Contains(lower, hint) {
				t.Skipf("宿主缺少 Hyper-V 权限或基础镜像，保持 blocked: %v", err)
			}
		}
		t.Fatalf("真实 Prepare 失败: %v", err)
	}
	defer func() {
		if _, err := backend.Destroy(context.Background(), ref); err != nil {
			t.Logf("清理失败: %v", err)
		}
	}()
	if err := backend.Start(ctx, ref); err != nil {
		t.Fatalf("真实 Start 失败: %v", err)
	}
	status, err := backend.Status(ctx, ref)
	if err != nil {
		t.Fatalf("真实 Status 失败: %v", err)
	}
	if status != "running" {
		t.Fatalf("状态应为 running，实际 %q", status)
	}
	if err := os.WriteFile(filepath.Join(spec.Workspace, "artifacts", "smoke.txt"), []byte("smoke"), 0o600); err != nil {
		t.Fatal(err)
	}
	refs, err := backend.Collect(ctx, ref)
	if err != nil {
		t.Fatalf("真实 Collect 失败: %v", err)
	}
	if len(refs) != 1 || strings.TrimSpace(refs[0].Digest) == "" {
		t.Fatalf("真实 Collect 结果不符: %v", refs)
	}
	if err := backend.Stop(ctx, ref); err != nil {
		t.Fatalf("真实 Stop 失败: %v", err)
	}
	evidence, err := backend.Destroy(ctx, ref)
	if err != nil {
		t.Fatalf("真实 Destroy 失败: %v", err)
	}
	t.Logf("smoke vm=%s evidence=%s", ref, evidence)
}
