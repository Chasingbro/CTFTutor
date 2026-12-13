package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// parallelFakeChannel 支持并发测试的线程安全 fake solver 面。
type parallelFakeChannel struct {
	mu             sync.Mutex
	challenges     []solver.ChallengeStatus
	active         int
	peakActive     int
	startedOrder   []string
	reaped         []string
	closed         []string
	submits        map[string][]string
	finishCnt      int
	startHook      func(code string) error
	submitHook     func(code, flag string) (solver.ArenaSubmitResult, error)
	markSolvedOnOK bool
}

func newParallelFakeChannel(list []solver.ChallengeStatus) *parallelFakeChannel {
	cp := make([]solver.ChallengeStatus, len(list))
	copy(cp, list)
	return &parallelFakeChannel{
		challenges:     cp,
		submits:        make(map[string][]string),
		markSolvedOnOK: true,
	}
}

func (f *parallelFakeChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]solver.ChallengeStatus, len(f.challenges))
	copy(out, f.challenges)
	return out, nil
}

func (f *parallelFakeChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.challenges {
		if ch.UniqueCode == uniqueCode {
			if ch.Description == "" {
				ch.Description = "solve " + uniqueCode
			}
			return ch, nil
		}
	}
	return solver.ChallengeStatus{}, fmt.Errorf("unknown challenge %s", uniqueCode)
}

func (f *parallelFakeChannel) Start(ctx context.Context, uniqueCode string) (solver.StartResult, error) {
	if f.startHook != nil {
		if err := f.startHook(uniqueCode); err != nil {
			return solver.StartResult{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startedOrder = append(f.startedOrder, uniqueCode)
	f.active++
	if f.active > f.peakActive {
		f.peakActive = f.active
	}
	return solver.StartResult{StatusCode: 200}, nil
}

func (f *parallelFakeChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.mu.Lock()
	f.submits[uniqueCode] = append(f.submits[uniqueCode], flag)
	hook := f.submitHook
	f.mu.Unlock()

	if hook != nil {
		res, err := hook(uniqueCode, flag)
		if err == nil && res.Correct && f.markSolvedOnOK && (!res.HasProgress || res.CorrectFlagCount >= res.TotalFlagCount) {
			f.mu.Lock()
			for i := range f.challenges {
				if f.challenges[i].UniqueCode == uniqueCode {
					f.challenges[i].IsCompleted = true
				}
			}
			f.mu.Unlock()
		}
		return res, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markSolvedOnOK {
		for i := range f.challenges {
			if f.challenges[i].UniqueCode == uniqueCode {
				f.challenges[i].IsCompleted = true
			}
		}
	}
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
}

func (f *parallelFakeChannel) Close(ctx context.Context, uniqueCode string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, uniqueCode)
	if f.active > 0 {
		f.active--
	}
	for i := range f.challenges {
		if f.challenges[i].UniqueCode == uniqueCode {
			if isActiveContainerStatus(f.challenges[i].ContainerStatus) {
				f.reaped = append(f.reaped, uniqueCode)
				f.challenges[i].ContainerStatus = "stopped"
			}
		}
	}
	return 200, nil
}

func (f *parallelFakeChannel) Finish(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finishCnt++
	return 200, nil
}

// funcProvider 按请求回调生成流式回答，方便验证并发、工具、mandate、token 与 Settlement。
type funcProvider struct {
	fn func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error)
}

func (p funcProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, usage, err := p.fn(ctx, req)
	return msg, "end_turn", usage, err
}

func (p funcProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, usage, err := p.fn(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		hasTool := false
		for _, blk := range msg.Content {
			switch blk.Type {
			case llm.BlockText:
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: blk.Text}, nil) {
					return
				}
			case llm.BlockToolUse:
				hasTool = true
				if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: blk.ID, ToolName: blk.Name}, nil) {
					return
				}
				if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(blk.Input)}, nil) {
					return
				}
			}
		}
		stopReason := "end_turn"
		if hasTool {
			stopReason = "tool_use"
		}
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stopReason, Usage: usage}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func allMessagesText(req llm.CompletionRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		for _, blk := range m.Content {
			if blk.Type == llm.BlockText {
				b.WriteString(blk.Text)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

func lastUserText(req llm.CompletionRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != llm.RoleUser {
			continue
		}
		var b strings.Builder
		for _, blk := range req.Messages[i].Content {
			if blk.Type == llm.BlockText {
				b.WriteString(blk.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// P0-0 验收 1：启动存在 3 个遗留活跃孤儿环境 → 全部被 Close 回收，已完成题不误关。
func TestSolverSupervisorReapsOrphansOnBoot(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{
		{UniqueCode: "c-orphan-1", ContainerStatus: "running"},
		{UniqueCode: "c-orphan-2", ContainerStatus: "pending"},
		{UniqueCode: "c-orphan-3", ContainerStatus: "starting"},
		{UniqueCode: "c-done", ContainerStatus: "running", IsCompleted: true},
	})
	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:         ch,
		Provider:        textProvider{text: "flag{ok}"},
		Log:             log.New(&buf, "arena-solver ", 0),
		WorkDir:         t.TempDir(),
		PollInterval:    time.Millisecond,
		SubmitInterval:  time.Millisecond,
		EnvLimitBackoff: time.Millisecond,
		Concurrency:     2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.reaped) != 3 {
		t.Fatalf("expected 3 orphans reaped, got %v", ch.reaped)
	}
	for _, code := range ch.reaped {
		if code == "c-done" {
			t.Fatalf("completed challenge must not be reaped: %v", ch.reaped)
		}
	}
	if !strings.Contains(buf.String(), "event=environment.reaped") {
		t.Fatalf("missing environment.reaped log: %s", buf.String())
	}
}

// P0-0 验收 2：全员持续返回 409 environment_limit 时，禁止误调 Finish() 提前终结 attempt。
func TestSolverSupervisorAllEnvLimitSkipsFinish(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{
		{UniqueCode: "c-1"},
		{UniqueCode: "c-2"},
		{UniqueCode: "c-3"},
	})
	ch.startHook = func(code string) error {
		return &solver.ArenaError{StatusCode: 409, Body: `{"code":"environment_limit"}`}
	}
	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:         ch,
		Provider:        textProvider{text: "flag{never}"},
		Log:             log.New(&buf, "arena-solver ", 0),
		WorkDir:         t.TempDir(),
		PollInterval:    time.Millisecond,
		SubmitInterval:  time.Millisecond,
		EnvLimitBackoff: time.Millisecond,
		Concurrency:     3,
		Budget:          time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.finishCnt != 0 {
		t.Fatalf("409 environment_limit blocked all challenges, Finish must not be called; got %d", ch.finishCnt)
	}
	if !strings.Contains(buf.String(), "event=attempt.finish.skipped reason=environment_limit") {
		t.Fatalf("expected finish.skipped log: %s", buf.String())
	}
}

// P0-1 验收 1：3 路并发解 6 题，峰值并发 ≥2 且 ≤3，每题在独立 WorkingDir 写同名文件互不覆盖且结束后已清理。
func TestSolverSupervisorConcurrentPoolAndWorkDirIsolation(t *testing.T) {
	list := make([]solver.ChallengeStatus, 6)
	for i := range list {
		list[i] = solver.ChallengeStatus{UniqueCode: fmt.Sprintf("c-%02d", i+1)}
	}
	ch := newParallelFakeChannel(list)
	workRoot := t.TempDir()

	// 每个模型先用 Write 工具在各自 cwd 写 poc.txt，再用 Read 读回确认内容未被其他路覆盖。
	var turnMu sync.Mutex
	turns := map[string]int{}
	prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		time.Sleep(15 * time.Millisecond) // 制造并发重叠窗口
		text := allMessagesText(req)
		code := "unknown"
		for _, c := range list {
			if strings.Contains(text, c.UniqueCode) {
				code = c.UniqueCode
				break
			}
		}
		turnMu.Lock()
		turns[code]++
		step := turns[code]
		turnMu.Unlock()

		if step == 1 {
			args, _ := json.Marshal(map[string]any{"file_path": "poc.txt", "content": "owner:" + code})
			return llm.Message{
				Role: llm.RoleAssistant,
				Content: []llm.ContentBlock{{
					Type:  llm.BlockToolUse,
					ID:    "w-" + code,
					Name:  "Write",
					Input: args,
				}},
			}, llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
		}
		if step == 2 {
			args, _ := json.Marshal(map[string]any{"file_path": "poc.txt"})
			return llm.Message{
				Role: llm.RoleAssistant,
				Content: []llm.ContentBlock{{
					Type:  llm.BlockToolUse,
					ID:    "r-" + code,
					Name:  "Read",
					Input: args,
				}},
			}, llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
		}
		// 检查上一步 Read 结果里必须还是本路写入的 owner:<code>。
		var lastTool string
		lastMsg := req.Messages[len(req.Messages)-1]
		for _, blk := range lastMsg.Content {
			if blk.Type == llm.BlockToolResult {
				for _, sub := range blk.Content {
					lastTool += sub.Text
				}
			}
		}
		if !strings.Contains(lastTool, "owner:"+code) {
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{llm.TextBlock("COLLISION: " + lastTool)},
			}, llm.Usage{}, nil
		}
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("flag{" + code + "}")},
		}, llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
	}}

	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              prov,
		Log:                   log.New(&buf, "arena-solver ", 0),
		WorkDir:               workRoot,
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		EnvLimitBackoff:       time.Millisecond,
		Concurrency:           3,
		ChallengeSoftDeadline: 5 * time.Second,
		Budget:                time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.peakActive < 2 || ch.peakActive > 3 {
		t.Fatalf("expected peak concurrent envs in [2,3], got %d", ch.peakActive)
	}
	if len(ch.submits) != 6 {
		t.Fatalf("expected all 6 challenges solved without collision, submits=%v", ch.submits)
	}
	// 验证按题隔离的 workDir 均已被清理。
	entries, err := os.ReadDir(workRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("workDir must be cleaned after round, remaining: %v", entries)
	}
}

// uncancelableHangProvider 模拟底层子进程/调用卡死不响应 ctx 取消，直到 release 被关闭。
type uncancelableHangProvider struct {
	hangCode string
	release  chan struct{}
}

func (p uncancelableHangProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "end_turn", llm.Usage{}, nil
}

func (p uncancelableHangProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		first := allMessagesText(req)
		if strings.Contains(first, p.hangCode) {
			<-p.release
			yield(llm.StreamEvent{}, context.DeadlineExceeded)
			return
		}
		time.Sleep(20 * time.Millisecond)
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "flag{healthy_lane}"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

// P0-1 验收 2：单路硬限卡死只放弃该路，不连坐另一路；全路卡死才触发 onAllLanesHung。
func TestSolverSupervisorLaneHungIsolation(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	ch := newParallelFakeChannel([]solver.ChallengeStatus{
		{UniqueCode: "c-hang"},
		{UniqueCode: "c-ok"},
	})
	var allHungCalled atomic.Int32
	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              uncancelableHangProvider{hangCode: "c-hang", release: release},
		Log:                   log.New(&buf, "arena-solver ", 0),
		WorkDir:               t.TempDir(),
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		EnvLimitBackoff:       time.Millisecond,
		Concurrency:           2,
		ChallengeSoftDeadline: 80 * time.Millisecond,
		SweepSoftDeadline:     time.Hour, // 关二轮聚焦单轮隔离
		Budget:                5 * time.Second,
		onAllLanesHung:        func() { allHungCalled.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if allHungCalled.Load() != 0 {
		t.Fatalf("single hung lane must not trigger all-lanes hardkill, got %d", allHungCalled.Load())
	}
	if len(ch.submits["c-ok"]) != 1 || ch.submits["c-ok"][0] != "flag{healthy_lane}" {
		t.Fatalf("healthy lane must finish normally: submits=%v", ch.submits)
	}
	if !strings.Contains(buf.String(), `event=challenge.lane_hung`) {
		t.Fatalf("expected challenge.lane_hung log: %s", buf.String())
	}
}

func TestSolverSupervisorAllLanesHungTriggersHardkill(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	ch := newParallelFakeChannel([]solver.ChallengeStatus{{UniqueCode: "c-hang"}})
	var allHungCalled atomic.Int32
	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              uncancelableHangProvider{hangCode: "c-hang", release: release},
		Log:                   log.New(&buf, "arena-solver ", 0),
		WorkDir:               t.TempDir(),
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		Concurrency:           1,
		ChallengeSoftDeadline: 60 * time.Millisecond,
		SweepSoftDeadline:     time.Hour,
		Budget:                5 * time.Second,
		onAllLanesHung:        func() { allHungCalled.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sup.Run(context.Background())
	if allHungCalled.Load() != 1 {
		t.Fatalf("all lanes hung must trigger hardkill hook once, got %d", allHungCalled.Load())
	}
	if !strings.Contains(buf.String(), "reason=all_lanes_hung") {
		t.Fatalf("expected all_lanes_hung log: %s", buf.String())
	}
}

// P0-1 验收 3：TokenBudget 达软上限后停止派发新题并正常 Finish。
func TestSolverSupervisorTokenBudgetStopsNewClaims(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{
		{UniqueCode: "c-1"},
		{UniqueCode: "c-2"},
		{UniqueCode: "c-3"},
	})
	prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("flag{tok}")},
		}, llm.Usage{InputTokens: 400, OutputTokens: 200}, nil
	}}
	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:         ch,
		Provider:        prov,
		Log:             log.New(&buf, "arena-solver ", 0),
		WorkDir:         t.TempDir(),
		PollInterval:    time.Millisecond,
		SubmitInterval:  time.Millisecond,
		Concurrency:     1,
		TokenBudget:     1000, // 每题 600，跑 2 题后 1200 >= 1000，第 3 题不开
		Budget:          time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.startedOrder) != 2 {
		t.Fatalf("expected only 2 challenges started before token budget exhausted, got %v", ch.startedOrder)
	}
	if ch.finishCnt != 1 {
		t.Fatalf("expected Finish called once, got %d", ch.finishCnt)
	}
	if !strings.Contains(buf.String(), "event=token_budget.exhausted") {
		t.Fatalf("expected token_budget.exhausted log: %s", buf.String())
	}
}

// P0-2 验收 1：MaxDuration 到点触发 Settlement，隐藏 Bash 保留 submit_flag。
func TestSolverSupervisorSettlementHidesBashKeepsSubmitFlag(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{{UniqueCode: "c-settle"}})
	ch.submitHook = func(code, flag string) (solver.ArenaSubmitResult, error) {
		if flag == "flag{settled_ok}" {
			return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
		}
		// 首次 submit_flag 跨越 MaxDuration（250ms）后正常返回，在回合边界触发 Settlement。
		time.Sleep(280 * time.Millisecond)
		return solver.ArenaSubmitResult{StatusCode: 200, Correct: false, Message: "wrong"}, nil
	}
	var sawSettlement bool
	var settleHadBash, settleHadSubmit bool
	var calls int
	prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		calls++
		if calls == 1 {
			args, _ := json.Marshal(map[string]any{"flag": "flag{try1}"})
			return llm.Message{
				Role: llm.RoleAssistant,
				Content: []llm.ContentBlock{{
					Type:  llm.BlockToolUse,
					ID:    "sub-1",
					Name:  "submit_flag",
					Input: args,
				}},
			}, llm.Usage{}, nil
		}
		if strings.Contains(lastUserText(req), "Time budget for this challenge is almost exhausted") {
			sawSettlement = true
			for _, ts := range req.Tools {
				if ts.Name == "Bash" {
					settleHadBash = true
				}
				if ts.Name == "submit_flag" {
					settleHadSubmit = true
				}
			}
		}
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("flag{settled_ok}")},
		}, llm.Usage{}, nil
	}}

	var buf bytes.Buffer
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              prov,
		Log:                   log.New(&buf, "arena-solver ", 0),
		WorkDir:               t.TempDir(),
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		Concurrency:           1,
		ChallengeSoftDeadline: 500 * time.Millisecond,
		SettlementDuration:    250 * time.Millisecond, // clamped to 125ms → MaxDuration = 375ms? 用 200ms → MaxDuration = 300ms? 改 450ms/200ms
		SettlementSet:         true,
		SweepSoftDeadline:     time.Hour,
		Budget:                time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	// soft=500ms, settlement=200ms (< 250ms 不夹逼) → MaxDuration=300ms；让 submitHook 睡 320ms 稳稳跨界。
	sup.cfg.SettlementDuration = 200 * time.Millisecond
	ch.submitHook = func(code, flag string) (solver.ArenaSubmitResult, error) {
		if flag == "flag{settled_ok}" {
			return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
		}
		time.Sleep(330 * time.Millisecond)
		return solver.ArenaSubmitResult{StatusCode: 200, Correct: false, Message: "wrong"}, nil
	}

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawSettlement {
		t.Fatalf("expected Settlement prompt to be injected; calls=%d logs=%s", calls, buf.String())
	}
	if settleHadBash {
		t.Fatal("Bash must be disabled during Settlement")
	}
	if !settleHadSubmit {
		t.Fatal("submit_flag must remain enabled during Settlement")
	}
	got := ch.submits["c-settle"]
	if len(got) != 2 || got[1] != "flag{settled_ok}" {
		t.Fatalf("settled flag not submitted: %v", ch.submits)
	}
}

// P0-2 验收 2：轻量跨轮接力（首轮摘要 + 拒收原因进二轮 mandate）+ SweepProvider 二轮路由。
func TestSolverSupervisorSweepHandoffAndSweepProvider(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{{UniqueCode: "c-hard"}})
	ch.submitHook = func(code, flag string) (solver.ArenaSubmitResult, error) {
		if flag == "flag{round2}" {
			return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
		}
		return solver.ArenaSubmitResult{
			StatusCode: 200,
			Correct:    false,
			Message:    "vul_exit_code=0, fix_exit_code=0",
		}, nil
	}
	round1Prov := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("Found overflow in parse_hdr. Trying flag{round1}")},
		}, llm.Usage{}, nil
	}}
	var sweepCalled bool
	var sweepMandate string
	sweepProv := funcProvider{fn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
		sweepCalled = true
		sweepMandate = lastUserText(req)
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("flag{round2}")},
		}, llm.Usage{}, nil
	}}

	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:               ch,
		Provider:              round1Prov,
		SweepProvider:         sweepProv,
		WorkDir:               t.TempDir(),
		PollInterval:          time.Millisecond,
		SubmitInterval:        time.Millisecond,
		Concurrency:           1,
		ChallengeSoftDeadline: time.Minute,
		SweepSoftDeadline:     2 * time.Minute,
		Budget:                time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sweepCalled {
		t.Fatal("expected SweepProvider to be called in round 2")
	}
	for _, want := range []string{"Previous round handoff", "Found overflow in parse_hdr", "vul_exit_code=0, fix_exit_code=0"} {
		if !strings.Contains(sweepMandate, want) {
			t.Fatalf("sweep mandate missing %q:\n%s", want, sweepMandate)
		}
	}
}

// P1-1 验收：5 档进度信号驱动扫尾轮严格按 Tier 4→3→2→1→0 降序排列。
func TestSolverSupervisorSweepOrdersByProgressTier(t *testing.T) {
	ch := newParallelFakeChannel([]solver.ChallengeStatus{
		{UniqueCode: "c-tier0"},
		{UniqueCode: "c-tier1"},
		{UniqueCode: "c-tier2"},
		{UniqueCode: "c-tier3"},
		{UniqueCode: "c-tier4", FlagCount: 2},
	})
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel:        ch,
		Provider:       textProvider{text: "no flag"},
		WorkDir:        t.TempDir(),
		PollInterval:   time.Millisecond,
		SubmitInterval: time.Millisecond,
		Concurrency:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 直接写入首轮 5 档进度记录，验证 sortForSweep 严格按 4→3→2→1→0 排序。
	sup.recordNote("c-tier0", roundNote{Tier: 0})
	sup.recordNote("c-tier1", roundNote{Tier: 1})
	sup.recordNote("c-tier2", roundNote{Tier: 2})
	sup.recordNote("c-tier3", roundNote{Tier: 3})
	sup.recordNote("c-tier4", roundNote{Tier: 4})

	sorted := sup.sortForSweep(ch.challenges)
	want := []string{"c-tier4", "c-tier3", "c-tier2", "c-tier1", "c-tier0"}
	for i, w := range want {
		if sorted[i].UniqueCode != w {
			t.Fatalf("pos %d = %s, want %s (full=%v)", i, sorted[i].UniqueCode, w, sorted)
		}
	}
}

// 确认 attachChallengeFiles 返回绝对路径，保证隔离 WorkingDir 内可访问。
func TestAttachChallengeFilesAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	ch := &filesChannel{
		fakeSolverChannel: fakeSolverChannel{submitOK: true},
		files:             []solver.ChallengeFile{{Path: "bin/chall", Kind: "handout"}},
		bodies:            map[string]string{"bin/chall": "ELF"},
	}
	sup, _ := newTestSolverSupervisorDir(t, ch, textProvider{text: "flag{ok}"}, dir, "c-06")
	fi := sup.attachChallengeFiles(context.Background(), solver.ChallengeStatus{UniqueCode: "c-06"})
	if len(fi.Handouts) != 1 || !filepath.IsAbs(filepath.FromSlash(fi.Handouts[0])) {
		t.Fatalf("expected absolute handout path, got %v", fi.Handouts)
	}
}
