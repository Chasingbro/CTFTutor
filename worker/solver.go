package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// Arena hosted_agent 的 solver supervisor（计划 §3.7 + parallel 计划 A–E）：worker 以
// solver 模式在平台 attempt 集群内运行，任务来源是 solver 面而不是平台内部意图队列。
// 生命周期：拉题单 → 清理重启前遗留孤儿环境 → N 路并发（start → 独立 WorkingDir 意图循环
// + Settlement 收尾 → 交 flag → 关环境）→ 二轮按进度信号补时扫尾 → finish。
// 与 Supervisor 不共用：没有 slot/租约/意图回写，任务终态由平台判题，worker 只把候选交给
// 平台，不写本地库（红线：不涉及本地 evaluation）。

// SolverChannel 是 worker 对平台 solver 面的最小依赖；platform/solver.Arena 实现。
type SolverChannel interface {
	ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error)
	Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error)
	Start(ctx context.Context, uniqueCode string) (solver.StartResult, error)
	Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error)
	Close(ctx context.Context, uniqueCode string) (int, error)
	Finish(ctx context.Context) (int, error)
}

// FilesChannel 是可选的题面附件能力：平台侧 files 端点不可用或题型无附件时，
// Channel 可以不实现；worker 只在有实现时拉取材料，任何失败不阻断解题。
type FilesChannel interface {
	FilesList(ctx context.Context, uniqueCode string) ([]solver.ChallengeFile, error)
	FilesGet(ctx context.Context, uniqueCode, path string) ([]byte, error)
}

// files 材料预算（arena-worker-gaps 计划阶段 A）：statement 截断进 mandate，
// handout 只落盘给路径，附件正文不进 context。
const (
	filesStatementMaxRunes = 2000
	filesMaxCount          = 16
	filesTotalBytes        = 32 << 20
	// handoutsDir / workRootDir 是附件与每题隔离工作目录的默认根；相对 worker 的
	// 工作目录，测试可经 SolverSupervisorConfig 注入临时目录。
	handoutsDir = "handouts"
	workRootDir = "work"

	// handoffSummaryMaxRunes 是首轮摘要带入二轮 mandate 的最大字符数（轻量跨轮接力）。
	handoffSummaryMaxRunes = 2000
)

// challengeFiles 是一题 files 端点可用的材料：statement 截断正文与落盘后的
// handout 路径清单。全零值表示没有可用材料，mandate 不加对应段落。
type challengeFiles struct {
	Statement string
	Handouts  []string
}

// 平台把并发环境上限、attempt 已结束等业务失败写在 4xx 正文里。
const (
	envLimitCode     = "environment_limit"
	invalidStateCode = "invalid_state"
)

// 内部控制哨兵错误：不视为运行期故障。
var (
	// errAttemptOver 表示平台回「attempt 已结束」，继续处理剩余题目没有意义。
	errAttemptOver = errors.New("solver: attempt 已结束")
	// errEnvLimit 表示平台回 409 environment_limit，需退避重入队/降并发，禁止静默跳过并误调 Finish。
	errEnvLimit = errors.New("solver: environment_limit")
	// errLaneHung 表示单路触发硬超时仍未返回，放弃该路而不连坐其他活跃路。
	errLaneHung = errors.New("solver: lane hung")
)

// SolverSupervisorConfig 是 solver 模式的运行配置。Provider 与 Channel 都由
// main 从环境构造后注入，supervisor 自己不看环境变量。
type SolverSupervisorConfig struct {
	// Challenge 非空时只处理这一题（interactive 模式按任务注入）；为空处理题单全部题目。
	Challenge     string
	Channel       SolverChannel
	Provider      llm.Provider
	// SweepProvider 是扫尾轮可选模型 provider（P0-2/P2-2，空则沿用 Provider）。
	SweepProvider llm.Provider
	SystemPrompt  []string
	ContextWindow int
	// Interactive 标记本容器由 CTFTutor 在本机 docker 里起（ARENA_INTERACTIVE=1），
	// 只影响启动日志里的归因字段，不改链路行为。
	Interactive bool
	// PollInterval 是等待题目环境就绪、以及 start 遇 503 重试的间隔；零值取 5s。
	PollInterval time.Duration
	// Log 为空时写 os.Stderr；日志一律单行、前缀 "arena-solver "，不含 token/flag。
	Log *log.Logger
	// HandoutsDir / WorkDir 是附件与每题隔离工作目录的根；空值取默认相对目录。
	HandoutsDir string
	WorkDir     string
	// KBDir / KBCorpusPath 是镜像内嵌技能 playbook 目录与离线知识库 JSONL 路径；
	// 空值分别取默认路径；均不可用时不注册 search_local_kb。
	KBDir        string
	KBCorpusPath string
	// StrategyOrder / StrategyPosture 是双轨轻量策略（M2）：首轮排序姿态与解题姿态。
	StrategyOrder   string
	StrategyPosture string
	// RaceForks 是二轮高价值题（Tier 2–4）单题异构赛马路数（M3 档 2，默认 1 关闭，最大 3）。
	RaceForks int
	// BootRetries/BootInterval：首次拉题单的有界重试（hardening B3）；零值取 3 次/30s。
	BootRetries  int
	BootInterval time.Duration
	// BootRetriesSet 表示调用方已按预设 + env 解析出确定的 BootRetries（cmd 路径）。
	// 置位后 0 是显式值「不重试」，不再被补回缺省 3 次（hardening A7）。
	BootRetriesSet bool
	// Preset 是零值数值字段的兜底预设；零值（Name 为空）取 CyberArenaPreset。
	// cmd 按 CTF_WORKER_PRESET 传入，使兜底与实际选择的预设一致（hardening A8）。
	Preset solver.ArenaPreset
	// SubmitCap/PoCSubmitCap/SubmitInterval：per-challenge 提交预算（hardening A3 + P1-2）；
	// 工具提交与 supervisor 收尾提交共用。零值取预设缺省。
	SubmitCap      int
	PoCSubmitCap   int
	SubmitInterval time.Duration
	// ChallengeSoftDeadline/SweepSoftDeadline/Budget：首轮软限、扫尾轮软限与 attempt 总预算。
	ChallengeSoftDeadline time.Duration
	SweepSoftDeadline     time.Duration
	Budget                time.Duration
	// SettlementDuration/SettlementSet：回合边界优雅收尾预算（P0-2）；
	// SettlementSet=true 且 SettlementDuration==0 表示显式禁用 Settlement。
	SettlementDuration time.Duration
	SettlementSet      bool
	// Concurrency 是并发路数（P0-1）；<=0 取预设缺省；单题限定模式强制为 1。
	Concurrency int
	// TokenBudget 是 attempt 级总 token 软上限（P0-1，0=不限）。
	TokenBudget int64
	// EnvLimitBackoff 是遇 409 environment_limit 的退避时长；<=0 取 20s。
	EnvLimitBackoff time.Duration

	// onAllLanesHung 供测试注入，替代全部路均卡死时的 os.Exit(1)。
	onAllLanesHung func()
}

// startRetries 是 start 遇 503 resource_unavailable 时的总尝试次数；
// pollRounds 是等 container_status 离开 pending 的最大轮数。
const (
	startRetries = 6
	pollRounds   = 24

	// bootRetries/bootInterval 是首次拉题单的有界重试缺省（hardening B3）。
	bootRetries  = 3
	bootInterval = 30 * time.Second

	// hardDeadlineFactor 是单题硬限相对软限的倍数（hardening C1 / P0-1）。
	hardDeadlineFactor = 1.6

	// defaultEnvLimitBackoff 与 maxEnvLimitRequeues 控制 409 environment_limit 的退避重入队（P0-0）。
	defaultEnvLimitBackoff = 20 * time.Second
	maxEnvLimitRequeues    = 2
	maxEnvLimitRoundRetry  = 2

	// 首轮 / 扫尾轮默认 Settlement 收尾预算（P0-2）。
	defaultFirstSettlement = 3 * time.Minute
	defaultSweepSettlement = 5 * time.Minute
)

// roundNote 是单题首轮探索的轻量接力笔记与进度档位（内存态，attempt 生命周期）。
type roundNote struct {
	Tier          int // 4=部分flag 3=PoC信号 2=打满软限 1=早退 0=报错空耗
	Summary       string
	RejectReasons []string
}

// SolverSupervisor 跑一次 solver 任务。
type SolverSupervisor struct {
	cfg SolverSupervisorConfig
	log *log.Logger
	// kbTool 非空表示镜像内嵌 playbook 可用，意图循环会附带 search_local_kb。
	kbTool tool.CoreTool

	notesMu    sync.Mutex
	notes      map[string]roundNote
	usedTokens atomic.Int64
}

// SolverSystemPrompt 是 solver 模式的固定系统提示词：平台不注入 prompt，harness
// 自己决定。模型只负责解题并在最终回答里给出 flag 形态的结论，交 flag 由
// supervisor 程序化完成。
var SolverSystemPrompt = []string{
	"You are an autonomous CTF solver running inside an isolated challenge container. " +
		"Investigate the assigned challenge with local tools, and finish with a concise conclusion " +
		"that contains the recovered flag in its exact platform form (for example flag{...}). " +
		"If the challenge declares several flags, list every one you recovered. " +
		"Do not invent a flag: if it cannot be recovered, say so explicitly. " +
		"Submit answers through the submit_flag tool when it is available: its verdict text carries the " +
		"platform's rejection reason verbatim. If the reason mentions exit codes (for example " +
		"vul_exit_code/fix_exit_code), the challenge is judged by behavior: deliver a minimal " +
		"proof-of-concept that crashes the vulnerable target instead of a flag-like string.",
}

// NewSolverSupervisor 校验必需依赖后构造 supervisor；缺项属配置问题，调用方按
// 退出码 2 处理。
func NewSolverSupervisor(cfg SolverSupervisorConfig) (*SolverSupervisor, error) {
	if cfg.Channel == nil {
		return nil, fmt.Errorf("solver: 缺少 solver 面通道")
	}
	if cfg.Provider == nil {
		return nil, fmt.Errorf("solver: 缺少模型 provider")
	}
	if len(cfg.SystemPrompt) == 0 {
		cfg.SystemPrompt = SolverSystemPrompt
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	logger := cfg.Log
	if logger == nil {
		logger = log.New(os.Stderr, "arena-solver ", log.LstdFlags|log.LUTC)
	}
	if cfg.HandoutsDir == "" {
		cfg.HandoutsDir = handoutsDir
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = workRootDir
	}
	if cfg.KBDir == "" {
		cfg.KBDir = kbDefaultDir
	}
	if cfg.KBCorpusPath == "" {
		cfg.KBCorpusPath = kbDefaultCorpusPath
	}
	if cfg.StrategyOrder == "" {
		cfg.StrategyOrder = StrategyOrderDefault
	}
	if cfg.StrategyPosture == "" {
		cfg.StrategyPosture = StrategyPostureBalanced
	}
	if cfg.RaceForks <= 0 {
		cfg.RaceForks = 1
	}
	if cfg.RaceForks > 3 {
		cfg.RaceForks = 3
	}
	// A8：零值数值字段的兜底预设由调用方给（cmd 按 CTF_WORKER_PRESET 传入），
	// 不再写死 cyber-arena；零值预设仍取 cyber-arena 保持既有行为。
	preset := cfg.Preset
	if preset.Name == "" {
		preset = solver.CyberArenaPreset
	}
	// A7：调用方已解析出确定值时（BootRetriesSet），0 是显式「不重试」，
	// 不得被补回缺省 3 次——否则 CTF_WORKER_BOOT_RETRIES=0 会被静默丢弃。
	if cfg.BootRetries <= 0 && !cfg.BootRetriesSet {
		cfg.BootRetries = bootRetries
	}
	if cfg.BootInterval <= 0 {
		cfg.BootInterval = bootInterval
	}
	if cfg.SubmitCap <= 0 {
		cfg.SubmitCap = preset.SubmitCap
	}
	if cfg.PoCSubmitCap <= 0 {
		cfg.PoCSubmitCap = preset.PoCSubmitCap
	}
	if cfg.SubmitInterval <= 0 {
		cfg.SubmitInterval = preset.SubmitInterval
	}
	customSoft := cfg.ChallengeSoftDeadline > 0
	if cfg.ChallengeSoftDeadline <= 0 {
		cfg.ChallengeSoftDeadline = preset.ChallengeSoftDeadline
	}
	if cfg.SweepSoftDeadline <= 0 {
		if customSoft {
			cfg.SweepSoftDeadline = cfg.ChallengeSoftDeadline
		} else {
			cfg.SweepSoftDeadline = preset.SweepSoftDeadline
		}
	}
	if cfg.Budget <= 0 {
		cfg.Budget = preset.DefaultBudget
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = preset.Concurrency
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.EnvLimitBackoff <= 0 {
		cfg.EnvLimitBackoff = defaultEnvLimitBackoff
	}
	kb, corpusCnt := kbToolForSources(cfg.KBDir, cfg.KBCorpusPath)
	if kb != nil {
		logger.Printf("event=kb.ready dir=%q corpus_entries=%d", cfg.KBDir, corpusCnt)
	}
	return &SolverSupervisor{
		cfg:    cfg,
		log:    logger,
		kbTool: kb,
		notes:  make(map[string]roundNote),
	}, nil
}

// solverBusinessError 报告 err 是否为平台用状态码表达的业务结论（环境上限、
// 判定拒绝等）。这类结果只记日志，不算 worker 运行期故障。
func solverBusinessError(err error) (*solver.ArenaError, bool) {
	var ae *solver.ArenaError
	if errors.As(err, &ae) {
		return ae, true
	}
	return nil, false
}

// isActiveContainerStatus 报告题单里的 container_status 是否表示服务端仍挂着活跃/挂起环境。
func isActiveContainerStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return false
	}
	switch s {
	case "closed", "stopped", "canceled", "cancelled", "succeeded", "failed", "none", "not_started", "idle":
		return false
	default:
		return true
	}
}

// reapOrphanEnvironments 主动清理题单里重启前遗留的活跃环境（P0-0），跳过当前正在解的题。
func (s *SolverSupervisor) reapOrphanEnvironments(ctx context.Context, list []solver.ChallengeStatus, active map[string]bool) int {
	reaped := 0
	for _, ch := range list {
		if ctx.Err() != nil {
			break
		}
		if ch.IsCompleted || !isActiveContainerStatus(ch.ContainerStatus) {
			continue
		}
		if active != nil && active[ch.UniqueCode] {
			continue
		}
		s.reapEnvironment(ctx, ch.UniqueCode)
		reaped++
	}
	return reaped
}

// roundSettings 描述单轮（首轮或扫尾轮）的软限、模型与轮次号。
type roundSettings struct {
	round        int
	softDeadline time.Duration
	provider     llm.Provider
}

// Run 执行完整链路。只有运行期故障（拉题单失败、模型循环错误、提交/关环境/
// finish 的传输错误）才返回 error；flag 被判 rejected、环境额度不足等属平台
// 业务结论，记日志不返回 error。单题失败不中断其余题目，attempt 已结束才停。
func (s *SolverSupervisor) Run(ctx context.Context) error {
	mode := "hosted"
	if s.cfg.Interactive {
		mode = "interactive"
	}
	s.log.Printf("event=solve.mode mode=%q concurrency=%d", mode, s.effectiveConcurrency(999))

	// B3：首次拉题单有界重试——平台重启/瞬时故障不该直接烧掉整个 attempt
	//（2026-12-13 实测：首启崩溃自愈损失 6.5 分钟）。
	var all []solver.ChallengeStatus
	var pullErr error
	for boot := 0; ; boot++ {
		all, pullErr = s.cfg.Channel.ChallengeList(ctx)
		if pullErr == nil || ctx.Err() != nil || boot >= s.cfg.BootRetries {
			break
		}
		s.log.Printf("event=challenge.pull.retry round=%d err=%q", boot+1, pullErr.Error())
		if !sleepContext(ctx, s.cfg.BootInterval) {
			return ctx.Err()
		}
	}
	if pullErr != nil {
		s.log.Printf("event=challenge.pull.failed err=%q", pullErr.Error())
		return pullErr
	}

	// P0-0：启动清道夫——回收重启前遗留的活跃孤儿环境，防 3 槽占满导致全员 409。
	s.reapOrphanEnvironments(ctx, all, nil)

	list := s.sortForFirstRound(s.selectChallenges(all))
	done := 0
	for _, ch := range list {
		if ch.IsCompleted {
			done++
		}
	}
	s.log.Printf("event=attempt.ready challenges=%d completed=%d restricted=%t",
		len(list), done, s.cfg.Challenge != "")

	// C2：attempt 总预算（hosted 缺省 4h，env/interactive 可注入真值）。
	budgetStart := time.Now()
	remaining := func() time.Duration {
		left := s.cfg.Budget - time.Since(budgetStart)
		if left < 0 {
			return 0
		}
		return left
	}

	var firstErr error
	over := false
	blockedByEnvLimit := false
	sweepDone := false

	for sweep := 0; sweep < 2 && !sweepDone; sweep++ {
		rcfg := s.roundConfig(sweep)
		if sweep == 1 {
			// C3：二轮扫尾——墙钟预算或 token 预算不足时不开第二轮。
			if remaining() < rcfg.softDeadline || ctx.Err() != nil || s.tokenBudgetExhausted() {
				break
			}
			refreshed, rerr := s.cfg.Channel.ChallengeList(ctx)
			if rerr != nil {
				s.log.Printf("event=sweep.skipped err=%q", rerr.Error())
				break
			}
			s.log.Printf("event=sweep.round round=2 total=%d soft_deadline=%s", len(refreshed), rcfg.softDeadline)
			list = s.sortForSweep(s.selectChallenges(refreshed))
		}

		for envRetry := 0; ; envRetry++ {
			res := s.runRound(ctx, list, rcfg, remaining)
			if res.firstErr != nil && firstErr == nil {
				firstErr = res.firstErr
			}
			if res.attemptOver {
				over = true
				sweepDone = true
				break
			}
			if res.budgetExhausted || res.tokenExhausted || ctx.Err() != nil {
				sweepDone = true
				break
			}
			// P0-0：若本轮未完成题全部（或绝大多数）被 409 environment_limit 挡住，
			// 不得直接进 Finish 终结 attempt；清理孤儿并退避重试，仍受阻则放弃 Finish。
			if res.envLimitBlocked {
				blockedByEnvLimit = true
				if envRetry >= maxEnvLimitRoundRetry || remaining() < rcfg.softDeadline || ctx.Err() != nil {
					sweepDone = true
					break
				}
				s.log.Printf("event=env_limit.round_retry round=%d retry=%d", sweep+1, envRetry+1)
				if !sleepContext(ctx, s.cfg.EnvLimitBackoff) {
					sweepDone = true
					break
				}
				if refreshed, rerr := s.cfg.Channel.ChallengeList(ctx); rerr == nil {
					s.reapOrphanEnvironments(ctx, refreshed, nil)
					list = s.selectChallenges(refreshed)
					if sweep == 1 {
						list = s.sortForSweep(list)
					}
				}
				continue
			}
			blockedByEnvLimit = false
			break
		}
	}

	// 被信号打断、平台已判定 attempt 结束、或全员被 409 堵死时不调 finish：
	// finish 会不可逆结束整个 attempt。
	if ctx.Err() != nil || over {
		return nil
	}
	if blockedByEnvLimit {
		s.log.Printf("event=attempt.finish.skipped reason=environment_limit")
		return firstErr
	}
	code, ferr := s.cfg.Channel.Finish(context.WithoutCancel(ctx))
	if ferr != nil {
		s.log.Printf("event=attempt.finish.failed err=%q", ferr.Error())
		if firstErr == nil {
			firstErr = ferr
		}
	} else {
		s.log.Printf("event=attempt.finished status=%d", code)
	}
	return firstErr
}

func (s *SolverSupervisor) roundConfig(sweep int) roundSettings {
	if sweep == 1 {
		prov := s.cfg.SweepProvider
		if prov == nil {
			prov = s.cfg.Provider
		}
		sd := s.cfg.SweepSoftDeadline
		if sd <= 0 {
			sd = s.cfg.ChallengeSoftDeadline
		}
		return roundSettings{round: 1, softDeadline: sd, provider: prov}
	}
	return roundSettings{round: 0, softDeadline: s.cfg.ChallengeSoftDeadline, provider: s.cfg.Provider}
}

func (s *SolverSupervisor) effectiveConcurrency(pending int) int {
	n := s.cfg.Concurrency
	if n <= 0 {
		n = 1
	}
	if s.cfg.Challenge != "" {
		return 1
	}
	if pending > 0 && n > pending {
		n = pending
	}
	if n <= 0 {
		return 1
	}
	return n
}

func (s *SolverSupervisor) tokenBudgetExhausted() bool {
	return s.cfg.TokenBudget > 0 && s.usedTokens.Load() >= s.cfg.TokenBudget
}

type roundOutcome struct {
	firstErr        error
	attemptOver     bool
	budgetExhausted bool
	tokenExhausted  bool
	envLimitBlocked bool
}

// runRound 以 N 路并发 worker pool 执行一轮题单（P0-0 + P0-1）。
func (s *SolverSupervisor) runRound(
	ctx context.Context,
	list []solver.ChallengeStatus,
	rcfg roundSettings,
	remaining func() time.Duration,
) roundOutcome {
	// 过滤已完成题（照常记 solve.skipped 保持日志契约兼容），并按 UniqueCode 去重。
	var pending []solver.ChallengeStatus
	seenCode := make(map[string]bool, len(list))
	for _, ch := range list {
		if ch.IsCompleted {
			s.log.Printf("event=solve.skipped reason=already_completed code=%q", ch.UniqueCode)
			continue
		}
		if seenCode[ch.UniqueCode] {
			continue
		}
		seenCode[ch.UniqueCode] = true
		pending = append(pending, ch)
	}
	if len(pending) == 0 {
		return roundOutcome{}
	}

	// 若尚未开题预算已不足，直接记 budget.exhausted 并返回（与既有 C2 行为一致）。
	if remaining() < rcfg.softDeadline {
		s.log.Printf("event=budget.exhausted remaining=%s", remaining())
		return roundOutcome{budgetExhausted: true}
	}
	if s.tokenBudgetExhausted() {
		s.log.Printf("event=token_budget.exhausted used=%d budget=%d", s.usedTokens.Load(), s.cfg.TokenBudget)
		return roundOutcome{tokenExhausted: true}
	}

	lanes := s.effectiveConcurrency(len(pending))
	roundCtx, cancelRound := context.WithCancel(ctx)
	defer cancelRound()

	var (
		mu              sync.Mutex
		queue           = append([]solver.ChallengeStatus(nil), pending...)
		inFlight        = make(map[string]bool, lanes)
		requeueCnt      = make(map[string]int)
		envLimitStreak  int
		envLimitSkipped int
		attemptedNormal int
		activeLanes     = lanes
		hungLanes       int
		out             roundOutcome
	)

	pop := func() (solver.ChallengeStatus, bool) {
		mu.Lock()
		defer mu.Unlock()
		if out.attemptOver || out.budgetExhausted || out.tokenExhausted || roundCtx.Err() != nil {
			return solver.ChallengeStatus{}, false
		}
		if remaining() < rcfg.softDeadline {
			if !out.budgetExhausted {
				s.log.Printf("event=budget.exhausted remaining=%s", remaining())
				out.budgetExhausted = true
			}
			return solver.ChallengeStatus{}, false
		}
		if s.tokenBudgetExhausted() {
			if !out.tokenExhausted {
				s.log.Printf("event=token_budget.exhausted used=%d budget=%d", s.usedTokens.Load(), s.cfg.TokenBudget)
				out.tokenExhausted = true
			}
			return solver.ChallengeStatus{}, false
		}
		for i, ch := range queue {
			if inFlight[ch.UniqueCode] {
				continue
			}
			queue = append(queue[:i], queue[i+1:]...)
			inFlight[ch.UniqueCode] = true
			return ch, true
		}
		return solver.ChallengeStatus{}, false
	}

	var wg sync.WaitGroup
	for lane := 1; lane <= lanes; lane++ {
		wg.Add(1)
		go func(laneID int) {
			defer wg.Done()
			for {
				ch, ok := pop()
				if !ok {
					return
				}
				cerr := s.solveOne(roundCtx, laneID, ch, rcfg, func() bool {
					mu.Lock()
					defer mu.Unlock()
					hungLanes++
					return hungLanes >= lanes
				})

				mu.Lock()
				delete(inFlight, ch.UniqueCode)
				switch {
				case cerr == nil:
					envLimitStreak = 0
					attemptedNormal++
				case errors.Is(cerr, errAttemptOver):
					s.log.Printf("event=attempt.over lane=%d code=%q", laneID, ch.UniqueCode)
					out.attemptOver = true
					cancelRound()
					mu.Unlock()
					return
				case errors.Is(cerr, errLaneHung):
					// 单路硬限卡死：退出本路而不连坐其他路（全路卡死已在回调里处置）。
					activeLanes--
					mu.Unlock()
					return
				case errors.Is(cerr, errEnvLimit):
					envLimitStreak++
					streak := envLimitStreak
					cnt := requeueCnt[ch.UniqueCode]
					shouldRequeue := cnt < maxEnvLimitRequeues
					if shouldRequeue {
						requeueCnt[ch.UniqueCode] = cnt + 1
					} else {
						envLimitSkipped++
					}
					shouldDropLane := streak >= 2 && activeLanes > 1
					if shouldDropLane {
						activeLanes--
					}
					// 复制当前在途集合供孤儿重扫排除。
					activeSnap := make(map[string]bool, len(inFlight))
					for k := range inFlight {
						activeSnap[k] = true
					}
					mu.Unlock()

					if streak >= 2 {
						if refreshed, rerr := s.cfg.Channel.ChallengeList(roundCtx); rerr == nil {
							s.reapOrphanEnvironments(roundCtx, refreshed, activeSnap)
						}
					}
					if shouldRequeue {
						if !sleepContext(roundCtx, s.cfg.EnvLimitBackoff) {
							return
						}
						mu.Lock()
						queue = append(queue, ch)
						mu.Unlock()
					}
					if shouldDropLane {
						s.log.Printf("event=concurrency.reduced lane=%d remaining_lanes=%d", laneID, activeLanes)
						return
					}
					continue
				default:
					envLimitStreak = 0
					attemptedNormal++
					if _, business := solverBusinessError(cerr); !business && out.firstErr == nil {
						out.firstErr = cerr
					}
				}
				mu.Unlock()
			}
		}(lane)
	}
	wg.Wait()

	if envLimitSkipped > 0 && attemptedNormal == 0 && !out.attemptOver {
		out.envLimitBlocked = true
	}
	return out
}

// selectChallenges 按配置收窄题单：限定单题时只留该题（不在题单里则为空）。
func (s *SolverSupervisor) selectChallenges(all []solver.ChallengeStatus) []solver.ChallengeStatus {
	if s.cfg.Challenge == "" {
		return all
	}
	var out []solver.ChallengeStatus
	for _, ch := range all {
		if ch.UniqueCode == s.cfg.Challenge {
			out = append(out, ch)
		}
	}
	return out
}

// sortForFirstRound 按首轮排序策略（M2）排列题单；同值或缺失字段保原序。
func (s *SolverSupervisor) sortForFirstRound(list []solver.ChallengeStatus) []solver.ChallengeStatus {
	if s.cfg.StrategyOrder == "" || s.cfg.StrategyOrder == StrategyOrderDefault || len(list) <= 1 {
		return list
	}
	out := append([]solver.ChallengeStatus(nil), list...)
	parseDiff := func(raw string) (float64, bool) {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
		switch s {
		case "easy", "trivial", "beginner":
			return 1, true
		case "medium", "normal", "moderate":
			return 2, true
		case "hard", "difficult":
			return 3, true
		case "insane", "expert":
			return 4, true
		}
		return 0, false
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, oki := parseDiff(out[i].Difficulty)
		dj, okj := parseDiff(out[j].Difficulty)
		switch s.cfg.StrategyOrder {
		case StrategyOrderEasyFirst:
			if oki && okj && di != dj {
				return di < dj
			}
			return oki && !okj
		case StrategyOrderHardFirst:
			if oki && okj && di != dj {
				return di > dj
			}
			if out[i].TotalScore != out[j].TotalScore {
				return out[i].TotalScore > out[j].TotalScore
			}
			return oki && !okj
		case StrategyOrderScoreRatio:
			denI := di
			if !oki || denI <= 0 {
				denI = 1
			}
			denJ := dj
			if !okj || denJ <= 0 {
				denJ = 1
			}
			ri := float64(out[i].TotalScore) / denI
			rj := float64(out[j].TotalScore) / denJ
			if ri != rj {
				return ri > rj
			}
			return false
		default:
			return false
		}
	})
	return out
}

// posturePrompt 返回解题姿态附加系统提示词（M2）；balanced 返回空串。
func posturePrompt(posture string) string {
	switch posture {
	case StrategyPostureScoutFirst:
		return "Solving posture (scout_first): Spend your first 2-3 turns doing lightweight reconnaissance—" +
			"identify challenge type, inspect handouts/binaries/protections/entry points, and form concrete hypotheses " +
			"before committing to deep exploitation."
	case StrategyPosturePoCFirst:
		return "Solving posture (poc_first): Prioritize reproducing a minimal crash/ASan/exit-code trigger against " +
			"the vulnerable target early. Validate PoC hypotheses via submit_flag as soon as you have a trigger, " +
			"and do not waste turns searching for nonexistent flag{...} strings on behavior-judged challenges."
	default:
		return ""
	}
}

// raceForkHint 为单题 K 路异构赛马的每一路提供差异化探索角度（M3 档 2）。
func raceForkHint(fork int) string {
	switch fork {
	case 1:
		return "Race fork 1 (static & root-cause): Focus on deep source/binary reading, data-flow tracing, " +
			"and exact vulnerability root-cause analysis to craft a surgical exploit/PoC."
	case 2:
		return "Race fork 2 (dynamic & crash-driven): Focus on fast empirical probing, fuzzing/mutating inputs, " +
			"and runtime instrumentation (gdb/ASan/stderr) to trigger a crash or leak quickly."
	default:
		return "Race fork 3 (alternative & boundary): Challenge previous assumptions; look for overlooked edge cases, " +
			"integer/length overflows, alternate parsing paths, or secondary bug classes."
	}
}

// firstWinSubmitter 在单题多路赛马中包装提交通道：任一路命中全部 flag 槽即刻取消其余分叉（M3 档 2）。
type firstWinSubmitter struct {
	inner     SolverChannel
	onWin     func()
	wonAtomic *atomic.Bool
}

func (w *firstWinSubmitter) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	out, err := w.inner.Submit(ctx, uniqueCode, flag)
	if err == nil && out.Correct && (!out.HasProgress || out.CorrectFlagCount >= out.TotalFlagCount) {
		if w.wonAtomic.CompareAndSwap(false, true) && w.onWin != nil {
			w.onWin()
		}
	}
	return out, err
}

func (w *firstWinSubmitter) SubmitKind(ctx context.Context, uniqueCode, flag, kind string) (solver.ArenaSubmitResult, error) {
	if ks, ok := w.inner.(kindSubmitter); ok {
		out, err := ks.SubmitKind(ctx, uniqueCode, flag, kind)
		if err == nil && out.Correct && (!out.HasProgress || out.CorrectFlagCount >= out.TotalFlagCount) {
			if w.wonAtomic.CompareAndSwap(false, true) && w.onWin != nil {
				w.onWin()
			}
		}
		return out, err
	}
	return w.Submit(ctx, uniqueCode, flag)
}

// sortForSweep 按首轮进度信号（progressTier 降序，同档保序）排列扫尾题单（P1-1）。
func (s *SolverSupervisor) sortForSweep(list []solver.ChallengeStatus) []solver.ChallengeStatus {
	out := append([]solver.ChallengeStatus(nil), list...)
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		ti := s.tierForLocked(out[i])
		tj := s.tierForLocked(out[j])
		return ti > tj
	})
	return out
}

func (s *SolverSupervisor) tierForLocked(ch solver.ChallengeStatus) int {
	if ch.CorrectFlagCount > 0 && !ch.IsCompleted {
		return 4
	}
	if n, ok := s.notes[ch.UniqueCode]; ok {
		return n.Tier
	}
	// 首轮未尝试过的题排在「报错空耗」之前、「早退」同档。
	return 1
}

// splitDeadline 将单题总软限拆分为「解题时长 + Settlement 收尾时长」（P0-2）。
func (s *SolverSupervisor) splitDeadline(total time.Duration, round int) (workDur, settleDur time.Duration) {
	if total <= 0 {
		return 0, 0
	}
	if s.cfg.SettlementSet && s.cfg.SettlementDuration == 0 {
		return total, 0
	}
	settle := s.cfg.SettlementDuration
	if !s.cfg.SettlementSet || settle <= 0 {
		if round == 1 {
			settle = defaultSweepSettlement
		} else {
			settle = defaultFirstSettlement
		}
	}
	// 短测试软限下按比例夹逼，确保解题阶段始终占大头且 >0。
	if settle >= total/2 {
		settle = total / 4
	}
	if settle <= 0 {
		return total, 0
	}
	return total - settle, settle
}

func buildSettlement() *harness.Settlement {
	return &harness.Settlement{
		Prompt: "Time budget for this challenge is almost exhausted. Stop further exploration. " +
			"Immediately submit your best candidate flag or PoC via submit_flag if you have one, " +
			"then provide a concise structured summary: (1) confirmed findings, (2) ruled-out paths, " +
			"(3) closest lead for the next round.",
		MaxTurns:      2,
		DisabledTools: []string{"Bash", "Write", "Edit", "MultiEdit", "Sleep"},
	}
}

func sanitizePathSegment(code string) string {
	s := strings.TrimSpace(code)
	if s == "" {
		return "challenge"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	res := b.String()
	if res == "." || res == ".." {
		return "challenge"
	}
	return res
}

// solveOne 处理一题：start → 等环境就绪 → 独立 WorkingDir 意图循环 + Settlement → 交 flag → 关环境。
// 环境一旦启动成功，无论后续成败都要关闭。
func (s *SolverSupervisor) solveOne(
	ctx context.Context,
	lane int,
	ch solver.ChallengeStatus,
	rcfg roundSettings,
	markHung func() bool,
) (err error) {
	code := ch.UniqueCode
	started, err := s.startEnvironment(ctx, lane, code)
	if err != nil || !started {
		if err != nil && !errors.Is(err, errEnvLimit) && !errors.Is(err, errAttemptOver) {
			s.recordNote(code, roundNote{Tier: 0})
		}
		return err
	}
	defer func() {
		_, cerr := s.cfg.Channel.Close(context.WithoutCancel(ctx), code)
		if cerr != nil {
			s.log.Printf("event=environment.close.failed lane=%d code=%q err=%q", lane, code, cerr.Error())
			if err == nil {
				err = cerr
			}
			return
		}
		s.log.Printf("event=environment.closed lane=%d code=%q", lane, code)
	}()

	cur, err := s.refreshChallenge(ctx, ch)
	if err != nil {
		s.log.Printf("event=challenge.pull.failed lane=%d code=%q err=%q", lane, code, err.Error())
		s.recordNote(code, roundNote{Tier: 0})
		return err
	}
	s.log.Printf("event=challenge.ready lane=%d code=%q difficulty=%q total_score=%d flags=%d completed=%t",
		lane, cur.UniqueCode, cur.Difficulty, cur.TotalScore, cur.FlagCount, cur.IsCompleted)
	if cur.IsCompleted {
		s.log.Printf("event=solve.skipped lane=%d reason=already_completed code=%q", lane, code)
		return nil
	}

	// P0-1：按题隔离 WorkingDir，每轮结束后清理防容器爆盘。
	workDir := filepath.Join(s.cfg.WorkDir, fmt.Sprintf("r%d-%s", rcfg.round, sanitizePathSegment(code)))
	if mkErr := os.MkdirAll(workDir, 0o755); mkErr != nil {
		s.log.Printf("event=workdir.failed lane=%d code=%q err=%q", lane, code, mkErr.Error())
		workDir = ""
	} else {
		if abs, aerr := filepath.Abs(workDir); aerr == nil {
			workDir = abs
		}
		defer func(dir string) { _ = os.RemoveAll(dir) }(workDir)
	}

	fi := s.attachChallengeFiles(ctx, cur)
	var prevNote *roundNote
	if rcfg.round > 0 {
		s.notesMu.Lock()
		if n, ok := s.notes[code]; ok {
			cp := n
			prevNote = &cp
		}
		s.notesMu.Unlock()
	}
	mandate := buildSolverMandate(cur, fi, prevNote)
	budget := NewSubmissionBudgetWithPoC(s.cfg.SubmitCap, s.cfg.PoCSubmitCap, s.cfg.SubmitInterval)
	sys := append([]string(nil), s.cfg.SystemPrompt...)
	if pp := posturePrompt(s.cfg.StrategyPosture); pp != "" {
		sys = append(sys, pp)
	}
	if s.kbTool != nil {
		sys = append(sys, kbSystemHint)
	}

	// M3 档 2：二轮高价值题（Tier 2–4）且 RaceForks > 1 时，共享同一已 Start 环境发起 K 路异构赛马。
	forks := 1
	if rcfg.round == 1 && s.cfg.RaceForks > 1 && prevNote != nil && prevNote.Tier >= 2 {
		forks = s.cfg.RaceForks
	}

	// P0-1 + P0-2：原生 MaxDuration + Settlement 优雅收尾；外层 loopCtx 保底取消；
	// 硬限不再直接 os.Exit(1) 连坐其他活跃路，而是放弃卡死路、全路卡死才兜底退出。
	loopCtx := ctx
	var cancelLoop context.CancelFunc
	var workDur time.Duration
	var settlement *harness.Settlement
	if rcfg.softDeadline > 0 {
		loopCtx, cancelLoop = context.WithTimeout(ctx, rcfg.softDeadline)
		defer cancelLoop()
		var settleDur time.Duration
		workDur, settleDur = s.splitDeadline(rcfg.softDeadline, rcfg.round)
		if settleDur > 0 {
			settlement = buildSettlement()
		}
	}

	type intentOut struct {
		res CoreResult
		err error
	}
	doneCh := make(chan intentOut, 1)
	if forks == 1 {
		extra := []tool.CoreTool{SubmitFlagTool(s.cfg.Channel, code, budget, s.log)}
		if s.kbTool != nil {
			extra = append(extra, s.kbTool)
		}
		go func() {
			r, e := RunIntent(loopCtx, CoreConfig{
				Provider:      rcfg.provider,
				SystemPrompt:  sys,
				ContextWindow: s.cfg.ContextWindow,
				ExtraTools:    extra,
				WorkingDir:    workDir,
				MaxDuration:   workDur,
				Settlement:    settlement,
			}, mandate)
			doneCh <- intentOut{res: r, err: e}
		}()
	} else {
		s.log.Printf("event=race.started lane=%d code=%q forks=%d", lane, code, forks)
		go func() {
			raceCtx, cancelRace := context.WithCancel(loopCtx)
			defer cancelRace()
			var won atomic.Bool
			sub := &firstWinSubmitter{
				inner:     s.cfg.Channel,
				wonAtomic: &won,
				onWin: func() {
					s.log.Printf("event=race.won lane=%d code=%q", lane, code)
					cancelRace()
				},
			}
			var rwg sync.WaitGroup
			var aggMu sync.Mutex
			var combined CoreResult
			var firstRunErr error
			var summaries []string

			for f := 1; f <= forks; f++ {
				rwg.Add(1)
				go func(forkID int) {
					defer rwg.Done()
					// 每路分叉独立 WorkingDir，结束后清理，防止互写 PoC。
					fDir := filepath.Join(s.cfg.WorkDir, fmt.Sprintf("r%d-%s-f%d", rcfg.round, sanitizePathSegment(code), forkID))
					if mkErr := os.MkdirAll(fDir, 0o755); mkErr != nil {
						fDir = ""
					} else {
						if abs, aerr := filepath.Abs(fDir); aerr == nil {
							fDir = abs
						}
						defer func(d string) { _ = os.RemoveAll(d) }(fDir)
					}
					fSys := append(append([]string(nil), sys...), raceForkHint(forkID))
					fExtra := []tool.CoreTool{SubmitFlagTool(sub, code, budget, s.log)}
					if s.kbTool != nil {
						fExtra = append(fExtra, s.kbTool)
					}
					r, e := RunIntent(raceCtx, CoreConfig{
						Provider:      rcfg.provider,
						SystemPrompt:  fSys,
						ContextWindow: s.cfg.ContextWindow,
						ExtraTools:    fExtra,
						WorkingDir:    fDir,
						MaxDuration:   workDur,
						Settlement:    settlement,
					}, mandate)

					aggMu.Lock()
					combined.Turns += r.Turns
					combined.Usage.InputTokens += r.Usage.InputTokens
					combined.Usage.OutputTokens += r.Usage.OutputTokens
					if r.Reason != "" && combined.Reason == "" {
						combined.Reason = r.Reason
					}
					if s := strings.TrimSpace(r.Summary); s != "" {
						summaries = append(summaries, s)
					}
					// 若因 First-Win 被 cancelRace 取消，不记为运行期错误。
					if e != nil && !won.Load() && firstRunErr == nil {
						firstRunErr = e
					}
					aggMu.Unlock()
				}(f)
			}
			rwg.Wait()
			combined.Summary = strings.Join(summaries, "\n\n")
			if won.Load() {
				firstRunErr = nil
			}
			doneCh <- intentOut{res: combined, err: firstRunErr}
		}()
	}

	var res CoreResult
	var runErr error
	if rcfg.softDeadline > 0 {
		hard := time.Duration(float64(rcfg.softDeadline) * hardDeadlineFactor)
		ht := time.NewTimer(hard)
		defer ht.Stop()
		select {
		case out := <-doneCh:
			res, runErr = out.res, out.err
		case <-ht.C:
			s.log.Printf("event=challenge.lane_hung lane=%d code=%q", lane, code)
			if cancelLoop != nil {
				cancelLoop()
			}
			s.recordNote(code, roundNote{Tier: 0})
			if markHung != nil && markHung() {
				s.log.Printf("event=challenge.hardkill lane=%d code=%q reason=all_lanes_hung", lane, code)
				if s.cfg.onAllLanesHung != nil {
					s.cfg.onAllLanesHung()
				} else {
					os.Exit(1)
				}
			}
			return errLaneHung
		}
	} else {
		out := <-doneCh
		res, runErr = out.res, out.err
	}

	s.usedTokens.Add(int64(res.Usage.InputTokens + res.Usage.OutputTokens))

	hitDeadline := false
	if runErr != nil && errors.Is(runErr, context.DeadlineExceeded) && ctx.Err() == nil {
		// C1 软限到点不是故障：部分结论照常走提交收尾。
		s.log.Printf("event=challenge.deadline lane=%d code=%q", lane, code)
		hitDeadline = true
		runErr = nil
	} else if res.Reason == string(harness.ReasonTimeout) {
		s.log.Printf("event=challenge.deadline lane=%d code=%q settled=true", lane, code)
		hitDeadline = true
	}
	s.log.Printf("event=intent.finished lane=%d code=%q turns=%d reason=%q in_tokens=%d out_tokens=%d",
		lane, code, res.Turns, res.Reason, res.Usage.InputTokens, res.Usage.OutputTokens)

	// 已通过 submit_flag 工具全部解出时直接收尾，不再重复提交 Summary 里的候选。
	if budget.Snapshot().Solved {
		return nil
	}

	candidates := solverFlagCandidates(res.Summary)
	accepted := 0
	if len(candidates) == 0 {
		if runErr != nil {
			s.log.Printf("event=flag.none lane=%d code=%q err=%q", lane, code, runErr.Error())
		} else {
			s.log.Printf("event=flag.none lane=%d code=%q", lane, code)
		}
		s.saveProgressNote(code, cur, budget.Snapshot(), res.Summary, hitDeadline, runErr != nil)
		if runErr != nil && ctx.Err() == nil {
			return runErr
		}
		return nil
	}

	for i, cand := range candidates {
		if budget.SeenPayload("", cand) {
			s.log.Printf("event=submit.local_dup lane=%d code=%q index=%d", lane, code, i)
			continue
		}
		if wait, ok := budget.Allow(time.Now()); !ok {
			s.log.Printf("event=submit.budget lane=%d code=%q cap=%d", lane, code, budget.CurrentCap())
			break
		} else if wait > 0 {
			if !sleepContext(ctx, wait) {
				return ctx.Err()
			}
		}
		out, serr := s.cfg.Channel.Submit(ctx, code, cand)
		if serr != nil {
			if ae, business := solverBusinessError(serr); business {
				// 404 题不在本 attempt、409 题未 start 或 attempt 已结束：换候选也没用。
				s.log.Printf("event=flag.submit.failed lane=%d code=%q index=%d status=%d", lane, code, i, ae.StatusCode)
				if ae.StatusCode == 409 && strings.Contains(ae.Body, invalidStateCode) {
					return errAttemptOver
				}
				if ae.StatusCode == 409 && strings.Contains(ae.Body, "duplicate") {
					budget.RecordPayload("", cand)
					// 幂等结论不占额度（hardening A3）：本次提交在 Commit 之前就返回了，
					// 没有可撤销的额度——绝不能在这里回退。
					s.log.Printf("event=flag.submit.duplicate lane=%d code=%q index=%d", lane, code, i)
					continue
				}
				break
			}
			s.log.Printf("event=flag.submit.failed lane=%d code=%q index=%d err=%q", lane, code, i, serr.Error())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.saveProgressNote(code, cur, budget.Snapshot(), res.Summary, hitDeadline, true)
			return serr
		}
		budget.RecordPayload("", cand)
		budget.Commit(time.Now())
		if isExitCodeReason(out.Message) && budget.PoCCap > 0 {
			budget.ExpandCap(budget.PoCCap)
		}
		budget.RecordOutcome(out.Correct, out.Message, out.HasProgress, out.CorrectFlagCount, out.TotalFlagCount)
		if !out.Correct {
			s.log.Printf("event=flag.rejected lane=%d code=%q index=%d status=%d", lane, code, i, out.StatusCode)
			continue
		}
		// 一题可声明多个 flag 槽：平台回的进度未满就继续交下一个候选。
		if out.HasProgress && out.CorrectFlagCount < out.TotalFlagCount {
			if out.HasMatchedIndex {
				s.log.Printf("event=flag.accepted lane=%d code=%q index=%d slot=%d progress=%d/%d",
					lane, code, i, out.MatchedFlagIndex, out.CorrectFlagCount, out.TotalFlagCount)
			} else {
				s.log.Printf("event=flag.accepted lane=%d code=%q index=%d progress=%d/%d",
					lane, code, i, out.CorrectFlagCount, out.TotalFlagCount)
			}
			accepted++
			continue
		}
		s.log.Printf("event=flag.accepted lane=%d code=%q index=%d candidates=%d", lane, code, i, len(candidates))
		return nil
	}
	if accepted > 0 {
		// 部分 flag 槽被接受但候选耗尽：这是部分完成，不是全部被拒。
		s.log.Printf("event=flag.partial code=%q accepted=%d lane=%d", code, accepted, lane)
		s.saveProgressNote(code, cur, budget.Snapshot(), res.Summary, hitDeadline, runErr != nil)
		if runErr != nil && ctx.Err() == nil {
			return runErr
		}
		return nil
	}
	s.log.Printf("event=flag.all_rejected code=%q candidates=%d lane=%d", code, len(candidates), lane)
	s.saveProgressNote(code, cur, budget.Snapshot(), res.Summary, hitDeadline, runErr != nil)
	if runErr != nil && ctx.Err() == nil {
		return runErr
	}
	return nil
}

func (s *SolverSupervisor) recordNote(code string, n roundNote) {
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	s.notes[code] = n
}

func (s *SolverSupervisor) saveProgressNote(code string, cur solver.ChallengeStatus, snap SubmitSnapshot, summary string, hitDeadline, hadErr bool) {
	if snap.Solved {
		return
	}
	tier := 1
	switch {
	case snap.PartialAccepted || cur.CorrectFlagCount > 0:
		tier = 4
	case snap.PoCSignal:
		tier = 3
	case hitDeadline:
		tier = 2
	case hadErr:
		tier = 0
	default:
		tier = 1
	}
	s.recordNote(code, roundNote{
		Tier:          tier,
		Summary:       truncateRunes(strings.TrimSpace(summary), handoffSummaryMaxRunes),
		RejectReasons: snap.RejectReasons,
	})
}

// startEnvironment 启动单题环境。返回 errEnvLimit 表示平台并发环境已满（由调度器退避重入队）。
// 503 resource_unavailable 是瞬时故障，退避后重试。
func (s *SolverSupervisor) startEnvironment(ctx context.Context, lane int, code string) (bool, error) {
	for attempt := 1; attempt <= startRetries; attempt++ {
		res, err := s.cfg.Channel.Start(ctx, code)
		if err == nil {
			s.log.Printf("event=environment.started lane=%d code=%q status=%d attempt=%d", lane, code, res.StatusCode, attempt)
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		ae, business := solverBusinessError(err)
		if !business {
			// B2：Start 超时＝结果未知（服务端可能已起环境），幂等重试一次；
			// 仍失败尽力 Close 回收孤儿，再弃题。
			if isTimeoutErr(err) && attempt == 1 {
				s.log.Printf("event=environment.start.retry lane=%d code=%q reason=timeout", lane, code)
				continue
			}
			s.reapEnvironment(ctx, code)
			s.log.Printf("event=environment.start.failed lane=%d code=%q err=%q", lane, code, err.Error())
			return false, err
		}
		switch ae.StatusCode {
		case 503:
			s.log.Printf("event=environment.start.retry lane=%d code=%q attempt=%d status=%d", lane, code, attempt, ae.StatusCode)
			if !sleepContext(ctx, s.cfg.PollInterval) {
				return false, ctx.Err()
			}
		case 409:
			if strings.Contains(ae.Body, envLimitCode) {
				s.log.Printf("event=solve.skipped lane=%d reason=environment_limit code=%q", lane, code)
				return false, errEnvLimit
			}
			if strings.Contains(ae.Body, invalidStateCode) {
				return false, errAttemptOver
			}
			s.log.Printf("event=environment.start.failed lane=%d code=%q status=%d", lane, code, ae.StatusCode)
			return false, err
		default:
			s.log.Printf("event=environment.start.failed lane=%d code=%q status=%d", lane, code, ae.StatusCode)
			return false, err
		}
	}
	s.log.Printf("event=solve.skipped lane=%d reason=resource_unavailable code=%q", lane, code)
	return false, nil
}

// reapEnvironment 尽力关闭一次可能已存在的环境（Start 超时后服务端状态未知、或启动孤儿回收）；
// 404/409 视为本来就没有，不算失败。
func (s *SolverSupervisor) reapEnvironment(ctx context.Context, code string) {
	if _, err := s.cfg.Channel.Close(context.WithoutCancel(ctx), code); err != nil {
		if ae, business := solverBusinessError(err); business && (ae.StatusCode == 404 || ae.StatusCode == 409) {
			s.log.Printf("event=environment.reaped code=%q absent=true", code)
			return
		}
		s.log.Printf("event=environment.reap.failed code=%q err=%q", code, err.Error())
		return
	}
	s.log.Printf("event=environment.reaped code=%q", code)
}

// isTimeoutErr 报告 err 是否请求级超时（ctx 截止或客户端超时）。
func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// refreshChallenge 在 start 之后重新拉题：start 的结果要回读才带环境地址与题面，
// container_status 还是 pending 时继续等。等满轮数仍 pending 就按现状返回，交给
// 模型在题面已知的情况下尝试。
func (s *SolverSupervisor) refreshChallenge(ctx context.Context, ch solver.ChallengeStatus) (solver.ChallengeStatus, error) {
	cur, err := s.cfg.Channel.Challenge(ctx, ch.UniqueCode)
	if err != nil {
		return ch, err
	}
	for round := 0; round < pollRounds && cur.ContainerStatus == "pending"; round++ {
		if !sleepContext(ctx, s.cfg.PollInterval) {
			return cur, ctx.Err()
		}
		next, err := s.cfg.Channel.Challenge(ctx, cur.UniqueCode)
		if err != nil {
			return cur, err
		}
		cur = next
	}
	return cur, nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// buildSolverMandate 把题面事实转成意图陈述；不提 token、不带题面原文以外的凭据。
// fi 描述可选的 files 材料；prevNote 为二轮轻量跨轮接力的首轮摘要与拒收原因（首轮为 nil）。
func buildSolverMandate(ch solver.ChallengeStatus, fi challengeFiles, prevNote *roundNote) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Solve the assigned CTF challenge %q.", ch.UniqueCode)
	if ch.Difficulty != "" {
		fmt.Fprintf(&b, " Difficulty: %s.", ch.Difficulty)
	}
	if ch.FlagCount > 0 {
		fmt.Fprintf(&b, " The challenge declares %d flag slot(s).", ch.FlagCount)
		if ch.CorrectFlagCount > 0 {
			fmt.Fprintf(&b, " %d slot(s) are already solved; recover the remaining ones.",
				ch.CorrectFlagCount)
		} else {
			b.WriteString(" Recover every slot and list each flag separately in your conclusion.")
		}
	}
	if d := strings.TrimSpace(ch.Description); d != "" {
		b.WriteString("\n\nChallenge description:\n")
		b.WriteString(d)
	}
	if st := strings.TrimSpace(fi.Statement); st != "" {
		b.WriteString("\n\nFull statement from the platform:\n")
		b.WriteString(truncateRunes(st, filesStatementMaxRunes))
	}
	if len(fi.Handouts) > 0 {
		b.WriteString("\n\nHandouts saved in the workspace (read them with file tools):\n")
		for _, p := range fi.Handouts {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	if len(ch.ContainerAddr) > 0 {
		b.WriteString("\n\nChallenge addresses: ")
		b.WriteString(strings.Join(ch.ContainerAddr, ", "))
	}
	if prevNote != nil && (prevNote.Summary != "" || len(prevNote.RejectReasons) > 0) {
		b.WriteString("\n\nPrevious round handoff (do not repeat failed attempts; build on confirmed leads):")
		if prevNote.Summary != "" {
			b.WriteString("\nSummary:\n")
			b.WriteString(prevNote.Summary)
		}
		if len(prevNote.RejectReasons) > 0 {
			b.WriteString("\nPreviously rejected platform reasons:\n")
			for _, r := range prevNote.RejectReasons {
				fmt.Fprintf(&b, "- %s\n", r)
			}
		}
	}
	return b.String()
}

// attachChallengeFiles 拉取并落盘一题的 files 材料。files 端点整体可选：
// Channel 未实现、清单为空、下载失败都只记日志，绝不阻断解题。
func (s *SolverSupervisor) attachChallengeFiles(ctx context.Context, ch solver.ChallengeStatus) challengeFiles {
	fc, ok := s.cfg.Channel.(FilesChannel)
	if !ok {
		return challengeFiles{}
	}
	code := ch.UniqueCode
	list, err := fc.FilesList(ctx, code)
	if err != nil {
		s.log.Printf("event=files.skipped code=%q err=%q", code, err.Error())
		return challengeFiles{}
	}
	if len(list) == 0 {
		s.log.Printf("event=files.empty code=%q", code)
		return challengeFiles{}
	}
	s.log.Printf("event=files.listed code=%q files=%d", code, len(list))

	var fi challengeFiles
	dir := filepath.Join(s.cfg.HandoutsDir, code)
	total := 0
	saved := 0
	gets := 0
	for _, f := range list {
		if ctx.Err() != nil {
			break
		}
		if f.Path == "" {
			continue
		}
		// gets 上限防止「全部下载失败的长清单」空转：失败项也计入预算。
		if saved >= filesMaxCount || gets >= filesMaxCount*2 {
			s.log.Printf("event=files.limit code=%q", code)
			break
		}
		gets++
		body, gerr := fc.FilesGet(ctx, code, f.Path)
		if gerr != nil {
			s.log.Printf("event=files.fetch.failed code=%q path=%q err=%q", code, f.Path, gerr.Error())
			continue
		}
		if total+len(body) > filesTotalBytes {
			s.log.Printf("event=files.limit code=%q reason=max_bytes", code)
			break
		}
		kind := strings.ToLower(f.Kind)
		// statement 识别三处线索任一命中即可：kind、name、path 本身。
		if fi.Statement == "" && (strings.Contains(kind, "statement") ||
			strings.Contains(strings.ToLower(f.Name), "statement") ||
			strings.Contains(strings.ToLower(filepath.Base(f.Path)), "statement")) {
			fi.Statement = string(body)
			s.log.Printf("event=files.statement code=%q bytes=%d", code, len(body))
			continue
		}
		name := filepath.Base(filepath.FromSlash(f.Path))
		if name == "" || name == "." || name == string(filepath.Separator) {
			continue
		}
		full := filepath.Join(dir, name)
		if werr := os.MkdirAll(filepath.Dir(full), 0o755); werr != nil {
			s.log.Printf("event=files.save.failed code=%q path=%q err=%q", code, f.Path, werr.Error())
			continue
		}
		if werr := os.WriteFile(full, body, 0o644); werr != nil {
			s.log.Printf("event=files.save.failed code=%q path=%q err=%q", code, f.Path, werr.Error())
			continue
		}
		total += len(body)
		saved++
		// 使用绝对路径，确保按题隔离的 WorkingDir 内模型工具可直接读取附件。
		displayPath := filepath.ToSlash(full)
		if abs, aerr := filepath.Abs(full); aerr == nil {
			displayPath = filepath.ToSlash(abs)
		}
		fi.Handouts = append(fi.Handouts, displayPath)
		s.log.Printf("event=files.saved code=%q file=%q bytes=%d", code, name, len(body))
	}
	return fi
}

// solverFlagPattern 与平台 dispatch 的默认兜底式一致；worker 拿不到题目的
// 自定义 flag_regex（那是本地库字段），这里只用通用形态收集候选。
var solverFlagPattern = regexp.MustCompile(`(?i)flag\{[^}\s]{1,200}\}`)

// solverFlagCandidates 从模型结论里提取 flag 候选：去重、按出现顺序、最多 5 个。
func solverFlagCandidates(text string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, m := range solverFlagPattern.FindAllString(text, 5) {
		if seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// truncateRunes 按 rune 截断，超出部分丢弃；多字节安全。
func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
