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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// Arena hosted_agent 的 solver supervisor（计划 §3.7）：worker 以 solver 模式
// 在平台 attempt 集群内运行，任务来源是 solver 面而不是平台内部意图队列。
// 生命周期：拉题单 → 逐题（start → 跑一次 agentcore 意图循环 → 交 flag → 关环境）
// → finish。平台不注入题目：一个容器负责整个 attempt，除非配置里限定了单题。
// 与 Supervisor 不共用：没有 slot/租约/意图回写，任务终态由平台判题，worker
// 只把候选交给平台，不写本地库（红线：不涉及本地 evaluation）。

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
	// handoutsDir 是附件落盘默认根；相对 worker 的工作目录，测试可经
	// SolverSupervisorConfig.HandoutsDir 注入临时目录。
	handoutsDir = "handouts"
)

// challengeFiles 是一题 files 端点可用的材料：statement 截断正文与落盘后的
// handout 相对路径清单。全零值表示没有可用材料，mandate 不加对应段落。
type challengeFiles struct {
	Statement string
	Handouts  []string
}

// 平台把并发环境上限、attempt 已结束等业务失败写在 4xx 正文里。
const (
	envLimitCode     = "environment_limit"
	invalidStateCode = "invalid_state"
)

// errAttemptOver 表示平台回「attempt 已结束」，继续处理剩余题目没有意义。
var errAttemptOver = errors.New("solver: attempt 已结束")

// SolverSupervisorConfig 是 solver 模式的运行配置。Provider 与 Channel 都由
// main 从环境构造后注入，supervisor 自己不看环境变量。
type SolverSupervisorConfig struct {
	// Challenge 非空时只处理这一题（interactive 模式按任务注入）；为空处理题单全部题目。
	Challenge     string
	Channel       SolverChannel
	Provider      llm.Provider
	SystemPrompt  []string
	ContextWindow int
	// Interactive 标记本容器由 CTFTutor 在本机 docker 里起（ARENA_INTERACTIVE=1），
	// 只影响启动日志里的归因字段，不改链路行为。
	Interactive bool
	// PollInterval 是等待题目环境就绪、以及 start 遇 503 重试的间隔；零值取 5s。
	PollInterval time.Duration
	// Log 为空时写 os.Stderr；日志一律单行、前缀 "arena-solver "，不含 token/flag。
	Log *log.Logger
	// HandoutsDir 是 files 附件的落盘根；空值取 handoutsDir（worker 工作目录内）。
	// 独立字段是为测试注入临时目录，线上不需要设置。
	HandoutsDir string
	// KBDir 是镜像内嵌技能 playbook 的目录；空值取 kbDefaultDir（/opt/arena/skills）。
	// 目录不存在时不注册 search_local_kb，行为与现状一致。
	KBDir string
	// BootRetries/BootInterval：首次拉题单的有界重试（hardening B3）；零值取 3 次/30s。
	BootRetries  int
	BootInterval time.Duration
	// BootRetriesSet 表示调用方已按预设 + env 解析出确定的 BootRetries（cmd 路径）。
	// 置位后 0 是显式值「不重试」，不再被补回缺省 3 次（hardening A7）。
	BootRetriesSet bool
	// Preset 是零值数值字段的兜底预设；零值（Name 为空）取 CyberArenaPreset。
	// cmd 按 CTF_WORKER_PRESET 传入，使兜底与实际选择的预设一致（hardening A8）。
	Preset solver.ArenaPreset
	// SubmitCap/SubmitInterval：per-challenge 提交预算（hardening A3）；
	// 工具提交与 supervisor 收尾提交共用。零值取预设缺省。
	SubmitCap      int
	SubmitInterval time.Duration
	// ChallengeSoftDeadline/Budget：单题软限与 attempt 总预算（hardening C1/C2）。
	ChallengeSoftDeadline time.Duration
	Budget                time.Duration
}

// startRetries 是 start 遇 503 resource_unavailable 时的总尝试次数；
// pollRounds 是等 container_status 离开 pending 的最大轮数。
const (
	startRetries = 6
	pollRounds   = 24

	// bootRetries/bootInterval 是首次拉题单的有界重试缺省（hardening B3）。
	bootRetries  = 3
	bootInterval = 30 * time.Second

	// hardDeadlineFactor 是单题硬限相对软限的倍数（hardening C1）。
	hardDeadlineFactor = 1.6
)

// SolverSupervisor 跑一次 solver 任务。
type SolverSupervisor struct {
	cfg SolverSupervisorConfig
	log *log.Logger
	// kbTool 非空表示镜像内嵌 playbook 可用，意图循环会附带 search_local_kb。
	kbTool tool.CoreTool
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
	if cfg.KBDir == "" {
		cfg.KBDir = kbDefaultDir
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
	if cfg.SubmitInterval <= 0 {
		cfg.SubmitInterval = preset.SubmitInterval
	}
	if cfg.ChallengeSoftDeadline <= 0 {
		cfg.ChallengeSoftDeadline = preset.ChallengeSoftDeadline
	}
	if cfg.Budget <= 0 {
		cfg.Budget = preset.DefaultBudget
	}
	kb := kbToolFor(cfg.KBDir)
	if kb != nil {
		logger.Printf("event=kb.ready dir=%q", cfg.KBDir)
	}
	return &SolverSupervisor{cfg: cfg, log: logger, kbTool: kb}, nil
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

// Run 执行完整链路。只有运行期故障（拉题单失败、模型循环错误、提交/关环境/
// finish 的传输错误）才返回 error；flag 被判 rejected、环境额度不足等属平台
// 业务结论，记日志不返回 error。单题失败不中断其余题目，attempt 已结束才停。
func (s *SolverSupervisor) Run(ctx context.Context) error {
	mode := "hosted"
	if s.cfg.Interactive {
		mode = "interactive"
	}
	s.log.Printf("event=solve.mode mode=%q", mode)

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
	list := s.selectChallenges(all)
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
	sweepDone := false
	for sweep := 0; sweep < 2 && !sweepDone; sweep++ {
		if sweep == 1 {
			// C3：二轮扫尾——预算剩余不足一个软限就不开第二轮。
			if remaining() < s.cfg.ChallengeSoftDeadline || ctx.Err() != nil {
				break
			}
			refreshed, rerr := s.cfg.Channel.ChallengeList(ctx)
			if rerr != nil {
				s.log.Printf("event=sweep.skipped err=%q", rerr.Error())
				break
			}
			s.log.Printf("event=sweep.round round=2 total=%d", len(refreshed))
			list = s.selectChallenges(refreshed)
		}
		for _, ch := range list {
			if ctx.Err() != nil {
				sweepDone = true
				break
			}
			if ch.IsCompleted {
				s.log.Printf("event=solve.skipped reason=already_completed code=%q", ch.UniqueCode)
				continue
			}
			// C2：剩余不足一个软限时不开新题，直接收尾 finish。
			if remaining() < s.cfg.ChallengeSoftDeadline {
				s.log.Printf("event=budget.exhausted remaining=%s", remaining())
				sweepDone = true
				break
			}
			if cerr := s.solveOne(ctx, ch); cerr != nil {
				if errors.Is(cerr, errAttemptOver) {
					s.log.Printf("event=attempt.over code=%q", ch.UniqueCode)
					over = true
					sweepDone = true
					break
				}
				if _, business := solverBusinessError(cerr); !business && firstErr == nil {
					firstErr = cerr
				}
			}
		}
	}
	// 被信号打断或平台已判定 attempt 结束时不调 finish：finish 会结束整个 attempt，
	// 这种时候是否收尾由平台决定。
	if ctx.Err() != nil || over {
		return nil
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

// solveOne 处理一题：start → 等环境就绪 → 意图循环 → 交 flag → 关环境。
// 环境一旦启动成功，无论后续成败都要关闭。
func (s *SolverSupervisor) solveOne(ctx context.Context, ch solver.ChallengeStatus) (err error) {
	code := ch.UniqueCode
	started, err := s.startEnvironment(ctx, code)
	if err != nil || !started {
		return err
	}
	defer func() {
		_, cerr := s.cfg.Channel.Close(context.WithoutCancel(ctx), code)
		if cerr != nil {
			s.log.Printf("event=environment.close.failed code=%q err=%q", code, cerr.Error())
			if err == nil {
				err = cerr
			}
			return
		}
		s.log.Printf("event=environment.closed code=%q", code)
	}()

	cur, err := s.refreshChallenge(ctx, ch)
	if err != nil {
		s.log.Printf("event=challenge.pull.failed code=%q err=%q", code, err.Error())
		return err
	}
	s.log.Printf("event=challenge.ready code=%q difficulty=%q total_score=%d flags=%d completed=%t",
		cur.UniqueCode, cur.Difficulty, cur.TotalScore, cur.FlagCount, cur.IsCompleted)
	if cur.IsCompleted {
		s.log.Printf("event=solve.skipped reason=already_completed code=%q", code)
		return nil
	}

	fi := s.attachChallengeFiles(ctx, cur)
	mandate := buildSolverMandate(cur, fi)
	budget := NewSubmissionBudget(s.cfg.SubmitCap, s.cfg.SubmitInterval)
	sys := s.cfg.SystemPrompt
	extra := []tool.CoreTool{SubmitFlagTool(s.cfg.Channel, code, budget, s.log)}
	if s.kbTool != nil {
		sys = append(append([]string{}, s.cfg.SystemPrompt...), kbSystemHint)
		extra = append(extra, s.kbTool)
	}

	// C1：单题软限——到点取消意图循环，收割部分候选照常提交（下一节）；
	// 硬限（软限 ×1.6）兜底杀进程，平台重启后从题单继续（attempt 服务端持续）。
	loopCtx := ctx
	var cancelLoop context.CancelFunc
	if s.cfg.ChallengeSoftDeadline > 0 {
		loopCtx, cancelLoop = context.WithTimeout(ctx, s.cfg.ChallengeSoftDeadline)
		defer cancelLoop()
		hard := time.Duration(float64(s.cfg.ChallengeSoftDeadline) * hardDeadlineFactor)
		hw := time.AfterFunc(hard, func() {
			s.log.Printf("event=challenge.hardkill code=%q", code)
			os.Exit(1)
		})
		defer hw.Stop()
	}
	res, runErr := RunIntent(loopCtx, CoreConfig{
		Provider:      s.cfg.Provider,
		SystemPrompt:  sys,
		ContextWindow: s.cfg.ContextWindow,
		ExtraTools:    extra,
	}, mandate)
	if runErr != nil && errors.Is(runErr, context.DeadlineExceeded) && ctx.Err() == nil {
		// C1 软限到点不是故障：部分结论照常走提交收尾。
		s.log.Printf("event=challenge.deadline code=%q", code)
		runErr = nil
	}
	s.log.Printf("event=intent.finished turns=%d reason=%q in_tokens=%d out_tokens=%d",
		res.Turns, res.Reason, res.Usage.InputTokens, res.Usage.OutputTokens)

	candidates := solverFlagCandidates(res.Summary)
	accepted := 0
	if len(candidates) == 0 {
		if runErr != nil {
			s.log.Printf("event=flag.none err=%q", runErr.Error())
		} else {
			s.log.Printf("event=flag.none")
		}
		if runErr != nil && ctx.Err() == nil {
			return runErr
		}
		return nil
	}

	for i, cand := range candidates {
		if wait, ok := budget.Allow(time.Now()); !ok {
			s.log.Printf("event=submit.budget code=%q cap=%d", code, budget.Cap)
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
				s.log.Printf("event=flag.submit.failed index=%d status=%d", i, ae.StatusCode)
				if ae.StatusCode == 409 && strings.Contains(ae.Body, invalidStateCode) {
					return errAttemptOver
				}
				if ae.StatusCode == 409 && strings.Contains(ae.Body, "duplicate") {
					// 幂等结论不占额度（hardening A3）：本次提交在 Commit 之前就返回了，
					// 没有可撤销的额度——绝不能在这里回退，否则会把此前真实提交占掉的
					// 额度退回来，工具与收尾的合计提交数就能超过 cap。
					s.log.Printf("event=flag.submit.duplicate index=%d", i)
					continue
				}
				break
			}
			s.log.Printf("event=flag.submit.failed index=%d err=%q", i, serr.Error())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return serr
		}
		budget.Commit(time.Now())
		if !out.Correct {
			s.log.Printf("event=flag.rejected index=%d status=%d", i, out.StatusCode)
			continue
		}
		// 一题可声明多个 flag 槽：平台回的进度未满就继续交下一个候选。
		// matched_flag_index 是平台给的槽位回执（可能缺失），缺失时按进度推断。
		if out.HasProgress && out.CorrectFlagCount < out.TotalFlagCount {
			if out.HasMatchedIndex {
				s.log.Printf("event=flag.accepted index=%d slot=%d progress=%d/%d",
					i, out.MatchedFlagIndex, out.CorrectFlagCount, out.TotalFlagCount)
			} else {
				s.log.Printf("event=flag.accepted index=%d progress=%d/%d",
					i, out.CorrectFlagCount, out.TotalFlagCount)
			}
			accepted++
			continue
		}
		s.log.Printf("event=flag.accepted index=%d candidates=%d", i, len(candidates))
		return nil
	}
	if accepted > 0 {
		// 部分 flag 槽被接受但候选耗尽：这是部分完成，不是全部被拒。
		s.log.Printf("event=flag.partial code=%q accepted=%d", code, accepted)
		if runErr != nil && ctx.Err() == nil {
			return runErr
		}
		return nil
	}
	s.log.Printf("event=flag.all_rejected code=%q candidates=%d", code, len(candidates))
	if runErr != nil && ctx.Err() == nil {
		return runErr
	}
	return nil
}

// startEnvironment 启动单题环境。started=false 且 err=nil 表示平台业务原因跳过
// 本题（环境额度已满）。503 resource_unavailable 是瞬时故障，退避后重试。
func (s *SolverSupervisor) startEnvironment(ctx context.Context, code string) (bool, error) {
	for attempt := 1; attempt <= startRetries; attempt++ {
		res, err := s.cfg.Channel.Start(ctx, code)
		if err == nil {
			s.log.Printf("event=environment.started code=%q status=%d attempt=%d", code, res.StatusCode, attempt)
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
				s.log.Printf("event=environment.start.retry code=%q reason=timeout", code)
				continue
			}
			s.reapEnvironment(ctx, code)
			s.log.Printf("event=environment.start.failed code=%q err=%q", code, err.Error())
			return false, err
		}
		switch ae.StatusCode {
		case 503:
			s.log.Printf("event=environment.start.retry code=%q attempt=%d status=%d", code, attempt, ae.StatusCode)
			if !sleepContext(ctx, s.cfg.PollInterval) {
				return false, ctx.Err()
			}
		case 409:
			if strings.Contains(ae.Body, envLimitCode) {
				s.log.Printf("event=solve.skipped reason=environment_limit code=%q", code)
				return false, nil
			}
			if strings.Contains(ae.Body, invalidStateCode) {
				return false, errAttemptOver
			}
			s.log.Printf("event=environment.start.failed code=%q status=%d", code, ae.StatusCode)
			return false, err
		default:
			s.log.Printf("event=environment.start.failed code=%q status=%d", code, ae.StatusCode)
			return false, err
		}
	}
	s.log.Printf("event=solve.skipped reason=resource_unavailable code=%q", code)
	return false, nil
}

// reapEnvironment 尽力关闭一次可能已存在的环境（Start 超时后服务端状态未知）；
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
// fi 描述可选的 files 材料：statement 截断正文与 handout 落盘路径。
func buildSolverMandate(ch solver.ChallengeStatus, fi challengeFiles) string {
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
		fi.Handouts = append(fi.Handouts, filepath.ToSlash(full))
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
