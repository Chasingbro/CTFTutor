//go:build unix

package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 本文件验证 KTD6/R9：Linux 下取消、watchdog、父进程正常退出、服务关闭与
// setsid 脱组后代都必须把副作用真正停掉——只把会话置为终态不算数。
//
// 假 CLI 是一个 shell 脚本，它拉起一个常驻孙进程（本测试二进制自身）：孙进程
// 监听回环端口、按 50ms 追加写文件，并把 pid 写进 pidfile。断言因此可以落在
// 「pid 不再存活」「端口拒绝连接」「文件不再增长」三件可观测事实上。

// TestCLIUnixHelperGrandchild 只有被假 CLI 拉起时才执行：常驻监听与写入。
func TestCLIUnixHelperGrandchild(t *testing.T) {
	if os.Getenv("CTF_UNIX_HELPER") != "1" {
		t.Skip("仅在假 CLI 子进程里运行")
	}
	port := os.Getenv("CTF_UNIX_HELPER_PORT")
	marker := os.Getenv("CTF_UNIX_HELPER_MARKER")
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(2)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(3)
	}
	if err := os.WriteFile(marker+".pid", []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		os.Exit(4)
	}
	for {
		if _, err := f.WriteString("tick\n"); err != nil {
			os.Exit(5)
		}
		_ = f.Sync()
		time.Sleep(50 * time.Millisecond)
	}
}

type unixCLIFixture struct {
	t      *testing.T
	dir    string
	script string
	pidf   string
	marker string
	port   int
	env    []string
}

// newUnixCLIFixture 生成假 CLI 脚本：拉起常驻孙进程后等待（或立刻退出）。
// detach 为 true 时孙进程用 setsid 脱离 CLI 的会话与进程组。
func newUnixCLIFixture(t *testing.T, detach, exitImmediately bool) *unixCLIFixture {
	t.Helper()
	dir := t.TempDir()
	f := &unixCLIFixture{
		t: t, dir: dir,
		marker: filepath.Join(dir, "marker.log"), port: freeLoopbackPort(t),
	}
	spawn := fmt.Sprintf("%q -test.run=TestCLIUnixHelperGrandchild &", os.Args[0])
	if detach {
		spawn = "setsid " + spawn
	}
	tail := "exec sleep 300\n"
	if exitImmediately {
		tail = "sleep 0.2\n"
	}
	body := "#!/bin/sh\necho $$ > " + fmt.Sprintf("%q", filepath.Join(dir, "cli.pid")) + "\n" + spawn + tail
	f.script = filepath.Join(dir, "cli.sh")
	if err := os.WriteFile(f.script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.pidf = f.marker + ".pid"
	f.env = []string{
		"CTF_UNIX_HELPER=1",
		"CTF_UNIX_HELPER_PORT=" + strconv.Itoa(f.port),
		"CTF_UNIX_HELPER_MARKER=" + f.marker,
	}
	return f
}

func (f *unixCLIFixture) argv() []string { return []string{"sh", f.script} }

func (f *unixCLIFixture) spawnConfig(timeout time.Duration, onExit func(error)) SpawnConfig {
	return SpawnConfig{Argv: f.argv(), Env: f.env, Timeout: timeout, OnExit: onExit,
		StderrPath: filepath.Join(f.dir, "cli.err")}
}

// waitHelperUp 等孙进程就绪：pid 文件、端口可连、标记文件非空。
func (f *unixCLIFixture) waitHelperUp() int {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(f.pidf)
		if err == nil {
			pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
			if perr == nil && pid > 0 && markerSize(f.t, f.marker) > 0 {
				if conn, derr := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(f.port), time.Second); derr == nil {
					_ = conn.Close()
					return pid
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	cliErr, _ := os.ReadFile(filepath.Join(f.dir, "cli.err"))
	f.t.Fatalf("假 CLI 的孙进程未就绪（port=%d marker=%d stderr=%s）",
		f.port, markerSize(f.t, f.marker), cliErr)
	return 0
}

// assertStopped 断言三种副作用都已消失。
func (f *unixCLIFixture) assertStopped(pid int) {
	f.t.Helper()
	if !waitProcessGone(pid, 20*time.Second) {
		f.t.Fatalf("后代进程 %d 未消失", pid)
	}
	// 端口关闭给内核一点回收时间；持续可连即说明还有监听者。
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(f.port), 300*time.Millisecond)
		if err != nil {
			break
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			f.t.Fatalf("后代监听端口 %d 仍可连接", f.port)
		}
		time.Sleep(100 * time.Millisecond)
	}
	before := markerSize(f.t, f.marker)
	if before == 0 {
		f.t.Fatal("标记文件为空，无法判断写入是否停止")
	}
	time.Sleep(400 * time.Millisecond)
	if after := markerSize(f.t, f.marker); after != before {
		f.t.Fatalf("后代仍在写入：%d → %d 字节", before, after)
	}
}

// cliGroupChanged 报告孙进程是否已离开 CLI 的进程组（setsid 用例使用）。
func cliGroupChanged(t *testing.T, fixtureDir string, helperPID int) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtureDir, "cli.pid"))
	if err != nil {
		t.Fatalf("读取 CLI pid 失败: %v", err)
	}
	cliPID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("CLI pid 不合法: %v", err)
	}
	helperPGID, err := syscall.Getpgid(helperPID)
	if err != nil {
		t.Fatalf("读取孙进程 pgid 失败: %v", err)
	}
	cliPGID, err := syscall.Getpgid(cliPID)
	if err != nil {
		t.Fatalf("读取 CLI pgid 失败: %v", err)
	}
	return helperPGID != cliPGID
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func markerSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// procState 返回 /proc/<pid>/stat 的状态字符；进程不存在返回 false。
func procState(pid int) (byte, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	i := strings.LastIndexByte(string(data), ')')
	if i < 0 || i+2 >= len(data) {
		return 0, false
	}
	return data[i+2], true
}

// waitProcessGone 等进程消失。容器里 PID 1 未必回收孤儿，已死的进程可能以
// 僵尸状态留在 /proc，因此僵尸也算消失（副作用已停止）。
func waitProcessGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if state, ok := procState(pid); !ok || state == 'Z' {
			return true
		}
		if err := syscall.Kill(pid, 0); err != nil && err != syscall.EPERM {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// 取消：后代、监听端口与持续写入都必须停下。
func TestCLIUnixCancelStopsDescendants(t *testing.T) {
	sup := newCliSupervisor()
	f := newUnixCLIFixture(t, false, false)
	out, err := sup.Start(1, f.spawnConfig(time.Minute, nil))
	if err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	if !sup.Cancel(1) {
		t.Fatal("cancel 应生效")
	}
	f.assertStopped(pid)
	// 孙进程也持有 stdout：只有它们都退出，读端才会 EOF。
	if _, err := io.ReadAll(out); err != nil {
		t.Fatalf("读取 stdout 失败: %v", err)
	}
}

// setsid 脱组：后代不在 CLI 的进程组里，仍必须被清掉。
func TestCLIUnixCancelStopsDetachedDescendant(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("本机没有 setsid，跳过脱组用例")
	}
	sup := newCliSupervisor()
	f := newUnixCLIFixture(t, true, false)
	if _, err := sup.Start(2, f.spawnConfig(time.Minute, nil)); err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	if !cliGroupChanged(t, f.dir, pid) {
		t.Skip("本机 setsid 未生效（后代仍在同一进程组），该场景已由普通用例覆盖")
	}
	if !sup.Cancel(2) {
		t.Fatal("cancel 应生效")
	}
	f.assertStopped(pid)
}

// watchdog 超时：用例自身不调用 Cancel，副作用只能由超时路径清理。
func TestCLIUnixWatchdogStopsDescendants(t *testing.T) {
	sup := newCliSupervisor()
	f := newUnixCLIFixture(t, false, false)
	done := make(chan struct{})
	if _, err := sup.Start(3, f.spawnConfig(6*time.Second, func(error) { close(done) })); err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("watchdog 未触发")
	}
	f.assertStopped(pid)
}

// 父进程正常退出：它留下的后台后代也必须停（否则监听与写入会一直持续）。
func TestCLIUnixParentExitStopsDescendants(t *testing.T) {
	sup := newCliSupervisor()
	f := newUnixCLIFixture(t, false, true)
	out, err := sup.Start(4, f.spawnConfig(time.Minute, nil))
	if err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	if !waitProcessGone(readInt(t, filepath.Join(f.dir, "cli.pid")), 10*time.Second) {
		t.Fatal("父进程应已退出")
	}
	f.assertStopped(pid)
	if _, err := io.ReadAll(out); err != nil {
		t.Fatalf("读取 stdout 失败: %v", err)
	}
}

// 服务关闭：ctx 结束后 CancelAll 终止进程表里的所有 CLI 进程树。
func TestCLIUnixShutdownStopsDescendants(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ctx: ctx}
	go s.stopCLIOnShutdown()
	f := newUnixCLIFixture(t, false, false)
	if _, err := s.cliSup().Start(5, f.spawnConfig(time.Minute, nil)); err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	cancel()
	f.assertStopped(pid)
}

// 重复/并发取消只触发一次 OnExit。
func TestCLIUnixConcurrentCancelTriggersOneExit(t *testing.T) {
	sup := newCliSupervisor()
	f := newUnixCLIFixture(t, false, false)
	var exits int32
	done := make(chan struct{})
	if _, err := sup.Start(6, f.spawnConfig(time.Minute, func(error) {
		atomic.AddInt32(&exits, 1)
		close(done)
	})); err != nil {
		t.Fatal(err)
	}
	pid := f.waitHelperUp()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sup.Cancel(6)
		}()
	}
	wg.Wait()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("进程未收尾")
	}
	// 进程退出后再取消一次：不应再触发 OnExit。
	sup.Cancel(6)
	time.Sleep(300 * time.Millisecond)
	if got := atomic.LoadInt32(&exits); got != 1 {
		t.Fatalf("OnExit 触发 %d 次，应为 1", got)
	}
	f.assertStopped(pid)
}

func readInt(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("%s 内容不合法: %v", path, err)
	}
	return n
}

// /proc/<pid>/stat 的 comm 字段可含空格与括号，ppid 必须从最后一个 ')' 之后取。
func TestProcStatPPIDParsing(t *testing.T) {
	cases := []struct {
		line string
		want int
		ok   bool
	}{
		{"123 (sleep) S 42 123 123 0 -1 4194560", 42, true},
		{"7 (a (b) c) R 1 7 7 0 -1 0", 1, true},
		{"9 (no-ppid) S", 0, false},
		{"garbage", 0, false},
	}
	for _, c := range cases {
		got, ok := procStatPPID([]byte(c.line))
		if ok != c.ok || got != c.want {
			t.Fatalf("%q → (%d,%v)，want (%d,%v)", c.line, got, ok, c.want, c.ok)
		}
	}
}
