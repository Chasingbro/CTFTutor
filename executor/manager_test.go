package executor

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackend 只记录调用并可按用例注入失败；U2 不接触 Docker/Hyper-V。
type fakeBackend struct {
	mu           sync.Mutex
	ref          string
	evidence     string
	prepareErr   error
	startErr     error
	stopErr      error
	destroyErr   error
	stopDelay    time.Duration
	stopHang     bool
	destroyHang  bool
	prepareCalls int
	startCalls   int
	stopCalls    int
	destroyCalls int
	collectCalls int
	statusCalls  int
	specs        []Spec
}

func (f *fakeBackend) Prepare(ctx context.Context, spec Spec) (string, error) {
	f.mu.Lock()
	f.prepareCalls++
	f.specs = append(f.specs, spec)
	err, ref := f.prepareErr, f.ref
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if ref == "" {
		return "inst-1", nil
	}
	return ref, nil
}

func (f *fakeBackend) Start(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	return f.startErr
}

func (f *fakeBackend) Stop(ctx context.Context, _ string) error {
	f.mu.Lock()
	f.stopCalls++
	delay, hang, err := f.stopDelay, f.stopHang, f.stopErr
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeBackend) Collect(context.Context, string) ([]ArtifactRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.collectCalls++
	return []ArtifactRef{{Name: "result.json", Digest: "sha256:" + strings.Repeat("a", 64)}}, nil
}

func (f *fakeBackend) Destroy(ctx context.Context, _ string) (string, error) {
	f.mu.Lock()
	f.destroyCalls++
	hang, err, evidence := f.destroyHang, f.destroyErr, f.evidence
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	if evidence == "" {
		return "cleanup:inst-1", nil
	}
	return evidence, nil
}

func (f *fakeBackend) Status(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	return "backend-running", nil
}

func (f *fakeBackend) calls() (prepare, start, stop, destroy int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prepareCalls, f.startCalls, f.stopCalls, f.destroyCalls
}

func newTestManager(t *testing.T, backends map[string]Backend, opts ...Option) (*Manager, *Policy) {
	t.Helper()
	p := loadPolicy(t, nil)
	m, err := NewManager(p, backends, opts...)
	if err != nil {
		t.Fatalf("创建管理器失败: %v", err)
	}
	return m, p
}

func testRequest(mutate func(*Request)) Request {
	req := Request{
		RunID:     "run-1",
		Backend:   BackendContainer,
		Image:     "worker",
		Network:   "run-internal",
		Workspace: "run-1/ws",
		Resources: Resources{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, ArtifactBytes: 64 << 20},
	}
	if mutate != nil {
		mutate(&req)
	}
	return req
}

func vmRequest(mutate func(*Request)) Request {
	return testRequest(func(req *Request) {
		req.Backend = BackendLinuxVM
		req.Disk = "ubuntu"
		if mutate != nil {
			mutate(req)
		}
	})
}

// TestPrepareRejectsRequestsOutsidePolicy 覆盖 brief 场景 1 及额外的穿越/超资源/未登记镜像。
func TestPrepareRejectsRequestsOutsidePolicy(t *testing.T) {
	cases := []struct {
		name      string
		req       Request
		wantErr   error
		zeroSpawn bool
	}{
		{"未登记镜像", testRequest(func(r *Request) { r.Image = "evil:latest" }), ErrRequestRejected, true},
		{"镜像摘要未登记", testRequest(func(r *Request) { r.Image = "sha256:" + strings.Repeat("b", 64) }), ErrRequestRejected, true},
		{"未登记 VHDX", vmRequest(func(r *Request) { r.Disk = "../../etc/passwd" }), ErrRequestRejected, true},
		{"linux_vm 缺少磁盘", vmRequest(func(r *Request) { r.Disk = "" }), ErrRequestRejected, true},
		{"container 携带磁盘", testRequest(func(r *Request) { r.Disk = "ubuntu" }), ErrRequestRejected, true},
		{"未登记网络策略", testRequest(func(r *Request) { r.Network = "host" }), ErrRequestRejected, true},
		{"路径穿越", testRequest(func(r *Request) { r.Workspace = "../../etc" }), ErrRequestRejected, true},
		{"绝对宿主路径", testRequest(func(r *Request) { r.Workspace = "/etc/shadow" }), ErrRequestRejected, true},
		{"超资源上限", testRequest(func(r *Request) { r.Resources.VCPUs = 64 }), ErrRequestRejected, true},
		{"非正资源", testRequest(func(r *Request) { r.Resources.MemoryBytes = 0 }), ErrRequestRejected, true},
		{"未知后端", testRequest(func(r *Request) { r.Backend = "server_local" }), ErrBackendInvalid, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeBackend{}
			m, _ := newTestManager(t, map[string]Backend{
				BackendContainer: fake,
				BackendLinuxVM:   fake,
			})
			inst, err := m.Prepare(context.Background(), tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if inst.State != StateBlocked {
				t.Fatalf("state = %s, want %s", inst.State, StateBlocked)
			}
			if inst.Reason == "" {
				t.Fatalf("blocked 必须带可定位原因")
			}
			if prepare, _, _, _ := fake.calls(); prepare != 0 {
				t.Fatalf("策略拒绝不得 spawn 后端, prepareCalls = %d", prepare)
			}
			if _, err := m.Status(context.Background(), tc.req.RunID); err != nil {
				t.Fatalf("blocked 实例应可查询: %v", err)
			}
		})
	}
}

func TestLifecyclePrepareStartStopDestroy(t *testing.T) {
	fake := &fakeBackend{ref: "container-42"}
	m, p := newTestManager(t, map[string]Backend{BackendContainer: fake})

	inst, err := m.Prepare(context.Background(), testRequest(nil))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if inst.State != StateStarting || inst.BackendRef != "container-42" {
		t.Fatalf("prepare 后 = %+v", inst)
	}
	if len(fake.specs) != 1 {
		t.Fatalf("prepare 应把一个已解析 spec 交给后端")
	}
	spec := fake.specs[0]
	if spec.ImageDigest != testImageDigest {
		t.Fatalf("spec 只应携带策略登记的摘要, got %q", spec.ImageDigest)
	}
	if !strings.HasPrefix(spec.Workspace, p.WorkspaceRoot) {
		t.Fatalf("spec 工作区 %q 不在登记根内", spec.Workspace)
	}

	grant, err := m.Start(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if grant.Capability == "" || grant.RunID != "run-1" || grant.Backend != BackendContainer {
		t.Fatalf("grant = %+v", grant)
	}

	if inst, err = m.Stop(context.Background(), "run-1"); err != nil || inst.State != StateStopping {
		t.Fatalf("stop = %+v err=%v", inst, err)
	}
	if inst, err = m.Destroy(context.Background(), "run-1"); err != nil {
		t.Fatalf("destroy: %v", err)
	}
	if inst.State != StateClosed || inst.Evidence == "" {
		t.Fatalf("destroy 后 = %+v", inst)
	}
	prepare, start, stop, destroy := fake.calls()
	if prepare != 1 || start != 1 || stop != 1 || destroy != 1 {
		t.Fatalf("调用次数 prepare/start/stop/destroy = %d/%d/%d/%d", prepare, start, stop, destroy)
	}
}

func TestStopAndDestroyAreIdempotent(t *testing.T) {
	fake := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if inst, err := m.Stop(context.Background(), "run-1"); err != nil || inst.State != StateStopping {
			t.Fatalf("第 %d 次 stop = %+v err=%v", i+1, inst, err)
		}
	}
	for i := 0; i < 3; i++ {
		inst, err := m.Destroy(context.Background(), "run-1")
		if err != nil || inst.State != StateClosed {
			t.Fatalf("第 %d 次 destroy = %+v err=%v", i+1, inst, err)
		}
	}
	_, _, stop, destroy := fake.calls()
	if stop != 1 || destroy != 1 {
		t.Fatalf("重复 stop/destroy 必须幂等, stop=%d destroy=%d", stop, destroy)
	}
}

func TestConcurrentStopIsIdempotent(t *testing.T) {
	fake := &fakeBackend{stopDelay: 50 * time.Millisecond}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := m.Stop(context.Background(), "run-1")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发 stop 不得失败: %v", err)
		}
	}
	if _, _, stop, _ := fake.calls(); stop != 1 {
		t.Fatalf("并发 stop 只能调用后端一次, got %d", stop)
	}
}

func TestUnknownInstanceCannotOperateOtherRuns(t *testing.T) {
	fake := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}

	for _, op := range []struct {
		name string
		call func() error
	}{
		{"stop", func() error { _, err := m.Stop(context.Background(), "run-unknown"); return err }},
		{"destroy", func() error { _, err := m.Destroy(context.Background(), "run-unknown"); return err }},
		{"status", func() error { _, err := m.Status(context.Background(), "run-unknown"); return err }},
		{"collect", func() error { _, err := m.Collect(context.Background(), "run-unknown"); return err }},
	} {
		if err := op.call(); !errors.Is(err, ErrUnknownInstance) {
			t.Fatalf("%s 未知实例应返回 ErrUnknownInstance, got %v", op.name, err)
		}
	}
	inst, err := m.Status(context.Background(), "run-1")
	if err != nil || inst.State != StateRunning {
		t.Fatalf("未知实例操作影响了其他运行: %+v err=%v", inst, err)
	}
}

// TestTimeoutLeavesInstanceStopping 覆盖 brief 场景 3 的超时分支：不得假装 closed。
func TestTimeoutLeavesInstanceStopping(t *testing.T) {
	fake := &fakeBackend{stopHang: true}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake}, WithCallTimeout(30*time.Millisecond))
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}

	inst, err := m.Stop(context.Background(), "run-1")
	if err == nil {
		t.Fatalf("超时 stop 必须返回错误")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if inst.State != StateStopping {
		t.Fatalf("超时后 state = %s, want %s", inst.State, StateStopping)
	}
	status, err := m.Status(context.Background(), "run-1")
	if err != nil || status.State != StateStopping {
		t.Fatalf("查询状态 = %+v err=%v", status, err)
	}
}

func TestCleanupFailureBlocksOnlyFailingBackend(t *testing.T) {
	container := &fakeBackend{destroyErr: errors.New("container 残留")}
	vm := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: container, BackendLinuxVM: vm})

	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stop(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	inst, err := m.Destroy(context.Background(), "run-1")
	if !errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("err = %v, want ErrCleanupFailed", err)
	}
	if inst.State != StateCleanupFailed {
		t.Fatalf("state = %s, want %s", inst.State, StateCleanupFailed)
	}

	blocked, err := m.Prepare(context.Background(), testRequest(func(r *Request) { r.RunID = "run-2" }))
	if !errors.Is(err, ErrBackendBlocked) || blocked.State != StateBlocked {
		t.Fatalf("清理失败后同一后端必须熔断: %+v err=%v", blocked, err)
	}
	if prepare, _, _, _ := container.calls(); prepare != 1 {
		t.Fatalf("熔断后不得再调用容器后端, prepareCalls = %d", prepare)
	}

	ok, err := m.Prepare(context.Background(), vmRequest(func(r *Request) { r.RunID = "run-3" }))
	if err != nil || ok.State != StateStarting {
		t.Fatalf("另一个后端不受熔断影响: %+v err=%v", ok, err)
	}
}

func TestCleanupRetryCanCloseAndUnblock(t *testing.T) {
	fake := &fakeBackend{destroyErr: errors.New("第一次清理失败")}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stop(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Destroy(context.Background(), "run-1"); !errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("err = %v", err)
	}

	fake.mu.Lock()
	fake.destroyErr = nil
	fake.mu.Unlock()
	inst, err := m.Destroy(context.Background(), "run-1")
	if err != nil || inst.State != StateClosed || inst.Evidence == "" {
		t.Fatalf("人工重试成功后应关闭: %+v err=%v", inst, err)
	}
	if after, err := m.Prepare(context.Background(), testRequest(func(r *Request) { r.RunID = "run-2" })); err != nil || after.State != StateStarting {
		t.Fatalf("清理完成后熔断必须解除: %+v err=%v", after, err)
	}
}

func TestCleanupFailureWithoutEvidenceStaysCleanupFailed(t *testing.T) {
	fake := &fakeBackend{evidence: "-"}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake},
		WithEvidenceValidator(func(string) error { return errors.New("证据不含停止证明") }))
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stop(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	if inst, err := m.Destroy(context.Background(), "run-1"); !errors.Is(err, ErrCleanupFailed) || inst.State != StateCleanupFailed {
		t.Fatalf("证据不足不得关闭: %+v err=%v", inst, err)
	}
}

// TestShutdownNeverReportsClosedWithoutEvidence 用管理器退出代表崩溃路径。
func TestShutdownNeverReportsClosedWithoutEvidence(t *testing.T) {
	t.Run("清理成功才 closed", func(t *testing.T) {
		fake := &fakeBackend{}
		m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
		if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Start(context.Background(), "run-1"); err != nil {
			t.Fatal(err)
		}
		views := m.Shutdown(context.Background())
		if len(views) != 1 || views[0].State != StateClosed || views[0].Evidence == "" {
			t.Fatalf("shutdown = %+v", views)
		}
	})

	t.Run("清理失败落 cleanup_failed", func(t *testing.T) {
		fake := &fakeBackend{destroyErr: errors.New("销毁失败")}
		m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
		if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Start(context.Background(), "run-1"); err != nil {
			t.Fatal(err)
		}
		views := m.Shutdown(context.Background())
		if len(views) != 1 || views[0].State != StateCleanupFailed {
			t.Fatalf("shutdown = %+v", views)
		}
		if _, err := m.Prepare(context.Background(), testRequest(func(r *Request) { r.RunID = "run-2" })); !errors.Is(err, ErrBackendBlocked) {
			t.Fatalf("清理失败必须熔断后端, err = %v", err)
		}
	})

	t.Run("超时留在 stopping", func(t *testing.T) {
		fake := &fakeBackend{stopHang: true, destroyHang: true}
		m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake}, WithCallTimeout(20*time.Millisecond))
		if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Start(context.Background(), "run-1"); err != nil {
			t.Fatal(err)
		}
		views := m.Shutdown(context.Background())
		if len(views) != 1 {
			t.Fatalf("shutdown = %+v", views)
		}
		if views[0].State != StateCleanupFailed && views[0].State != StateStopping {
			t.Fatalf("超时后不得 closed, got %s", views[0].State)
		}
	})
}

func TestPrepareIsIdempotentPerRun(t *testing.T) {
	fake := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	first, err := m.Prepare(context.Background(), testRequest(nil))
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Prepare(context.Background(), testRequest(nil))
	if err != nil || second.State != first.State {
		t.Fatalf("重放同一请求应返回同一实例: %+v err=%v", second, err)
	}
	if prepare, _, _, _ := fake.calls(); prepare != 1 {
		t.Fatalf("重放不得产生第二实例, prepareCalls = %d", prepare)
	}
	if _, err := m.Prepare(context.Background(), testRequest(func(r *Request) { r.Image = testImageDigest })); !errors.Is(err, ErrInstanceConflict) {
		t.Fatalf("同一 RunID 换参数应冲突, err = %v", err)
	}
}

// TestPrepareReplayRequiresLiveState 覆盖重放缺陷：实例一旦落到 blocked/cleanup_failed/closed，
// 同一请求再 Prepare 不能被当作「环境已就绪」而返回 nil error。
func TestPrepareReplayRequiresLiveState(t *testing.T) {
	cases := []struct {
		name      string
		newFake   func() *fakeBackend
		drive     func(t *testing.T, m *Manager) Request
		wantState State
		wantErr   bool
	}{
		{
			name:    "blocked 重放返回状态错误",
			newFake: func() *fakeBackend { return &fakeBackend{} },
			drive: func(t *testing.T, m *Manager) Request {
				req := testRequest(func(r *Request) { r.Image = "evil:latest" })
				if _, err := m.Prepare(context.Background(), req); !errors.Is(err, ErrRequestRejected) {
					t.Fatalf("首次 prepare 应被策略拒绝, err = %v", err)
				}
				return req
			},
			wantState: StateBlocked,
			wantErr:   true,
		},
		{
			name:    "cleanup_failed 重放返回状态错误",
			newFake: func() *fakeBackend { return &fakeBackend{destroyErr: errors.New("实例残留")} },
			drive: func(t *testing.T, m *Manager) Request {
				req := testRequest(nil)
				if _, err := m.Prepare(context.Background(), req); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Start(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Stop(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Destroy(context.Background(), req.RunID); !errors.Is(err, ErrCleanupFailed) {
					t.Fatalf("清理失败应返回 ErrCleanupFailed, err = %v", err)
				}
				return req
			},
			wantState: StateCleanupFailed,
			wantErr:   true,
		},
		{
			name:    "closed 重放返回状态错误",
			newFake: func() *fakeBackend { return &fakeBackend{} },
			drive: func(t *testing.T, m *Manager) Request {
				req := testRequest(nil)
				if _, err := m.Prepare(context.Background(), req); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Start(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Stop(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Destroy(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				return req
			},
			wantState: StateClosed,
			wantErr:   true,
		},
		{
			name:    "running 重放仍视为就绪",
			newFake: func() *fakeBackend { return &fakeBackend{} },
			drive: func(t *testing.T, m *Manager) Request {
				req := testRequest(nil)
				if _, err := m.Prepare(context.Background(), req); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Start(context.Background(), req.RunID); err != nil {
					t.Fatal(err)
				}
				return req
			},
			wantState: StateRunning,
			wantErr:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := tc.newFake()
			m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
			req := tc.drive(t, m)
			beforePrepare, _, _, _ := fake.calls()

			inst, err := m.Prepare(context.Background(), req)
			if tc.wantErr {
				if !errors.Is(err, ErrStateTransition) {
					t.Fatalf("重放 %s 实例应返回 ErrStateTransition, got %v", tc.wantState, err)
				}
				if !strings.Contains(err.Error(), string(tc.wantState)) {
					t.Fatalf("错误信息必须包含当前状态 %q: %v", tc.wantState, err)
				}
			} else if err != nil {
				t.Fatalf("重放 running 实例不应报错: %v", err)
			}
			if inst.State != tc.wantState {
				t.Fatalf("state = %s, want %s", inst.State, tc.wantState)
			}
			if prepare, _, _, _ := fake.calls(); prepare != beforePrepare {
				t.Fatalf("重放不得再次调用后端 Prepare, %d -> %d", beforePrepare, prepare)
			}
		})
	}
}

func TestUnavailableBackendReportsBlockedWithoutSpawn(t *testing.T) {
	m, _ := newTestManager(t, map[string]Backend{
		BackendContainer: UnavailableBackend(BackendContainer),
		BackendLinuxVM:   UnavailableBackend(BackendLinuxVM),
	})
	inst, err := m.Prepare(context.Background(), testRequest(nil))
	if !errors.Is(err, ErrBackendUnavailable) {
		t.Fatalf("err = %v, want ErrBackendUnavailable", err)
	}
	if inst.State != StateBlocked || inst.Reason == "" {
		t.Fatalf("未实现后端必须 blocked 并给出原因: %+v", inst)
	}
}

func TestGrantIsPerRunCapability(t *testing.T) {
	fake := &fakeBackend{}
	fixed := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake},
		WithClock(func() time.Time { return fixed }),
		WithCapabilityTTL(10*time.Minute))
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	g1, err := m.Start(context.Background(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if !g1.ExpiresAt.Equal(fixed.Add(10 * time.Minute)) {
		t.Fatalf("过期时间 = %v", g1.ExpiresAt)
	}

	if _, err := m.Prepare(context.Background(), testRequest(func(r *Request) { r.RunID = "run-2" })); err != nil {
		t.Fatal(err)
	}
	g2, err := m.Start(context.Background(), "run-2")
	if err != nil {
		t.Fatal(err)
	}
	if g1.Capability == g2.Capability {
		t.Fatalf("每次运行必须获得独立单次能力")
	}
	spec := g1.WorkerSpec(nil)
	if spec.Capability != g1.Capability || spec.RunID != "run-1" {
		t.Fatalf("worker spec = %+v", spec)
	}
}

func TestWorkerTypesCarryNoHostControlFields(t *testing.T) {
	workerForbidden := []string{"docker", "socket", "hyperv", "hyper-v", "vhdx", "dsn", "database", "password", "secret", "credential", "expected", "flag", "probe", "answer", "shell", "command", "cmd", "args", "argv", "mount", "workspace", "hostpath"}
	for _, sample := range []any{WorkerSpec{}, Grant{}, ArtifactRef{}} {
		assertNoFields(t, sample, workerForbidden)
	}
	// 请求允许相对工作区名，但不得出现命令、socket、DSN 或裁决数据字段。
	requestForbidden := []string{"docker", "socket", "hyperv", "hyper-v", "vhdx", "dsn", "database", "password", "secret", "credential", "expected", "flag", "probe", "answer", "shell", "command", "cmd", "args", "argv", "mount"}
	assertNoFields(t, Request{}, requestForbidden)
}

func assertNoFields(t *testing.T, sample any, forbidden []string) {
	t.Helper()
	typ := reflect.TypeOf(sample)
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		label := strings.ToLower(f.Name + " " + f.Tag.Get("json") + " " + f.Tag.Get("yaml"))
		for _, bad := range forbidden {
			if strings.Contains(label, bad) {
				t.Fatalf("%s.%s 暴露了禁止字段 %q", typ.Name(), f.Name, bad)
			}
		}
	}
}

func TestDecodeRequestRejectsFreeFormFields(t *testing.T) {
	bad := []string{
		`{"run_id":"r1","command":"rm -rf /"}`,
		`{"run_id":"r1","docker_socket":"/var/run/docker.sock"}`,
		`{"run_id":"r1","dsn":"postgres://user@host/db"}`,
		`{"run_id":"r1","expected_flag":"flag{x}"}`,
		`{"run_id":"r1"} {"run_id":"r2"}`,
	}
	for _, payload := range bad {
		if _, err := DecodeRequest(strings.NewReader(payload)); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("载荷 %s 应被拒, err = %v", payload, err)
		}
	}
	ok := `{"run_id":"r1","backend":"container","image":"worker","network":"run-internal","workspace":"r1/ws","resources":{"vcpus":1,"memory_bytes":1073741824,"disk_bytes":1073741824,"artifact_bytes":1048576}}`
	req, err := DecodeRequest(strings.NewReader(ok))
	if err != nil {
		t.Fatalf("合法结构化请求应通过: %v", err)
	}
	if req.RunID != "r1" || req.Backend != BackendContainer || req.Resources.VCPUs != 1 {
		t.Fatalf("req = %+v", req)
	}
}

func TestInstanceViewExposesNoHostPaths(t *testing.T) {
	fake := &fakeBackend{}
	m, p := newTestManager(t, map[string]Backend{BackendContainer: fake, BackendLinuxVM: &fakeBackend{}})
	if _, err := m.Prepare(context.Background(), vmRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	inst, err := m.Status(context.Background(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := m.Start(context.Background(), "run-1")
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range []any{inst, grant, grant.WorkerSpec(nil)} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		view := string(data)
		for _, secret := range []string{p.WorkspaceRoot, p.Disks[0].Path, "vhdx", "docker.sock", "postgres"} {
			if strings.Contains(strings.ToLower(view), strings.ToLower(secret)) {
				t.Fatalf("视图泄露了宿主信息 %q: %s", secret, view)
			}
		}
	}
}

func TestCollectRequiresLiveInstance(t *testing.T) {
	fake := &fakeBackend{}
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: fake})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Collect(context.Background(), "run-1"); !errors.Is(err, ErrStateTransition) {
		t.Fatalf("starting 阶段不得 collect, err = %v", err)
	}
	if _, err := m.Start(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	refs, err := m.Collect(context.Background(), "run-1")
	if err != nil || len(refs) != 1 || refs[0].Digest == "" {
		t.Fatalf("collect = %+v err=%v", refs, err)
	}
}

func TestStatusSnapshotIsStableAcrossRuns(t *testing.T) {
	m, _ := newTestManager(t, map[string]Backend{BackendContainer: &fakeBackend{}, BackendLinuxVM: &fakeBackend{}})
	if _, err := m.Prepare(context.Background(), testRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Prepare(context.Background(), vmRequest(func(r *Request) { r.RunID = "run-vm" })); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 2)
	m.mu.Lock()
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)
	if len(ids) != 2 || ids[0] != "run-1" || ids[1] != "run-vm" {
		t.Fatalf("实例表 = %v", ids)
	}
}
