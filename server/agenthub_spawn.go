package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ---------- CLI 进程 supervisor（P3） ----------
//
// argv 直构（不经 shell）；进程表按 session 去重；终止统一走
// agenthub_process_{unix,windows}.go：unix 建独立进程组并补杀脱组后代，
// Windows 沿用 taskkill /T 的整棵树语义。

type SpawnConfig struct {
	Argv    []string
	Stdin   string
	Workdir string
	Env     []string
	Timeout time.Duration
	OnExit  func(error)
	// StderrPath 非空时把客户端诊断写独立文件（0600），不与 stdout 事件流混合。
	StderrPath string
}

type cliProc struct {
	cmd    *exec.Cmd
	done   chan struct{}
	onExit func(error)
	once   sync.Once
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
//
// 管道用 os.Pipe 而不是 cmd.StdoutPipe：后者的读端由 Wait 关闭，进程退出瞬间
// 缓冲里的尾部事件会被截断；os.Pipe 的读端由调用方独立 drain，Wait 只负责
// 回收父进程。收尾也不依赖 EOF——CTF 场景里 agent 常留下 `nc -l` 之类的
// 后台孙进程继承 stdout，EOF 可能永远不来。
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
	cmd.Env = append(cliBaseEnv(), cfg.Env...)
	cmd.SysProcAttr = cliSysProcAttr()
	if cfg.Workdir != "" {
		cmd.Dir = cfg.Workdir
	}
	if cfg.Stdin != "" {
		cmd.Stdin = strings.NewReader(cfg.Stdin)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		sup.mu.Unlock()
		return nil, err
	}
	cmd.Stdout = pw
	var stderrFile *os.File
	if cfg.StderrPath != "" {
		f, ferr := os.OpenFile(cfg.StderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if ferr == nil {
			stderrFile = f
			cmd.Stderr = f
		} else {
			cmd.Stderr = pw
		}
	} else {
		cmd.Stderr = pw
	}
	if err := cmd.Start(); err != nil {
		if stderrFile != nil {
			_ = stderrFile.Close()
		}
		sup.mu.Unlock()
		_ = pr.Close()
		_ = pw.Close()
		return nil, err
	}
	// 父进程立刻放开写端，只留子进程（及其子孙）持有；否则读端永远等不到 EOF。
	_ = pw.Close()
	p := &cliProc{cmd: cmd, done: make(chan struct{}), onExit: cfg.OnExit}
	sup.procs[sessID] = p
	sup.mu.Unlock()

	// Wait 只在父进程退出时返回（不受孙进程持有 stdout 影响），收尾幂等。
	go func() {
		err := cmd.Wait()
		// 父进程退出不等于后代退出：后台子进程会继续持有 stdout 并监听/写文件。
		killCLILeftovers(cmd.Process.Pid)
		if stderrFile != nil {
			_ = stderrFile.Close()
		}
		p.once.Do(func() {
			close(p.done)
			sup.mu.Lock()
			if sup.procs[sessID] == p {
				delete(sup.procs, sessID)
			}
			sup.mu.Unlock()
			if p.onExit != nil {
				p.onExit(err)
			}
		})
	}()
	// 超时 watchdog：到点杀整棵进程树。
	go func() {
		select {
		case <-time.After(timeout):
			_ = sup.Cancel(sessID)
		case <-p.done:
		}
	}()
	return pr, nil
}

// Cancel 终止会话进程树（unix 按进程组+后代，Windows 按 taskkill /T）；
// 不存在返回 false。
func (sup *cliSupervisor) Cancel(sessID int64) bool {
	sup.mu.Lock()
	p, ok := sup.procs[sessID]
	sup.mu.Unlock()
	if !ok || p.cmd.Process == nil {
		return false
	}
	killCLITree(p.cmd.Process.Pid)
	return true
}

// CancelAll 终止进程表里的所有 CLI 进程树，返回处理的会话数。
// 服务关闭时调用：HTTP 关闭只停接入层，后台 CLI 子进程必须显式收尾。
func (sup *cliSupervisor) CancelAll() int {
	sup.mu.Lock()
	pids := make([]int, 0, len(sup.procs))
	for _, p := range sup.procs {
		if p.cmd.Process != nil {
			pids = append(pids, p.cmd.Process.Pid)
		}
	}
	sup.mu.Unlock()
	for _, pid := range pids {
		killCLITree(pid)
	}
	return len(pids)
}

// stopCLIOnShutdown 在服务上下文结束时终止所有在跑的 CLI 进程树。
func (s *Server) stopCLIOnShutdown() {
	<-s.ctx.Done()
	if n := s.cliSup().CancelAll(); n > 0 {
		log.Printf("[agenthub] 服务关闭：已终止 %d 个 CLI 进程树", n)
	}
}

// cliBaseEnv 返回 CLI 子进程继承的父环境：只保留 OS/客户端启动需要的变量，
// 去掉后端自身的数据库口令、模型密钥与运行配置。CLI 是受信任执行主体，但不能
// 顺手读到后端凭据（发布合同 R1）。
func cliBaseEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if cliEnvBlocked(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// cliEnvBlocked 判定后端秘密类环境变量；连接自定义 env 由调用方在其后追加，
// 属于显式授权，不在此过滤范围。
func cliEnvBlocked(name string) bool {
	up := strings.ToUpper(name)
	switch up {
	case "CTF_PG_DSN", "CTF_PG_URL", "DATABASE_URL", "PGPASSWORD",
		"ANTHROPIC_API_KEY", "OPENAI_API_KEY",
		// runner 的 pi 登录态来源目录只由后端读取并播种，不是客户端配置。
		"CTF_PI_CONFIG_SEED":
		return true
	}
	return strings.HasPrefix(up, "CTF_LLM_") || strings.HasPrefix(up, "CTF_PG_")
}

// purgeStaleCLISecrets 清理上一实例遗留的临时秘密副本：CLI 进程已随旧服务退出，
// 这些文件不会自己回收；不清理就会在业务卷里留下登录态与 MCP 令牌副本（KTD5）。
func purgeStaleCLISecrets(dataDir string) (int, error) {
	if strings.TrimSpace(dataDir) == "" {
		return 0, nil
	}
	patterns := []string{
		filepath.Join(dataDir, "agent-pi", "*", "auth.json"),
		filepath.Join(dataDir, "agent-pi", "*", "settings.json"),
		filepath.Join(dataDir, "agent-mcp", "*.json"),
	}
	removed := 0
	for _, pat := range patterns {
		paths, err := filepath.Glob(pat)
		if err != nil {
			return removed, err
		}
		for _, path := range paths {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// clearPiSeededConfig 删除本会话播种的 pi 登录态副本；清理失败只记录，
// 不阻断进程收尾。
func clearPiSeededConfig(dir string) {
	for _, name := range []string{"auth.json", "settings.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			log.Printf("[agenthub] 清理 pi 配置副本失败(%s): %v", name, err)
		}
	}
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
	// CLI 以本次运行的工作目录为 cwd 启动；相对 data 目录会让 --mcp-config 在
	// 子进程里按另一基准解析而找不到文件（实测 claude 直接以配置错误退出）。
	if abs, aerr := filepath.Abs(dir); aerr == nil {
		dir = abs
	}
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

// writePiMCPConfig 在本次运行的独有工作目录里写项目级 .pi/mcp.json（0600）。
// 工作目录由服务端创建、每会话独立，不含用户项目扩展；令牌只在这里与进程内。
func writePiMCPConfig(baseURL, workdir, token string) (string, func(), error) {
	dir := filepath.Join(workdir, ".pi")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"ctftutor": map[string]any{
				"url":     baseURL + "/mcp",
				"headers": map[string]string{"Authorization": "Bearer " + token},
			},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", nil, err
	}
	_ = os.Chmod(path, 0o600)
	cleanup := func() { _ = os.Remove(path) }
	return path, cleanup, nil
}

// seedPiConfig 把 runner 显式提供的 pi 登录态（auth.json/settings.json）复制进
// 本会话配置目录。只复制这两个文件，不接管来源目录的其余内容。
func seedPiConfig(srcDir, dstDir string) error {
	for _, name := range []string{"auth.json", "settings.json"} {
		src := filepath.Join(srcDir, name)
		data, err := os.ReadFile(src)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), data, 0o600); err != nil {
			return err
		}
		_ = os.Chmod(filepath.Join(dstDir, name), 0o600)
	}
	return nil
}

// readRedactedStderr 读取客户端诊断的有限片段并打码；超长只保留开头，避免把
// 令牌或 flag 形态明文写进 turns。文件不存在或为空返回空串。
func readRedactedStderr(path string, limit int64) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	fh, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer fh.Close()
	buf := make([]byte, limit)
	n, _ := io.ReadFull(fh, buf)
	if n == 0 {
		return ""
	}
	text := strings.TrimSpace(redactToolText(string(buf[:n])))
	if text == "" {
		return ""
	}
	return text
}
