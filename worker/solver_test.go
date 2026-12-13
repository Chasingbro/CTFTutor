package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fmt"
	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// fakeSolverChannel 记录 solver 面调用顺序；行为由字段驱动。
type fakeSolverChannel struct {
	mu           sync.Mutex
	challengeErr error
	listErr      error
	submitOK     bool
	submitErr    error
	closeErr     error
	finishErr    error
	challenge    solver.ChallengeStatus
	// afterStart 是 start 之后返回的题目状态（用于 pending 轮询）。
	afterStart *solver.ChallengeStatus
	// solved 在成功提交后置位（模拟服务端完成标记，供 C3 扫尾重拉）。
	solved   bool
	startErr error
	// progress 依次作为每次 submit 的返回；用完后回落到 submitOK。
	progress []solver.ArenaSubmitResult

	calls    []string
	submits  []string
	closeCnt int
}

func (f *fakeSolverChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "challenge")
	if f.challengeErr != nil {
		return solver.ChallengeStatus{}, f.challengeErr
	}
	ch := f.challenge
	if f.afterStart != nil {
		ch = *f.afterStart
	}
	if ch.UniqueCode == "" {
		ch.UniqueCode = uniqueCode
		ch.Description = "find the flag in the web app"
		ch.FlagCount = 1
	}
	return ch, nil
}

func (f *fakeSolverChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "challenges")
	if f.listErr != nil {
		return nil, f.listErr
	}
	ch := f.challenge
	if ch.UniqueCode == "" {
		ch = solver.ChallengeStatus{UniqueCode: "c-06"}
	}
	// C3 扫尾会重拉题单：成功提交后持久置完成位（模拟服务端）。
	ch.IsCompleted = ch.IsCompleted || f.solved
	return []solver.ChallengeStatus{ch}, nil
}

func (f *fakeSolverChannel) Start(ctx context.Context, uniqueCode string) (solver.StartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start")
	if f.startErr != nil {
		if ctx.Err() != nil {
			return solver.StartResult{}, ctx.Err()
		}
		return solver.StartResult{}, f.startErr
	}
	return solver.StartResult{StatusCode: 200}, nil
}

func (f *fakeSolverChannel) Finish(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "finish")
	return 200, f.finishErr
}

func (f *fakeSolverChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "submit")
	if f.submitErr != nil {
		return solver.ArenaSubmitResult{}, f.submitErr
	}
	f.submits = append(f.submits, flag)
	if len(f.progress) > 0 {
		out := f.progress[0]
		f.progress = f.progress[1:]
		if out.Correct {
			f.challenge.IsCompleted = true
		}
		return out, nil
	}
	if f.submitOK {
		f.solved = true
	}
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: f.submitOK}, nil
}

func (f *fakeSolverChannel) Close(ctx context.Context, uniqueCode string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "close")
	f.closeCnt++
	return 200, f.closeErr
}

// multiChallengeChannel 是一份多题题单：记录每题是否被解、被关，以及 attempt 是否 finish。
type multiChallengeChannel struct {
	fakeSolverChannel
	list     []solver.ChallengeStatus
	done     []string
	finished int
}

func (f *multiChallengeChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "challenges")
	out := make([]solver.ChallengeStatus, len(f.list))
	copy(out, f.list)
	return out, nil
}

func (f *multiChallengeChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.list {
		if ch.UniqueCode == uniqueCode {
			ch.Description = "find the flag"
			return ch, nil
		}
	}
	return solver.ChallengeStatus{}, errors.New("challenge not in list")
}

func (f *multiChallengeChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, uniqueCode)
	for i := range f.list {
		if f.list[i].UniqueCode == uniqueCode {
			f.list[i].IsCompleted = true
		}
	}
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
}

func (f *multiChallengeChannel) Finish(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished++
	return 200, nil
}

func (f *multiChallengeChannel) solved() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.done))
	copy(out, f.done)
	return out
}

// textProvider 返回固定文本（无工具调用），驱动 agentcore 循环完成。
type textProvider struct {
	text string
	err  error
}

func (p textProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.text)}}, "stop", llm.Usage{}, nil
}

func (p textProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if p.err != nil {
			yield(llm.StreamEvent{}, p.err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: p.text}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func newTestSolverSupervisor(t *testing.T, ch SolverChannel, prov llm.Provider) (*SolverSupervisor, *bytes.Buffer) {
	t.Helper()
	return newTestSolverSupervisorWith(t, ch, prov, "c-06")
}

func newTestSolverSupervisorWith(t *testing.T, ch SolverChannel, prov llm.Provider, challenge string) (*SolverSupervisor, *bytes.Buffer) {
	t.Helper()
	return newTestSolverSupervisorDir(t, ch, prov, "", challenge)
}

// newTestSolverSupervisorDir 允许注入附件落盘目录；dir 为空时走默认值。
func newTestSolverSupervisorDir(t *testing.T, ch SolverChannel, prov llm.Provider, dir, challenge string) (*SolverSupervisor, *bytes.Buffer) {
	t.Helper()
	buf := &bytes.Buffer{}
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Challenge:    challenge,
		Channel:      ch,
		Provider:     prov,
		Log:          log.New(buf, "arena-solver ", 0),
		PollInterval:    time.Millisecond,
		HandoutsDir:     dir,
		WorkDir:         t.TempDir(),
		EnvLimitBackoff: time.Millisecond,
		BootRetries:     1,
		BootInterval: time.Millisecond,
		// A3 提交间隔在测试里缩到微秒，避免吃 10s 预设间隔。
		SubmitInterval: time.Millisecond,
		// C1/C2 用真实预设值（soft 25min / budget 4h）；C3 扫尾默认开启，
		// 对单遍序敏感的用例自行收窄 Budget。
		ChallengeSoftDeadline: 25 * time.Minute,
		Budget:                4 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSolverSupervisor: %v", err)
	}
	return sup, buf
}

// 全链路：拉题单 → start → 拉题 → 循环 → 交 flag → 关环境 → finish，顺序固定。
func TestSolverSupervisorRunHappy(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "The flag is flag{arena_ok}."})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 1 || ch.submits[0] != "flag{arena_ok}" {
		t.Fatalf("submits = %v", ch.submits)
	}
	if ch.closeCnt != 1 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
	// C3 扫尾默认开启：单遍完成后预算仍足，再拉一次题单确认完成。
	if got := strings.Join(ch.calls, ","); got != "challenges,start,challenge,submit,close,challenges,finish" {
		t.Fatalf("call order = %s", got)
	}
	if !strings.Contains(logs.String(), "event=flag.accepted") {
		t.Fatalf("logs = %s", logs.String())
	}
	// flag 明文不进日志。
	if strings.Contains(logs.String(), "flag{arena_ok}") {
		t.Fatalf("log leaks flag: %s", logs.String())
	}
}

// filesChannel 给 fake 通道加上可选 files 能力；记录调用与可驱动的失败。
type filesChannel struct {
	fakeSolverChannel
	listErr  error
	getErr   error
	files    []solver.ChallengeFile
	bodies   map[string]string
	filesGot []string
}

func (f *filesChannel) FilesList(ctx context.Context, uniqueCode string) ([]solver.ChallengeFile, error) {
	f.calls = append(f.calls, "files")
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.files, nil
}

func (f *filesChannel) FilesGet(ctx context.Context, uniqueCode, path string) ([]byte, error) {
	f.filesGot = append(f.filesGot, path)
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.bodies == nil {
		return []byte("body-of-" + path), nil
	}
	return []byte(f.bodies[path]), nil
}

// 有附件时：statement 与 handout 路径进 mandate，附件落盘，解题照常走完。
func TestSolverSupervisorFilesHappy(t *testing.T) {
	ch := &filesChannel{
		fakeSolverChannel: fakeSolverChannel{submitOK: true},
		files: []solver.ChallengeFile{
			{Path: "statement.md", Kind: "statement", Name: "题面"},
			{Path: "att.tar.gz", Kind: "handout"},
		},
	}
	dir := t.TempDir()
	sup, logs := newTestSolverSupervisorDir(t, ch, textProvider{text: "The flag is flag{arena_ok}."}, dir, "c-06")

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 1 || ch.submits[0] != "flag{arena_ok}" {
		t.Fatalf("submits = %v", ch.submits)
	}
	saved := filepath.Join(dir, "c-06", "att.tar.gz")
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("handout not saved: %v", err)
	}
	if !strings.Contains(logs.String(), "event=files.saved") || !strings.Contains(logs.String(), "event=files.statement") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// files 端点整体失败不阻断：仍然解完这题。
func TestSolverSupervisorFilesFailureStillSolves(t *testing.T) {
	ch := &filesChannel{
		fakeSolverChannel: fakeSolverChannel{submitOK: true},
		listErr:           errors.New("500 boom"),
	}
	sup, logs := newTestSolverSupervisorDir(t, ch, textProvider{text: "flag{abc}"}, t.TempDir(), "c-06")

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 1 {
		t.Fatalf("submits = %v", ch.submits)
	}
	if !strings.Contains(logs.String(), "event=files.skipped") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 多 flag 部分接受后候选耗尽：收尾记 flag.partial，不是 all_rejected。
func TestSolverSupervisorPartialFlags(t *testing.T) {
	ch := &fakeSolverChannel{
		submitOK: false,
		progress: []solver.ArenaSubmitResult{
			{Correct: true, HasProgress: true, CorrectFlagCount: 1, TotalFlagCount: 3,
				HasMatchedIndex: true, MatchedFlagIndex: 0},
			{Correct: false, StatusCode: 200},
		},
	}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flags: flag{one} flag{two}"})
	// 部分接受不置完成位：收窄预算关掉 C3 扫尾（留 1s 余量避免亚毫秒时钟抖动触发 budget.exhausted）。
	sup.cfg.Budget = sup.cfg.ChallengeSoftDeadline + time.Second
	sup.cfg.SweepSoftDeadline = sup.cfg.Budget + time.Minute

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(logs.String(), "slot=0") ||
		!strings.Contains(logs.String(), `event=flag.partial code="c-06" accepted=1`) {
		t.Fatalf("logs = %s", logs.String())
	}
	if strings.Contains(logs.String(), "flag.all_rejected") {
		t.Fatalf("partial must not log all_rejected: %s", logs.String())
	}
}

// 槽位语义进 mandate：未解槽时提示逐槽列出。
func TestBuildSolverMandateFlagSlots(t *testing.T) {
	m := buildSolverMandate(solver.ChallengeStatus{UniqueCode: "c-06", FlagCount: 3, CorrectFlagCount: 1}, challengeFiles{}, nil)
	for _, want := range []string{"3 flag slot(s)", "1 slot(s) are already solved"} {
		if !strings.Contains(m, want) {
			t.Fatalf("mandate missing %q: %s", want, m)
		}
	}
	m2 := buildSolverMandate(solver.ChallengeStatus{UniqueCode: "c-07", FlagCount: 2}, challengeFiles{}, nil)
	if !strings.Contains(m2, "list each flag separately") {
		t.Fatalf("mandate = %s", m2)
	}
}

// C3 扫尾：首轮解完且预算仍足，会重拉题单确认完成（不重复解题）。
func TestSolverSupervisorSweepSecondRound(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})
	sup.cfg.ChallengeSoftDeadline = time.Minute
	sup.cfg.SweepSoftDeadline = time.Minute
	sup.cfg.Budget = 2 * time.Minute // 剩余 ≥ 一个软限，扫尾发生

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	challengePulls := strings.Count(logs.String(), "event=challenge.pull") + strings.Count(strings.Join(ch.calls, ","), "challenges")
	if challengePulls < 2 {
		t.Fatalf("expected a second list pull, calls = %v", ch.calls)
	}
	if len(ch.submits) != 1 {
		t.Fatalf("completed challenge must not be re-solved: submits = %v", ch.submits)
	}
}

// B3：首次拉题单失败重试后成功。
func TestSolverSupervisorBootRetry(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true}
	flaky := &flakyListChannel{inner: ch, failFirst: 1}
	_ = flaky
	sup, logs := newTestSolverSupervisor(t, flaky, textProvider{text: "flag{abc}"})
	sup.cfg.BootRetries = 2
	sup.cfg.BootInterval = time.Millisecond

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(logs.String(), "event=challenge.pull.retry") {
		t.Fatalf("logs = %s", logs.String())
	}
	if len(ch.submits) != 1 {
		t.Fatalf("submits = %v", ch.submits)
	}
}

// flakyListChannel：前 N 次 List 失败，之后全部委托 inner（其余方法透传，
// 保证提交/完成位都记在同一实例上）。
type flakyListChannel struct {
	inner     SolverChannel
	failFirst int
	calls     int
}

func (f *flakyListChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.calls++
	if f.calls <= f.failFirst {
		return nil, errors.New("transient 503")
	}
	return f.inner.ChallengeList(ctx)
}

func (f *flakyListChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	return f.inner.Challenge(ctx, uniqueCode)
}

func (f *flakyListChannel) Start(ctx context.Context, uniqueCode string) (solver.StartResult, error) {
	return f.inner.Start(ctx, uniqueCode)
}

func (f *flakyListChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	return f.inner.Submit(ctx, uniqueCode, flag)
}

func (f *flakyListChannel) Close(ctx context.Context, uniqueCode string) (int, error) {
	return f.inner.Close(ctx, uniqueCode)
}

func (f *flakyListChannel) Finish(ctx context.Context) (int, error) {
	return f.inner.Finish(ctx)
}

// B2：Start 超时重试一次成功，环境照常走完链路。
func TestSolverSupervisorStartTimeoutRetried(t *testing.T) {
	ch := &timeoutStartChannel{fakeSolverChannel: fakeSolverChannel{submitOK: true}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.starts != 2 {
		t.Fatalf("starts = %d", ch.starts)
	}
	if !strings.Contains(logs.String(), "reason=timeout") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// B2：Start 持续超时 → 尽力回收（Close 兜底）→ 本题跳过。
func TestSolverSupervisorStartTimeoutReaped(t *testing.T) {
	ch := &timeoutStartChannel{fakeSolverChannel: fakeSolverChannel{submitOK: true}, always: true}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	// 弃题错误照旧上抛（进 firstErr），但孤儿已回收。
	err := sup.Run(context.Background())
	if err == nil {
		t.Fatal("persistent start timeout must surface")
	}
	// C3 扫尾会对该题再试一轮（2 次/轮，含幂等重试），共 4 次。
	if ch.starts != 4 {
		t.Fatalf("starts = %d, want 2 per sweep round", ch.starts)
	}
	if !strings.Contains(logs.String(), "event=environment.reaped") {
		t.Fatalf("logs = %s", logs.String())
	}
	if len(ch.submits) != 0 {
		t.Fatalf("submits = %v", ch.submits)
	}
}

// timeoutStartChannel 的 Start 前N次返回超时错误（结果未知）。
type timeoutStartChannel struct {
	fakeSolverChannel
	starts int
	always bool
}

func (f *timeoutStartChannel) Start(ctx context.Context, uniqueCode string) (solver.StartResult, error) {
	f.starts++
	if f.always || f.starts == 1 {
		return solver.StartResult{}, fmt.Errorf("start: %w", context.DeadlineExceeded)
	}
	return f.fakeSolverChannel.Start(ctx, uniqueCode)
}

// rejected 是正常结果：不返回 error，但仍要关环境。
func TestSolverSupervisorRejectedStillCloses(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: false}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "candidate flag{guess}"})
	sup.cfg.Budget = sup.cfg.ChallengeSoftDeadline + time.Second // 关掉 C3 扫尾，聚焦单遍语义
	sup.cfg.SweepSoftDeadline = sup.cfg.Budget + time.Minute

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.closeCnt != 1 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
	if !strings.Contains(logs.String(), "event=flag.all_rejected") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 拉题失败：没有领到题，不能去关别人的环境。
func TestSolverSupervisorPullFailureNoClose(t *testing.T) {
	ch := &fakeSolverChannel{listErr: errors.New("401 invalid_token")}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "x"})

	if err := sup.Run(context.Background()); err == nil {
		t.Fatal("pull failure must return error")
	}
	if ch.closeCnt != 0 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
	if len(ch.submits) != 0 {
		t.Fatalf("submits = %v", ch.submits)
	}
}

// 模型循环失败：仍要关环境，且没有候选就不提交。
func TestSolverSupervisorRunErrorStillCloses(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{err: errors.New("model exploded")})
	sup.cfg.Budget = sup.cfg.ChallengeSoftDeadline + time.Second // 关掉 C3 扫尾，聚焦单遍语义
	sup.cfg.SweepSoftDeadline = sup.cfg.Budget + time.Minute

	if err := sup.Run(context.Background()); err == nil {
		t.Fatal("run error must surface")
	}
	if ch.closeCnt != 1 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
	if len(ch.submits) != 0 {
		t.Fatalf("submits = %v", ch.submits)
	}
}

// 提交传输失败是运行期故障：关环境仍执行。
func TestSolverSupervisorSubmitErrorCloses(t *testing.T) {
	ch := &fakeSolverChannel{submitErr: errors.New("connection reset")}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})
	sup.cfg.Budget = sup.cfg.ChallengeSoftDeadline + time.Second // 关掉 C3 扫尾，聚焦单遍语义
	sup.cfg.SweepSoftDeadline = sup.cfg.Budget + time.Minute

	if err := sup.Run(context.Background()); err == nil {
		t.Fatal("submit error must surface")
	}
	if ch.closeCnt != 1 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
}

// 关闭环境失败要报出来（环境泄漏不能被静默吞掉）。
func TestSolverSupervisorCloseErrorSurfaces(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true, closeErr: errors.New("502 bad gateway")}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	if err := sup.Run(context.Background()); err == nil {
		t.Fatal("close error must surface")
	}
}

// 平台已标记完成：不 start、不跑模型、不交 flag，也不占环境。
func TestSolverSupervisorSkipsCompleted(t *testing.T) {
	ch := &fakeSolverChannel{challenge: solver.ChallengeStatus{UniqueCode: "c-06", IsCompleted: true}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{should_not_submit}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 0 {
		t.Fatalf("submits = %v", ch.submits)
	}
	if ch.closeCnt != 0 || strings.Contains(strings.Join(ch.calls, ","), "start") {
		t.Fatalf("completed challenge must not take an environment: calls=%v close=%d", ch.calls, ch.closeCnt)
	}
	if !strings.Contains(logs.String(), "event=solve.skipped") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 限定单题：题单里其他题目不 start、不解、不交，最后仍 finish 整个 attempt。
func TestSolverSupervisorRestrictedChallenge(t *testing.T) {
	other := solver.ChallengeStatus{UniqueCode: "c-99", Description: "other"}
	ch := &fakeSolverChannel{submitOK: true, challenge: other}
	ch.calls = nil
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(strings.Join(ch.calls, ","), "start") || len(ch.submits) != 0 {
		t.Fatalf("restricted mode must leave other challenges alone: calls=%v submits=%v", ch.calls, ch.submits)
	}
	if !strings.Contains(strings.Join(ch.calls, ","), "finish") {
		t.Fatalf("attempt must still be finished: calls=%v", ch.calls)
	}
	if !strings.Contains(logs.String(), "restricted=true") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 不限定单题：题单里每道未完成的题都走一遍完整链路。
func TestSolverSupervisorSolvesWholeList(t *testing.T) {
	list := []solver.ChallengeStatus{
		{UniqueCode: "c-01"},
		{UniqueCode: "c-02", IsCompleted: true},
		{UniqueCode: "c-03"},
	}
	ch := &multiChallengeChannel{list: list}
	sup, logs := newTestSolverSupervisorWith(t, ch, textProvider{text: "flag{abc}"}, "")
	sup.cfg.Concurrency = 1 // 本用例断言单路串行顺序；多路并发由 solver_parallel_test.go 专项覆盖。

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Join(ch.solved(), ",") != "c-01,c-03" || ch.closeCnt != 2 || ch.finished != 1 {
		t.Fatalf("solved=%v close=%d finished=%d", ch.solved(), ch.closeCnt, ch.finished)
	}
	if strings.Count(logs.String(), "event=flag.accepted") != 2 {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 一题多个 flag 槽：首个 accepted 后平台回的进度未满，继续交下一个候选。
func TestSolverSupervisorMultiFlag(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true, progress: []solver.ArenaSubmitResult{
		{StatusCode: 200, Correct: true, HasProgress: true, CorrectFlagCount: 1, TotalFlagCount: 2},
	}}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "flag{one} then flag{two}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 2 {
		t.Fatalf("submits = %v, want both candidates", ch.submits)
	}
}

// start 回 409 environment_limit：记为跳过，不算运行期故障，也不去关别人的环境。
func TestSolverSupervisorEnvironmentLimitSkips(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true, startErr: &solver.ArenaError{StatusCode: 409, Body: `{"code":"environment_limit"}`}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("environment limit must not be a worker error: %v", err)
	}
	if ch.closeCnt != 0 || len(ch.submits) != 0 {
		t.Fatalf("calls=%v submits=%v", ch.calls, ch.submits)
	}
	if !strings.Contains(logs.String(), "reason=environment_limit") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// 平台回 attempt 已结束：立刻停，不再 finish。
func TestSolverSupervisorAttemptOverStops(t *testing.T) {
	ch := &fakeSolverChannel{startErr: &solver.ArenaError{StatusCode: 409, Body: `{"code":"invalid_state"}`}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})

	_ = sup.Run(context.Background())
	if strings.Contains(strings.Join(ch.calls, ","), "finish") || !strings.Contains(logs.String(), "event=attempt.over") {
		t.Fatalf("calls=%v logs=%s", ch.calls, logs.String())
	}
}

// 被信号打断：不调 finish（finish 会结束整个 attempt），退出码按正常收尾处理。
func TestSolverSupervisorCancelledNoFinish(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true, startErr: context.Canceled}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := sup.Run(ctx); err != nil {
		t.Fatalf("cancelled run must not be a worker error: %v", err)
	}
	if strings.Contains(strings.Join(ch.calls, ","), "finish") {
		t.Fatalf("cancelled run must not finish the attempt: calls=%v", ch.calls)
	}
}

func TestSolverFlagCandidates(t *testing.T) {
	got := solverFlagCandidates("a flag{one} b flag{one} c flag{two} FLAG{three}")
	want := []string{"flag{one}", "flag{two}", "FLAG{three}"}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidates[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if len(solverFlagCandidates("no flag here")) != 0 {
		t.Fatal("text without flag must yield no candidate")
	}
}

func TestNewSolverSupervisorValidation(t *testing.T) {
	prov := textProvider{}
	// 题目不是必需项：平台不注入题目，为空即处理整个 attempt 的题单。
	if _, err := NewSolverSupervisor(SolverSupervisorConfig{Channel: &fakeSolverChannel{}, Provider: prov}); err != nil {
		t.Fatalf("empty challenge must be valid: %v", err)
	}
	if _, err := NewSolverSupervisor(SolverSupervisorConfig{Challenge: "c", Provider: prov}); err == nil {
		t.Fatal("missing channel must error")
	}
	if _, err := NewSolverSupervisor(SolverSupervisorConfig{Challenge: "c", Channel: &fakeSolverChannel{}}); err == nil {
		t.Fatal("missing provider must error")
	}
}

// mandate 带题面事实，且不含任何凭据。
func TestBuildSolverMandate(t *testing.T) {
	m := buildSolverMandate(solver.ChallengeStatus{
		UniqueCode: "c-06", Difficulty: "easy", FlagCount: 2, Description: "web app",
		ContainerAddr: []string{"10.0.0.5:8080"},
	}, challengeFiles{}, nil)
	for _, want := range []string{"c-06", "easy", "2 flag", "10.0.0.5:8080"} {
		if !strings.Contains(m, want) {
			t.Fatalf("mandate missing %q: %s", want, m)
		}
	}
	if strings.Contains(m, "Full statement") || strings.Contains(m, "Handouts") {
		t.Fatalf("empty files must not add sections: %s", m)
	}
}

// files 材料：statement 截断进 mandate，handout 只给路径。
func TestBuildSolverMandateFilesSections(t *testing.T) {
	long := strings.Repeat("汉", filesStatementMaxRunes+50)
	m := buildSolverMandate(solver.ChallengeStatus{UniqueCode: "c-06"}, challengeFiles{
		Statement: long,
		Handouts:  []string{"handouts/c-06/a.tar.gz"},
	}, nil)
	if strings.Count(m, "汉") != filesStatementMaxRunes {
		t.Fatalf("statement not truncated to %d runes", filesStatementMaxRunes)
	}
	for _, want := range []string{"Full statement from the platform", "Handouts saved", "handouts/c-06/a.tar.gz"} {
		if !strings.Contains(m, want) {
			t.Fatalf("mandate missing %q: %s", want, m)
		}
	}
}

// ---------------------------------------------------------------------------
// hardening 差集补测（A3 预算 / C1 软限 / C2 预算 / C3 扫尾）
// ---------------------------------------------------------------------------

// scriptedChannel：题单从第 listErrFrom 次起失败（用于确定性地关掉 C3 扫尾），
// 提交按脚本回放——dupAt 里的序号回 409 duplicate。
type scriptedChannel struct {
	fakeSolverChannel
	pulls       int
	listErrFrom int
	n           int
	dupAt       map[int]bool
	submits     []string
	dups        int
}

func (f *scriptedChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.pulls++
	if f.listErrFrom > 0 && f.pulls >= f.listErrFrom {
		return nil, errors.New("sweep pull unavailable")
	}
	return f.fakeSolverChannel.ChallengeList(ctx)
}

func (f *scriptedChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.n++
	f.submits = append(f.submits, flag)
	if f.dupAt[f.n] {
		f.dups++
		return solver.ArenaSubmitResult{StatusCode: 409},
			&solver.ArenaError{StatusCode: 409, Body: `{"code":"duplicate"}`}
	}
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: false}, nil
}

// A3：409 duplicate 不占额度，但也不得把此前真实提交占掉的额度退回来——
// 工具与收尾共用同一预算，合计真实提交数必须 ≤ cap。
func TestSolverSupervisorDuplicateDoesNotRefundBudget(t *testing.T) {
	ch := &scriptedChannel{listErrFrom: 2, dupAt: map[int]bool{2: true}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{a} flag{b} flag{c} flag{d}"})
	sup.cfg.SubmitCap = 2
	sup.cfg.SubmitInterval = time.Millisecond

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.dups != 1 {
		t.Fatalf("dups = %d, want 1", ch.dups)
	}
	if real := len(ch.submits) - ch.dups; real != 2 {
		t.Fatalf("真实提交 %d 次（submits=%v dups=%d），不得超过 cap=2", real, ch.submits, ch.dups)
	}
	if !strings.Contains(logs.String(), "event=submit.budget") {
		t.Fatalf("预算耗尽应记 submit.budget: %s", logs.String())
	}
}

// A3：最小间隔生效——同一题第二次提交必须等满 SubmitInterval。
func TestSolverSupervisorSubmitIntervalEnforced(t *testing.T) {
	ch := &scriptedChannel{listErrFrom: 2}
	sup, _ := newTestSolverSupervisor(t, ch, textProvider{text: "flag{a} flag{b}"})
	sup.cfg.SubmitCap = 5
	sup.cfg.SubmitInterval = 80 * time.Millisecond

	start := time.Now()
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 2 {
		t.Fatalf("submits = %v", ch.submits)
	}
	if elapsed := time.Since(start); elapsed < sup.cfg.SubmitInterval {
		t.Fatalf("第二次提交未等满最小间隔: elapsed=%s interval=%s", elapsed, sup.cfg.SubmitInterval)
	}
}

// A3：工具侧同样受间隔约束（与收尾共用同一预算实例）。
func TestSubmitFlagToolIntervalEnforced(t *testing.T) {
	rec := &submitRecorder{}
	budget := NewSubmissionBudget(5, 60*time.Millisecond)
	tl := SubmitFlagTool(rec, "c-06", budget, nil)

	start := time.Now()
	for _, flag := range []string{"flag{a}", "flag{b}"} {
		in := json.RawMessage("{\"flag\":\"" + flag + "\"}")
		if _, err := tl.Call(context.Background(), in, nil); err != nil {
			t.Fatalf("Call: %v", err)
		}
	}
	if elapsed := time.Since(start); elapsed < budget.Interval {
		t.Fatalf("工具第二次提交未等满最小间隔: elapsed=%s interval=%s", elapsed, budget.Interval)
	}
	if budget.Remaining() != 3 {
		t.Fatalf("remaining = %d, want 3", budget.Remaining())
	}
}

// hangProvider 先流式给出含 flag 的结论，再挂住直到 ctx 结束（模拟永不停的模型）。
type hangProvider struct{ text string }

func (p hangProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	<-ctx.Done()
	return llm.Message{}, "", llm.Usage{}, ctx.Err()
}

func (p hangProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: p.text}, nil) {
			return
		}
		<-ctx.Done()
		// 软限到点：把 ctx 错误交回循环，让它按「被取消」收尾。
		yield(llm.StreamEvent{}, ctx.Err())
	}
}

// C1：软限到点取消意图循环，但已产出的部分候选照常提交、环境照常关闭，且不算故障。
func TestSolverSupervisorSoftDeadlineHarvestsCandidates(t *testing.T) {
	ch := &scriptedChannel{listErrFrom: 2}
	ch.submitOK = true
	sup, logs := newTestSolverSupervisor(t, ch, hangProvider{text: "partial conclusion flag{deadline}"})
	sup.cfg.ChallengeSoftDeadline = 200 * time.Millisecond
	sup.cfg.Budget = time.Second

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("软限到点不是运行期故障: %v", err)
	}
	if len(ch.submits) != 1 || ch.submits[0] != "flag{deadline}" {
		t.Fatalf("部分候选应照常提交: %v", ch.submits)
	}
	if !strings.Contains(logs.String(), "event=challenge.deadline") {
		t.Fatalf("应记 challenge.deadline: %s", logs.String())
	}
	if ch.closeCnt != 1 {
		t.Fatalf("环境应照常关闭: close=%d", ch.closeCnt)
	}
}

// C2：剩余预算不足一个软限时不开新题，直接收尾 finish。
func TestSolverSupervisorBudgetExhaustedFinishes(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: true}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{abc}"})
	sup.cfg.ChallengeSoftDeadline = time.Minute
	sup.cfg.Budget = time.Millisecond

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("预算耗尽不是运行期故障: %v", err)
	}
	joined := strings.Join(ch.calls, ",")
	if strings.Contains(joined, "start") || len(ch.submits) != 0 {
		t.Fatalf("预算不足不得开新题: calls=%v submits=%v", ch.calls, ch.submits)
	}
	if !strings.Contains(logs.String(), "event=budget.exhausted") {
		t.Fatalf("应记 budget.exhausted: %s", logs.String())
	}
	if !strings.Contains(joined, "finish") {
		t.Fatalf("应直接收尾 finish: calls=%v", ch.calls)
	}
}

// growingListChannel：首轮题单只有已完成题，二轮重拉时出现新的未完成题。
type growingListChannel struct {
	fakeSolverChannel
	pulls  int
	solved []string
}

func (f *growingListChannel) ChallengeList(ctx context.Context) ([]solver.ChallengeStatus, error) {
	f.pulls++
	if f.pulls == 1 {
		return []solver.ChallengeStatus{{UniqueCode: "c-01", IsCompleted: true}}, nil
	}
	return []solver.ChallengeStatus{
		{UniqueCode: "c-01", IsCompleted: true},
		{UniqueCode: "c-02"},
	}, nil
}

func (f *growingListChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	return solver.ChallengeStatus{UniqueCode: uniqueCode, Description: "find the flag", FlagCount: 1}, nil
}

func (f *growingListChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.solved = append(f.solved, uniqueCode)
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
}

// C3：二轮扫尾必须命中刷新后仍未完成的题（首轮题单里没有它）。
func TestSolverSupervisorSweepSolvesIncompleteChallenge(t *testing.T) {
	ch := &growingListChannel{}
	sup, logs := newTestSolverSupervisorWith(t, ch, textProvider{text: "flag{abc}"}, "")
	sup.cfg.Concurrency = 1 // 本用例断言单路串行顺序；多路并发由 solver_parallel_test.go 专项覆盖。

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ch.pulls < 2 {
		t.Fatalf("应发生二轮重拉: pulls=%d", ch.pulls)
	}
	if strings.Join(ch.solved, ",") != "c-02" {
		t.Fatalf("二轮应解出未完成题: solved=%v", ch.solved)
	}
	if !strings.Contains(logs.String(), "event=sweep.round") {
		t.Fatalf("应记 sweep.round: %s", logs.String())
	}
}

// A7：调用方已解析出确定值时，显式 BootRetries=0 是「不重试」，不得被补回缺省 3 次。
func TestSolverSupervisorBootRetriesZeroHonored(t *testing.T) {
	newSup := func(t *testing.T, set bool) (*SolverSupervisor, *fakeSolverChannel, *bytes.Buffer) {
		t.Helper()
		ch := &fakeSolverChannel{listErr: errors.New("transient 503")}
		buf := &bytes.Buffer{}
		sup, err := NewSolverSupervisor(SolverSupervisorConfig{
			Channel:        ch,
			Provider:       textProvider{text: "flag{abc}"},
			Log:            log.New(buf, "arena-solver ", 0),
			BootRetries:    0,
			BootRetriesSet: set,
			BootInterval:   time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewSolverSupervisor: %v", err)
		}
		return sup, ch, buf
	}

	sup, ch, logs := newSup(t, true)
	if err := sup.Run(context.Background()); err == nil {
		t.Fatal("拉题单失败必须返回错误")
	}
	if n := strings.Count(strings.Join(ch.calls, ","), "challenges"); n != 1 {
		t.Fatalf("显式 0 重试应只拉一次题单，实际 %d 次: %v", n, ch.calls)
	}
	if strings.Contains(logs.String(), "event=challenge.pull.retry") {
		t.Fatalf("显式 0 重试不得重试: %s", logs.String())
	}

	// 未置位时零值仍取缺省 3 次（1 次首拉 + 3 次重试）。
	sup2, ch2, logs2 := newSup(t, false)
	if err := sup2.Run(context.Background()); err == nil {
		t.Fatal("拉题单失败必须返回错误")
	}
	if n := strings.Count(strings.Join(ch2.calls, ","), "challenges"); n != 4 {
		t.Fatalf("零值应取缺省 3 次重试（共 4 次拉取），实际 %d 次: %v", n, ch2.calls)
	}
	if !strings.Contains(logs2.String(), "event=challenge.pull.retry") {
		t.Fatalf("缺省应重试: %s", logs2.String())
	}
}

// A8：零值数值字段的兜底取调用方给的预设，而不是写死 cyber-arena。
func TestNewSolverSupervisorPresetFallback(t *testing.T) {
	prov := textProvider{}
	gen, err := NewSolverSupervisor(SolverSupervisorConfig{
		Channel: &fakeSolverChannel{}, Provider: prov, Preset: solver.GenericPreset,
	})
	if err != nil {
		t.Fatalf("NewSolverSupervisor: %v", err)
	}
	if gen.cfg.SubmitCap != solver.GenericPreset.SubmitCap ||
		gen.cfg.SubmitInterval != solver.GenericPreset.SubmitInterval ||
		gen.cfg.ChallengeSoftDeadline != solver.GenericPreset.ChallengeSoftDeadline ||
		gen.cfg.Budget != solver.GenericPreset.DefaultBudget {
		t.Fatalf("兜底应取 generic 预设: %+v", gen.cfg)
	}
	def, err := NewSolverSupervisor(SolverSupervisorConfig{Channel: &fakeSolverChannel{}, Provider: prov})
	if err != nil {
		t.Fatalf("NewSolverSupervisor: %v", err)
	}
	if def.cfg.SubmitCap != solver.CyberArenaPreset.SubmitCap ||
		def.cfg.Budget != solver.CyberArenaPreset.DefaultBudget {
		t.Fatalf("零值预设应回落 cyber-arena: %+v", def.cfg)
	}
}
