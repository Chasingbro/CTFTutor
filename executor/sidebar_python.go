package executor

// 侧边栏填表副驾的独立 Python 沙箱（P3）。
//
// 不复用 DockerBackend 的解题会话协议，也不改 run_protocol.go：由可信进程直接
// 拉起一次性无网络容器，显式 python3 -I argv，代码从 stdin 送入，不给 Shell。
// Docker 不可用一律报告 blocked，绝不退回宿主机执行。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// SidebarPythonImage 是冻结镜像；只使用本机已有镜像，不隐式拉取。
	SidebarPythonImage = "python:3.12-slim"

	sidebarPythonMaxCodeBytes   = 64 << 10
	sidebarPythonDefaultTimeout = 10 * time.Second
	sidebarPythonDefaultMaxOut  = 64 << 10
	sidebarPythonCleanupTimeout = 5 * time.Second
	sidebarPythonNamePrefix     = "ctf-sidebar-py-"

	// SidebarPythonContainerLabel 是归属标签：一次性容器都带它，启动恢复只按它
	// 清理遗留容器，不触碰本机其他容器。
	SidebarPythonContainerLabel = "ctftutor.sidebar_python=1"
)

var (
	// ErrSidebarPythonUnavailable 表示 Docker 不可用；调用方必须报告 blocked。
	ErrSidebarPythonUnavailable = errors.New("sidebar: python sandbox unavailable (blocked)")
	// ErrSidebarPythonImageMissing 表示本机没有冻结镜像；不隐式拉取，报告 blocked。
	ErrSidebarPythonImageMissing = errors.New("sidebar: python sandbox image missing (blocked)")
	// ErrSidebarPythonTimeout 表示执行超时；容器已被强制回收。
	ErrSidebarPythonTimeout = errors.New("sidebar: python sandbox timed out")
	// ErrSidebarPythonCleanupFailed 是致命错误：容器可能仍在运行、可能残留资源，
	// 调用方必须立即终止本轮运行，不得把容器当作已回收。
	ErrSidebarPythonCleanupFailed = errors.New("sidebar: python container cleanup failed (fatal)")
	ErrSidebarPythonCodeEmpty     = errors.New("sidebar: python code empty")
	ErrSidebarPythonCodeTooBig    = errors.New("sidebar: python code too large")
)

// SidebarPythonLimits 是服务端冻结的单次执行预算；模型参数不能覆盖。
type SidebarPythonLimits struct {
	Timeout        time.Duration
	MaxOutputBytes int
}

// SidebarPythonOptions 的零值即生产默认。command/removeContainer/newName
// 只供同包测试注入，生产路径不可通过 API 改写。
type SidebarPythonOptions struct {
	DockerPath string
	Image      string
	Limits     SidebarPythonLimits

	command         sidebarCommandRunner
	removeContainer func(ctx context.Context, name string) error
	newName         func() string
}

// SidebarPythonResult 是一次沙箱执行的可观测结果；进程退出码非零不算基础设施
// 错误，由调用方决定如何反馈给模型。
type SidebarPythonResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Truncated bool
	TimedOut  bool
}

type sidebarCommandRunner interface {
	Run(ctx context.Context, bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

type sidebarExecRunner struct{}

func (sidebarExecRunner) Run(ctx context.Context, bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return -1, err
	}
	return 0, nil
}

// SidebarPythonDockerArgs 返回固定 argv。安全边界全部写死在参数里，调用方无法
// 追加挂载、端口、网络或 shell。
func SidebarPythonDockerArgs(name, image string) []string {
	return []string{
		"run", "-i", "--name", name,
		"--pull=never",
		"--label", SidebarPythonContainerLabel,
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=64",
		"--memory=256m",
		"--memory-swap=256m",
		"--cpus=1",
		"--user=65534:65534",
		"--tmpfs", "/work:rw,noexec,nosuid,size=64m",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
		"-w", "/work",
		"-e", "HOME=/work",
		"-e", "PYTHONDONTWRITEBYTECODE=1",
		image,
		"python3", "-I", "-",
	}
}

// RunSidebarPython 执行一段代码并返回截断后的输出。取消或超时都会用
// docker rm -f 强制回收容器；清理失败返回错误，不伪装成功。
func RunSidebarPython(ctx context.Context, code string, opts SidebarPythonOptions) (SidebarPythonResult, error) {
	var res SidebarPythonResult
	if strings.TrimSpace(code) == "" {
		return res, ErrSidebarPythonCodeEmpty
	}
	if len(code) > sidebarPythonMaxCodeBytes {
		return res, ErrSidebarPythonCodeTooBig
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}

	limits := opts.Limits
	if limits.Timeout <= 0 {
		limits.Timeout = sidebarPythonDefaultTimeout
	}
	if limits.MaxOutputBytes <= 0 {
		limits.MaxOutputBytes = sidebarPythonDefaultMaxOut
	}
	dockerPath := strings.TrimSpace(opts.DockerPath)
	if dockerPath == "" {
		dockerPath = "docker"
	}
	image := strings.TrimSpace(opts.Image)
	if image == "" {
		image = SidebarPythonImage
	}
	runner := opts.command
	if runner == nil {
		runner = sidebarExecRunner{}
	}
	remove := opts.removeContainer
	if remove == nil {
		remove = sidebarDockerRemove
	}
	name := ""
	if opts.newName != nil {
		name = opts.newName()
	}
	if name == "" {
		name = sidebarNewPythonContainerName()
	}

	outBudget := &sidebarOutputBudget{remaining: limits.MaxOutputBytes}
	stdout := &sidebarLimitWriter{budget: outBudget}
	stderr := &sidebarLimitWriter{budget: outBudget}

	runCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()

	args := SidebarPythonDockerArgs(name, image)
	exitCode, runErr := runner.Run(runCtx, dockerPath, args, strings.NewReader(code), stdout, stderr)

	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	canceled := ctx.Err() != nil

	res.Stdout = stdout.String()
	res.Stderr = stderr.String()
	res.Truncated = outBudget.isTruncated()
	res.ExitCode = exitCode
	res.TimedOut = timedOut

	// 无论成功、失败还是取消，都强制回收；调用方 ctx 取消后仍要完成清理。
	cleanupErr := remove(context.WithoutCancel(ctx), name)
	if cleanupErr != nil {
		return res, fmt.Errorf("%w: %v", ErrSidebarPythonCleanupFailed, cleanupErr)
	}
	switch {
	case canceled:
		return res, ctx.Err()
	case timedOut:
		return res, ErrSidebarPythonTimeout
	case runErr != nil:
		if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
			return res, fmt.Errorf("%w: %v", ErrSidebarPythonUnavailable, runErr)
		}
		if sidebarPythonImageMissing(res.Stderr) {
			return res, fmt.Errorf("%w: %s", ErrSidebarPythonImageMissing, sidebarClip(res.Stderr, 300))
		}
		if sidebarPythonDockerUnavailable(res.Stderr) {
			return res, fmt.Errorf("%w: %s", ErrSidebarPythonUnavailable, sidebarClip(res.Stderr, 300))
		}
		return res, fmt.Errorf("sidebar: python sandbox failed: %w", runErr)
	case exitCode == 125:
		if sidebarPythonImageMissing(res.Stderr) {
			return res, fmt.Errorf("%w: %s", ErrSidebarPythonImageMissing, sidebarClip(res.Stderr, 300))
		}
		return res, fmt.Errorf("%w: %s", ErrSidebarPythonUnavailable, sidebarClip(res.Stderr, 300))
	case sidebarPythonDockerUnavailable(res.Stderr):
		return res, fmt.Errorf("%w: %s", ErrSidebarPythonUnavailable, sidebarClip(res.Stderr, 300))
	}
	return res, nil
}

func sidebarNewPythonContainerName() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s%d", sidebarPythonNamePrefix, time.Now().UnixNano())
	}
	return sidebarPythonNamePrefix + hex.EncodeToString(b)
}

func sidebarDockerRemove(ctx context.Context, name string) error {
	cctx, cancel := context.WithTimeout(ctx, sidebarPythonCleanupTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "docker", "rm", "-f", name)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "no such container") || strings.Contains(msg, "no such object") {
			return nil
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil // Docker 本来就不存在，没有可回收资源
		}
		return fmt.Errorf("%v: %s", err, sidebarClip(stderr.String(), 200))
	}
	return nil
}

// sidebarDockerListOrphanArgs 只按本进程的归属标签筛选；不带该标签的容器不会
// 出现在结果里，从源头避免误删其他容器。
func sidebarDockerListOrphanArgs() []string {
	return []string{"ps", "-aq", "--filter", "label=" + SidebarPythonContainerLabel}
}

// sidebarDockerListOrphans 列出遗留的一次性容器 ID。
var sidebarDockerListOrphans = func(ctx context.Context) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, sidebarPythonCleanupTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "docker", sidebarDockerListOrphanArgs()...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%v: %s", err, sidebarClip(stderr.String(), 200))
	}
	return strings.Fields(stdout.String()), nil
}

// CleanupOrphanSidebarPythonContainers 在启动恢复时回收上次进程崩溃遗留的
// 一次性容器。只按归属标签筛选，不误删其他容器；Docker 不可用时返回错误，
// 由调用方记录日志而不是阻断启动。
func CleanupOrphanSidebarPythonContainers(ctx context.Context) (int, error) {
	return cleanupOrphanSidebarPythonContainers(ctx, sidebarDockerListOrphans, sidebarDockerRemove)
}

func cleanupOrphanSidebarPythonContainers(ctx context.Context, list func(context.Context) ([]string, error), remove func(context.Context, string) error) (int, error) {
	ids, err := list(ctx)
	if err != nil {
		return 0, fmt.Errorf("sidebar: 列出遗留 Python 容器失败: %w", err)
	}
	removed := 0
	var firstErr error
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if err := remove(context.WithoutCancel(ctx), id); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// sidebarPythonImageMissing 把「本机没有冻结镜像」与用户代码失败、守护进程不可用
// 区分开：禁止隐式拉取，调用方必须报告 blocked。
func sidebarPythonImageMissing(stderr string) bool {
	m := strings.ToLower(stderr)
	for _, marker := range []string{
		"unable to find image",
		"no such image",
		"pull access denied",
		"image does not exist locally",
	} {
		if strings.Contains(m, marker) {
			return true
		}
	}
	return false
}

// sidebarPythonDockerUnavailable 把 Docker 客户端/守护进程不可用与用户代码
// 失败区分开，前者必须报告 blocked 而不是普通执行错误。
func sidebarPythonDockerUnavailable(stderr string) bool {
	m := strings.ToLower(stderr)
	for _, marker := range []string{
		"cannot connect to the docker daemon",
		"error during connect",
		"is the docker daemon running",
		"docker daemon is not running",
		"docker: not found",
		"docker: command not found",
		"open //./pipe/docker_engine",
		"the system cannot find the file specified",
	} {
		if strings.Contains(m, marker) {
			return true
		}
	}
	return false
}

type sidebarOutputBudget struct {
	mu        sync.Mutex
	remaining int
	truncated bool
}

func (b *sidebarOutputBudget) isTruncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// sidebarLimitWriter 让 stdout/stderr 共享同一字节预算，超过后只记录截断标记，
// 不再增长内存。
type sidebarLimitWriter struct {
	budget *sidebarOutputBudget
	buf    bytes.Buffer
}

func (w *sidebarLimitWriter) Write(p []byte) (int, error) {
	w.budget.mu.Lock()
	defer w.budget.mu.Unlock()
	n := len(p)
	if w.budget.remaining <= 0 {
		w.budget.truncated = true
		return n, nil
	}
	take := n
	if take > w.budget.remaining {
		take = w.budget.remaining
		w.budget.truncated = true
	}
	w.buf.Write(p[:take])
	w.budget.remaining -= take
	return n, nil
}

func (w *sidebarLimitWriter) String() string {
	w.budget.mu.Lock()
	defer w.budget.mu.Unlock()
	return w.buf.String()
}

func sidebarClip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
