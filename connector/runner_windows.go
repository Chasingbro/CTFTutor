//go:build windows

package connector

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 本机运行器（计划 2026-11-20 U5 / KTD5 / KTD6）。
//
// 一个运行 = 一个受管 Job Object + 一次 CREATE_SUSPENDED 的新进程：
//   - 先用 CreateProcess(CREATE_SUSPENDED) 建进程，归属 Job（kill-on-close、禁
//     breakaway）后才 ResumeThread；任一步失败都不会真正开始执行。
//   - 取消、墙钟截止、租约到期都走 TerminateJobObject；正常退出时关闭 Job 句柄，
//     kill-on-close 会带走仍在 Job 里的普通后代（不承诺拦截显式逃逸）。
//   - 本地账本按 session+epoch 去重，start/cancel 在同一把锁内串行：已接受取消
//     的 key 留 tombstone，之后到达的 start 直接拒绝，不会再有第二个进程。
//   - stdout/stderr 分两路读取，事件统一编号（seq 单调）；退出、取消或租约到期
//     时关闭中继并删除本次运行配置目录与秘密副本。

var (
	ErrDuplicateRun  = errors.New("同一 session+epoch 已有运行中的进程")
	ErrRunCanceled   = errors.New("运行已被取消，不再启动")
	ErrInvalidRunReq = errors.New("运行请求不完整")
)

const (
	defaultRunFlushInterval = 250 * time.Millisecond
	defaultLeaseStaleAfter  = 20 * time.Second
	runLeaseTick            = 5 * time.Second
	cancelTombstoneTTL      = 10 * time.Minute
)

// RunRequest 是一次 claim 得到的启动参数；密钥只出现在 Profile（内存）里。
type RunRequest struct {
	SessionID   int64
	Epoch       int64
	RuntimeKind string
	Argv        []string
	Prompt      string
	Timeout     time.Duration
	// ConfigSource 为空按 client（沿用客户端配置）。
	ConfigSource string
	// Profile 只在 config_source=profile 时使用，APIKey 只在本机内存与运行目录。
	Profile *ProfileInput
	// MCPPlatformURL / MCPPlatformToken 是平台受限工具端点与本次会话令牌。
	MCPPlatformURL   string
	MCPPlatformToken string
	BypassPerms      bool
	// Env 是额外环境变量（不得含秘密；秘密走运行配置目录）。
	Env []string
}

func (r RunRequest) validate() error {
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return fmt.Errorf("%w: session/epoch 必填", ErrInvalidRunReq)
	}
	if len(r.Argv) == 0 || strings.TrimSpace(r.Argv[0]) == "" {
		return fmt.Errorf("%w: argv 不能为空", ErrInvalidRunReq)
	}
	switch strings.ToLower(strings.TrimSpace(r.RuntimeKind)) {
	case RuntimeClaude, RuntimePi:
	default:
		return fmt.Errorf("%w: %q", ErrRuntimeUnsupported, r.RuntimeKind)
	}
	if r.ConfigSource == ConfigSourceProfile && r.Profile == nil {
		return fmt.Errorf("%w: profile 来源缺少快照", ErrInvalidRunReq)
	}
	return nil
}

// Runner 是本机运行账本。零值不可用，必须用 NewRunner。
type Runner struct {
	opts RunnerOptions

	mu        sync.Mutex
	runs      map[string]*winRun
	cancelled map[string]time.Time
}

type RunnerOptions struct {
	// RootDir 是运行目录根，默认 %LOCALAPPDATA%\CTFTutor\connector\runs。
	RootDir string
	// OnEvents 接收输出事件批（平台上报）。为空表示丢弃。
	OnEvents func(sessionID, epoch int64, events []RunEvent)
	// OnExit 在进程树收尾后调用；reason 是停止原因（正常退出为空）。
	OnExit        func(sessionID, epoch int64, exitCode int, reason string)
	FlushInterval time.Duration
	LeaseStaleFor time.Duration
}

func NewRunner(opts RunnerOptions) *Runner {
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = defaultRunFlushInterval
	}
	if opts.LeaseStaleFor <= 0 {
		opts.LeaseStaleFor = defaultLeaseStaleAfter
	}
	return &Runner{opts: opts, runs: map[string]*winRun{}, cancelled: map[string]time.Time{}}
}

func defaultRunRoot() string {
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
		return filepath.Join(base, "CTFTutor", "connector", "runs")
	}
	return filepath.Join(os.TempDir(), "ctftutor-connector-runs")
}

func runKey(sessionID, epoch int64) string {
	return fmt.Sprintf("%d:%d", sessionID, epoch)
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// RunHandle 是一次运行的完成后门闩；Close 之后 ExitCode 有效。
type RunHandle struct {
	SessionID int64
	Epoch     int64
	PID       int
	done      chan struct{}

	mu       sync.Mutex
	exitCode int
	reason   string
}

func (h *RunHandle) Done() <-chan struct{} { return h.done }

// Wait 阻塞到进程树收尾，返回退出码与停止原因。
func (h *RunHandle) Wait() (int, string) {
	if h == nil {
		return -1, ""
	}
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.exitCode, h.reason
}

// winRun 是一次运行的全部本机状态；除 done 外的可变字段都由 mu 保护。
type winRun struct {
	sessionID int64
	epoch     int64
	job       windows.Handle
	proc      windows.Handle
	runDir    string
	relay     *MCPRelay
	handle    *RunHandle

	mu         sync.Mutex
	stopReason string
	stopped    bool

	stopOnce  sync.Once
	timer     *time.Timer
	lastLease atomic.Int64

	eventsMu sync.Mutex
	events   []RunEvent
	seq      atomic.Int64
	flushEnd chan struct{}
	readers  sync.WaitGroup
}

func (r *Runner) pruneLocked() {
	cutoff := time.Now().Add(-cancelTombstoneTTL)
	for k, at := range r.cancelled {
		if at.Before(cutoff) {
			delete(r.cancelled, k)
		}
	}
}

// Start 在单一锁内完成「取消检查 → 建配置目录 → 归属 Job → 恢复线程 → 登记账本」。
// 任何一步失败都不会留下进程；已被取消的 key 之后也不会再启动。
func (r *Runner) Start(req RunRequest) (*RunHandle, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	key := runKey(req.SessionID, req.Epoch)
	r.mu.Lock()
	r.pruneLocked()
	if _, ok := r.cancelled[key]; ok {
		r.mu.Unlock()
		return nil, ErrRunCanceled
	}
	if _, ok := r.runs[key]; ok {
		r.mu.Unlock()
		return nil, ErrDuplicateRun
	}
	run, err := r.prepare(req)
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	r.runs[key] = run
	r.mu.Unlock()

	go run.supervise(r)
	go run.watchLease(r)
	return run.handle, nil
}

// prepare 建配置副本、回环中继、管道与受管进程；失败时按逆序清理。
func (r *Runner) prepare(req RunRequest) (*winRun, error) {
	runtimeKind := strings.ToLower(strings.TrimSpace(req.RuntimeKind))
	root := strings.TrimSpace(r.opts.RootDir)
	if root == "" {
		root = defaultRunRoot()
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	runDir := filepath.Join(root, fmt.Sprintf("sess-%d-epoch-%d-%s", req.SessionID, req.Epoch, randomHex(4)))
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	dropDir := func() {
		// 配置与密钥副本只在本目录：先按标记清理，再兜底删空目录。
		_ = CleanupRunConfig(runDir)
		_ = os.RemoveAll(runDir)
	}

	configDirVar, err := writeRunConfigCopy(runtimeKind, req, runDir)
	if err != nil {
		dropDir()
		return nil, err
	}
	relay, err := NewMCPRelay(MCPRelayOptions{
		PlatformURL:   req.MCPPlatformURL,
		PlatformToken: req.MCPPlatformToken,
		SessionID:     req.SessionID,
		Epoch:         req.Epoch,
	})
	if err != nil {
		dropDir()
		return nil, fmt.Errorf("启动 MCP 中继失败: %w", err)
	}
	dropAll := func() {
		_ = relay.Close()
		dropDir()
	}

	argv := append([]string(nil), req.Argv...)
	switch runtimeKind {
	case RuntimeClaude:
		cfgPath, err := writeClaudeRelayConfig(runDir, relay)
		if err != nil {
			dropAll()
			return nil, err
		}
		// 发现项只给出可执行文件；headless 协议参数由 runner 补齐，否则 claude 进入交互 TUI。
		if !hasFlagValue(argv, "-p") && !hasFlagValue(argv, "--print") {
			argv = append(argv, "-p")
		}
		if !hasFlagValue(argv, "--output-format") {
			argv = append(argv, "--output-format", "stream-json")
		}
		if !hasFlagValue(argv, "--verbose") {
			argv = append(argv, "--verbose")
		}
		if !hasFlagValue(argv, "--mcp-config") {
			argv = append(argv, "--mcp-config", cfgPath)
		}
		if req.BypassPerms && !hasFlagValue(argv, "--dangerously-skip-permissions") {
			argv = append(argv, "--dangerously-skip-permissions")
		}
	case RuntimePi:
		if err := writePiRelayConfig(runDir, relay); err != nil {
			dropAll()
			return nil, err
		}
		if !hasFlagValue(argv, "--mode") {
			argv = append(argv, "--mode", "json")
		}
		if !hasFlagValue(argv, "-a") && !hasFlagValue(argv, "--approve") {
			argv = append(argv, "-a")
		}
	}

	stdinR, stdinW, err := newPipe()
	if err != nil {
		dropAll()
		return nil, err
	}
	stdoutR, stdoutW, err := newPipe()
	if err != nil {
		_ = windows.CloseHandle(stdinR)
		_ = windows.CloseHandle(stdinW)
		dropAll()
		return nil, err
	}
	stderrR, stderrW, err := newPipe()
	if err != nil {
		_ = windows.CloseHandle(stdinR)
		_ = windows.CloseHandle(stdinW)
		_ = windows.CloseHandle(stdoutR)
		_ = windows.CloseHandle(stdoutW)
		dropAll()
		return nil, err
	}
	closePipes := func() {
		for _, h := range []windows.Handle{stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW} {
			_ = windows.CloseHandle(h)
		}
	}
	if err := windows.SetHandleInformation(stdinR, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		closePipes()
		dropAll()
		return nil, err
	}
	if err := windows.SetHandleInformation(stdoutW, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		closePipes()
		dropAll()
		return nil, err
	}
	if err := windows.SetHandleInformation(stderrW, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		closePipes()
		dropAll()
		return nil, err
	}

	job, err := createKillOnCloseJob()
	if err != nil {
		closePipes()
		dropAll()
		return nil, fmt.Errorf("创建 Job Object 失败: %w", err)
	}
	childEnv := buildChildEnv(req.Env, configDirVar, runDir)
	proc, thread, err := createSuspendedProcess(argv, childEnv, runDir, stdinR, stdoutW, stderrW)
	if err != nil {
		_ = windows.CloseHandle(job)
		closePipes()
		dropAll()
		return nil, fmt.Errorf("创建进程失败: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.TerminateProcess(proc, 1)
		_ = windows.CloseHandle(thread)
		_ = windows.CloseHandle(proc)
		_ = windows.CloseHandle(job)
		closePipes()
		dropAll()
		return nil, fmt.Errorf("归属 Job Object 失败: %w", err)
	}
	if _, err := windows.ResumeThread(thread); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(thread)
		_ = windows.CloseHandle(proc)
		_ = windows.CloseHandle(job)
		closePipes()
		dropAll()
		return nil, fmt.Errorf("恢复进程线程失败: %w", err)
	}
	_ = windows.CloseHandle(thread)
	// 父进程侧只留自己那端；子进程侧句柄必须在这里关掉，否则读端等不到 EOF。
	_ = windows.CloseHandle(stdinR)
	_ = windows.CloseHandle(stdoutW)
	_ = windows.CloseHandle(stderrW)

	run := &winRun{
		sessionID: req.SessionID, epoch: req.Epoch,
		job: job, proc: proc, runDir: runDir, relay: relay,
		flushEnd: make(chan struct{}),
		handle:   &RunHandle{SessionID: req.SessionID, Epoch: req.Epoch, PID: int(proc), done: make(chan struct{})},
	}
	run.lastLease.Store(time.Now().UnixNano())

	stdinFile := os.NewFile(uintptr(stdinW), "connector-run-stdin")
	stdoutFile := os.NewFile(uintptr(stdoutR), "connector-run-stdout")
	stderrFile := os.NewFile(uintptr(stderrR), "connector-run-stderr")
	go func() {
		if req.Prompt != "" {
			_, _ = stdinFile.WriteString(req.Prompt)
		}
		_ = stdinFile.Close()
	}()
	run.readers.Add(2)
	go run.readStream(stdoutFile, StreamStdout)
	go run.readStream(stderrFile, StreamStderr)
	go run.flushLoop(r.opts)
	// 墙钟截止：在登记账本之前就装好，避免与首个取消请求的定时器竞争。
	if req.Timeout > 0 {
		run.timer = time.AfterFunc(req.Timeout, func() { run.stop("timeout") })
	}
	return run, nil
}

// writeRunConfigCopy 生成本次运行的配置副本并返回客户端读取该目录的环境变量名。
func writeRunConfigCopy(runtimeKind string, req RunRequest, runDir string) (string, error) {
	switch strings.TrimSpace(req.ConfigSource) {
	case ConfigSourceProfile:
		plan, err := BuildProfileConfig(runtimeKind, *req.Profile)
		if err != nil {
			return "", err
		}
		if err := WriteRunConfig(plan, runDir); err != nil {
			return "", err
		}
		return plan.ConfigDirVar, nil
	case "", ConfigSourceClient:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("无法确定用户主目录: %w", err)
		}
		imp, err := ImportLocalConfig(runtimeKind, home)
		if err != nil {
			return "", err
		}
		if imp.ManualLogin {
			return "", fmt.Errorf("需要人工登录客户端后才能在本机运行：%s", imp.ManualReason)
		}
		if len(imp.Files) > 0 {
			if err := WriteRunConfig(imp.Plan(), runDir); err != nil {
				return "", err
			}
		}
		return imp.ConfigDirVar, nil
	default:
		return "", fmt.Errorf("%w: 未知配置来源 %q", ErrInvalidRunReq, req.ConfigSource)
	}
}

// writeClaudeRelayConfig 写本次运行的 --mcp-config（0600），只含回环中继地址与本机密钥。
func writeClaudeRelayConfig(runDir string, relay *MCPRelay) (string, error) {
	path := filepath.Join(runDir, "mcp.json")
	if err := writeMCPFile(path, relay); err != nil {
		return "", err
	}
	return path, nil
}

// writePiRelayConfig 在运行目录写项目级 .pi/mcp.json（pi 从工作目录发现它）。
func writePiRelayConfig(runDir string, relay *MCPRelay) error {
	dir := filepath.Join(runDir, ".pi")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeMCPFile(filepath.Join(dir, "mcp.json"), relay)
}

func writeMCPFile(path string, relay *MCPRelay) error {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"ctftutor": map[string]any{
				"type":    "http",
				"url":     relay.URL(),
				"headers": map[string]string{"Authorization": "Bearer " + relay.Key()},
			},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return nil
}

func hasFlagValue(argv []string, flag string) bool {
	for _, a := range argv {
		if a == flag {
			return true
		}
	}
	return false
}

// readStream 逐行读取一路输出并登记事件（seq 由统一原子计数器分配）。
func (w *winRun) readStream(f *os.File, stream string) {
	defer w.readers.Done()
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		text := sc.Text()
		if len(text) > MaxRunEventTextBytes {
			text = text[:MaxRunEventTextBytes]
		}
		seq := w.seq.Add(1)
		w.eventsMu.Lock()
		w.events = append(w.events, RunEvent{Seq: seq, Stream: stream, Text: text})
		w.eventsMu.Unlock()
	}
}

func (w *winRun) flushLoop(opts RunnerOptions) {
	ticker := time.NewTicker(opts.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.flushEnd:
			w.flush(opts)
			return
		case <-ticker.C:
			w.flush(opts)
		}
	}
}

func (w *winRun) flush(opts RunnerOptions) {
	if opts.OnEvents == nil {
		w.eventsMu.Lock()
		w.events = nil
		w.eventsMu.Unlock()
		return
	}
	for {
		w.eventsMu.Lock()
		if len(w.events) == 0 {
			w.eventsMu.Unlock()
			return
		}
		n := len(w.events)
		if n > MaxRunEventsPerBatch {
			n = MaxRunEventsPerBatch
		}
		batch := append([]RunEvent(nil), w.events[:n]...)
		w.events = w.events[n:]
		w.eventsMu.Unlock()
		opts.OnEvents(w.sessionID, w.epoch, batch)
	}
}

// supervise 收尾一次运行：关 Job（连带杀普通后代）→ 读尽输出 → 关中继 →
// 删配置副本 → 通知完成。所有清理都幂等。
func (w *winRun) supervise(r *Runner) {
	code := waitProcess(w.proc)
	_ = windows.CloseHandle(w.proc)
	// KILL_ON_JOB_CLOSE：仍在 Job 里的后代随句柄关闭被终止。
	_ = windows.CloseHandle(w.job)
	w.readers.Wait()
	close(w.flushEnd)
	_ = w.relay.Close()
	_ = CleanupRunConfig(w.runDir)
	_ = os.RemoveAll(w.runDir)
	if w.timer != nil {
		w.timer.Stop()
	}
	reason := w.stopReasonValue()
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.handle.mu.Lock()
	w.handle.exitCode = int(code)
	w.handle.reason = reason
	w.handle.mu.Unlock()
	close(w.handle.done)

	r.mu.Lock()
	key := runKey(w.sessionID, w.epoch)
	if r.runs[key] == w {
		delete(r.runs, key)
	}
	r.mu.Unlock()
	if r.opts.OnExit != nil {
		r.opts.OnExit(w.sessionID, w.epoch, int(code), reason)
	}
}

// watchLease 是本机有界租约：持续没有租约确认（心跳/平台租约接口）就杀树。
func (w *winRun) watchLease(r *Runner) {
	ticker := time.NewTicker(runLeaseTick)
	defer ticker.Stop()
	for {
		select {
		case <-w.handle.done:
			return
		case <-ticker.C:
			last := time.Unix(0, w.lastLease.Load())
			if time.Since(last) > r.opts.LeaseStaleFor {
				w.stop("lease_expired")
				return
			}
		}
	}
}

// stop 是唯一的终止入口：幂等，记录原因并终止整个 Job。
func (w *winRun) stop(reason string) {
	w.stopOnce.Do(func() {
		w.mu.Lock()
		w.stopReason = reason
		w.mu.Unlock()
		_ = windows.TerminateJobObject(w.job, 1)
		if w.timer != nil {
			w.timer.Stop()
		}
	})
}

func (w *winRun) stopReasonValue() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopReason
}

// Lease 标记本机租约仍然有效（连接器每次拿到平台租约确认后调用）。
func (r *Runner) Lease(sessionID, epoch int64) {
	r.mu.Lock()
	run, ok := r.runs[runKey(sessionID, epoch)]
	r.mu.Unlock()
	if ok {
		run.lastLease.Store(time.Now().UnixNano())
	}
}

// Cancel 终止一次运行；运行还没开始时留下 tombstone，随后的 Start 会被拒绝。
func (r *Runner) Cancel(sessionID, epoch int64, reason string) bool {
	if strings.TrimSpace(reason) == "" {
		reason = "canceled"
	}
	key := runKey(sessionID, epoch)
	r.mu.Lock()
	if run, ok := r.runs[key]; ok {
		r.mu.Unlock()
		run.stop(reason)
		return true
	}
	r.cancelled[key] = time.Now()
	r.mu.Unlock()
	return false
}

// CancelAll 终止全部在跑的运行（连接器退出/撤销）。
func (r *Runner) CancelAll(reason string) int {
	r.mu.Lock()
	runs := make([]*winRun, 0, len(r.runs))
	for _, run := range r.runs {
		runs = append(runs, run)
	}
	r.mu.Unlock()
	for _, run := range runs {
		run.stop(reason)
	}
	return len(runs)
}

// Active 报告本机是否仍持有该运行的进程。
func (r *Runner) Active(sessionID, epoch int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.runs[runKey(sessionID, epoch)]
	return ok
}

// ---------- Win32 封装 ----------

func newPipe() (read, write windows.Handle, err error) {
	if err := windows.CreatePipe(&read, &write, nil, 0); err != nil {
		return 0, 0, err
	}
	return read, write, nil
}

// createKillOnCloseJob 建只带 kill-on-close 的 Job：不设 BREAKAWAY_OK，
// 子进程无法主动脱离；句柄关闭（含连接器崩溃）即终止 Job 内所有进程。
func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// createSuspendedProcess 用 CREATE_SUSPENDED 建进程：调用方先归属 Job 再恢复线程。
func createSuspendedProcess(argv, env []string, dir string, stdinR, stdoutW, stderrW windows.Handle) (windows.Handle, windows.Handle, error) {
	appName, err := windows.UTF16PtrFromString(argv[0])
	if err != nil {
		return 0, 0, err
	}
	cmdLine := windows.ComposeCommandLine(argv)
	cmdLinePtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return 0, 0, err
	}
	var dirPtr *uint16
	if strings.TrimSpace(dir) != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			return 0, 0, err
		}
	}
	envBlock, err := envBlockPtr(env)
	if err != nil {
		return 0, 0, err
	}
	si := &windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{}))}
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = stdinR
	si.StdOutput = stdoutW
	si.StdErr = stderrW
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(appName, cmdLinePtr, nil, nil, true,
		windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT, envBlock, dirPtr, si, &pi); err != nil {
		return 0, 0, err
	}
	return pi.Process, pi.Thread, nil
}

// envBlockPtr 构造 CreateProcess 的环境块：按变量名排序、双 NUL 结尾。
func envBlockPtr(env []string) (*uint16, error) {
	if len(env) == 0 {
		return nil, nil
	}
	entries := append([]string(nil), env...)
	sort.Slice(entries, func(i, j int) bool { return strings.ToUpper(entries[i]) < strings.ToUpper(entries[j]) })
	block := strings.Join(entries, "\x00") + "\x00\x00"
	units := utf16.Encode([]rune(block))
	return &units[0], nil
}

// buildChildEnv 继承父环境并覆盖配置目录；同名变量只保留覆盖值。
func buildChildEnv(extra []string, configDirVar, runDir string) []string {
	override := map[string]string{}
	if configDirVar != "" {
		override[strings.ToUpper(configDirVar)] = configDirVar + "=" + runDir
	}
	for _, kv := range extra {
		name, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		override[strings.ToUpper(name)] = kv
	}
	out := make([]string, 0, len(os.Environ())+len(override))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if _, replaced := override[strings.ToUpper(name)]; replaced {
			continue
		}
		out = append(out, kv)
	}
	for _, kv := range override {
		out = append(out, kv)
	}
	return out
}

func waitProcess(proc windows.Handle) uint32 {
	_, _ = windows.WaitForSingleObject(proc, windows.INFINITE)
	var code uint32
	_ = windows.GetExitCodeProcess(proc, &code)
	return code
}
