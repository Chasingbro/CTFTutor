package server

import (
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCliSupervisorEchoAndCancel(t *testing.T) {
	sup := newCliSupervisor()
	echo := []string{"cmd", "/c", "echo hi"}
	sleepCmd := []string{"cmd", "/c", "ping -n 30 127.0.0.1 > NUL"}
	if runtime.GOOS != "windows" {
		echo = []string{"sh", "-c", "echo hi"}
		sleepCmd = []string{"sh", "-c", "sleep 30"}
	}
	out, err := sup.Start(1, SpawnConfig{Argv: echo, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out)
	if !strings.Contains(string(b), "hi") {
		t.Fatalf("输出不符: %q", b)
	}
	// 自然退出：Wait goroutine 收尾并摘表（等待片刻，避免与调度竞态）。
	for i := 0; i < 50 && sup.Running(1); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if sup.Running(1) {
		t.Fatal("进程退出后应已摘表")
	}
	done := make(chan error, 1)
	if _, err := sup.Start(2, SpawnConfig{Argv: sleepCmd, Timeout: time.Minute,
		OnExit: func(e error) { done <- e }}); err != nil {
		t.Fatal(err)
	}
	if !sup.Cancel(2) {
		t.Fatal("cancel 应生效")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("进程未退出")
	}
	// 重复 sessID 拒绝：用长进程，避免短进程已自然退出后的竞态。
	if _, err := sup.Start(3, SpawnConfig{Argv: sleepCmd, Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := sup.Start(3, SpawnConfig{Argv: echo, Timeout: time.Second}); err == nil {
		t.Fatal("重复 sessID 应报错")
	}
	sup.Cancel(3)
}

func TestWriteAgentMCPConfig(t *testing.T) {
	dir := t.TempDir()
	path, cleanup, err := writeAgentMCPConfig("http://127.0.0.1:9999", dir, 42, "tok-abc")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "http://127.0.0.1:9999/mcp") || !strings.Contains(string(b), "Bearer tok-abc") {
		t.Fatalf("配置内容不符: %s", b)
	}
	cleanup()
	if _, err := os.ReadFile(path); err == nil {
		t.Fatal("cleanup 应删除临时文件")
	}
}

func TestMCPBaseURLResolution(t *testing.T) {
	cases := []struct{ name, base, addr, want string }{
		// 覆盖值只接受回环：非回环被忽略，回落到监听地址。
		{"非回环覆盖被忽略", "http://10.0.0.5:9000/", "0.0.0.0:8787", "http://127.0.0.1:8787"},
		{"回环覆盖生效", "http://localhost:9999/", ":8787", "http://localhost:9999"},
		{"空监听地址落默认", "", "", "http://127.0.0.1:8787"},
		{"仅端口", "", ":8787", "http://127.0.0.1:8787"},
		{"通配 IPv4", "", "0.0.0.0:8787", "http://127.0.0.1:8787"},
		{"通配 IPv6", "", "[::]:8787", "http://127.0.0.1:8787"},
		{"具体主机", "", "127.0.0.1:9787", "http://127.0.0.1:9787"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("ARTEX_MCP_BASE_URL", c.base)
			t.Setenv("ARTEX_HTTP_ADDR", c.addr)
			s := &Server{}
			if got := s.mcpBaseURL(); got != c.want {
				t.Fatalf("mcpBaseURL() = %q, want %q", got, c.want)
			}
		})
	}
}
