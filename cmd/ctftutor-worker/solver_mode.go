package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/platform/solver"
	"github.com/Chasingbro/ctftutor/worker"
)

// runSolverMode 是 Arena hosted_agent 场景下的 solver 模式入口（计划 §3.7）：
// 同一二进制、同一镜像，靠环境变量分流；返回进程退出码。
//
// 退出码语义（docs/arena-image-contract.md）：
//   - 0 正常收尾（含未解出、flag rejected、信号优雅停机）
//   - 1 运行期故障（拉题失败、模型循环错误、提交/关环境失败）
//   - 2 配置缺失或非法（缺任一必需变量，打印变量名，不做网络请求）
func runSolverMode(ctx context.Context) int {
	cfg, missing := worker.LoadSolverConfig(os.Getenv)
	if len(missing) > 0 {
		fmt.Fprintln(os.Stderr, "arena solver config missing:", strings.Join(missing, " "))
		return 2
	}
	prov, err := worker.NewSolverProvider(cfg.Model, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "arena solver init failed:", err)
		return 2
	}
	supCfg := worker.SolverSupervisorConfig{
		Challenge:   cfg.Challenge,
		Channel:     solver.NewArena(cfg.APIBase, cfg.Token, nil),
		Provider:    prov,
		Interactive: strings.TrimSpace(os.Getenv(worker.EnvInteractive)) == "1",
	}
	if w := os.Getenv("CTF_WORKER_CONTEXT_WINDOW"); w != "" {
		if supCfg.ContextWindow, err = strconv.Atoi(w); err != nil {
			fmt.Fprintln(os.Stderr, "arena solver config invalid: CTF_WORKER_CONTEXT_WINDOW")
			return 2
		}
	}
	sup, err := worker.NewSolverSupervisor(supCfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "arena solver init failed:", err)
		return 2
	}
	if err := sup.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "arena solver stopped:", err)
		return 1
	}
	return 0
}
