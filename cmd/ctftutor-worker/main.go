// Command ctftutor-worker 是隔离环境内的固定 worker 二进制（计划 2026-11-23 U5/U6）。
// 题面不能指定自由启动命令；二进制/工具目录/版本写构建 manifest。
//
// 三种运行模式（同一二进制，环境变量分流）：
//   - stdio（隔离生产路径，KTD6/C1）：CTF_WORKER_TRANSPORT=stdio。guest 经 stdin/stdout
//     帧管道与 executor 通信，由 executor 转发到平台固定端点；guest 不持 URL/平台 token/
//     provider key，无 HTTP 出站能力。优先级最高，行为不随 solver 模式改动。
//   - arena solver（Arena hosted_agent，计划 §3.7）：检测到 ARENA_* solver 环境变量时
//     走 runSolverMode，领取平台下发的题目并在本容器内解题。
//   - http（仅测试/非隔离）：从 env 读基址与能力令牌直连平台。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/Chasingbro/ctftutor/worker"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var sup *worker.Supervisor
	var err error
	switch {
	case os.Getenv("CTF_WORKER_TRANSPORT") == "stdio":
		sup, err = newStdioSupervisor(ctx)
	case worker.SolverModeEnabled(os.Getenv):
		// solver 模式有独立生命周期与退出码语义，不进 Supervisor 分支。
		os.Exit(runSolverMode(ctx))
	default:
		var cfg worker.SupervisorConfig
		cfg, err = configFromEnv()
		if err == nil {
			sup, err = worker.NewSupervisor(cfg)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "worker init failed:", err)
		os.Exit(2)
	}
	if err := sup.Run(ctx); err != nil && ctx.Err() == nil && !isGracefulStopError(err) {
		fmt.Fprintln(os.Stderr, "worker stopped:", err)
		os.Exit(1)
	}
}

// isGracefulStopError 识别平台正常停机/取消/管道关闭，避免正常取消被记成 exit 1 异常退出。
func isGracefulStopError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "run stopped") ||
		strings.Contains(msg, "run stopping") ||
		strings.Contains(msg, "closed pipe") ||
		strings.Contains(msg, "eof")
}

// newStdioSupervisor 建隔离 stdio supervisor：guest 只经帧管道通信，不持 URL/token。
func newStdioSupervisor(ctx context.Context) (*worker.Supervisor, error) {
	sessionID, err := strconv.ParseInt(os.Getenv("CTF_WORKER_SESSION_ID"), 10, 64)
	if err != nil || sessionID <= 0 {
		return nil, fmt.Errorf("invalid session id")
	}
	epoch, err := strconv.ParseInt(os.Getenv("CTF_WORKER_EPOCH"), 10, 64)
	if err != nil || epoch <= 0 {
		return nil, fmt.Errorf("invalid epoch")
	}
	slots := 1
	if s := os.Getenv("CTF_WORKER_SLOTS"); s != "" {
		if slots, err = strconv.Atoi(s); err != nil || slots <= 0 {
			return nil, fmt.Errorf("invalid slots")
		}
	}
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		return nil, err
	}

	sw := executor.NewStdioWorker(os.Stdin, os.Stdout)
	go func() { _ = sw.Pump() }()
	hello := executor.WorkerHello{
		ProtocolVersion: executor.WorkerTransportVersion,
		Binary:          binary,
		WorkerVersion:   "u5",
		RuntimeKind:     executor.KindBuiltinWorker,
		Tools:           executor.CollabToolNames(),
		Slots:           slots,
		SessionID:       sessionID,
		Epoch:           epoch,
	}
	if _, err := sw.Handshake(ctx, hello); err != nil {
		return nil, fmt.Errorf("handshake rejected: %w", err)
	}

	cfg := worker.SupervisorConfig{
		SessionID: sessionID, Epoch: epoch, Slots: slots,
		SystemPrompt: []string{
			"You are an isolated CTF solve worker. Investigate the assigned intent with local tools, " +
				"record facts and findings through the platform MCP, and submit flag candidates for deterministic probe adjudication. " +
				"You cannot access the platform database or provider keys; all collaboration goes through the restricted executor pipe.",
		},
		TransportFor: func(slot int) worker.CollabTransport { return worker.NewStdioCollabClient(sw, slot) },
		ProviderFor: func(slot int, intentID, generation int64) llm.Provider {
			return worker.NewStdioRelayProvider(sw, slot, intentID, generation)
		},
	}
	if w := os.Getenv("CTF_WORKER_CONTEXT_WINDOW"); w != "" {
		if cfg.ContextWindow, err = strconv.Atoi(w); err != nil {
			return nil, fmt.Errorf("invalid context window")
		}
	}
	return worker.NewSupervisor(cfg)
}

func configFromEnv() (worker.SupervisorConfig, error) {
	cfg := worker.SupervisorConfig{
		BaseURL:    os.Getenv("CTF_WORKER_BASE_URL"),
		MCPToken:   os.Getenv("CTF_WORKER_MCP_TOKEN"),
		ModelToken: os.Getenv("CTF_WORKER_MODEL_TOKEN"),
		SystemPrompt: []string{
			"You are an isolated CTF solve worker. Investigate the assigned intent with local tools, " +
				"record facts and findings through the platform MCP, and submit flag candidates for deterministic probe adjudication.",
		},
	}
	if cfg.BaseURL == "" || cfg.MCPToken == "" || cfg.ModelToken == "" {
		return cfg, fmt.Errorf("missing base url or capability tokens")
	}
	var err error
	if cfg.SessionID, err = strconv.ParseInt(os.Getenv("CTF_WORKER_SESSION_ID"), 10, 64); err != nil || cfg.SessionID <= 0 {
		return cfg, fmt.Errorf("invalid session id")
	}
	if cfg.Epoch, err = strconv.ParseInt(os.Getenv("CTF_WORKER_EPOCH"), 10, 64); err != nil || cfg.Epoch <= 0 {
		return cfg, fmt.Errorf("invalid epoch")
	}
	cfg.Slots = 1
	if s := os.Getenv("CTF_WORKER_SLOTS"); s != "" {
		if cfg.Slots, err = strconv.Atoi(s); err != nil || cfg.Slots <= 0 {
			return cfg, fmt.Errorf("invalid slots")
		}
	}
	if w := os.Getenv("CTF_WORKER_CONTEXT_WINDOW"); w != "" {
		if cfg.ContextWindow, err = strconv.Atoi(w); err != nil {
			return cfg, fmt.Errorf("invalid context window")
		}
	}
	return cfg, nil
}