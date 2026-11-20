package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// serve 的运行循环（计划 2026-11-20 U5 接线 / KTD5 / KTD6）。
//
// 与心跳、控制长轮询并发运行的一条独立循环：
//   - 主动领取一次性启动授权；空授权退避，撤销/协议不兼容才让 serve 退出；
//   - 本地账本按 session+epoch 去重：已见 key 不重复启动，终态只复述不补开进程；
//   - 启动前校验授权、MCP 端点、截止时间与配置快照，任何一项不成立就不产生进程；
//   - 输出按 seq 上报，平台 last_seq 是唯一去重水位；上报失败保留待发队列重试；
//   - 5s 租约校验：平台说停止或租约失效就关 Job；平台不可达时不杀树，
//     由运行器本地租约（20s 无续租）兜底；
//   - 进程收尾后确认停止（终态由平台裁决，连接器不自报 done），运行目录由
//     运行器在中继关闭后清理。

const (
	defaultRunClaimBackoff = 2 * time.Second
	// runLeaseCheckInterval 是向平台校验租约的周期（KTD5：心跳 5s、失联 20s 杀树）。
	defaultRunLeaseCheckInterval = 5 * time.Second
	defaultRunEventRetry         = 2 * time.Second
	// defaultRunDrainWindow 给运行器关闭中继前的最后一次 flush 留窗口。
	defaultRunDrainWindow = 150 * time.Millisecond
	// runEventQueueMax 是单个运行的待发事件上限，防止平台长时不可达时无限占内存。
	runEventQueueMax      = 512
	runStopLedgerTTL      = 30 * time.Minute
	runStopReasonMaxBytes = 200
)

var errRunLoopNoClient = errors.New("运行循环缺少平台客户端")

// RunClient 是运行生命周期用到的设备端能力；生产实现是 (*Client)。
type RunClient interface {
	ClaimRun(ctx context.Context) (*RunStartPayload, error)
	SendRunEvents(ctx context.Context, req RunEventsRequest) (*RunEventsResponse, error)
	CheckRunLease(ctx context.Context, req RunLeaseRequest) (*RunLeaseResponse, error)
	AckRunStop(ctx context.Context, req RunStopRequest) (*RunStopResponse, error)
}

// RunProcess 是运行器返回的进程门闩；Wait 在进程树收尾后返回退出码与停止原因。
// *RunHandle 满足它，测试用自己的实现替代，不必碰平台专有的 Job 字段。
type RunProcess interface {
	Wait() (int, string)
}

// RunStarter 是本机运行器；生产实现是 realRunStarter（包住 *Runner）。
// 测试注入假实现，绝不启动真实 CLI。
type RunStarter interface {
	Start(req RunRequest) (RunProcess, error)
	Lease(sessionID, epoch int64)
	Cancel(sessionID, epoch int64, reason string) bool
}

// realRunStarter 把 *Runner 接到 RunStarter：Start 的错误与进程句柄原样透传。
type realRunStarter struct {
	runner *Runner
}

func (s realRunStarter) Start(req RunRequest) (RunProcess, error) {
	handle, err := s.runner.Start(req)
	if err != nil {
		return nil, err
	}
	if handle == nil {
		return nil, errors.New("运行器没有返回进程门闩")
	}
	return handle, nil
}

func (s realRunStarter) Lease(sessionID, epoch int64) { s.runner.Lease(sessionID, epoch) }

func (s realRunStarter) Cancel(sessionID, epoch int64, reason string) bool {
	return s.runner.Cancel(sessionID, epoch, reason)
}

type RunLoopOptions struct {
	Client RunClient
	// NewRunner 默认真实运行器；测试用它换入假运行器。
	NewRunner func(RunnerOptions) RunStarter
	Log       io.Writer
	// RootDir 是运行目录根，空表示运行器默认位置。
	RootDir       string
	ClaimBackoff  time.Duration
	LeaseCheck    time.Duration
	EventRetry    time.Duration
	DrainWindow   time.Duration
	FlushInterval time.Duration
	LeaseStaleFor time.Duration
}

// RunLoop 领取平台授权并把运行生命周期接到本机运行器。
type RunLoop struct {
	opts   RunLoopOptions
	runner RunStarter
	log    io.Writer

	mu     sync.Mutex
	active map[string]*activeRun
	closed map[string]closedRun
}

// closedRun 是已收尾运行的终态记录：平台重投时只复述，不补开进程。
type closedRun struct {
	req RunStopRequest
	at  time.Time
}

func NewRunLoop(opts RunLoopOptions) (*RunLoop, error) {
	if opts.Client == nil {
		return nil, errRunLoopNoClient
	}
	if opts.NewRunner == nil {
		opts.NewRunner = func(o RunnerOptions) RunStarter { return realRunStarter{runner: NewRunner(o)} }
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.ClaimBackoff <= 0 {
		opts.ClaimBackoff = defaultRunClaimBackoff
	}
	if opts.LeaseCheck <= 0 {
		opts.LeaseCheck = defaultRunLeaseCheckInterval
	}
	if opts.EventRetry <= 0 {
		opts.EventRetry = defaultRunEventRetry
	}
	if opts.DrainWindow <= 0 {
		opts.DrainWindow = defaultRunDrainWindow
	}
	l := &RunLoop{
		opts:   opts,
		log:    opts.Log,
		active: map[string]*activeRun{},
		closed: map[string]closedRun{},
	}
	l.runner = opts.NewRunner(RunnerOptions{
		RootDir:       opts.RootDir,
		OnEvents:      l.onEvents,
		FlushInterval: opts.FlushInterval,
		LeaseStaleFor: opts.LeaseStaleFor,
	})
	return l, nil
}

// Run 是领取循环本体；返回 nil 表示被 ctx 正常收尾。
func (l *RunLoop) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		payload, err := l.opts.Client.ClaimRun(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if IsConnectorRevoked(err) || errors.Is(err, ErrUnsupportedProtocolVersion) {
				return err
			}
			fmt.Fprintf(l.log, "领取运行授权失败，%s 后重试: %v\n", l.opts.ClaimBackoff, err)
			if !waitCtx(ctx, l.opts.ClaimBackoff) {
				return nil
			}
			continue
		}
		if payload == nil {
			if !waitCtx(ctx, l.opts.ClaimBackoff) {
				return nil
			}
			continue
		}
		l.adopt(ctx, payload)
	}
}

// adopt 处理一次领取：校验 → 账本去重 → 启动 → 交给独立的生命周期 goroutine。
func (l *RunLoop) adopt(ctx context.Context, p *RunStartPayload) {
	if err := p.Validate(); err != nil {
		// 缺 session/epoch 时连回报都对不上，只能留在日志里。
		fmt.Fprintf(l.log, "启动授权不可用，无法回报平台: %v\n", err)
		return
	}
	key := runLedgerKey(p.SessionID, p.Epoch)
	l.mu.Lock()
	_, running := l.active[key]
	prev, reported := l.closed[key]
	l.mu.Unlock()
	if running {
		fmt.Fprintf(l.log, "运行 %s 已在本机启动，忽略重复授权\n", key)
		return
	}
	if reported {
		l.confirmStop(ctx, key, prev.req, "重复授权")
		return
	}

	req, reason, err := runRequestFromPayload(p)
	if err != nil {
		fmt.Fprintf(l.log, "运行 %s 拒绝启动（%s）: %v\n", key, reason, err)
		l.reject(ctx, p, reason)
		return
	}
	if req.BypassPerms {
		fmt.Fprintf(l.log, "运行 %s 由平台授权跳过客户端权限确认\n", key)
	}
	ar := newActiveRun(p.SessionID, p.Epoch)
	l.mu.Lock()
	l.active[key] = ar
	l.mu.Unlock()
	handle, err := l.runner.Start(req)
	if err != nil {
		l.forget(key, ar)
		if errors.Is(err, ErrDuplicateRun) {
			// 账本与运行器不一致时不动平台状态：平台侧仍有自己的运行记录。
			fmt.Fprintf(l.log, "运行 %s 启动被运行器拒绝（本地仍然活跃）: %v\n", key, err)
			return
		}
		fmt.Fprintf(l.log, "运行 %s 启动失败: %v\n", key, err)
		if errors.Is(err, ErrRunCanceled) {
			l.rejectWith(ctx, p, RunFinalStatusCanceled, "canceled_before_start")
			return
		}
		l.reject(ctx, p, "run_start_failed")
		return
	}
	ar.handle = handle
	fmt.Fprintf(l.log, "运行 %s 已启动（运行时 %s）\n", key, p.RuntimeKind)
	go l.supervise(ctx, key, ar)
}

// supervise 收尾一次运行：租约与输出两条辅助循环随进程结束一起停。
func (l *RunLoop) supervise(ctx context.Context, key string, ar *activeRun) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); l.eventLoop(ctx, ar, stop) }()
	go func() { defer wg.Done(); l.leaseLoop(ctx, ar, stop) }()
	code, reason := ar.handle.Wait()
	close(stop)
	wg.Wait()
	req := ar.stopRequest(code, reason)
	// 先记终态再移出活跃表：重投授权在任何时刻都只会「复述」或「忽略」，不会补开进程。
	l.recordClosed(key, req)
	l.forget(key, ar)
	l.confirmStop(ctx, key, req, "运行收尾")
}

// eventLoop 上报输出：唤醒即发，失败由 ticker 重试。
func (l *RunLoop) eventLoop(ctx context.Context, ar *activeRun, stop <-chan struct{}) {
	ticker := time.NewTicker(l.opts.EventRetry)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			if !waitCtx(ctx, l.opts.DrainWindow) {
				return
			}
			for attempt := 0; attempt < 3 && ar.pendingCount() > 0 && ctx.Err() == nil; attempt++ {
				l.sendEvents(ctx, ar)
			}
			return
		case <-ar.wake:
			l.sendEvents(ctx, ar)
		case <-ticker.C:
			l.sendEvents(ctx, ar)
		}
	}
}

// sendEvents 上报一批输出。平台的 last_seq 是去重水位：重试已送达的 seq 由平台忽略。
func (l *RunLoop) sendEvents(ctx context.Context, ar *activeRun) {
	batch := ar.takeBatch(MaxRunEventsPerBatch)
	if len(batch) == 0 {
		return
	}
	resp, err := l.opts.Client.SendRunEvents(ctx, RunEventsRequest{
		ProtocolVersion: ProtocolVersion,
		SessionID:       ar.sessionID,
		Epoch:           ar.epoch,
		Events:          batch,
	})
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(l.log, "运行 %d/%d 上报 %d 条输出失败，稍后重试: %v\n",
				ar.sessionID, ar.epoch, len(batch), err)
		}
		return
	}
	sent := batch[len(batch)-1].Seq
	if resp != nil && resp.LastSeq > sent {
		sent = resp.LastSeq
	}
	ar.markSent(sent)
}

// leaseLoop 校验租约：有效则续本机租约；平台要求停止或租约失效即关树。
func (l *RunLoop) leaseLoop(ctx context.Context, ar *activeRun, stop <-chan struct{}) {
	ticker := time.NewTicker(l.opts.LeaseCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			resp, err := l.opts.Client.CheckRunLease(ctx, RunLeaseRequest{
				ProtocolVersion: ProtocolVersion,
				SessionID:       ar.sessionID,
				Epoch:           ar.epoch,
			})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				// 平台不可达不杀树：运行器本地租约到期会自己停（KTD5）。
				fmt.Fprintf(l.log, "运行 %d/%d 租约校验失败: %v\n", ar.sessionID, ar.epoch, err)
				continue
			}
			if resp != nil && resp.Valid {
				l.runner.Lease(ar.sessionID, ar.epoch)
				continue
			}
			final, reason := "", "lease_lost"
			if resp != nil {
				if s := strings.TrimSpace(resp.FinalStatus); s != "" {
					final = s
				}
				if s := strings.TrimSpace(resp.Reason); s != "" {
					reason = s
				}
			}
			ar.setPlatformStop(final, reason)
			fmt.Fprintf(l.log, "平台要求停止运行 %d/%d（%s），关闭进程树\n", ar.sessionID, ar.epoch, reason)
			l.runner.Cancel(ar.sessionID, ar.epoch, reason)
			return
		}
	}
}

// reject 上报「没有启动」的失败终态，避免平台一直停在停止待确认。
func (l *RunLoop) reject(ctx context.Context, p *RunStartPayload, reason string) {
	l.rejectWith(ctx, p, RunFinalStatusFailed, reason)
}

func (l *RunLoop) rejectWith(ctx context.Context, p *RunStartPayload, final, reason string) {
	key := runLedgerKey(p.SessionID, p.Epoch)
	req := RunStopRequest{
		ProtocolVersion: ProtocolVersion,
		SessionID:       p.SessionID,
		Epoch:           p.Epoch,
		FinalStatus:     final,
		Reason:          trimReason(reason),
		ExitCode:        -1,
	}
	l.recordClosed(key, req)
	l.confirmStop(ctx, key, req, "启动被拒")
}

// confirmStop 确认停止并回报退出码；终态由平台裁决，连接器只复述平台给的值。
func (l *RunLoop) confirmStop(ctx context.Context, key string, req RunStopRequest, note string) {
	if ctx.Err() != nil {
		fmt.Fprintf(l.log, "%s：连接器退出中，运行 %s 的停止确认留给平台租约到期回收\n", note, key)
		return
	}
	resp, err := l.opts.Client.AckRunStop(ctx, req)
	if err != nil {
		fmt.Fprintf(l.log, "%s：运行 %s 停止确认失败（平台会按租约到期回收）: %v\n", note, key, err)
		return
	}
	status := ""
	if resp != nil {
		status = resp.SessionStatus
	}
	fmt.Fprintf(l.log, "%s：运行 %s 已停止，平台会话状态 %q，退出码 %d\n", note, key, status, req.ExitCode)
}

func (l *RunLoop) forget(key string, ar *activeRun) {
	l.mu.Lock()
	if l.active[key] == ar {
		delete(l.active, key)
	}
	l.mu.Unlock()
}

func (l *RunLoop) recordClosed(key string, req RunStopRequest) {
	now := time.Now()
	l.mu.Lock()
	l.closed[key] = closedRun{req: req, at: now}
	cutoff := now.Add(-runStopLedgerTTL)
	for k, v := range l.closed {
		if v.at.Before(cutoff) {
			delete(l.closed, k)
		}
	}
	l.mu.Unlock()
}

// onEvents 是运行器的输出回调：按 session+epoch 路由到本地账本里的运行。
func (l *RunLoop) onEvents(sessionID, epoch int64, events []RunEvent) {
	if len(events) == 0 {
		return
	}
	key := runLedgerKey(sessionID, epoch)
	l.mu.Lock()
	ar := l.active[key]
	l.mu.Unlock()
	if ar == nil {
		fmt.Fprintf(l.log, "运行 %s 不在本机账本，丢弃 %d 条输出\n", key, len(events))
		return
	}
	ar.enqueue(events)
}

// ---------- 本机运行状态 ----------

// activeRun 是一次运行在连接器侧的账本项；可变字段由 mu 保护。
type activeRun struct {
	sessionID int64
	epoch     int64
	handle    RunProcess
	wake      chan struct{}

	mu             sync.Mutex
	pending        []RunEvent
	sentSeq        int64
	platformFinal  string
	platformReason string
}

func newActiveRun(sessionID, epoch int64) *activeRun {
	return &activeRun{sessionID: sessionID, epoch: epoch, wake: make(chan struct{}, 1)}
}

func (a *activeRun) enqueue(events []RunEvent) {
	a.mu.Lock()
	for _, ev := range events {
		if len(a.pending) >= runEventQueueMax {
			// 平台长时间不可达时先保旧事件：seq 单调，重连后从断点续传。
			break
		}
		a.pending = append(a.pending, ev)
	}
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// takeBatch 取一批待发事件：按 seq 排序去重，已上报水位以下的一律丢弃。
func (a *activeRun) takeBatch(limit int) []RunEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 {
		return nil
	}
	sort.SliceStable(a.pending, func(i, j int) bool { return a.pending[i].Seq < a.pending[j].Seq })
	kept := a.pending[:0]
	for _, ev := range a.pending {
		if ev.Seq <= a.sentSeq {
			continue
		}
		if n := len(kept); n > 0 && kept[n-1].Seq == ev.Seq {
			continue
		}
		kept = append(kept, ev)
	}
	a.pending = kept
	n := len(a.pending)
	if n > limit {
		n = limit
	}
	return append([]RunEvent(nil), a.pending[:n]...)
}

func (a *activeRun) markSent(seq int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if seq <= a.sentSeq {
		return
	}
	a.sentSeq = seq
	kept := a.pending[:0]
	for _, ev := range a.pending {
		if ev.Seq > a.sentSeq {
			kept = append(kept, ev)
		}
	}
	a.pending = kept
}

func (a *activeRun) pendingCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending)
}

func (a *activeRun) setPlatformStop(final, reason string) {
	a.mu.Lock()
	a.platformFinal = final
	a.platformReason = reason
	a.mu.Unlock()
}

// stopRequest 组装停止确认。平台已给终态（含 done）时原样复述，否则按本机停止原因收敛：
// 自然退出与超时不替平台裁决，取消类原因报 canceled。
func (a *activeRun) stopRequest(exitCode int, stopReason string) RunStopRequest {
	a.mu.Lock()
	final, reason := a.platformFinal, a.platformReason
	a.mu.Unlock()
	if reason == "" {
		reason = strings.TrimSpace(stopReason)
	}
	if reason == "" {
		reason = "run_exited"
	}
	if final == "" {
		switch reason {
		case "timeout", "run_exited":
		default:
			final = RunFinalStatusCanceled
		}
	}
	return RunStopRequest{
		ProtocolVersion: ProtocolVersion,
		SessionID:       a.sessionID,
		Epoch:           a.epoch,
		FinalStatus:     final,
		Reason:          trimReason(reason),
		ExitCode:        exitCode,
	}
}

// ---------- 授权与配置快照校验 ----------

// runRequestFromPayload 把一次性授权翻译成本机运行请求；返回的 reason 是
// 可回报平台的非秘密分类，error 里也不含密钥正文。
func runRequestFromPayload(p *RunStartPayload) (RunRequest, string, error) {
	if err := p.Validate(); err != nil {
		return RunRequest{}, "authorization_invalid", err
	}
	if p.MCP == nil || strings.TrimSpace(p.MCP.URL) == "" || strings.TrimSpace(p.MCP.Token) == "" {
		return RunRequest{}, "authorization_invalid", errors.New("启动授权缺少会话 MCP 端点或令牌")
	}
	now := time.Now()
	if !p.Deadline.IsZero() && !now.Before(p.Deadline) {
		return RunRequest{}, "deadline_expired", errors.New("启动授权已过期")
	}
	timeout := time.Duration(p.TimeoutMS) * time.Millisecond
	if timeout < 0 {
		timeout = 0
	}
	if !p.Deadline.IsZero() {
		if left := p.Deadline.Sub(now); timeout == 0 || left < timeout {
			timeout = left
		}
	}
	source := normalizeRunConfigSource(p.ConfigSource)
	req := RunRequest{
		SessionID:        p.SessionID,
		Epoch:            p.Epoch,
		RuntimeKind:      p.RuntimeKind,
		Argv:             append([]string(nil), p.Argv...),
		Prompt:           p.Prompt,
		Timeout:          timeout,
		ConfigSource:     source,
		MCPPlatformURL:   strings.TrimSpace(p.MCP.URL),
		MCPPlatformToken: strings.TrimSpace(p.MCP.Token),
		BypassPerms:      p.BypassPerms,
	}
	switch source {
	case ConfigSourceClient:
		if p.RunConfig != nil {
			return RunRequest{}, "config_snapshot_invalid", errors.New("配置来源是 client，但授权里带了 profile 快照")
		}
	case ConfigSourceProfile:
		profile, err := profileFromRunConfig(p.RuntimeKind, p.RunConfig, p.ConfigFingerprint)
		if err != nil {
			return RunRequest{}, "config_snapshot_invalid", err
		}
		req.Profile = profile
	default:
		return RunRequest{}, "config_source_invalid", fmt.Errorf("未知配置来源 %q", p.ConfigSource)
	}
	return req, "", nil
}

// normalizeRunConfigSource 收敛两种拼写：平台 schema 落库值是 llm_profile。
func normalizeRunConfigSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ConfigSourceClient:
		return ConfigSourceClient
	case "llm_profile", ConfigSourceProfile:
		return ConfigSourceProfile
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// profileFromRunConfig 把平台渲染好的配置快照还原成本机 profile：运行器按 profile
// 重渲染并写进本次运行目录，因此必须确认重渲染结果与平台快照一致（指纹 + 目录变量）
// 才允许启动；不一致宁可不启动，也不用未经验证的配置去调模型。
func profileFromRunConfig(runtimeKind string, snap *RunConfigPayload, wantFingerprint string) (*ProfileInput, error) {
	if snap == nil {
		return nil, errors.New("profile 来源缺少配置快照")
	}
	kind := strings.ToLower(strings.TrimSpace(runtimeKind))
	if n := strings.ToLower(strings.TrimSpace(snap.RuntimeKind)); n != "" && n != kind {
		return nil, fmt.Errorf("配置快照运行时 %q 与启动授权 %q 不一致", snap.RuntimeKind, runtimeKind)
	}
	if src := normalizeRunConfigSource(snap.ConfigSource); src != ConfigSourceProfile {
		return nil, fmt.Errorf("配置快照来源不是 profile: %q", snap.ConfigSource)
	}
	if len(snap.Files) == 0 {
		return nil, errors.New("配置快照没有文件")
	}
	files := make(map[string][]byte, len(snap.Files))
	for _, f := range snap.Files {
		rel := filepath.Clean(strings.TrimSpace(f.Path))
		if rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("配置快照文件名越界: %q", f.Path)
		}
		files[filepath.ToSlash(rel)] = f.Content
	}
	var (
		profile ProfileInput
		err     error
	)
	switch kind {
	case RuntimeClaude:
		profile, err = claudeProfileFromSnapshot(files)
	case RuntimePi:
		profile, err = piProfileFromSnapshot(files)
	default:
		return nil, fmt.Errorf("%w: %q", ErrRuntimeUnsupported, runtimeKind)
	}
	if err != nil {
		return nil, err
	}
	plan, err := BuildProfileConfig(kind, profile)
	if err != nil {
		return nil, err
	}
	if dir := strings.TrimSpace(snap.ConfigDirVar); dir != "" && dir != plan.ConfigDirVar {
		return nil, fmt.Errorf("配置快照目录变量 %q 与本地期望 %q 不一致", snap.ConfigDirVar, plan.ConfigDirVar)
	}
	if want := strings.TrimSpace(wantFingerprint); want != "" && SnapshotFingerprint(plan, profile.APIKey) != want {
		return nil, errors.New("配置快照指纹与本地重渲染结果不一致")
	}
	return &profile, nil
}

// claudeProfileFromSnapshot 读回 CLAUDE_CONFIG_DIR/settings.json 的 env 三项。
func claudeProfileFromSnapshot(files map[string][]byte) (ProfileInput, error) {
	raw, ok := files[claudeSettingsFile]
	if !ok {
		return ProfileInput{}, fmt.Errorf("配置快照缺少 %s", claudeSettingsFile)
	}
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ProfileInput{}, fmt.Errorf("配置快照 %s 不是合法 JSON", claudeSettingsFile)
	}
	return ProfileInput{
		Format:  "anthropic",
		Model:   strings.TrimSpace(doc.Env["ANTHROPIC_MODEL"]),
		BaseURL: strings.TrimSpace(doc.Env["ANTHROPIC_BASE_URL"]),
		APIKey:  firstNonEmptyValue(doc.Env["ANTHROPIC_API_KEY"], doc.Env["ANTHROPIC_AUTH_TOKEN"]),
	}, nil
}

// piSnapshotProvider 只取 pi models.json 里生成配置用到的字段。
type piSnapshotProvider struct {
	BaseURL string `json:"baseUrl"`
	API     string `json:"api"`
	APIKey  string `json:"apiKey"`
	Models  []struct {
		ID string `json:"id"`
	} `json:"models"`
}

// piProfileFromSnapshot 读回 PI_CODING_AGENT_DIR 下的 models.json provider 定义。
func piProfileFromSnapshot(files map[string][]byte) (ProfileInput, error) {
	raw, ok := files[piModelsFile]
	if !ok {
		return ProfileInput{}, fmt.Errorf("配置快照缺少 %s", piModelsFile)
	}
	var doc struct {
		Providers map[string]piSnapshotProvider `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ProfileInput{}, fmt.Errorf("配置快照 %s 不是合法 JSON", piModelsFile)
	}
	if len(doc.Providers) != 1 {
		return ProfileInput{}, fmt.Errorf("配置快照应只含一个 provider，实际 %d 个", len(doc.Providers))
	}
	for providerID, provider := range doc.Providers {
		id, ok := piProfileIDFromProvider(providerID)
		if !ok {
			return ProfileInput{}, fmt.Errorf("配置快照 provider %q 不是连接器生成的", providerID)
		}
		var format string
		switch provider.API {
		case APIKindOpenAIChat:
			format = "openai"
		case APIKindAnthropicMessages:
			format = "anthropic"
		default:
			return ProfileInput{}, fmt.Errorf("配置快照 provider 协议未知: %q", provider.API)
		}
		if len(provider.Models) != 1 {
			return ProfileInput{}, fmt.Errorf("配置快照应只含一个模型，实际 %d 个", len(provider.Models))
		}
		return ProfileInput{
			ID:      id,
			Format:  format,
			BaseURL: strings.TrimSpace(provider.BaseURL),
			Model:   strings.TrimSpace(provider.Models[0].ID),
			APIKey:  strings.TrimSpace(provider.APIKey),
		}, nil
	}
	return ProfileInput{}, errors.New("配置快照没有 provider")
}

// piProfileIDFromProvider 反解 providerProviderID 里的 profile id，重渲染才能得到同名 provider。
func piProfileIDFromProvider(providerID string) (int64, bool) {
	const prefix = "ctftutor-profile"
	if providerID == prefix {
		return 0, true
	}
	rest, ok := strings.CutPrefix(providerID, prefix+"-")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ---------- 小工具 ----------

// runLedgerKey 是本地账本的 key：session+epoch 唯一标识一次运行。
func runLedgerKey(sessionID, epoch int64) string {
	return fmt.Sprintf("%d:%d", sessionID, epoch)
}

func firstNonEmptyValue(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// trimReason 只截断长度：停止原因是平台侧可读的分类与运行器原因，不含密钥。
func trimReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if len(reason) <= runStopReasonMaxBytes {
		return reason
	}
	cut := reason[:runStopReasonMaxBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// waitCtx 等待 d，ctx 结束返回 false。
func waitCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
