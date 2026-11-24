// Command ctftutor-worker 是隔离环境内的固定 worker 二进制（计划 2026-11-23 U5）。
// 题面不能指定自由启动命令；二进制/工具目录/版本写构建 manifest（U6）。握手配置由
// executor 经环境注入（基址/能力令牌/session/epoch/slots），guest 不可改写 URL/key。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/Chasingbro/ctftutor/worker"
)

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "worker handshake invalid:", err)
		os.Exit(2)
	}
	sup, err := worker.NewSupervisor(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "worker init failed:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := sup.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "worker stopped:", err)
		os.Exit(1)
	}
}

func configFromEnv() (worker.SupervisorConfig, error) {
	cfg := worker.SupervisorConfig{
		BaseURL:    os.Getenv("CTF_WORKER_BASE_URL"),
		MCPToken:   os.Getenv("CTF_WORKER_MCP_TOKEN"),
		ModelToken: os.Getenv("CTF_WORKER_MODEL_TOKEN"),
		SystemPrompt: []string{
			"You are an isolated CTF solve worker. Investigate the assigned intent with local tools, " +
				"record facts and findings through the platform MCP, and submit flag candidates for deterministic probe adjudication. " +
				"You cannot access the platform database or provider keys; all collaboration goes through the restricted relay.",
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