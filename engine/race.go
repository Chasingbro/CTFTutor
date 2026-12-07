package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrTooManyBranches 在赛马分支数超过 MaxRaceBranches 时返回。
var ErrTooManyBranches = errors.New("赛马分支数超过上限")

// ErrNoSolvers 在未提供任何 Solver 时返回。
var ErrNoSolvers = errors.New("未提供任何 Solver")

// RaceSpec 定义一次统一运行（单跑或并发赛马）的全部参数。
type RaceSpec struct {
	RunID          string
	TaskID         int64
	Title          string
	Description    string
	Category       string
	ConnectionInfo string
	WorkDir        string
	Solvers        []Solver
	BranchBudget   BudgetPolicy
	RaceBudget     BudgetPolicy // 可选：整组赛马总预算上限
	Verifier       FlagVerifier
	Hints          HintProvider
	Snapshotter    StateSnapshotter
	OnEvent        func(Event)
	// WallCheckInterval 控制墙钟预算检查频率，默认 1s（测试可调小）。
	WallCheckInterval time.Duration
}

// RaceResult 是一次单跑或赛马运行的最终结算。
type RaceResult struct {
	RunID          string      `json:"run_id"`
	TaskID         int64       `json:"task_id"`
	Solved         bool        `json:"solved"`
	Flag           string      `json:"flag,omitempty"`
	WinnerBranchID string      `json:"winner_branch_id,omitempty"`
	WinnerSolverID string      `json:"winner_solver_id,omitempty"`
	StopReason     StopReason  `json:"stop_reason"`
	Branches       []RunResult `json:"branches"`
	TotalTokens    int64       `json:"total_tokens"`
	TotalToolCalls int         `json:"total_tool_calls"`
	DurationMs     int64       `json:"duration_ms"`
}

// Orchestrator 是统一解题工作引擎的赛马与多策略编排器。
type Orchestrator struct{}

// NewOrchestrator 创建一个无状态编排器实例。
func NewOrchestrator() *Orchestrator {
	return &Orchestrator{}
}

// Run 执行一次单跑或并发赛马（Winner-Takes-All）：
// 任意分支经确定性 FlagVerifier 裁决命中后，立刻锁定胜者并广播取消其余分支。
func (o *Orchestrator) Run(ctx context.Context, spec RaceSpec) (RaceResult, error) {
	if len(spec.Solvers) == 0 {
		return RaceResult{}, ErrNoSolvers
	}
	if len(spec.Solvers) > MaxRaceBranches {
		return RaceResult{}, fmt.Errorf("%w: got %d, max %d", ErrTooManyBranches, len(spec.Solvers), MaxRaceBranches)
	}

	startedAt := time.Now()
	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()

	wallTick := spec.WallCheckInterval
	if wallTick <= 0 {
		wallTick = time.Second
	}

	emit := func(ev Event) {
		if ev.Timestamp.IsZero() {
			ev.Timestamp = time.Now()
		}
		if ev.RunID == "" {
			ev.RunID = spec.RunID
		}
		if spec.OnEvent != nil {
			spec.OnEvent(ev)
		}
	}

	// 可选的整组赛马总预算治理器
	var raceGov *BudgetGovernor
	if spec.RaceBudget.MaxTokens > 0 || spec.RaceBudget.MaxToolCalls > 0 || spec.RaceBudget.MaxWallTime > 0 {
		raceGov = NewBudgetGovernor(spec.RaceBudget,
			func(msg string, st BudgetState) {
				emit(Event{Type: EventBudgetWarn, Summary: "[赛马总预算] " + msg, Budget: &st})
			},
			func(reason StopReason, st BudgetState) {
				emit(Event{Type: EventBudgetStop, StopReason: reason, Summary: "[赛马总预算耗尽]", Budget: &st})
				raceCancel()
			},
		)
	}

	var (
		winMu          sync.Mutex
		winnerBranchID string
		winnerSolverID string
		winnerFlag     string
	)
	claimWinner := func(branchID, solverID, flag string) bool {
		winMu.Lock()
		defer winMu.Unlock()
		if winnerBranchID != "" {
			return false
		}
		winnerBranchID = branchID
		winnerSolverID = solverID
		winnerFlag = flag
		raceCancel()
		return true
	}
	hasWinner := func() bool {
		winMu.Lock()
		defer winMu.Unlock()
		return winnerBranchID != ""
	}

	results := make([]RunResult, len(spec.Solvers))
	var wg sync.WaitGroup

	for i, solver := range spec.Solvers {
		idx := i
		s := solver
		branchID := fmt.Sprintf("b%d-%s", idx+1, s.ID())

		policy := spec.BranchBudget
		if policy.MaxTokens == 0 && policy.MaxToolCalls == 0 && policy.MaxWallTime == 0 && policy.MaxConsecutiveStalls == 0 {
			if s.Kind() == SolverExternalCLI {
				policy = DefaultExternalCLIBudgetPolicy()
			} else if stratSpec, ok := GetStrategySpec(s.Strategy()); ok {
				policy = stratSpec.DefaultBudget
			} else {
				policy = DefaultBudgetPolicy()
			}
		}
		if s.Kind() == SolverExternalCLI {
			policy.TokensAvailable = false
		}

		branchCtx, branchCancel := context.WithCancel(raceCtx)
		branchGov := NewBudgetGovernor(policy,
			func(msg string, st BudgetState) {
				emit(Event{
					Type:       EventBudgetWarn,
					BranchID:   branchID,
					SolverID:   s.ID(),
					SolverKind: s.Kind(),
					Strategy:   s.Strategy(),
					Summary:    msg,
					Budget:     &st,
				})
			},
			func(reason StopReason, st BudgetState) {
				emit(Event{
					Type:       EventBudgetStop,
					BranchID:   branchID,
					SolverID:   s.ID(),
					SolverKind: s.Kind(),
					Strategy:   s.Strategy(),
					StopReason: reason,
					Summary:    fmt.Sprintf("触发早停: %s", reason),
					Budget:     &st,
				})
				branchCancel()
			},
		)

		sink := &branchSink{
			runID:       spec.RunID,
			taskID:      spec.TaskID,
			branchID:    branchID,
			solver:      s,
			branchGov:   branchGov,
			raceGov:     raceGov,
			verifier:    spec.Verifier,
			claimWinner: claimWinner,
			emit:        emit,
			ctx:         branchCtx,
		}

		var allowedTools []string
		if stratSpec, ok := GetStrategySpec(s.Strategy()); ok {
			allowedTools = append([]string(nil), stratSpec.AllowedTools...)
		}

		req := RunRequest{
			RunID:          spec.RunID,
			BranchID:       branchID,
			TaskID:         spec.TaskID,
			Title:          spec.Title,
			Description:    spec.Description,
			Category:       spec.Category,
			ConnectionInfo: spec.ConnectionInfo,
			Strategy:       s.Strategy(),
			AllowedTools:   allowedTools,
			WorkDir:        spec.WorkDir,
			Budget:         policy,
			Governor:       branchGov,
			Hints:          spec.Hints,
			Snapshotter:    spec.Snapshotter,
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer branchCancel()

			// 墙钟早停监控
			wallDone := make(chan struct{})
			go func() {
				ticker := time.NewTicker(wallTick)
				defer ticker.Stop()
				for {
					select {
					case <-wallDone:
						return
					case <-branchCtx.Done():
						return
					case <-ticker.C:
						branchGov.CheckWallTime()
						if raceGov != nil {
							raceGov.CheckWallTime()
						}
					}
				}
			}()

			bStart := time.Now()
			emit(Event{
				Type:       EventStarted,
				BranchID:   branchID,
				SolverID:   s.ID(),
				SolverKind: s.Kind(),
				Strategy:   s.Strategy(),
			})

			res, err := s.Run(branchCtx, req, sink)
			close(wallDone)

			res.BranchID = branchID
			res.SolverID = s.ID()
			res.SolverKind = s.Kind()
			if res.Strategy == "" {
				res.Strategy = s.Strategy()
			}
			res.DurationMs = time.Since(bStart).Milliseconds()
			res.Budget = branchGov.Snapshot()

			// 若分支在返回值中带了候选 flag 且尚未通过事件裁决，再走一次确定性裁决
			if !res.Solved && res.Flag != "" && spec.Verifier != nil && !hasWinner() {
				if matched, _, verr := spec.Verifier.VerifyFlag(context.Background(), spec.TaskID, res.Flag); verr == nil && matched {
					if claimWinner(branchID, s.ID(), res.Flag) {
						res.Solved = true
						res.StopReason = StopSolved
						emit(Event{
							Type:       EventSolved,
							BranchID:   branchID,
							SolverID:   s.ID(),
							SolverKind: s.Kind(),
							Strategy:   s.Strategy(),
							Flag:       res.Flag,
							StopReason: StopSolved,
							Budget:     &res.Budget,
						})
					}
				}
			}

			// 归一终态原因
			winMu.Lock()
			isWinner := winnerBranchID == branchID
			otherWon := winnerBranchID != "" && !isWinner
			winFlag := winnerFlag
			winMu.Unlock()

			switch {
			case isWinner:
				res.Solved = true
				res.Flag = winFlag
				res.StopReason = StopSolved
			case otherWon:
				res.Solved = false
				res.StopReason = StopRaceLost
			case branchGov.StopReason() != "":
				res.StopReason = branchGov.StopReason()
			case raceGov != nil && raceGov.StopReason() != "":
				res.StopReason = raceGov.StopReason()
			case ctx.Err() != nil:
				res.StopReason = StopCancelled
			case err != nil:
				res.StopReason = StopError
				res.Error = err.Error()
			case res.StopReason == "":
				res.StopReason = StopCompleted
			}

			emit(Event{
				Type:       EventFinished,
				BranchID:   branchID,
				SolverID:   s.ID(),
				SolverKind: s.Kind(),
				Strategy:   s.Strategy(),
				StopReason: res.StopReason,
				Summary:    res.Summary,
				Budget:     &res.Budget,
			})

			results[idx] = res
		}()
	}

	wg.Wait()

	out := RaceResult{
		RunID:          spec.RunID,
		TaskID:         spec.TaskID,
		Solved:         winnerBranchID != "",
		Flag:           winnerFlag,
		WinnerBranchID: winnerBranchID,
		WinnerSolverID: winnerSolverID,
		Branches:       results,
		DurationMs:     time.Since(startedAt).Milliseconds(),
	}
	for _, b := range results {
		out.TotalTokens += b.Budget.TokensUsed
		out.TotalToolCalls += b.Budget.ToolCalls
	}
	switch {
	case out.Solved:
		out.StopReason = StopSolved
	case raceGov != nil && raceGov.StopReason() != "":
		out.StopReason = raceGov.StopReason()
	case ctx.Err() != nil:
		out.StopReason = StopCancelled
	default:
		out.StopReason = StopCompleted
		// 若所有分支都因预算/早停结束，透出首个分支的早停原因
		allBudget := len(results) > 0
		for _, b := range results {
			if b.StopReason != StopBudgetTokens && b.StopReason != StopBudgetTools &&
				b.StopReason != StopBudgetWallTime && b.StopReason != StopStalledEarlyStop {
				allBudget = false
				break
			}
		}
		if allBudget {
			out.StopReason = results[0].StopReason
		}
	}

	return out, nil
}

type branchSink struct {
	runID       string
	taskID      int64
	branchID    string
	solver      Solver
	branchGov   *BudgetGovernor
	raceGov     *BudgetGovernor
	verifier    FlagVerifier
	claimWinner func(branchID, solverID, flag string) bool
	emit        func(Event)
	ctx         context.Context
}

func (s *branchSink) Emit(ev Event) {
	ev.RunID = s.runID
	ev.BranchID = s.branchID
	ev.SolverID = s.solver.ID()
	ev.SolverKind = s.solver.Kind()
	if ev.Strategy == "" {
		ev.Strategy = s.solver.Strategy()
	}

	if ev.Tokens > 0 {
		s.branchGov.RecordTokens(ev.Tokens)
		if s.raceGov != nil {
			s.raceGov.RecordTokens(ev.Tokens)
		}
	}
	switch ev.Type {
	case EventTool:
		s.branchGov.RecordToolCall()
		if s.raceGov != nil {
			s.raceGov.RecordToolCall()
		}
	case EventProgress:
		s.branchGov.RecordProgress()
		if s.raceGov != nil {
			s.raceGov.RecordProgress()
		}
	case EventFlagCandidate:
		if ev.Flag != "" && s.verifier != nil {
			matched, detail, err := s.verifier.VerifyFlag(s.ctx, s.taskID, ev.Flag)
			if err == nil && matched {
				if s.claimWinner(s.branchID, s.solver.ID(), ev.Flag) {
					st := s.branchGov.Snapshot()
					s.emit(Event{
						Type:       EventSolved,
						BranchID:   s.branchID,
						SolverID:   s.solver.ID(),
						SolverKind: s.solver.Kind(),
						Strategy:   s.solver.Strategy(),
						Flag:       ev.Flag,
						Summary:    detail,
						StopReason: StopSolved,
						Budget:     &st,
					})
				}
			}
		}
	}

	st := s.branchGov.Snapshot()
	ev.Budget = &st
	s.emit(ev)
}
