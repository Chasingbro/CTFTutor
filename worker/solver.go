package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// Arena hosted_agent 的 solver supervisor（计划 §3.7）：worker 以 solver 模式
// 在平台 attempt 集群内运行，任务来源是 solver 面而不是平台内部意图队列。
// 生命周期：拉本题状态 → 跑一次 agentcore 意图循环 → 交 flag → 关环境 → 退出。
// 与 Supervisor 不共用：没有 slot/租约/意图回写，任务终态由平台判题，worker
// 只把候选交给平台，不写本地库（红线：不涉及本地 evaluation）。

// SolverChannel 是 worker 对平台 solver 面的最小依赖；platform/solver.Arena 实现。
type SolverChannel interface {
	Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error)
	Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error)
	Close(ctx context.Context, uniqueCode string) (int, error)
}

// SolverSupervisorConfig 是 solver 模式的运行配置。Provider 与 Channel 都由
// main 从环境构造后注入，supervisor 自己不看环境变量。
type SolverSupervisorConfig struct {
	Challenge     string
	Channel       SolverChannel
	Provider      llm.Provider
	SystemPrompt  []string
	ContextWindow int
	// Interactive 标记本容器由 CTFTutor 在本机 docker 里起（ARENA_INTERACTIVE=1），
	// 只影响启动日志里的归因字段，不改链路行为。
	Interactive bool
	// Log 为空时写 os.Stderr；日志一律单行、前缀 "arena-solver "，不含 token/flag。
	Log *log.Logger
}

// SolverSupervisor 跑一次 solver 任务。
type SolverSupervisor struct {
	cfg SolverSupervisorConfig
	log *log.Logger
}

// SolverSystemPrompt 是 solver 模式的固定系统提示词：模型只负责解题并在最终
// 回答里给出 flag 形态的结论，交 flag 由 supervisor 程序化完成。
var SolverSystemPrompt = []string{
	"You are an autonomous CTF solver running inside an isolated challenge container. " +
		"Investigate the assigned challenge with local tools, and finish with a concise conclusion " +
		"that contains the recovered flag in its exact platform form (for example flag{...}). " +
		"Do not invent a flag: if it cannot be recovered, say so explicitly.",
}

// NewSolverSupervisor 校验必需依赖后构造 supervisor；缺项属配置问题，调用方按
// 退出码 2 处理。
func NewSolverSupervisor(cfg SolverSupervisorConfig) (*SolverSupervisor, error) {
	if strings.TrimSpace(cfg.Challenge) == "" {
		return nil, fmt.Errorf("solver: 缺少题目 unique_code")
	}
	if cfg.Channel == nil {
		return nil, fmt.Errorf("solver: 缺少 solver 面通道")
	}
	if cfg.Provider == nil {
		return nil, fmt.Errorf("solver: 缺少模型 provider")
	}
	if len(cfg.SystemPrompt) == 0 {
		cfg.SystemPrompt = SolverSystemPrompt
	}
	logger := cfg.Log
	if logger == nil {
		logger = log.New(os.Stderr, "arena-solver ", log.LstdFlags|log.LUTC)
	}
	return &SolverSupervisor{cfg: cfg, log: logger}, nil
}

// Run 执行完整链路。只有运行期故障（拉题失败、模型循环错误、提交传输错误、
// 关闭环境失败）才返回 error；flag 被判 rejected 属正常结果，不返回 error。
// 环境关闭一旦拿到题目就必须执行，因此用 defer 兜住提前返回的路径。
func (s *SolverSupervisor) Run(ctx context.Context) (err error) {
	mode := "hosted"
	if s.cfg.Interactive {
		mode = "interactive"
	}
	s.log.Printf("event=solve.mode mode=%q", mode)
	ch, err := s.cfg.Channel.Challenge(ctx, s.cfg.Challenge)
	if err != nil {
		s.log.Printf("event=challenge.pull.failed code=%q err=%q", s.cfg.Challenge, err.Error())
		return err
	}
	s.log.Printf("event=challenge.ready code=%q difficulty=%q total_score=%d flags=%d completed=%t",
		ch.UniqueCode, ch.Difficulty, ch.TotalScore, ch.FlagCount, ch.IsCompleted)

	// 题目已领到手：无论后续成败都要还环境（平台 attempt 侧按 unique_code 关闭）。
	defer func() {
		code, cerr := s.cfg.Channel.Close(context.WithoutCancel(ctx), s.cfg.Challenge)
		if cerr != nil {
			s.log.Printf("event=environment.close.failed code=%q err=%q", s.cfg.Challenge, cerr.Error())
			if err == nil {
				err = cerr
			}
			return
		}
		s.log.Printf("event=environment.closed code=%q status=%d", s.cfg.Challenge, code)
	}()

	if ch.IsCompleted {
		s.log.Printf("event=solve.skipped reason=already_completed code=%q", s.cfg.Challenge)
		return nil
	}

	mandate := buildSolverMandate(ch)
	res, runErr := RunIntent(ctx, CoreConfig{
		Provider:      s.cfg.Provider,
		SystemPrompt:  s.cfg.SystemPrompt,
		ContextWindow: s.cfg.ContextWindow,
	}, mandate)
	s.log.Printf("event=intent.finished turns=%d reason=%q in_tokens=%d out_tokens=%d",
		res.Turns, res.Reason, res.Usage.InputTokens, res.Usage.OutputTokens)

	candidates := solverFlagCandidates(res.Summary)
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
		out, serr := s.cfg.Channel.Submit(ctx, s.cfg.Challenge, cand)
		if serr != nil {
			s.log.Printf("event=flag.submit.failed index=%d err=%q", i, serr.Error())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return serr
		}
		if out.Correct {
			s.log.Printf("event=flag.accepted index=%d candidates=%d", i, len(candidates))
			return nil
		}
		s.log.Printf("event=flag.rejected index=%d status=%d", i, out.StatusCode)
	}
	s.log.Printf("event=flag.all_rejected candidates=%d", len(candidates))
	if runErr != nil && ctx.Err() == nil {
		return runErr
	}
	return nil
}

// buildSolverMandate 把题面事实转成意图陈述；不提 token、不带题面原文以外的凭据。
func buildSolverMandate(ch solver.ChallengeStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Solve the assigned CTF challenge %q.", ch.UniqueCode)
	if ch.Difficulty != "" {
		fmt.Fprintf(&b, " Difficulty: %s.", ch.Difficulty)
	}
	if ch.FlagCount > 0 {
		fmt.Fprintf(&b, " The challenge has %d flag(s).", ch.FlagCount)
	}
	if d := strings.TrimSpace(ch.Description); d != "" {
		b.WriteString("\n\nChallenge description:\n")
		b.WriteString(d)
	}
	if len(ch.ContainerAddr) > 0 {
		b.WriteString("\n\nChallenge addresses: ")
		b.WriteString(strings.Join(ch.ContainerAddr, ", "))
	}
	return b.String()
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
