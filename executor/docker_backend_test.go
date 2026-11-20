package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeContainer 是假 docker CLI 里的容器记录；它只认识后端真正会用的那几个子命令。
type fakeContainer struct {
	id     string
	labels map[string]string
	status string
}

// fakeDocker 记录每次调用的 argv，并按最小语义模拟 create/inspect/start/stop/rm/ps。
// 任何未预置的命令都直接失败，防止实现悄悄扩宽 docker 调用面。
type fakeDocker struct {
	mu         sync.Mutex
	calls      [][]string
	containers map[string]*fakeContainer
	networks   map[string]bool
	seq        int
	hook       func(ctx context.Context, args []string) (out, errOut string, err error, handled bool)
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		containers: map[string]*fakeContainer{},
		networks:   map[string]bool{},
	}
}

func (f *fakeDocker) addNetwork(name string, internal bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks[name] = internal
}

func (f *fakeDocker) addContainer(name string, labels map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.containers[name] = &fakeContainer{id: fmt.Sprintf("fake-%d", f.seq), labels: labels, status: "created"}
}

func (f *fakeDocker) removeContainer(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, name)
}

func (f *fakeDocker) hasContainer(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.containers[name]
	return ok
}

func (f *fakeDocker) allCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeDocker) Run(ctx context.Context, args []string) (string, string, error) {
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
	fail := func(msg string) (string, string, error) {
		return "", "Error response from daemon: " + msg, errors.New("exit status 1")
	}
	switch {
	case len(args) >= 2 && args[0] == "network" && args[1] == "inspect":
		name := args[len(args)-1]
		internal, ok := f.networks[name]
		if !ok {
			return fail("network " + name + " not found")
		}
		return strconv.FormatBool(internal), "", nil
	case len(args) >= 4 && args[0] == "inspect":
		format, name := args[2], args[3]
		c, ok := f.containers[name]
		if !ok {
			return "", "Error: No such object: " + name, errors.New("exit status 1")
		}
		switch {
		case strings.Contains(format, "Labels"):
			data, err := json.Marshal(c.labels)
			if err != nil {
				return fail(err.Error())
			}
			return string(data), "", nil
		case strings.Contains(format, "Status"):
			return c.status, "", nil
		case format == "{{.Id}}":
			return c.id, "", nil
		}
		return fail("unsupported inspect format " + format)
	case args[0] == "create":
		name := argAfter(args, "--name")
		if name == "" {
			return fail("missing --name")
		}
		if _, exists := f.containers[name]; exists {
			return fail("Conflict. The container name \"" + name + "\" is already in use")
		}
		labels := map[string]string{}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--label" {
				kv := strings.SplitN(args[i+1], "=", 2)
				if len(kv) == 2 {
					labels[kv[0]] = kv[1]
				}
			}
		}
		f.seq++
		id := fmt.Sprintf("fake-%d", f.seq)
		f.containers[name] = &fakeContainer{id: id, labels: labels, status: "created"}
		return id, "", nil
	case args[0] == "start":
		name := args[len(args)-1]
		c, ok := f.containers[name]
		if !ok {
			return fail("No such container: " + name)
		}
		c.status = "running"
		return name, "", nil
	case args[0] == "stop":
		name := args[len(args)-1]
		c, ok := f.containers[name]
		if !ok {
			return fail("No such container: " + name)
		}
		c.status = "exited"
		return name, "", nil
	case args[0] == "rm":
		name := args[len(args)-1]
		if _, ok := f.containers[name]; !ok {
			return fail("No such container: " + name)
		}
		delete(f.containers, name)
		return name, "", nil
	case args[0] == "ps":
		filters := map[string]string{}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--filter" && strings.HasPrefix(args[i+1], "label=") {
				kv := strings.SplitN(strings.TrimPrefix(args[i+1], "label="), "=", 2)
				if len(kv) == 2 {
					filters[kv[0]] = kv[1]
				}
			}
		}
		var ids []string
		for _, c := range f.containers {
			match := true
			for k, v := range filters {
				if c.labels[k] != v {
					match = false
					break
				}
			}
			if match {
				ids = append(ids, c.id)
			}
		}
		return strings.Join(ids, "\n"), "", nil
	}
	return "", "", fmt.Errorf("未预置的 docker 调用: %v", args)
}

func argAfter(args []string, flag string) string {
	value := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			value = args[i+1]
		}
	}
	return value
}

func flagValues(args []string, flag string) []string {
	var values []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			values = append(values, args[i+1])
		}
	}
	return values
}

func hasArgValue(args []string, flag, want string) bool {
	for _, v := range flagValues(args, flag) {
		if v == want {
			return true
		}
	}
	return false
}

func callsWhere(calls [][]string, match func([]string) bool) [][]string {
	var out [][]string
	for _, call := range calls {
		if match(call) {
			out = append(out, call)
		}
	}
	return out
}

func oneCall(t *testing.T, f *fakeDocker, match func([]string) bool) []string {
	t.Helper()
	calls := callsWhere(f.allCalls(), match)
	if len(calls) != 1 {
		t.Fatalf("期望 1 次调用，实际 %d 次: %v", len(calls), f.allCalls())
	}
	return calls[0]
}

func dockerTestPolicy(t *testing.T, mutate func(*Policy)) *Policy {
	t.Helper()
	root := t.TempDir()
	p := &Policy{
		Version:       "test.1",
		Backends:      []string{BackendContainer},
		WorkspaceRoot: filepath.Join(root, "workspaces"),
		Concurrency:   1,
		Limits: Resources{
			VCPUs:         2,
			MemoryBytes:   512 << 20,
			DiskBytes:     1 << 30,
			ArtifactBytes: 64 << 20,
		},
		Images:   []ImagePolicy{{ID: "worker", Digest: testImageDigest}},
		Networks: []NetworkPolicy{{Name: "run-internal", Mode: "internal"}},
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func dockerTestSpec(t *testing.T, p *Policy, runID string) Spec {
	t.Helper()
	ws, err := p.resolveWorkspace("ws-" + runID)
	if err != nil {
		t.Fatalf("构造工作区失败: %v", err)
	}
	return Spec{
		RunID:       runID,
		Backend:     BackendContainer,
		ImageDigest: p.Images[0].Digest,
		Network:     p.Networks[0].Name,
		Workspace:   ws,
		Resources: Resources{
			VCPUs:         1,
			MemoryBytes:   256 << 20,
			DiskBytes:     1 << 30,
			ArtifactBytes: 16 << 20,
		},
	}
}

func newTestDockerBackend(t *testing.T, p *Policy, fake *fakeDocker) *DockerBackend {
	t.Helper()
	if len(p.Networks) > 0 {
		internal := p.Networks[0].Mode == "internal"
		fake.addNetwork(p.Networks[0].Name, internal)
	}
	backend, err := NewDockerBackend(p, WithDockerRunner(fake), WithDockerClock(func() time.Time {
		return time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	}))
	if err != nil {
		t.Fatalf("NewDockerBackend 失败: %v", err)
	}
	return backend
}

// 场景：创建参数必须包含全部硬化项，只挂本次工作区，且不带 socket/特权/卷。
func TestDockerBackendPrepareCreatesHardenedContainer(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-a")

	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	if !strings.HasPrefix(ref, "ctftutor-exec-") {
		t.Fatalf("容器引用应以项目前缀开头，实际 %q", ref)
	}
	if !fake.hasContainer(ref) {
		t.Fatalf("容器 %q 未创建", ref)
	}

	create := oneCall(t, fake, func(args []string) bool { return len(args) > 0 && args[0] == "create" })
	if !hasArgValue(create, "--cap-drop", "ALL") {
		t.Fatalf("缺少 --cap-drop ALL: %v", create)
	}
	if !hasArgValue(create, "--security-opt", "no-new-privileges=true") {
		t.Fatalf("缺少 no-new-privileges: %v", create)
	}
	if v := argAfter(create, "--pids-limit"); v == "" {
		t.Fatalf("缺少 --pids-limit: %v", create)
	}
	if v := argAfter(create, "--memory"); v != strconv.FormatInt(spec.Resources.MemoryBytes, 10)+"b" {
		t.Fatalf("--memory 应为请求字节数，实际 %q", v)
	}
	if v := argAfter(create, "--cpus"); v != strconv.Itoa(spec.Resources.VCPUs) {
		t.Fatalf("--cpus 应为请求核数，实际 %q", v)
	}
	if !hasArgValue(create, "--read-only", "") && !hasFlag(create, "--read-only") {
		t.Fatalf("缺少 --read-only: %v", create)
	}
	if got := len(flagValues(create, "--tmpfs")); got != 2 {
		t.Fatalf("应有两个 tmpfs，实际 %d: %v", got, flagValues(create, "--tmpfs"))
	}
	if !hasArgValue(create, "--user", "10001:10001") {
		t.Fatalf("缺少非 root 用户: %v", create)
	}
	if !hasArgValue(create, "--network", spec.Network) {
		t.Fatalf("网络应为登记名 %q: %v", spec.Network, create)
	}
	if !hasArgValue(create, "--label", dockerLabelExecutor+"=1") {
		t.Fatalf("缺少执行器标签: %v", create)
	}
	if !hasArgValue(create, "--label", dockerLabelRunID+"="+spec.RunID) {
		t.Fatalf("缺少运行标签: %v", create)
	}
	mounts := flagValues(create, "--mount")
	if len(mounts) != 1 {
		t.Fatalf("只允许一个工作区挂载，实际 %d: %v", len(mounts), mounts)
	}
	wantMount := "type=bind,source=" + filepath.ToSlash(spec.Workspace) + ",target=" + containerWorkDir
	if mounts[0] != wantMount {
		t.Fatalf("挂载参数不符\nwant %q\ngot  %q", wantMount, mounts[0])
	}
	if create[len(create)-1] != spec.ImageDigest {
		t.Fatalf("镜像必须是登记摘要，实际 %q", create[len(create)-1])
	}
	for _, call := range fake.allCalls() {
		for _, arg := range call {
			if arg == "--privileged" || strings.Contains(arg, "docker.sock") || arg == "--volume" {
				t.Fatalf("出现禁止参数 %q: %v", arg, call)
			}
		}
		switch call[0] {
		case "create", "inspect", "network", "start", "stop", "rm", "ps":
		default:
			t.Fatalf("出现未登记 docker 子命令: %v", call)
		}
	}

	for _, dir := range []string{"work", "artifacts"} {
		if _, err := os.Stat(filepath.Join(spec.Workspace, dir)); err != nil {
			t.Fatalf("工作区缺少 %s 目录: %v", dir, err)
		}
	}
	if _, err := os.Stat(filepath.Join(spec.Workspace, "run.json")); err != nil {
		t.Fatalf("工作区缺少运行标记: %v", err)
	}
}

func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

// 场景：两次运行拥有不同容器、工作区与制品命名空间。
func TestDockerBackendTwoRunsAreIsolated(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)

	specA := dockerTestSpec(t, p, "run-a")
	specB := dockerTestSpec(t, p, "run-b")
	refA, err := backend.Prepare(context.Background(), specA)
	if err != nil {
		t.Fatalf("Prepare A 失败: %v", err)
	}
	refB, err := backend.Prepare(context.Background(), specB)
	if err != nil {
		t.Fatalf("Prepare B 失败: %v", err)
	}
	if refA == refB {
		t.Fatalf("两次运行不能再共用容器: %q", refA)
	}
	if specA.Workspace == specB.Workspace {
		t.Fatalf("两次运行不能再共用工作区: %q", specA.Workspace)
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

// 场景：未登记网络、镜像、后端一律拒绝且零创建。
func TestDockerBackendRejectsUnregisteredInputs(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	cases := []struct {
		name   string
		mutate func(*Spec)
	}{
		{"未登记网络", func(s *Spec) { s.Network = "not-registered" }},
		{"未登记镜像", func(s *Spec) {
			s.ImageDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		}},
		{"错误后端", func(s *Spec) { s.Backend = BackendLinuxVM }},
		{"非摘要镜像", func(s *Spec) { s.ImageDigest = "worker:latest" }},
		{"超限资源", func(s *Spec) { s.Resources.MemoryBytes = 8 << 30 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeDocker()
			backend := newTestDockerBackend(t, p, fake)
			spec := dockerTestSpec(t, p, "run-x")
			tc.mutate(&spec)
			if _, err := backend.Prepare(context.Background(), spec); err == nil {
				t.Fatal("应拒绝未登记输入")
			}
			if calls := callsWhere(fake.allCalls(), func(args []string) bool { return args[0] == "create" }); len(calls) != 0 {
				t.Fatalf("被拒绝的请求不得创建容器: %v", calls)
			}
		})
	}
}

// 场景：策略里登记了业务/宿主网络时后端必须整体拒绝装载。
func TestDockerBackendRejectsReservedNetworkPolicy(t *testing.T) {
	for _, name := range []string{"host", "ctftutor_default", "ctftutor-net", "artex_default", "gzctf-net", "p3y-box-net", "agentrange-net"} {
		t.Run(name, func(t *testing.T) {
			p := dockerTestPolicy(t, func(p *Policy) {
				p.Networks = []NetworkPolicy{{Name: name, Mode: "internal"}}
			})
			if _, err := NewDockerBackend(p); err == nil {
				t.Fatalf("登记 %q 时后端必须拒绝装载", name)
			}
		})
	}
}

// 场景：工作区路径穿越与外部标记都必须拒绝。
func TestDockerBackendWorkspaceGuards(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)

	t.Run("路径穿越", func(t *testing.T) {
		spec := dockerTestSpec(t, p, "run-t")
		spec.Workspace = filepath.Join(p.WorkspaceRoot, "..", "escape")
		if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("应拒绝逃出登记根的工作区，实际 %v", err)
		}
	})

	t.Run("外部标记", func(t *testing.T) {
		spec := dockerTestSpec(t, p, "run-m")
		if err := os.MkdirAll(spec.Workspace, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.Workspace, "run.json"), []byte(`{"run_id":"other-run"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Prepare(context.Background(), spec); err == nil {
			t.Fatal("工作区已有其他运行标记时必须拒绝")
		}
	})
}

// 场景：同名容器被非本项目容器占用时绝不覆盖或删除。
func TestDockerBackendContainerNameConflictRefused(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-c")
	name := containerName(spec.RunID)
	fake.addContainer(name, map[string]string{dockerLabelExecutor: "1", dockerLabelRunID: "other-run"})

	if _, err := backend.Prepare(context.Background(), spec); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("应拒绝复用外部容器，实际 %v", err)
	}
	if calls := callsWhere(fake.allCalls(), func(args []string) bool { return args[0] == "rm" }); len(calls) != 0 {
		t.Fatalf("不得删除外部容器: %v", calls)
	}
	if !fake.hasContainer(name) {
		t.Fatal("外部容器必须保持原状")
	}
}

// 场景：Start/Stop 前必须按标签核验，操作参数只含本次容器名。
func TestDockerBackendStartStopVerifyLabels(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-s")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Start(context.Background(), ref); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	start := oneCall(t, fake, func(args []string) bool { return args[0] == "start" })
	if start[len(start)-1] != ref {
		t.Fatalf("start 只允许引用本次容器: %v", start)
	}
	if err := backend.Stop(context.Background(), ref); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	stop := oneCall(t, fake, func(args []string) bool { return args[0] == "stop" })
	if stop[len(stop)-1] != ref || argAfter(stop, "--time") != "10" {
		t.Fatalf("stop 参数不符: %v", stop)
	}

	// 标签被换成其他运行后，Start 必须拒绝且不调用 docker start。
	fake.mu.Lock()
	fake.containers[ref].labels[dockerLabelRunID] = "other-run"
	fake.mu.Unlock()
	fake.mu.Lock()
	fake.calls = nil
	fake.mu.Unlock()
	if err := backend.Start(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("标签不符时必须拒绝启动，实际 %v", err)
	}
	if calls := callsWhere(fake.allCalls(), func(args []string) bool { return args[0] == "start" }); len(calls) != 0 {
		t.Fatalf("标签不符时不得启动容器: %v", calls)
	}
}

// 场景：Destroy 幂等，证据稳定且不含宿主路径。
func TestDockerBackendDestroyIdempotent(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-d")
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
	if strings.TrimSpace(first) == "" {
		t.Fatal("清理证据不得为空")
	}
	if fake.hasContainer(ref) {
		t.Fatal("容器应已删除")
	}
	if _, err := os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Fatalf("工作区应已删除: %v", err)
	}
	if strings.Contains(first, p.WorkspaceRoot) || strings.Contains(first, filepath.ToSlash(p.WorkspaceRoot)) {
		t.Fatalf("证据泄露宿主路径: %q", first)
	}
	rmCalls := callsWhere(fake.allCalls(), func(args []string) bool { return args[0] == "rm" })
	if len(rmCalls) != 1 {
		t.Fatalf("期望一次删除，实际 %v", rmCalls)
	}
	if !hasFlag(rmCalls[0], "--force") || rmCalls[0][len(rmCalls[0])-1] != ref {
		t.Fatalf("删除参数不符: %v", rmCalls[0])
	}

	fake.mu.Lock()
	fake.calls = nil
	fake.mu.Unlock()
	second, err := backend.Destroy(context.Background(), ref)
	if err != nil {
		t.Fatalf("重复 Destroy 应幂等: %v", err)
	}
	if second != first {
		t.Fatalf("重复 Destroy 证据应稳定\nfirst  %q\nsecond %q", first, second)
	}
	if len(fake.allCalls()) != 0 {
		t.Fatalf("重复 Destroy 不应再调用 docker: %v", fake.allCalls())
	}
}

// 场景：标签不属于本运行时绝不删除。
func TestDockerBackendDestroyRefusesForeignLabels(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-f")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.containers[ref].labels[dockerLabelRunID] = "other-run"
	fake.mu.Unlock()

	if _, err := backend.Destroy(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("标签不符时必须拒绝删除，实际 %v", err)
	}
	if calls := callsWhere(fake.allCalls(), func(args []string) bool { return args[0] == "rm" }); len(calls) != 0 {
		t.Fatalf("不得删除非本运行容器: %v", calls)
	}
	if !fake.hasContainer(ref) {
		t.Fatal("外部标签容器必须保持原状")
	}
	if _, err := os.Stat(spec.Workspace); err != nil {
		t.Fatalf("删除失败时工作区不得被清掉: %v", err)
	}
}

// 场景：Prepare 失败后的空引用清理必须发现残留并如实报错。
func TestDockerBackendEmptyRefDestroyChecksResidue(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)

	evidence, err := backend.Destroy(context.Background(), "")
	if err != nil {
		t.Fatalf("无残留时应成功: %v", err)
	}
	if !strings.Contains(evidence, "residue=0") {
		t.Fatalf("证据应声明无残留: %q", evidence)
	}

	fake.addContainer("ctftutor-exec-foreign-deadbeef", map[string]string{
		dockerLabelExecutor: "1",
		dockerLabelBackend:  dockerBackendDocker,
	})
	if _, err := backend.Destroy(context.Background(), ""); !errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("存在未登记容器时必须报清理失败，实际 %v", err)
	}
}

// 场景：Collect 只回传名字与摘要，不泄露宿主路径。
func TestDockerBackendCollectReturnsDigestsOnly(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-g")
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"notes/a.txt": "alpha",
		"b.bin":       "bravo",
	}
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
		t.Fatalf("制品名应为工作区内相对路径且排序: %v", refs)
	}
	for _, art := range refs {
		sum := sha256.Sum256([]byte(files[art.Name]))
		want := "sha256:" + hex.EncodeToString(sum[:])
		if art.Digest != want {
			t.Fatalf("%s 摘要不符: want %s got %s", art.Name, want, art.Digest)
		}
		if strings.Contains(art.Name, p.WorkspaceRoot) || strings.ContainsAny(art.Name, `\`) || strings.HasPrefix(art.Name, "/") {
			t.Fatalf("制品名泄露宿主路径: %q", art.Name)
		}
	}
}

// 场景：制品超过预算时拒绝，而不是静默截断。
func TestDockerBackendCollectArtifactLimit(t *testing.T) {
	p := dockerTestPolicy(t, func(p *Policy) { p.Limits.ArtifactBytes = 16 })
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-l")
	spec.Resources.ArtifactBytes = 16
	ref, err := backend.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spec.Workspace, "artifacts", "big.bin"), []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Collect(context.Background(), ref); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("超预算制品必须拒绝，实际 %v", err)
	}
}

// 场景：docker 失败可定位到具体步骤，且失败后不留下工作区。
func TestDockerBackendCommandFailureLocatable(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-e")
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == "create" {
			return "", "permission denied while trying to connect to the Docker daemon", errors.New("exit status 1"), true
		}
		return "", "", nil, false
	}
	_, err := backend.Prepare(context.Background(), spec)
	if err == nil {
		t.Fatal("创建失败必须报错")
	}
	if !errors.Is(err, ErrBackendFailed) {
		t.Fatalf("错误应包装 ErrBackendFailed，实际 %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "create") || !strings.Contains(msg, "permission denied") {
		t.Fatalf("错误应可定位到步骤与原因，实际 %q", msg)
	}
	if _, statErr := os.Stat(spec.Workspace); !os.IsNotExist(statErr) {
		t.Fatalf("创建失败后不得留下工作区: %v", statErr)
	}
}

// 场景：docker 调用超时必须是可定位错误，且不产生半成品。
func TestDockerBackendCommandTimeout(t *testing.T) {
	p := dockerTestPolicy(t, nil)
	fake := newFakeDocker()
	backend := newTestDockerBackend(t, p, fake)
	spec := dockerTestSpec(t, p, "run-t2")
	fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
		if args[0] == "create" {
			<-ctx.Done()
			return "", "", ctx.Err(), true
		}
		return "", "", nil, false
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
	if len(fake.allCalls()) > 0 {
		for _, call := range fake.allCalls() {
			if call[0] == "rm" {
				t.Fatalf("创建超时没有容器可删: %v", call)
			}
		}
	}
}

// 真实 smoke 只能显式开启；默认离线跑假 CLI。
func TestDockerBackendLiveSmoke(t *testing.T) {
	if os.Getenv("CTF_EXECUTOR_DOCKER_SMOKE") != "1" {
		t.Skip("未设置 CTF_EXECUTOR_DOCKER_SMOKE=1，跳过真实 Docker smoke")
	}
	policyPath := os.Getenv("CTF_EXECUTOR_DOCKER_POLICY")
	if strings.TrimSpace(policyPath) == "" {
		t.Fatal("真实 smoke 需要 CTF_EXECUTOR_DOCKER_POLICY")
	}
	p, err := LoadPolicy(policyPath)
	if err != nil {
		t.Fatalf("装载 smoke 策略失败: %v", err)
	}
	backend, err := NewDockerBackend(p)
	if err != nil {
		t.Fatalf("构造真实后端失败: %v", err)
	}
	runID := strings.TrimSpace(os.Getenv("CTF_EXECUTOR_DOCKER_SMOKE_RUN_ID"))
	if runID == "" {
		runID = fmt.Sprintf("smoke-%d", time.Now().UnixNano())
	}
	ws, err := p.resolveWorkspace(runID)
	if err != nil {
		t.Fatalf("解析 smoke 工作区失败: %v", err)
	}
	spec := Spec{
		RunID:       runID,
		Backend:     BackendContainer,
		ImageDigest: p.Images[0].Digest,
		Network:     p.Networks[0].Name,
		Workspace:   ws,
		Resources:   p.Limits,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	ref, err := backend.Prepare(ctx, spec)
	if err != nil {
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
	if strings.TrimSpace(status) == "" {
		t.Fatal("容器状态不得为空")
	}

	inspect := rawDockerInspect(t, ref)
	if inspect.HostConfig.Privileged {
		t.Fatal("容器不得是 privileged")
	}
	if len(inspect.HostConfig.CapDrop) != 1 || inspect.HostConfig.CapDrop[0] != "ALL" {
		t.Fatalf("CapDrop 应为 ALL，实际 %v", inspect.HostConfig.CapDrop)
	}
	joinedOpts := strings.Join(inspect.HostConfig.SecurityOpt, ",")
	if !strings.Contains(joinedOpts, "no-new-privileges") {
		t.Fatalf("缺少 no-new-privileges: %v", inspect.HostConfig.SecurityOpt)
	}
	if !inspect.HostConfig.ReadonlyRootfs {
		t.Fatal("根文件系统必须只读")
	}
	if inspect.HostConfig.Memory != spec.Resources.MemoryBytes {
		t.Fatalf("内存上限不符: want %d got %d", spec.Resources.MemoryBytes, inspect.HostConfig.Memory)
	}
	if inspect.HostConfig.NanoCpus != int64(spec.Resources.VCPUs)*1e9 {
		t.Fatalf("CPU 上限不符: want %d got %d", spec.Resources.VCPUs*1e9, inspect.HostConfig.NanoCpus)
	}
	if inspect.Config.User != "10001:10001" {
		t.Fatalf("容器用户必须是 10001:10001，实际 %q", inspect.Config.User)
	}
	if inspect.Config.Labels[dockerLabelExecutor] != "1" || inspect.Config.Labels[dockerLabelRunID] != runID {
		t.Fatalf("容器标签不符: %v", inspect.Config.Labels)
	}
	if len(inspect.Mounts) != 1 {
		t.Fatalf("只允许挂载本次工作区，实际 %v", inspect.Mounts)
	}
	mount := inspect.Mounts[0]
	if mount.Destination != containerWorkDir || !mount.RW {
		t.Fatalf("挂载目标/权限不符: %+v", mount)
	}
	src := strings.ToLower(strings.ReplaceAll(mount.Source, `\`, "/"))
	if !strings.HasSuffix(src, strings.ToLower(runID)) {
		t.Fatalf("挂载源不是本次运行工作区: %q", mount.Source)
	}
	if strings.Contains(src, "docker.sock") {
		t.Fatalf("不得挂载 docker socket: %q", mount.Source)
	}
	if len(inspect.NetworkSettings.Networks) != 1 {
		t.Fatalf("只允许接入登记网络，实际 %v", inspect.NetworkSettings.Networks)
	}
	if _, ok := inspect.NetworkSettings.Networks[spec.Network]; !ok {
		t.Fatalf("未接入登记网络 %q: %v", spec.Network, inspect.NetworkSettings.Networks)
	}
	networks := make([]string, 0, len(inspect.NetworkSettings.Networks))
	for name := range inspect.NetworkSettings.Networks {
		networks = append(networks, name)
	}
	t.Logf("smoke 容器 name=%s id=%s image=%s", ref, inspect.ID, spec.ImageDigest)
	t.Logf("硬化 privileged=%v capdrop=%v secopt=%v readonly=%v memory=%d nanocpus=%d user=%s pids_limit=%d",
		inspect.HostConfig.Privileged, inspect.HostConfig.CapDrop, inspect.HostConfig.SecurityOpt,
		inspect.HostConfig.ReadonlyRootfs, inspect.HostConfig.Memory, inspect.HostConfig.NanoCpus,
		inspect.Config.User, inspect.HostConfig.PidsLimit)
	t.Logf("挂载 mounts=%v 网络=%v", inspect.Mounts, networks)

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

	// 外部同名形态的容器不得被本次 Destroy 影响。
	decoy := ref + "-decoy"
	if out, stderr, err := runDockerCLI(ctx, "create", "--name", decoy,
		"--label", dockerLabelExecutor+"=1",
		"--label", dockerLabelRunID+"=decoy",
		spec.ImageDigest); err != nil {
		t.Fatalf("创建诱饵容器失败: %v: %s", err, stderr)
	} else if strings.TrimSpace(out) == "" {
		t.Fatal("诱饵容器未返回 ID")
	}
	defer func() {
		if _, stderr, err := runDockerCLI(context.Background(), "rm", "--force", decoy); err != nil {
			t.Logf("诱饵容器清理失败: %v: %s", err, stderr)
		}
	}()

	if err := backend.Stop(ctx, ref); err != nil {
		t.Fatalf("真实 Stop 失败: %v", err)
	}
	evidence, err := backend.Destroy(ctx, ref)
	if err != nil {
		t.Fatalf("真实 Destroy 失败: %v", err)
	}
	if strings.TrimSpace(evidence) == "" {
		t.Fatal("真实清理证据为空")
	}
	if _, _, err := runDockerCLI(context.Background(), "inspect", decoy); err != nil {
		t.Fatalf("Destroy 不应影响诱饵容器: %v", err)
	}
}

type dockerInspectView struct {
	ID     string `json:"Id"`
	Config struct {
		User   string            `json:"User"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		Privileged     bool     `json:"Privileged"`
		CapDrop        []string `json:"CapDrop"`
		SecurityOpt    []string `json:"SecurityOpt"`
		ReadonlyRootfs bool     `json:"ReadonlyRootfs"`
		Memory         int64    `json:"Memory"`
		NanoCpus       int64    `json:"NanoCpus"`
		PidsLimit      int64    `json:"PidsLimit"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
}

func rawDockerInspect(t *testing.T, ref string) dockerInspectView {
	t.Helper()
	out, stderr, err := runDockerCLI(context.Background(), "inspect", "--format", "{{json .}}", ref)
	if err != nil {
		t.Fatalf("docker inspect 失败: %v: %s", err, stderr)
	}
	var view dockerInspectView
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &view); err != nil {
		t.Fatalf("解析 docker inspect 失败: %v", err)
	}
	return view
}

func runDockerCLI(ctx context.Context, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
