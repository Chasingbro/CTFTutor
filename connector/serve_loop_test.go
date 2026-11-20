package connector

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// serve 运行循环的定向用例（计划 2026-11-20 U5 接线）：
// 假客户端 + 假运行器覆盖状态机，Windows 主机另用真 Job Object 验证停树与清理。
// 所有用例只用替身 profile，不读真实凭据、不调用模型。

// ---------- 假客户端 ----------

type fakeRunClient struct {
	mu       sync.Mutex
	claims   []*RunStartPayload
	claimErr error

	sent         [][]RunEvent
	sendSeq      int64
	sendErr      error
	sendFailures int

	leases  []RunLeaseRequest
	leaseFn func(RunLeaseRequest) (*RunLeaseResponse, error)

	stops []RunStopRequest
}

func (f *fakeRunClient) ClaimRun(ctx context.Context) (*RunStartPayload, error) {
	for {
		f.mu.Lock()
		if f.claimErr != nil {
			err := f.claimErr
			f.mu.Unlock()
			return nil, err
		}
		if len(f.claims) > 0 {
			p := f.claims[0]
			f.claims = f.claims[1:]
			f.mu.Unlock()
			return p, nil
		}
		f.mu.Unlock()
		// 没有更多授权：轮询等待测试追加，直到收尾；不空转忙等。
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (f *fakeRunClient) SendRunEvents(_ context.Context, req RunEventsRequest) (*RunEventsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		f.sendFailures++
		return nil, f.sendErr
	}
	f.sent = append(f.sent, append([]RunEvent(nil), req.Events...))
	last := req.Events[len(req.Events)-1].Seq
	if last > f.sendSeq {
		f.sendSeq = last
	}
	return &RunEventsResponse{ProtocolVersion: ProtocolVersion, Accepted: len(req.Events), LastSeq: f.sendSeq}, nil
}

func (f *fakeRunClient) CheckRunLease(_ context.Context, req RunLeaseRequest) (*RunLeaseResponse, error) {
	f.mu.Lock()
	f.leases = append(f.leases, req)
	fn := f.leaseFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &RunLeaseResponse{ProtocolVersion: ProtocolVersion, Valid: true}, nil
}

func (f *fakeRunClient) AckRunStop(_ context.Context, req RunStopRequest) (*RunStopResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.stops = append(f.stops, req)
	f.mu.Unlock()
	return &RunStopResponse{ProtocolVersion: ProtocolVersion, OK: true, SessionStatus: "closed"}, nil
}

func (f *fakeRunClient) AddClaim(p *RunStartPayload) {
	f.mu.Lock()
	f.claims = append(f.claims, p)
	f.mu.Unlock()
}

func (f *fakeRunClient) SetLeaseFn(fn func(RunLeaseRequest) (*RunLeaseResponse, error)) {
	f.mu.Lock()
	f.leaseFn = fn
	f.mu.Unlock()
}

func (f *fakeRunClient) SetSendErr(err error) {
	f.mu.Lock()
	f.sendErr = err
	f.mu.Unlock()
}

func (f *fakeRunClient) SendFailures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sendFailures
}

func (f *fakeRunClient) SentSeqs() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int64, 0, len(f.sent))
	for _, batch := range f.sent {
		for _, ev := range batch {
			out = append(out, ev.Seq)
		}
	}
	return out
}

func (f *fakeRunClient) SentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.sent))
	for _, batch := range f.sent {
		for _, ev := range batch {
			out = append(out, ev.Text)
		}
	}
	return out
}

func (f *fakeRunClient) Stops() []RunStopRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]RunStopRequest(nil), f.stops...)
}

func (f *fakeRunClient) LeaseCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.leases)
}

// ---------- 假运行器 ----------

type fakeRun struct {
	req     RunRequest
	process *fakeProcess
	once    sync.Once
}

func (r *fakeRun) finish(code int, reason string) {
	r.once.Do(func() { r.process.finish(code, reason) })
}

// fakeProcess 是可移植的进程门闩：不碰 Windows 专有的 Job/句柄字段。
type fakeProcess struct {
	done chan struct{}

	mu       sync.Mutex
	exitCode int
	reason   string
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{done: make(chan struct{})}
}

func (p *fakeProcess) finish(code int, reason string) {
	p.mu.Lock()
	p.exitCode = code
	p.reason = reason
	p.mu.Unlock()
	close(p.done)
}

func (p *fakeProcess) Wait() (int, string) {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode, p.reason
}

type fakeRunStarter struct {
	mu       sync.Mutex
	opts     RunnerOptions
	attempts int
	runs     []*fakeRun
	startErr error
	leases   int
	cancels  []string
}

func (f *fakeRunStarter) setOpts(o RunnerOptions) {
	f.mu.Lock()
	f.opts = o
	f.mu.Unlock()
}

func (f *fakeRunStarter) Start(req RunRequest) (RunProcess, error) {
	f.mu.Lock()
	f.attempts++
	if err := f.startErr; err != nil {
		f.mu.Unlock()
		return nil, err
	}
	process := newFakeProcess()
	f.runs = append(f.runs, &fakeRun{req: req, process: process})
	f.mu.Unlock()
	return process, nil
}

func (f *fakeRunStarter) Lease(int64, int64) {
	f.mu.Lock()
	f.leases++
	f.mu.Unlock()
}

func (f *fakeRunStarter) Cancel(_, _ int64, reason string) bool {
	f.mu.Lock()
	f.cancels = append(f.cancels, reason)
	var run *fakeRun
	if n := len(f.runs); n > 0 {
		run = f.runs[n-1]
	}
	f.mu.Unlock()
	if run == nil {
		return false
	}
	run.finish(1, reason)
	return true
}

func (f *fakeRunStarter) Spawned() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

func (f *fakeRunStarter) Attempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

func (f *fakeRunStarter) LeaseCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leases
}

func (f *fakeRunStarter) CancelReasons() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cancels...)
}

func (f *fakeRunStarter) Emit(t *testing.T, sessionID, epoch int64, events ...RunEvent) {
	t.Helper()
	f.mu.Lock()
	opts := f.opts
	f.mu.Unlock()
	if opts.OnEvents == nil {
		t.Fatal("运行器没有拿到 OnEvents 回调")
	}
	opts.OnEvents(sessionID, epoch, events)
}

func (f *fakeRunStarter) FinishLatest(code int, reason string) {
	f.mu.Lock()
	var run *fakeRun
	if n := len(f.runs); n > 0 {
		run = f.runs[n-1]
	}
	f.mu.Unlock()
	if run != nil {
		run.finish(code, reason)
	}
}

// ---------- 测试脚手架 ----------

func testRunLoopOptions(client RunClient) RunLoopOptions {
	return RunLoopOptions{
		Client:        client,
		Log:           io.Discard,
		ClaimBackoff:  5 * time.Millisecond,
		LeaseCheck:    10 * time.Millisecond,
		EventRetry:    5 * time.Millisecond,
		DrainWindow:   20 * time.Millisecond,
		FlushInterval: 10 * time.Millisecond,
	}
}

func startTestRunLoop(t *testing.T, opts RunLoopOptions) func() {
	t.Helper()
	loop, err := NewRunLoop(opts)
	if err != nil {
		t.Fatalf("NewRunLoop: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	return func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("运行循环未在 5s 内收尾")
		}
	}
}

func startFakeRunLoop(t *testing.T, client RunClient, starter *fakeRunStarter) func() {
	t.Helper()
	opts := testRunLoopOptions(client)
	opts.NewRunner = func(o RunnerOptions) RunStarter {
		starter.setOpts(o)
		return starter
	}
	return startTestRunLoop(t, opts)
}

// testRunPayload 用替身 profile 走一遍平台渲染，得到与真实领取同构的启动授权。
func testRunPayload(t *testing.T, sessionID, epoch int64) *RunStartPayload {
	t.Helper()
	profile := ProfileInput{
		ID: 7, Format: "anthropic", Model: "claude-test",
		BaseURL: "https://llm.example.invalid", APIKey: "sk-run-loop-fake",
	}
	plan, err := BuildProfileConfig(RuntimeClaude, profile)
	if err != nil {
		t.Fatalf("BuildProfileConfig: %v", err)
	}
	files := make([]RunConfigFile, 0, len(plan.Files))
	for _, f := range plan.Files {
		files = append(files, RunConfigFile{Path: f.Path, Content: f.Content, Mode: uint32(f.Mode)})
	}
	return &RunStartPayload{
		ProtocolVersion:   ProtocolVersion,
		SessionID:         sessionID,
		Epoch:             epoch,
		ConnectionID:      3,
		TaskID:            9,
		ConnectorID:       5,
		RuntimeKind:       RuntimeClaude,
		Argv:              []string{"ctftutor-fake-claude"},
		Prompt:            "solve the challenge",
		TimeoutMS:         60000,
		Deadline:          time.Now().Add(time.Minute),
		ConfigSource:      ConfigSourceProfile,
		ConfigFingerprint: plan.Fingerprint,
		RunConfig: &RunConfigPayload{
			RuntimeKind:  plan.RuntimeKind,
			ConfigSource: plan.ConfigSource,
			ConfigDirVar: plan.ConfigDirVar,
			APIKind:      plan.APIKind,
			ProviderID:   plan.ProviderID,
			Files:        files,
			Fingerprint:  plan.Fingerprint,
			SecretHint:   "••••fake",
		},
		MCP: &RunMCPPayload{URL: "http://127.0.0.1:9/mcp", Token: "session-token"},
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func waitForStartRequest(t *testing.T, starter *fakeRunStarter) RunRequest {
	t.Helper()
	waitFor(t, "运行启动", func() bool { return starter.Spawned() > 0 })
	starter.mu.Lock()
	defer starter.mu.Unlock()
	return starter.runs[0].req
}

func waitForStopCount(t *testing.T, client *fakeRunClient, n int) RunStopRequest {
	t.Helper()
	waitFor(t, "停止确认", func() bool { return len(client.Stops()) >= n })
	stops := client.Stops()
	return stops[n-1]
}

// ---------- 用例 ----------

// 1. 领取 → 校验 → 启动 → 上报输出 → 租约停止 → 确认停止。
func TestRunLoopClaimsStartsStreamsAndStops(t *testing.T) {
	client := &fakeRunClient{claims: []*RunStartPayload{testRunPayload(t, 41, 3)}}
	starter := &fakeRunStarter{}
	var leaseCalls int
	client.SetLeaseFn(func(RunLeaseRequest) (*RunLeaseResponse, error) {
		leaseCalls++
		if leaseCalls == 1 {
			return &RunLeaseResponse{ProtocolVersion: ProtocolVersion, Valid: true}, nil
		}
		return &RunLeaseResponse{
			ProtocolVersion: ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: RunFinalStatusCanceled, Reason: "user_canceled",
		}, nil
	})
	stop := startFakeRunLoop(t, client, starter)
	defer stop()

	req := waitForStartRequest(t, starter)
	if req.SessionID != 41 || req.Epoch != 3 {
		t.Fatalf("运行 key = %d/%d", req.SessionID, req.Epoch)
	}
	if req.RuntimeKind != RuntimeClaude || len(req.Argv) == 0 || req.Prompt == "" {
		t.Fatalf("运行参数不完整: %+v", req)
	}
	if req.ConfigSource != ConfigSourceProfile || req.Profile == nil {
		t.Fatalf("profile 快照未还原: %+v", req)
	}
	if req.Profile.APIKey != "sk-run-loop-fake" || req.Profile.Model != "claude-test" {
		t.Fatal("profile 还原内容与快照不一致")
	}
	if req.MCPPlatformURL != "http://127.0.0.1:9/mcp" || req.MCPPlatformToken != "session-token" {
		t.Fatal("会话 MCP 端点未传给运行器")
	}
	if req.Timeout <= 0 || req.Timeout > time.Minute {
		t.Fatalf("运行超时 = %s", req.Timeout)
	}

	starter.Emit(t, 41, 3,
		RunEvent{Seq: 1, Stream: StreamStdout, Text: "hello"},
		RunEvent{Seq: 2, Stream: StreamStderr, Text: "warn"})
	waitFor(t, "输出上报", func() bool { return len(client.SentSeqs()) == 2 })

	waitFor(t, "租约停止", func() bool { return len(starter.CancelReasons()) == 1 })
	if reason := starter.CancelReasons()[0]; reason != "user_canceled" {
		t.Fatalf("停止原因 = %q", reason)
	}
	stopReq := waitForStopCount(t, client, 1)
	if stopReq.FinalStatus != RunFinalStatusCanceled || stopReq.Reason != "user_canceled" {
		t.Fatalf("停止确认 = %+v", stopReq)
	}
	if stopReq.ExitCode != 1 {
		t.Fatalf("退出码应取自进程收尾: %d", stopReq.ExitCode)
	}
	if client.LeaseCount() < 2 || starter.LeaseCount() == 0 {
		t.Fatalf("租约续期未生效: 平台 %d 次, 本机 %d 次", client.LeaseCount(), starter.LeaseCount())
	}
}

// 2. 同一 session+epoch 不重复启动；结束后重投只复述终态。
func TestRunLoopDoesNotRestartKnownRun(t *testing.T) {
	payload := testRunPayload(t, 42, 1)
	client := &fakeRunClient{claims: []*RunStartPayload{payload, payload}}
	starter := &fakeRunStarter{}
	stop := startFakeRunLoop(t, client, starter)
	defer stop()

	waitForStartRequest(t, starter)
	time.Sleep(30 * time.Millisecond)
	if attempts := starter.Attempts(); attempts != 1 {
		t.Fatalf("重复授权应零启动，实际尝试 %d 次", attempts)
	}

	starter.FinishLatest(0, "")
	first := waitForStopCount(t, client, 1)
	if first.FinalStatus != "" || first.Reason != "run_exited" {
		t.Fatalf("自然退出不替平台裁决 done: %+v", first)
	}

	// 运行已结束后平台重投同一授权：只复述已知终态，不补开进程。
	client.AddClaim(payload)
	second := waitForStopCount(t, client, 2)
	if starter.Attempts() != 1 {
		t.Fatalf("重投不得补开进程，实际尝试 %d 次", starter.Attempts())
	}
	if second != first {
		t.Fatalf("重投复述的终态不一致: %+v vs %+v", second, first)
	}
}

// 3. 租约失效停树；平台不可达时不杀树（交给运行器本地租约）。
func TestRunLoopLeaseInvalidStopsTree(t *testing.T) {
	client := &fakeRunClient{claims: []*RunStartPayload{testRunPayload(t, 43, 2)}}
	starter := &fakeRunStarter{}
	var leaseCalls int
	client.SetLeaseFn(func(RunLeaseRequest) (*RunLeaseResponse, error) {
		leaseCalls++
		if leaseCalls <= 2 {
			return nil, errors.New("平台不可达")
		}
		return &RunLeaseResponse{
			ProtocolVersion: ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: RunFinalStatusCanceled, Reason: "lease_lost",
		}, nil
	})
	stop := startFakeRunLoop(t, client, starter)
	defer stop()

	waitForStartRequest(t, starter)
	waitFor(t, "两次租约失败", func() bool { return client.LeaseCount() >= 2 })
	if len(starter.CancelReasons()) != 0 {
		t.Fatal("平台不可达时不得杀树")
	}
	if starter.LeaseCount() != 0 {
		t.Fatal("平台未确认时不得续本机租约")
	}

	waitFor(t, "租约失效停树", func() bool { return len(starter.CancelReasons()) == 1 })
	if reason := starter.CancelReasons()[0]; reason != "lease_lost" {
		t.Fatalf("停止原因 = %q", reason)
	}
	stopReq := waitForStopCount(t, client, 1)
	if stopReq.FinalStatus != RunFinalStatusCanceled || stopReq.Reason != "lease_lost" {
		t.Fatalf("停止确认 = %+v", stopReq)
	}
}

// 4. 输出按 seq 去重：重试不重复计数，重复 seq 只上报一次。
func TestRunLoopDedupesEventSeq(t *testing.T) {
	client := &fakeRunClient{claims: []*RunStartPayload{testRunPayload(t, 44, 1)}}
	starter := &fakeRunStarter{}
	client.SetSendErr(errors.New("平台不可达"))
	stop := startFakeRunLoop(t, client, starter)
	defer stop()

	waitForStartRequest(t, starter)
	batch := []RunEvent{
		{Seq: 1, Stream: StreamStdout, Text: "one"},
		{Seq: 2, Stream: StreamStderr, Text: "two"},
	}
	starter.Emit(t, 44, 1, batch...)
	waitFor(t, "上报失败重试", func() bool { return client.SendFailures() > 0 })
	starter.Emit(t, 44, 1, batch...)

	client.SetSendErr(nil)
	waitFor(t, "补发成功", func() bool { return len(client.SentSeqs()) == 2 })
	starter.Emit(t, 44, 1, RunEvent{Seq: 3, Stream: StreamStdout, Text: "three"})
	waitFor(t, "新事件上报", func() bool { return len(client.SentSeqs()) == 3 })

	want := []int64{1, 2, 3}
	got := client.SentSeqs()
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("上报 seq 序列 = %v，期望 %v", got, want)
		}
	}
	texts := client.SentTexts()
	if len(texts) != 3 || texts[0] != "one" || texts[2] != "three" {
		t.Fatalf("上报正文 = %v", texts)
	}
}

// 5. 授权或配置快照不成立时不产生进程，并回报失败终态。
func TestRunLoopRejectsInvalidAuthorization(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*RunStartPayload)
		wantReason string
	}{
		{"缺少会话 MCP 端点", func(p *RunStartPayload) { p.MCP = nil }, "authorization_invalid"},
		{"授权已过期", func(p *RunStartPayload) { p.Deadline = time.Now().Add(-time.Second) }, "deadline_expired"},
		{"快照指纹不符", func(p *RunStartPayload) { p.ConfigFingerprint = "deadbeef" }, "config_snapshot_invalid"},
		{"client 来源却带快照", func(p *RunStartPayload) { p.ConfigSource = ConfigSourceClient }, "config_snapshot_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := testRunPayload(t, 45, 1)
			tc.mutate(payload)
			client := &fakeRunClient{claims: []*RunStartPayload{payload}}
			starter := &fakeRunStarter{}
			stop := startFakeRunLoop(t, client, starter)
			defer stop()

			stopReq := waitForStopCount(t, client, 1)
			if stopReq.FinalStatus != RunFinalStatusFailed || stopReq.Reason != tc.wantReason {
				t.Fatalf("停止确认 = %+v", stopReq)
			}
			if starter.Attempts() != 0 {
				t.Fatalf("被拒授权不得启动进程，实际尝试 %d 次", starter.Attempts())
			}
		})
	}
}

// 6. 运行器拒绝启动（无 Windows Job 可用、配置目录写失败等）时回报失败终态。
func TestRunLoopReportsStartFailure(t *testing.T) {
	client := &fakeRunClient{claims: []*RunStartPayload{testRunPayload(t, 46, 1)}}
	starter := &fakeRunStarter{startErr: errors.New("Job Object 不可用")}
	stop := startFakeRunLoop(t, client, starter)
	defer stop()

	stopReq := waitForStopCount(t, client, 1)
	if stopReq.FinalStatus != RunFinalStatusFailed || stopReq.Reason != "run_start_failed" {
		t.Fatalf("停止确认 = %+v", stopReq)
	}
	if starter.Spawned() != 0 {
		t.Fatalf("启动失败不得留下进程: %d", starter.Spawned())
	}
}

// 7. 设备令牌被撤销：领取失败即结束运行循环，serve 不能假装仍在线。
func TestRunLoopStopsOnRevokedToken(t *testing.T) {
	client := &fakeRunClient{claimErr: &PlatformError{StatusCode: 401, Code: "connector_revoked", Message: "已撤销"}}
	loop, err := NewRunLoop(testRunLoopOptions(client))
	if err != nil {
		t.Fatalf("NewRunLoop: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runErr := loop.Run(ctx)
	if !IsConnectorRevoked(runErr) {
		t.Fatalf("撤销后应返回可定位错误，实际 %v", runErr)
	}
}

// 8. 真 Job Object：领取 → 真进程树 → 租约停止 → 后代不再写入 → 运行目录清理。
func TestRunLoopRealRunnerStopsTreeAndCleansRunDir(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Job Object 只在 Windows 主机可用")
	}
	if testing.Short() {
		t.Skip("真进程树用例在 short 模式跳过")
	}
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "ticks.log")
	// 启动授权里没有环境变量；受测进程继承本进程环境，替身模式由此注入。
	t.Setenv("CTF_RUNNER_HELPER", "1")
	t.Setenv("CTF_RUNNER_HELPER_MODE", "tree")
	t.Setenv("CTF_RUNNER_TARGET", target)
	payload := testRunPayload(t, 71, 5)
	payload.Argv = []string{os.Args[0]}

	client := &fakeRunClient{claims: []*RunStartPayload{payload}}
	var leaseCalls int
	client.SetLeaseFn(func(RunLeaseRequest) (*RunLeaseResponse, error) {
		leaseCalls++
		if leaseCalls < 3 {
			return &RunLeaseResponse{ProtocolVersion: ProtocolVersion, Valid: true}, nil
		}
		return &RunLeaseResponse{
			ProtocolVersion: ProtocolVersion, Valid: false, Stop: true,
			FinalStatus: RunFinalStatusCanceled, Reason: "user_canceled",
		}, nil
	})
	opts := testRunLoopOptions(client)
	opts.RootDir = root
	opts.LeaseCheck = 40 * time.Millisecond
	stop := startTestRunLoop(t, opts)
	defer stop()

	waitForFileGrowth(t, target, 15*time.Second)
	stopReq := waitForStopCount(t, client, 1)
	if stopReq.FinalStatus != RunFinalStatusCanceled || stopReq.Reason != "user_canceled" {
		t.Fatalf("停止确认 = %+v", stopReq)
	}
	size := fileSizeOf(t, target)
	time.Sleep(600 * time.Millisecond)
	if grown := fileSizeOf(t, target); grown != size {
		t.Fatalf("停止后后代仍在写入（%d → %d），Job 未生效", size, grown)
	}
	waitFor(t, "运行目录清理", func() bool { return runRootEntries(root) == 0 })
}

func waitForFileGrowth(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 未在 %s 内出现写入", filepath.Base(path), timeout)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func fileSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Base(path), err)
	}
	return info.Size()
}

func runRootEntries(root string) int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return -1
	}
	return len(entries)
}
