package worker

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"log"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// fakeSolverChannel 记录 solver 面调用顺序；行为由字段驱动。
type fakeSolverChannel struct {
	challengeErr error
	submitOK     bool
	submitErr    error
	closeErr     error
	challenge    solver.ChallengeStatus

	calls    []string
	submits  []string
	closeCnt int
}

func (f *fakeSolverChannel) Challenge(ctx context.Context, uniqueCode string) (solver.ChallengeStatus, error) {
	f.calls = append(f.calls, "challenge")
	if f.challengeErr != nil {
		return solver.ChallengeStatus{}, f.challengeErr
	}
	ch := f.challenge
	if ch.UniqueCode == "" {
		ch.UniqueCode = uniqueCode
		ch.Description = "find the flag in the web app"
		ch.FlagCount = 1
	}
	return ch, nil
}

func (f *fakeSolverChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	f.calls = append(f.calls, "submit")
	if f.submitErr != nil {
		return solver.ArenaSubmitResult{}, f.submitErr
	}
	f.submits = append(f.submits, flag)
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: f.submitOK}, nil
}

func (f *fakeSolverChannel) Close(ctx context.Context, uniqueCode string) (int, error) {
	f.calls = append(f.calls, "close")
	f.closeCnt++
	return 200, f.closeErr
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
	buf := &bytes.Buffer{}
	sup, err := NewSolverSupervisor(SolverSupervisorConfig{
		Challenge: "c-06", Channel: ch, Provider: prov,
		Log: log.New(buf, "arena-solver ", 0),
	})
	if err != nil {
		t.Fatalf("NewSolverSupervisor: %v", err)
	}
	return sup, buf
}

// 全链路：拉题 → 循环 → 交 flag → 关环境，顺序固定。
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
	if got := strings.Join(ch.calls, ","); got != "challenge,submit,close" {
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

// rejected 是正常结果：不返回 error，但仍要关环境。
func TestSolverSupervisorRejectedStillCloses(t *testing.T) {
	ch := &fakeSolverChannel{submitOK: false}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "candidate flag{guess}"})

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
	ch := &fakeSolverChannel{challengeErr: errors.New("401 invalid_token")}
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

// 平台已标记完成：不再跑模型、不交 flag，但仍关环境。
func TestSolverSupervisorSkipsCompleted(t *testing.T) {
	ch := &fakeSolverChannel{challenge: solver.ChallengeStatus{UniqueCode: "c-06", IsCompleted: true}}
	sup, logs := newTestSolverSupervisor(t, ch, textProvider{text: "flag{should_not_submit}"})

	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ch.submits) != 0 {
		t.Fatalf("submits = %v", ch.submits)
	}
	if ch.closeCnt != 1 {
		t.Fatalf("close count = %d", ch.closeCnt)
	}
	if !strings.Contains(logs.String(), "event=solve.skipped") {
		t.Fatalf("logs = %s", logs.String())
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
	if _, err := NewSolverSupervisor(SolverSupervisorConfig{Channel: &fakeSolverChannel{}, Provider: prov}); err == nil {
		t.Fatal("missing challenge must error")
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
	})
	for _, want := range []string{"c-06", "easy", "2 flag", "10.0.0.5:8080"} {
		if !strings.Contains(m, want) {
			t.Fatalf("mandate missing %q: %s", want, m)
		}
	}
}
