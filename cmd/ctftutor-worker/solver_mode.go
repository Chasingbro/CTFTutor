package main

import (
	"context"
	"fmt"
	"os"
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
	// 凭据已装入内存配置：从进程环境抹掉，防止 Bash 子进程读到 token 直刷平台
	//（2026-12-13 CG-50 轨迹实测：模型 env 自查后 curl 刷提交/finish）。
	worker.ScrubSolverEnv()
	prov, err := worker.NewSolverProvider(cfg.Model, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "arena solver init failed:", err)
		return 2
	}
	// 预设缺省 + CTF_WORKER_* 覆盖合成运行时数值（hardening E3/E4）；非法值 exit 2。
	tuning, terr := worker.LoadRuntimeTuning(os.Getenv)
	if terr != nil {
		fmt.Fprintln(os.Stderr, "arena solver config invalid:", terr.Error())
		return 2
	}
	supCfg := worker.SolverSupervisorConfig{
		Challenge:   cfg.Challenge,
		Channel:     solver.NewArenaTuned(cfg.BaseURL, cfg.Token, nil, tuning.RequestTimeout, tuning.StartTimeout),
		Provider:    prov,
		Interactive: strings.TrimSpace(os.Getenv(worker.EnvInteractive)) == "1",
		// hardening：boot 重试、提交预算、题级软限与 attempt 总预算。
		BootRetries:           tuning.BootRetries,
		BootInterval:          tuning.BootInterval,
		SubmitCap:             tuning.SubmitCap,
		SubmitInterval:        tuning.SubmitInterval,
		ChallengeSoftDeadline: tuning.ChallengeSoftDeadline,
		Budget:                tuning.Budget,
	}
	supCfg.ContextWindow = tuning.ContextWindow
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
