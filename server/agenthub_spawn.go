package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ---------- CLI 进程 supervisor（P3） ----------
//
// argv 直构（不经 shell）；进程表按 session 去重；取消在 Windows 用
// taskkill /T 杀整棵进程树（air/next 风格的子进程不会残留）。

type SpawnConfig struct {
	Argv    []string
	Stdin   string
	Workdir string
	Env     []string
	Timeout time.Duration
	OnExit  func(error)
}

type cliProc struct {
	cmd    *exec.Cmd
	done   chan struct{}
	onExit func(error)
}

type cliSupervisor struct {
	mu    sync.Mutex
	procs map[int64]*cliProc
}

func newCliSupervisor() *cliSupervisor {
	return &cliSupervisor{procs: map[int64]*cliProc{}}
}

// cliSup 懒初始化进程表。
func (s *Server) cliSup() *cliSupervisor {
	s.cliSupMu.Lock()
	defer s.cliSupMu.Unlock()
	if s.cliSupVal == nil {
		s.cliSupVal = newCliSupervisor()
	}
	return s.cliSupVal
}

// Start 拉起一个 CLI 智能体进程并返回 stdout 流。同一会话已在跑时拒绝。
// 不在 Start 里起 Wait goroutine：调用方必须读尽 stdout 后再调 Done，
// 否则 Wait 先关管道会截断尾部事件。
func (sup *cliSupervisor) Start(sessID int64, cfg SpawnConfig) (io.Reader, error) {
	if len(cfg.Argv) == 0 {
		return nil, fmt.Errorf("argv 不能为空")
	}
	sup.mu.Lock()
	if _, exists := sup.procs[sessID]; exists {
		sup.mu.Unlock()
		return nil, fmt.Errorf("会话 %d 已有运行中的进程", sessID)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	cmd := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	cmd.Env = append(os.Environ(), cfg.Env...)
	if cfg.Workdir != "" {
		cmd.Dir = cfg.Workdir
	}
	if cfg.Stdin != "" {
		cmd.Stdin = strings.NewReader(cfg.Stdin)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		sup.mu.Unlock()
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		sup.mu.Unlock()
		return nil, err
	}
	p := &cliProc{cmd: cmd, done: make(chan struct{}), onExit: cfg.OnExit}
	sup.procs[sessID] = p
	sup.mu.Unlock()

	// 超时 watchdog：到点杀整棵进程树（收尾仍由读端 EOF 后的 Done 负责）。
	go func() {
		select {
		case <-time.After(timeout):
			_ = sup.Cancel(sessID)
		case <-p.done:
		}
	}()
	return stdout, nil
}

// Done 收尾一个已退出（或被取消）的会话进程：Wait 回收、摘表、回调 OnExit。
// 读端必须在 scanner 结束后调用，此时管道已无剩余字节。
func (sup *cliSupervisor) Done(sessID int64) error {
	sup.mu.Lock()
	p, ok := sup.procs[sessID]
	sup.mu.Unlock()
	if !ok {
		return nil
	}
	err := p.cmd.Wait()
	close(p.done)
	sup.mu.Lock()
	delete(sup.procs, sessID)
	sup.mu.Unlock()
	if p.onExit != nil {
		p.onExit(err)
	}
	return err
}

// Cancel 终止会话进程（Windows 杀整棵树）；不存在返回 false。
func (sup *cliSupervisor) Cancel(sessID int64) bool {
	sup.mu.Lock()
	p, ok := sup.procs[sessID]
	sup.mu.Unlock()
	if !ok || p.cmd.Process == nil {
		return false
	}
	if runtime.GOOS == "windows" {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(p.cmd.Process.Pid))
		_ = kill.Run()
	} else {
		_ = p.cmd.Process.Kill()
	}
	return true
}

// Running 报告会话是否有在跑的进程。
func (sup *cliSupervisor) Running(sessID int64) bool {
	sup.mu.Lock()
	defer sup.mu.Unlock()
	_, ok := sup.procs[sessID]
	return ok
}

// writeAgentMCPConfig 写 claude 的 --mcp-config 临时文件（0600），返回清理函数。
// baseURL 是本机 MCP 端点基址（不含 /mcp）；令牌只存在这个文件和进程内，
// 不落库、不写日志。
func writeAgentMCPConfig(baseURL, dataDir string, sessID int64, token string) (string, func(), error) {
	dir := filepath.Join(dataDir, "agent-mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"ctftutor": map[string]any{
				"type": "http",
				"url":  baseURL + "/mcp",
				"headers": map[string]string{
					"Authorization": "Bearer " + token,
				},
			},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("sess-%d.json", sessID))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", nil, err
	}
	// Windows 上 chmod 基本无效；失败忽略。
	_ = os.Chmod(path, 0o600)
	cleanup := func() { _ = os.Remove(path) }
	return path, cleanup, nil
}
