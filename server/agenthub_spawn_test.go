package server

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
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
	// CLI 以运行工作目录为 cwd；相对路径会在子进程里按另一基准解析。
	if !filepath.IsAbs(path) {
		t.Fatalf("MCP 配置路径必须是绝对路径: %s", path)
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
			t.Setenv("CTF_MCP_BASE_URL", c.base)
			t.Setenv("CTF_HTTP_ADDR", c.addr)
			s := &Server{}
			if got := s.mcpBaseURL(); got != c.want {
				t.Fatalf("mcpBaseURL() = %q, want %q", got, c.want)
			}
		})
	}
}

// 子进程只继承 OS 必需环境：后端数据库口令、模型密钥与 pi 播种来源都不可见；
// 连接自定义 env 属于显式授权，仍要下发（KTD5 / R1）。
func TestCliChildEnvExcludesBackendSecrets(t *testing.T) {
	t.Setenv("CTF_PG_DSN", "postgres://artex:pw@127.0.0.1:5433/ctf_probe_test?sslmode=disable")
	t.Setenv("CTF_LLM_API_KEY", "secret-llm-key")
	t.Setenv("ANTHROPIC_API_KEY", "secret-anthropic-key")
	t.Setenv("OPENAI_API_KEY", "secret-openai-key")
	t.Setenv("CTF_PI_CONFIG_SEED", "/run/pi-seed")
	argv := []string{"sh", "-c", "env"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd", "/c", "set"}
	}
	sup := newCliSupervisor()
	out, err := sup.Start(1, SpawnConfig{Argv: argv, Timeout: 30 * time.Second,
		Env: []string{"CTF_TEST_MARKER=1"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out)
	text := string(b)
	for _, blocked := range []string{"CTF_PG_DSN", "secret-llm-key", "secret-anthropic-key",
		"secret-openai-key", "CTF_PI_CONFIG_SEED"} {
		if strings.Contains(text, blocked) {
			t.Fatalf("子进程环境泄漏 %q", blocked)
		}
	}
	if !strings.Contains(text, "CTF_TEST_MARKER=1") {
		t.Fatal("连接自定义 env 应下发给子进程")
	}
	// CLI 启动必需变量必须保留，否则 claude/pi 在 Windows 上直接起不来。
	needed := "PATH="
	if runtime.GOOS == "windows" {
		needed = "USERPROFILE="
	}
	if !strings.Contains(strings.ToUpper(text), needed) {
		t.Fatalf("子进程缺少 OS 必需变量 %s", needed)
	}
}

// 启动扫除：上一实例遗留的 pi 登录态与 MCP 令牌副本必须删除，非秘密文件保留。
func TestPurgeStaleCLISecrets(t *testing.T) {
	dir := t.TempDir()
	piDir := filepath.Join(dir, "agent-pi", "sess-1")
	mcpDir := filepath.Join(dir, "agent-mcp")
	for _, d := range []string{piDir, mcpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secrets := []string{
		filepath.Join(piDir, "auth.json"),
		filepath.Join(piDir, "settings.json"),
		filepath.Join(mcpDir, "sess-1.json"),
	}
	for _, p := range secrets {
		if err := os.WriteFile(p, []byte(`{"stub":"placeholder"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{
		filepath.Join(piDir, "session.jsonl"),
		filepath.Join(dir, "agent-mcp", "readme.txt"),
	}
	for _, p := range keep {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n, err := purgeStaleCLISecrets(dir)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(secrets) {
		t.Fatalf("清理数量 = %d，应为 %d", n, len(secrets))
	}
	for _, p := range secrets {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s 未被清理", filepath.Base(p))
		}
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s 不应被清理: %v", filepath.Base(p), err)
		}
	}
}

// pi 播种的登录态副本在进程收尾时删除：运行期存在，退出后不残留。
func TestPiSeedCopyCleanedOnExit(t *testing.T) {
	s, _ := newCTFTestServer(t)
	seedDir := t.TempDir()
	for _, name := range []string{"auth.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(seedDir, name), []byte(`{"stub":"placeholder"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CTF_PI_CONFIG_SEED", seedDir)
	const sessID int64 = 424242
	piDir := filepath.Join(s.dataDir, "agent-pi", "sess-424242")
	conn := db.AgentConnection{AdapterKind: "pi-cli", Command: writeCLIHelper(t, `time.Sleep(1500 * time.Millisecond)`)}
	if err := s.startCLIProcess(sessID, conn, "probe", cliRun{SessionID: sessID, Owner: "test-inst", Epoch: 1}); err != nil {
		t.Fatal(err)
	}
	// 播种确实发生：运行期间副本存在。
	seeded := false
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !seeded {
		if _, err := os.Stat(filepath.Join(piDir, "auth.json")); err == nil {
			seeded = true
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !seeded {
		t.Fatal("pi 登录态未被播种，用例前提不成立")
	}
	for time.Now().Before(deadline) && s.cliSup().Running(sessID) {
		time.Sleep(100 * time.Millisecond)
	}
	if s.cliSup().Running(sessID) {
		t.Fatal("假 CLI 未退出")
	}
	for _, name := range []string{"auth.json", "settings.json"} {
		if _, err := os.Stat(filepath.Join(piDir, name)); err == nil {
			t.Fatalf("%s 副本在进程退出后仍未清理", name)
		}
	}
}
