package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultCallTimeout 是单次后端调用的上限：超时只能落到 stopping/cleanup_failed，
	// 不能因为远端没回话就当作已关闭。
	DefaultCallTimeout = 30 * time.Second
	// DefaultCapabilityTTL 是单次运行能力的有效期，不是管理器设备凭据。
	DefaultCapabilityTTL = 15 * time.Minute
)

// State 与 U1 账本的状态字符串一一对应，U6 直接映射，不做第二套命名。
type State string

const (
	StatePreparing     State = "preparing"
	StateStarting      State = "starting"
	StateRunning       State = "running"
	StateStopping      State = "stopping"
	StateClosed        State = "closed"
	StateBlocked       State = "blocked"
	StateCleanupFailed State = "cleanup_failed"
)

// allowTransition 与 U1 账本状态机一致；管理器只向前推进。
func allowTransition(from, to State) bool {
	switch from {
	case StatePreparing:
		return to == StateStarting || to == StateBlocked || to == StateCleanupFailed
	case StateStarting:
		return to == StateRunning || to == StateStopping || to == StateCleanupFailed
	case StateRunning:
		return to == StateStopping || to == StateCleanupFailed
	case StateStopping:
		return to == StateClosed || to == StateCleanupFailed
	case StateCleanupFailed:
		// 人工重试清理成功后才允许关闭。
		return to == StateClosed
	}
	return false
}

// Request 是管理器唯一的输入。字段全部是登记标识与相对名字，没有命令、参数、
// 宿主路径、socket、DSN、凭据或裁决数据；JSON 解码拒绝未知字段。
type Request struct {
	RunID     string    `json:"run_id"`
	Backend   string    `json:"backend"`
	Image     string    `json:"image"`
	Disk      string    `json:"disk"`
	Network   string    `json:"network"`
	Workspace string    `json:"workspace"`
	Resources Resources `json:"resources"`
}

// DecodeRequest 严格解码：任何额外字段都视为试图注入自由命令或管理接口。
func DecodeRequest(r io.Reader) (Request, error) {
	var req Request
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrRequestRejected, err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return Request{}, fmt.Errorf("%w: 请求必须只含一个 JSON 值", ErrRequestRejected)
	}
	return req, nil
}

// Spec 是策略解析后交给后端的唯一参数集合，只在管理器进程内流转。
type Spec struct {
	RunID       string
	Backend     string
	ImageDigest string
	DiskPath    string
	DiskDigest  string
	SecureBoot  *bool
	Network     string
	NetworkMode string
	Workspace   string
	Resources   Resources
}

// ArtifactRef 是受限制品引用，不是宿主路径。
type ArtifactRef struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// Grant 是发给单次运行的能力令牌；它不是管理器设备凭据，也不能换取管理接口。
type Grant struct {
	RunID      string    `json:"run_id"`
	Backend    string    `json:"backend"`
	Capability string    `json:"capability"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// WorkerSpec 是交给隔离 Worker 的最小配置：没有 Docker socket、Hyper-V 管理
// 凭据、数据库 DSN、宿主路径或裁决数据。
type WorkerSpec struct {
	RunID      string        `json:"run_id"`
	Backend    string        `json:"backend"`
	Capability string        `json:"capability"`
	Inputs     []ArtifactRef `json:"inputs,omitempty"`
	ExpiresAt  time.Time     `json:"expires_at"`
}

func (g Grant) WorkerSpec(inputs []ArtifactRef) WorkerSpec {
	return WorkerSpec{
		RunID:      g.RunID,
		Backend:    g.Backend,
		Capability: g.Capability,
		Inputs:     inputs,
		ExpiresAt:  g.ExpiresAt,
	}
}

// Backend 只负责环境生命周期，不裁决 flag，也不接触数据库。
type Backend interface {
	Prepare(context.Context, Spec) (string, error)
	Start(context.Context, string) error
	Stop(context.Context, string) error
	Collect(context.Context, string) ([]ArtifactRef, error)
	Destroy(context.Context, string) (string, error)
	Status(context.Context, string) (string, error)
}

// UnavailableBackend 是真实后端（U3/U5）落地前的占位：所有调用明确报不可用，
// 绝不静默成功，也不回退到宿主执行。
type UnavailableBackend string

func (b UnavailableBackend) Prepare(context.Context, Spec) (string, error) {
	return "", fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

func (b UnavailableBackend) Start(context.Context, string) error {
	return fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

func (b UnavailableBackend) Stop(context.Context, string) error {
	return fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

func (b UnavailableBackend) Collect(context.Context, string) ([]ArtifactRef, error) {
	return nil, fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

func (b UnavailableBackend) Destroy(context.Context, string) (string, error) {
	return "", fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

func (b UnavailableBackend) Status(context.Context, string) (string, error) {
	return "", fmt.Errorf("%w: %s", ErrBackendUnavailable, string(b))
}

// Instance 是管理器对外视图。它不含工作区、VHDX 或其他宿主路径。
type Instance struct {
	RunID      string    `json:"run_id"`
	Backend    string    `json:"backend"`
	State      State     `json:"state"`
	BackendRef string    `json:"backend_ref,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Evidence   string    `json:"evidence,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type instance struct {
	mu    sync.Mutex
	view  Instance
	req   Request
	grant Grant
}

type Option func(*Manager)

func WithClock(now func() time.Time) Option {
	return func(m *Manager) { m.now = now }
}

func WithCallTimeout(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.callTimeout = d
		}
	}
}

func WithCapabilityTTL(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.capTTL = d
		}
	}
}

// WithEvidenceValidator 允许部署按后端证明要求收紧清理证据；默认只要求非空。
func WithEvidenceValidator(check func(string) error) Option {
	return func(m *Manager) {
		if check != nil {
			m.evidenceOK = check
		}
	}
}

// Manager 持有实例状态与按后端的清理熔断。它只依赖可注入的 Backend，
// 不直接接触 Docker/Hyper-V、数据库或平台协议。
type Manager struct {
	policy      *Policy
	backends    map[string]Backend
	now         func() time.Time
	callTimeout time.Duration
	capTTL      time.Duration
	evidenceOK  func(string) error

	mu            sync.Mutex
	instances     map[string]*instance
	blocked       map[string]string
	cleanupFailed map[string]int
}

func NewManager(p *Policy, backends map[string]Backend, opts ...Option) (*Manager, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	m := &Manager{
		policy:        p,
		backends:      make(map[string]Backend, len(backends)),
		now:           time.Now,
		callTimeout:   DefaultCallTimeout,
		capTTL:        DefaultCapabilityTTL,
		evidenceOK:    nonEmptyEvidence,
		instances:     map[string]*instance{},
		blocked:       map[string]string{},
		cleanupFailed: map[string]int{},
	}
	for name, backend := range backends {
		if !ValidBackend(name) {
			return nil, fmt.Errorf("%w: %q", ErrBackendInvalid, name)
		}
		if backend == nil {
			return nil, fmt.Errorf("%w: %q", ErrBackendUnavailable, name)
		}
		m.backends[name] = backend
	}
	for _, opt := range opts {
		opt(m)
	}
	return m, nil
}

func nonEmptyEvidence(evidence string) error {
	if strings.TrimSpace(evidence) == "" {
		return errors.New("清理证据为空")
	}
	return nil
}

// PolicyDigest 供 U6 把运行绑定到本次装载的策略版本。
func (m *Manager) PolicyDigest() string { return m.policy.Digest() }

// Prepare 校验登记标识并创建实例，成功后才进入 starting。所有拒绝路径都是
// blocked 且零 spawn。
func (m *Manager) Prepare(ctx context.Context, req Request) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	if strings.TrimSpace(req.RunID) == "" {
		return Instance{}, fmt.Errorf("%w: 缺少运行标识", ErrRequestRejected)
	}
	inst, existed := m.instanceFor(req)
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if existed {
		if inst.req != req {
			return inst.view, fmt.Errorf("%w: 运行 %q 已用不同参数登记", ErrInstanceConflict, req.RunID)
		}
		// 只有仍在推进中的实例才算已就绪；blocked/cleanup_failed/closed 必须让调用方
		// 看到错误，否则会误以为环境可用并继续 Start。
		switch inst.view.State {
		case StatePreparing, StateStarting, StateRunning, StateStopping:
			return inst.view, nil
		default:
			return inst.view, fmt.Errorf("%w: 运行 %q 当前状态 %s，不能视为已就绪", ErrStateTransition, req.RunID, inst.view.State)
		}
	}

	if reason, blocked := m.blockedFor(req.Backend); blocked {
		return m.fail(inst, StateBlocked, "后端因清理失败熔断: "+reason, fmt.Errorf("%w: %s", ErrBackendBlocked, req.Backend))
	}
	if !ValidBackend(req.Backend) {
		return m.fail(inst, StateBlocked, "后端不在白名单: "+req.Backend, fmt.Errorf("%w: %q", ErrBackendInvalid, req.Backend))
	}
	if !m.policy.Enabled(req.Backend) {
		return m.fail(inst, StateBlocked, "策略未启用后端: "+req.Backend, fmt.Errorf("%w: %q", ErrBackendInvalid, req.Backend))
	}
	backend := m.backends[req.Backend]
	if backend == nil {
		return m.fail(inst, StateBlocked, "后端未实现: "+req.Backend, fmt.Errorf("%w: %s", ErrBackendUnavailable, req.Backend))
	}
	spec, err := m.policy.resolveSpec(req)
	if err != nil {
		return m.fail(inst, StateBlocked, err.Error(), err)
	}

	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	ref, err := backend.Prepare(callCtx, spec)
	cancel()
	if err != nil {
		if errors.Is(err, ErrBackendUnavailable) {
			return m.fail(inst, StateBlocked, "后端不可用: "+err.Error(), fmt.Errorf("%w: %w", ErrBackendUnavailable, err))
		}
		// 创建失败可能留下半成品：先尽力清理，清理不掉就熔断后端。
		if cleanupErr := m.destroyAfterFailure(ctx, backend); cleanupErr != nil {
			return m.fail(inst, StateCleanupFailed, "创建失败且无法清理: "+cleanupErr.Error(), fmt.Errorf("%w: %w", ErrCleanupFailed, err))
		}
		return m.fail(inst, StateBlocked, "创建失败: "+err.Error(), err)
	}
	inst.view.BackendRef = ref
	if err := m.setState(inst, StateStarting); err != nil {
		return inst.view, err
	}
	return inst.view, nil
}

// Start 只在 starting 上执行一次；已在 running 时返回同一份能力，不重复启动。
func (m *Manager) Start(ctx context.Context, runID string) (Grant, error) {
	if err := ctx.Err(); err != nil {
		return Grant{}, err
	}
	inst, err := m.get(runID)
	if err != nil {
		return Grant{}, err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	switch inst.view.State {
	case StateRunning:
		return inst.grant, nil
	case StateStarting:
	default:
		return Grant{}, fmt.Errorf("%w: %s -> running", ErrStateTransition, inst.view.State)
	}
	backend := m.backends[inst.view.Backend]
	if backend == nil {
		return Grant{}, fmt.Errorf("%w: %s", ErrBackendUnavailable, inst.view.Backend)
	}
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	err = backend.Start(callCtx, inst.view.BackendRef)
	cancel()
	if err != nil {
		// 启动失败停在 stopping：调用方必须再走 Destroy 才可能 closed。
		inst.view.Reason = "启动失败: " + err.Error()
		_ = m.setState(inst, StateStopping)
		return Grant{}, fmt.Errorf("%w: %w", ErrBackendFailed, err)
	}
	grant := Grant{RunID: runID, Backend: inst.view.Backend, Capability: newCapability(), ExpiresAt: m.now().Add(m.capTTL)}
	inst.grant = grant
	if err := m.setState(inst, StateRunning); err != nil {
		return Grant{}, err
	}
	return grant, nil
}

// Stop 幂等：running/starting 第一次推进到 stopping，之后重复调用不再触达后端。
func (m *Manager) Stop(ctx context.Context, runID string) (Instance, error) {
	inst, err := m.get(runID)
	if err != nil {
		return Instance{}, err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	switch inst.view.State {
	case StateStopping, StateClosed, StateBlocked, StateCleanupFailed:
		return inst.view, nil
	case StateRunning, StateStarting:
	default:
		return inst.view, fmt.Errorf("%w: %s -> stopping", ErrStateTransition, inst.view.State)
	}
	if err := m.setState(inst, StateStopping); err != nil {
		return inst.view, err
	}
	backend := m.backends[inst.view.Backend]
	if backend == nil {
		return inst.view, fmt.Errorf("%w: %s", ErrBackendUnavailable, inst.view.Backend)
	}
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	err = backend.Stop(callCtx, inst.view.BackendRef)
	cancel()
	if err != nil {
		inst.view.Reason = "停止失败: " + err.Error()
		_ = m.setState(inst, StateCleanupFailed)
		return inst.view, fmt.Errorf("%w: %w", ErrBackendFailed, err)
	}
	return inst.view, nil
}

// Destroy 幂等：只有拿到后端清理证据才允许 closed；失败或证据不足落
// cleanup_failed 并熔断该后端，绝不假装关闭。
func (m *Manager) Destroy(ctx context.Context, runID string) (Instance, error) {
	inst, err := m.get(runID)
	if err != nil {
		return Instance{}, err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	switch inst.view.State {
	case StateClosed, StateBlocked:
		return inst.view, nil
	case StatePreparing:
		return inst.view, fmt.Errorf("%w: preparing 阶段不得销毁", ErrStateTransition)
	case StateStarting, StateRunning:
		if err := m.setState(inst, StateStopping); err != nil {
			return inst.view, err
		}
		if backend := m.backends[inst.view.Backend]; backend != nil {
			stopCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
			_ = backend.Stop(stopCtx, inst.view.BackendRef)
			cancel()
		}
	}
	backend := m.backends[inst.view.Backend]
	if backend == nil {
		return m.cleanupFailedView(inst, fmt.Errorf("%w: %s", ErrBackendUnavailable, inst.view.Backend))
	}
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	evidence, err := backend.Destroy(callCtx, inst.view.BackendRef)
	cancel()
	if err != nil {
		return m.cleanupFailedView(inst, err)
	}
	if err = m.evidenceOK(evidence); err != nil {
		return m.cleanupFailedView(inst, err)
	}
	inst.view.Evidence = evidence
	inst.view.Reason = ""
	if err := m.setState(inst, StateClosed); err != nil {
		return inst.view, err
	}
	return inst.view, nil
}

func (m *Manager) Status(_ context.Context, runID string) (Instance, error) {
	inst, err := m.get(runID)
	if err != nil {
		return Instance{}, err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.view, nil
}

func (m *Manager) Collect(ctx context.Context, runID string) ([]ArtifactRef, error) {
	inst, err := m.get(runID)
	if err != nil {
		return nil, err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	switch inst.view.State {
	case StateRunning, StateStopping:
	default:
		return nil, fmt.Errorf("%w: %s 不能回收制品", ErrStateTransition, inst.view.State)
	}
	backend := m.backends[inst.view.Backend]
	if backend == nil {
		return nil, fmt.Errorf("%w: %s", ErrBackendUnavailable, inst.view.Backend)
	}
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	return backend.Collect(callCtx, inst.view.BackendRef)
}

// BackendStatus 把后端自报状态透传给上层；它不是关闭证据。
func (m *Manager) BackendStatus(ctx context.Context, runID string) (string, error) {
	inst, err := m.get(runID)
	if err != nil {
		return "", err
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	backend := m.backends[inst.view.Backend]
	if backend == nil {
		return "", fmt.Errorf("%w: %s", ErrBackendUnavailable, inst.view.Backend)
	}
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	return backend.Status(callCtx, inst.view.BackendRef)
}

// Shutdown 代表管理器退出：非终态实例一律先停再清理，结果只能是
// stopping/cleanup_failed/closed，不存在「关掉管理器就当作已关闭」。
func (m *Manager) Shutdown(ctx context.Context) []Instance {
	m.mu.Lock()
	ids := make([]string, 0, len(m.instances))
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)

	views := make([]Instance, 0, len(ids))
	for _, id := range ids {
		inst, err := m.Status(ctx, id)
		if err != nil {
			continue
		}
		switch inst.State {
		case StateStarting, StateRunning:
			_, _ = m.Stop(ctx, id)
			_, _ = m.Destroy(ctx, id)
		case StateStopping:
			_, _ = m.Destroy(ctx, id)
		}
		if view, err := m.Status(ctx, id); err == nil {
			views = append(views, view)
		}
	}
	return views
}

func (m *Manager) instanceFor(req Request) (*instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst, ok := m.instances[req.RunID]; ok {
		return inst, true
	}
	inst := &instance{
		req: req,
		view: Instance{
			RunID:     req.RunID,
			Backend:   req.Backend,
			State:     StatePreparing,
			UpdatedAt: m.now(),
		},
	}
	m.instances[req.RunID] = inst
	return inst, false
}

func (m *Manager) get(runID string) (*instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[runID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownInstance, runID)
	}
	return inst, nil
}

func (m *Manager) blockedFor(backend string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	reason, ok := m.blocked[backend]
	return reason, ok
}

// setState 在实例锁内推进状态，并按后端维护清理失败熔断计数。
func (m *Manager) setState(inst *instance, to State) error {
	from := inst.view.State
	if from != to {
		if !allowTransition(from, to) {
			return fmt.Errorf("%w: %s -> %s", ErrStateTransition, from, to)
		}
		inst.view.State = to
		inst.view.UpdatedAt = m.now()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case to == StateCleanupFailed:
		if from != to {
			m.cleanupFailed[inst.view.Backend]++
		}
		m.blocked[inst.view.Backend] = inst.view.Reason
	case from == StateCleanupFailed && to == StateClosed:
		if m.cleanupFailed[inst.view.Backend] > 1 {
			m.cleanupFailed[inst.view.Backend]--
		} else {
			delete(m.cleanupFailed, inst.view.Backend)
			delete(m.blocked, inst.view.Backend)
		}
	}
	return nil
}

func (m *Manager) fail(inst *instance, to State, reason string, err error) (Instance, error) {
	inst.view.Reason = reason
	_ = m.setState(inst, to)
	return inst.view, err
}

func (m *Manager) cleanupFailedView(inst *instance, cause error) (Instance, error) {
	inst.view.Reason = "清理失败: " + cause.Error()
	_ = m.setState(inst, StateCleanupFailed)
	return inst.view, fmt.Errorf("%w: %w", ErrCleanupFailed, cause)
}

// destroyAfterFailure 用脱离原 ctx 的短超时重试清理，避免请求超时后不清理。
func (m *Manager) destroyAfterFailure(ctx context.Context, backend Backend) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.callTimeout)
	defer cancel()
	evidence, err := backend.Destroy(cleanupCtx, "")
	if err != nil {
		return err
	}
	return m.evidenceOK(evidence)
}

func newCapability() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// 熵源失败时宁可拒绝启动运行，也不发可猜测的能力。
		panic("executor: 无法生成运行能力: " + err.Error())
	}
	return hex.EncodeToString(buf)
}
