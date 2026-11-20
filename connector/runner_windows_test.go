//go:build windows

package connector

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Windows 真进程测试：Job Object 归属、暂停后恢复、取消/超时/租约到期杀树、
// 输出分路与运行目录清理。helper 子进程用测试二进制自身重入（TestMain 拦截）。

func TestMain(m *testing.M) {
	if os.Getenv("CTF_RUNNER_HELPER") == "1" {
		runnerHelperProcess()
	}
	os.Exit(m.Run())
}

// runnerHelperProcess 是受测进程本体：不解析测试参数（运行器会追加客户端 flag）。
func runnerHelperProcess() {
	switch os.Getenv("CTF_RUNNER_HELPER_MODE") {
	case "echo":
		fmt.Println("stdout-one")
		fmt.Fprintln(os.Stderr, "stderr-one")
		fmt.Println("stdout-two")
	case "tree":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "CTF_RUNNER_HELPER=1", "CTF_RUNNER_HELPER_MODE=writer")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		time.Sleep(60 * time.Second)
	case "writer":
		f, err := os.OpenFile(os.Getenv("CTF_RUNNER_TARGET"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			os.Exit(4)
		}
		for {
			if _, err := f.WriteString("tick\n"); err != nil {
				os.Exit(0)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	os.Exit(0)
}

type eventSink struct {
	mu     sync.Mutex
	events []RunEvent
}

func (s *eventSink) OnEvents(_ int64, _ int64, batch []RunEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, batch...)
}

func (s *eventSink) snapshot() []RunEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]RunEvent(nil), s.events...)
}

func newRunTestRunner(t *testing.T, root string, sink *eventSink, staleAfter time.Duration) *Runner {
	t.Helper()
	return NewRunner(RunnerOptions{
		RootDir: root, OnEvents: sink.OnEvents,
		FlushInterval: 30 * time.Millisecond, LeaseStaleFor: staleAfter,
	})
}

func helperRunRequest(t *testing.T, mode string, extraEnv ...string) RunRequest {
	t.Helper()
	env := append([]string{"CTF_RUNNER_HELPER=1", "CTF_RUNNER_HELPER_MODE=" + mode}, extraEnv...)
	return RunRequest{
		SessionID: 11, Epoch: 1, RuntimeKind: RuntimeClaude,
		Argv:   []string{os.Args[0]},
		Prompt: "solve it",
		// 只用替身 profile：测试不读真实用户配置或凭据。
		ConfigSource:     ConfigSourceProfile,
		Profile:          &ProfileInput{ID: 99, Format: "anthropic", Model: "claude-test", APIKey: "sk-runner-test-fake"},
		MCPPlatformURL:   "http://127.0.0.1:9/mcp",
		MCPPlatformToken: "session-token",
		Env:              env,
	}
}

func waitHandle(t *testing.T, h *RunHandle, timeout time.Duration) (int, string) {
	t.Helper()
	type result struct {
		code   int
		reason string
	}
	ch := make(chan result, 1)
	go func() {
		code, reason := h.Wait()
		ch <- result{code, reason}
	}()
	select {
	case r := <-ch:
		return r.code, r.reason
	case <-time.After(timeout):
		t.Fatalf("运行 %d/%d 未在 %s 内收尾", h.SessionID, h.Epoch, timeout)
		return 0, ""
	}
}

func waitFileGrowth(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 未在 %s 内出现写入", filepath.Base(path), timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Base(path), err)
	}
	return info.Size()
}

func assertNoRunDir(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("运行目录与秘密副本应被清理: %v", entries)
	}
}

// 1. 正常退出：stdout/stderr 分路、seq 单调、运行目录清理、账本移除。
func TestRunnerStreamsSeparateAndCleansUp(t *testing.T) {
	root := t.TempDir()
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 30*time.Second)
	h, err := r.Start(helperRunRequest(t, "echo"))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if h.PID <= 0 {
		t.Fatalf("应返回真实进程 pid: %d", h.PID)
	}
	code, reason := waitHandle(t, h, 20*time.Second)
	if code != 0 || reason != "" {
		t.Fatalf("退出码/原因 = %d/%q", code, reason)
	}
	time.Sleep(100 * time.Millisecond)
	events := sink.snapshot()
	var sawStdout, sawStderr bool
	lastSeq := int64(0)
	for _, ev := range events {
		if ev.Seq <= lastSeq {
			t.Fatalf("seq 必须单调递增: %d 在 %d 之后", ev.Seq, lastSeq)
		}
		lastSeq = ev.Seq
		if ev.Stream == StreamStdout && ev.Text == "stdout-one" {
			sawStdout = true
		}
		if ev.Stream == StreamStderr && ev.Text == "stderr-one" {
			sawStderr = true
		}
	}
	if !sawStdout || !sawStderr {
		t.Fatalf("stdout/stderr 未分路上报: %+v", events)
	}
	if r.Active(11, 1) {
		t.Fatal("结束后不应留在本地账本")
	}
	assertNoRunDir(t, root)
}

// 2. 领取后、启动前取消：留 tombstone，之后 Start 为零进程。
func TestRunnerCancelBeforeStartLeavesNoProcess(t *testing.T) {
	root := t.TempDir()
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 30*time.Second)
	if r.Cancel(21, 1, "user_canceled") {
		t.Fatal("没有运行中的进程时 Cancel 应返回 false")
	}
	req := helperRunRequest(t, "tree")
	req.SessionID = 21
	if _, err := r.Start(req); !errors.Is(err, ErrRunCanceled) {
		t.Fatalf("取消后启动应被拒: %v", err)
	}
	if r.Active(21, 1) {
		t.Fatal("不应有活跃运行")
	}
	assertNoRunDir(t, root)
}

// 3. 同一 session+epoch 重复启动被拒。
func TestRunnerRejectsDuplicateRun(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "ticks.log")
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 30*time.Second)
	req := helperRunRequest(t, "tree", "CTF_RUNNER_TARGET="+target)
	h, err := r.Start(req)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := r.Start(req); !errors.Is(err, ErrDuplicateRun) {
		t.Fatalf("重复启动应被拒: %v", err)
	}
	r.Cancel(11, 1, "user_canceled")
	waitHandle(t, h, 20*time.Second)
	assertNoRunDir(t, root)
}

// 4. 取消必须杀掉 Job 内的后代，且不留运行目录。
func TestRunnerCancelKillsProcessTree(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "ticks.log")
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 30*time.Second)
	h, err := r.Start(helperRunRequest(t, "tree", "CTF_RUNNER_TARGET="+target))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFileGrowth(t, target, 10*time.Second)
	if !r.Cancel(11, 1, "user_canceled") {
		t.Fatal("取消应命中在跑的运行")
	}
	_, reason := waitHandle(t, h, 20*time.Second)
	if reason != "user_canceled" {
		t.Fatalf("停止原因 = %q", reason)
	}
	size := fileSize(t, target)
	time.Sleep(1200 * time.Millisecond)
	if grown := fileSize(t, target); grown != size {
		t.Fatalf("后代仍在写入（%d → %d），Job 未生效", size, grown)
	}
	assertNoRunDir(t, root)
}

// 5. 墙钟截止关闭 Job。
func TestRunnerTimeoutStopsTree(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "ticks.log")
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 30*time.Second)
	req := helperRunRequest(t, "tree", "CTF_RUNNER_TARGET="+target)
	req.Timeout = time.Second
	h, err := r.Start(req)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFileGrowth(t, target, 10*time.Second)
	code, reason := waitHandle(t, h, 20*time.Second)
	if reason != "timeout" || code == 0 {
		t.Fatalf("超时应非零退出：code=%d reason=%q", code, reason)
	}
	size := fileSize(t, target)
	time.Sleep(1200 * time.Millisecond)
	if grown := fileSize(t, target); grown != size {
		t.Fatalf("超时后后代仍在写入（%d → %d）", size, grown)
	}
	assertNoRunDir(t, root)
}

// 6. 本机租约到期（没有心跳）关闭 Job。
func TestRunnerLeaseExpiryStopsTree(t *testing.T) {
	if testing.Short() {
		t.Skip("有界租约按 5s tick 检测，short 模式跳过")
	}
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "ticks.log")
	sink := &eventSink{}
	r := newRunTestRunner(t, root, sink, 200*time.Millisecond)
	h, err := r.Start(helperRunRequest(t, "tree", "CTF_RUNNER_TARGET="+target))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFileGrowth(t, target, 10*time.Second)
	_, reason := waitHandle(t, h, 20*time.Second)
	if reason != "lease_expired" {
		t.Fatalf("停止原因 = %q", reason)
	}
	size := fileSize(t, target)
	time.Sleep(1200 * time.Millisecond)
	if grown := fileSize(t, target); grown != size {
		t.Fatalf("租约到期后后代仍在写入（%d → %d）", size, grown)
	}
	assertNoRunDir(t, root)
}
