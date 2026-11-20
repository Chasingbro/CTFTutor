//go:build !windows

package connector

import (
	"errors"
	"time"
)

// 非 Windows 平台的运行器占位（计划 2026-11-20 U5 / KTD5）。
//
// Job Object 与 CREATE_SUSPENDED 只有 Windows 提供：其他平台明确返回
// ErrRunnerWindowsOnly，绝不退化成「普通 exec」后宣称受管进程树。
// 对应门禁只在 Windows 主机执行，其他环境 SKIP 不计通过。

var (
	ErrRunnerWindowsOnly = errors.New("本机运行器只在 Windows 主机可用")
	ErrDuplicateRun      = errors.New("同一 session+epoch 已有运行中的进程")
	ErrRunCanceled       = errors.New("运行已被取消，不再启动")
	ErrInvalidRunReq     = errors.New("运行请求不完整")
)

// RunRequest 与 Windows 实现保持同一字段合同。
type RunRequest struct {
	SessionID        int64
	Epoch            int64
	RuntimeKind      string
	Argv             []string
	Prompt           string
	Timeout          time.Duration
	ConfigSource     string
	Profile          *ProfileInput
	MCPPlatformURL   string
	MCPPlatformToken string
	BypassPerms      bool
	Env              []string
}

type RunnerOptions struct {
	RootDir       string
	OnEvents      func(sessionID, epoch int64, events []RunEvent)
	OnExit        func(sessionID, epoch int64, exitCode int, reason string)
	FlushInterval time.Duration
	LeaseStaleFor time.Duration
}

type Runner struct{ opts RunnerOptions }

type RunHandle struct {
	SessionID int64
	Epoch     int64
	PID       int
}

func (h *RunHandle) Done() <-chan struct{} {
	closed := make(chan struct{})
	close(closed)
	return closed
}

func (h *RunHandle) Wait() (int, string) { return -1, "" }

func NewRunner(opts RunnerOptions) *Runner { return &Runner{opts: opts} }

func (r *Runner) Start(RunRequest) (*RunHandle, error) { return nil, ErrRunnerWindowsOnly }

func (r *Runner) Lease(int64, int64) {}

func (r *Runner) Cancel(int64, int64, string) bool { return false }

func (r *Runner) CancelAll(string) int { return 0 }

func (r *Runner) Active(int64, int64) bool { return false }
