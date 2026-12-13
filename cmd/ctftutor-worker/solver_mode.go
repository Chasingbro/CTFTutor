package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Autumn-27/norma/llm"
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
	getenv := os.Getenv
	// /proc 泄露修复（hardening A1 补强）：进程内 unset 抹不掉内核保留的原始环境块，
	// 同容器子进程仍能读 /proc/<pid>/environ 拿回 token。这里在读配置前先 re-exec 自身：
	// 敏感变量写进 0600 handoff 文件、新进程的环境里只剩非敏感变量（solver 基址保留，
	// 否则会落到 http 分支），新进程启动后读回 handoff 再按既有逻辑净化。
	if path := strings.TrimSpace(os.Getenv(worker.EnvHandoffFile)); path != "" {
		secrets, err := worker.ReadSolverSecrets(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "arena solver handoff unreadable:", err)
			return 2
		}
		getenv = func(k string) string {
			if v, ok := secrets[k]; ok {
				return v
			}
			return os.Getenv(k)
		}
	} else if secrets := worker.SolverSecrets(os.Environ()); len(secrets) > 0 {
		if path, err := worker.WriteSolverSecrets(secrets); err == nil && path != "" {
			env := append(worker.SolverExecEnv(os.Environ()), worker.EnvHandoffFile+"="+path)
			if rerr := reexecSelf(env); rerr != nil {
				// re-exec 不可用（如 Windows 开发机）：删掉 handoff，退回进程内净化。
				_ = os.Remove(path)
				fmt.Fprintln(os.Stderr, "arena solver re-exec skipped:", rerr)
			}
		}
	}

	cfg, missing := worker.LoadSolverConfig(getenv)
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
	// 预设缺省 + CTF_WORKER_* 覆盖合成运行时数值（hardening E3/E4 + parallel）；非法值 exit 2。
	tuning, terr := worker.LoadRuntimeTuning(os.Getenv)
	if terr != nil {
		fmt.Fprintln(os.Stderr, "arena solver config invalid:", terr.Error())
		return 2
	}
	// P0-2：可选二轮强模型路由（CTF_WORKER_SWEEP_MODEL），复用同一出口凭据与 BaseURL。
	var sweepProv llm.Provider
	if tuning.SweepModel != "" {
		sweepModel := cfg.Model
		sweepModel.Model = tuning.SweepModel
		var serr error
		sweepProv, serr = worker.NewSolverProvider(sweepModel, nil)
		if serr != nil {
			fmt.Fprintln(os.Stderr, "arena solver sweep provider init failed:", serr)
			return 2
		}
	}
	// A8：把实际选择的预设交给 supervisor，零值兜底与 CTF_WORKER_PRESET 一致。
	// LoadRuntimeTuning 已校验过预设名，这里不会失败。
	preset, _ := solver.PresetByName(tuning.PresetName)
	supCfg := worker.SolverSupervisorConfig{
		Challenge:     cfg.Challenge,
		Channel:       solver.NewArenaTuned(cfg.BaseURL, cfg.Token, nil, tuning.RequestTimeout, tuning.StartTimeout),
		Provider:      prov,
		SweepProvider: sweepProv,
		Interactive:   strings.TrimSpace(os.Getenv(worker.EnvInteractive)) == "1",
		// hardening + parallel：boot 重试、提交预算、两段软限、并发与 token 预算。
		BootRetries:           tuning.BootRetries,
		BootInterval:          tuning.BootInterval,
		SubmitCap:             tuning.SubmitCap,
		PoCSubmitCap:          tuning.PoCSubmitCap,
		SubmitInterval:        tuning.SubmitInterval,
		ChallengeSoftDeadline: tuning.ChallengeSoftDeadline,
		SweepSoftDeadline:     tuning.SweepSoftDeadline,
		SettlementDuration:    tuning.SettlementDuration,
		SettlementSet:         tuning.SettlementSet,
		Concurrency:           tuning.Concurrency,
		Budget:                tuning.Budget,
		TokenBudget:           tuning.TokenBudget,
		KBCorpusPath:          tuning.KBCorpusPath,
		StrategyOrder:         tuning.StrategyOrder,
		StrategyPosture:       tuning.StrategyPosture,
		RaceForks:             tuning.RaceForks,
		// A7/A8：数值已由预设 + env 解析完成；显式 0（如不重试）不得被兜底覆盖。
		Preset:         preset,
		BootRetriesSet: true,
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
