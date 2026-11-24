package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// 隔离执行器与平台之间的运行协议（计划 2026-11-20 U6 / KTD2 / KTD6）。
//
// 与 connector/protocol_runs.go 并列而不是复用：
//   - Windows 运行的 argv 来自本机发现项，隔离运行的 CLI 由 Worker 镜像固定；
//   - 设备长期 token 只用于设备端鉴权，任何载荷都不携带它；
//   - 载荷只允许登记 ID（镜像/磁盘/网络/工作区/MCP 端点）与相对名，
//     不允许自由 URL、宿主路径、数据库 DSN 或裁决数据。
//
// 平台仍然唯一持有会话 MCP 令牌、租约、事件 seq 与 flag 裁决；执行器只拿到
// 一次运行的登记标识、资源预算与题面文字。

const (
	// RunProtocolVersion 是隔离运行协议的独立版本号，与 connector.ProtocolVersion 无关。
	RunProtocolVersion = 1

	StreamStdout = "stdout"
	StreamStderr = "stderr"

	MaxRunEventsPerBatch = 200
	MaxRunEventTextBytes = 16 << 10
	MaxRunPromptBytes    = 256 << 10
	MaxRunReasonBytes    = 512

	// 停止回报只接受平台可下发或执行器可自报的终态；done 只能由平台裁决。
	RunFinalStatusCanceled = "canceled"
	RunFinalStatusDone     = "done"
	RunFinalStatusFailed   = "failed"

	// 清理报告的两种结果：closed 表示已停止并销毁，cleanup_failed 表示清理失败。
	CleanupOutcomeClosed = "closed"
	CleanupOutcomeFailed = "cleanup_failed"

	// MCPEndpointSession 是平台会话 MCP 的登记 ID；载荷里只有这个 ID 与令牌，
	// 没有可用 URL——执行器按本机配置解析实际入口。
	MCPEndpointSession = "session_mcp"

	// 统一解题策略（计划 2026-11-23 KTD1）：两种策略共享运行服务。
	StrategyPlannerWorker = "planner_worker"
	StrategyDirectCLI     = "direct_cli"

	// KindBuiltinWorker 是隔离环境内完整 LLM worker 的运行类型（U5/U6 实现）；
	// 与 claude/pi 并列，旧连接不自动获得协作权限。
	KindBuiltinWorker = "builtin_worker"

	// MCPEndpointWorkerModel 是受限模型中继的登记 ID（U4 实现）；与 MCP 分 audience，
	// 令牌用途隔离，guest 不可提供 URL/provider key/headers。
	MCPEndpointWorkerModel = "worker_model"
)

// ValidStrategy 报告策略名是否合法。
func ValidStrategy(name string) bool {
	return name == StrategyPlannerWorker || name == StrategyDirectCLI
}

var (
	ErrRunProtocolInvalid = errors.New("isolated run protocol invalid")
	ErrRunBackendInvalid  = errors.New("isolated run backend invalid")
	ErrRunStopUnsupported = errors.New("isolated run stop status not accepted")
)

var (
	// runRefPattern 是登记 ID / 实例引用的安全形态：没有路径分隔符、协议前缀或空白。
	runRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// runIDPattern 绑定 session-epoch，用作运行目录的相对名。
	runIDPattern = regexp.MustCompile(`^[0-9]{1,20}-[0-9]{1,20}$`)
	// runRelativePattern 是运行工作区的相对名（允许一段或多段子目录）。
	runRelativePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(/[A-Za-z0-9][A-Za-z0-9._-]{0,63})*$`)
)

// DecodeRunRequest 严格解码：未知字段、多余 JSON 值一律拒绝，避免借载荷注入
// 自由命令、宿主路径或管理接口参数。
func DecodeRunRequest(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrRunProtocolInvalid, err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: 请求必须只含一个 JSON 值", ErrRunProtocolInvalid)
	}
	return nil
}

func validRunVersion(v int) bool { return v == RunProtocolVersion }

// RunResources 是单次运行的硬上限，字段与 db.ExecutionResources 对齐。
type RunResources struct {
	VCPUs         int   `json:"vcpus"`
	MemoryBytes   int64 `json:"memory_bytes"`
	DiskBytes     int64 `json:"disk_bytes"`
	ArtifactBytes int64 `json:"artifact_bytes"`
}

// RunInput 是运行输入的受限制品引用：相对名 + 摘要，不是宿主路径。
type RunInput struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// RunMCPCapability 是本会话的受限工具入口：端点用登记 ID，令牌是平台会话令牌，
// 不是设备长期 token，也不能换取管理接口。
type RunMCPCapability struct {
	EndpointID string `json:"endpoint_id"`
	Token      string `json:"token"`
}

func (m RunMCPCapability) String() string {
	return fmt.Sprintf("RunMCPCapability{endpoint:%s token:***}", m.EndpointID)
}

// RunModelCapability 是本轮受限模型中继入口（U4 填实现）：登记 ID + 用途令牌，
// 与 MCP 令牌分 audience；不含 URL/provider key。planner_worker 策略才下发。
type RunModelCapability struct {
	EndpointID string `json:"endpoint_id"`
	Token      string `json:"token"`
}

func (m RunModelCapability) String() string {
	return fmt.Sprintf("RunModelCapability{endpoint:%s token:***}", m.EndpointID)
}

// RunStartPayload 是一次性启动授权：登记标识 + 资源预算 + 题面文字。
type RunStartPayload struct {
	ProtocolVersion int               `json:"protocol_version"`
	RunID           string            `json:"run_id"`
	SessionID       int64             `json:"session_id"`
	Epoch           int64             `json:"epoch"`
	ConnectionID    int64             `json:"connection_id"`
	TaskID          int64             `json:"task_id,omitempty"`
	ConnectorID     int64             `json:"connector_id"`
	Backend         string            `json:"backend"`
	RuntimeKind     string            `json:"runtime_kind"`
	Image           string            `json:"image"`
	Disk            string            `json:"disk,omitempty"`
	Network         string            `json:"network"`
	Workspace       string            `json:"workspace"`
	Resources       RunResources      `json:"resources"`
	PolicyDigest    string            `json:"policy_digest"`
	Inputs          []RunInput        `json:"inputs,omitempty"`
	Prompt          string            `json:"prompt"`
	TimeoutMS       int               `json:"timeout_ms"`
	Deadline        time.Time         `json:"deadline"`
	MCP             *RunMCPCapability `json:"mcp,omitempty"`
	Model           *RunModelCapability `json:"model,omitempty"`
	// WorkerLimit 是协作运行声明的 guest 并发槽上限（0=非协作/不约束）。builtin guest
	// 槽位取 min(manifest.Slots, WorkerLimit)；服务端 claim 另按此校验 slot 范围。
	WorkerLimit int `json:"worker_limit,omitempty"`
}

func (p *RunStartPayload) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: 空启动授权", ErrRunProtocolInvalid)
	}
	if !validRunVersion(p.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, p.ProtocolVersion)
	}
	if p.SessionID <= 0 || p.Epoch <= 0 || p.ConnectorID <= 0 || p.ConnectionID <= 0 {
		return fmt.Errorf("%w: 缺少 session/epoch/连接登记", ErrRunProtocolInvalid)
	}
	if !runIDPattern.MatchString(p.RunID) {
		return fmt.Errorf("%w: 运行标识 %q", ErrRunProtocolInvalid, p.RunID)
	}
	if !ValidBackend(p.Backend) {
		return fmt.Errorf("%w: 后端 %q", ErrRunBackendInvalid, p.Backend)
	}
	switch p.RuntimeKind {
	case "claude", "pi", KindBuiltinWorker:
	default:
		return fmt.Errorf("%w: 运行类型 %q", ErrRunProtocolInvalid, p.RuntimeKind)
	}
	if !runRefPattern.MatchString(p.Image) {
		return fmt.Errorf("%w: 镜像登记 %q", ErrRunProtocolInvalid, p.Image)
	}
	if !runRefPattern.MatchString(p.Network) {
		return fmt.Errorf("%w: 网络登记 %q", ErrRunProtocolInvalid, p.Network)
	}
	if p.Backend == BackendLinuxVM && !runRefPattern.MatchString(p.Disk) {
		return fmt.Errorf("%w: VM 运行缺磁盘登记", ErrRunProtocolInvalid)
	}
	if p.Disk != "" && !runRefPattern.MatchString(p.Disk) {
		return fmt.Errorf("%w: 磁盘登记 %q", ErrRunProtocolInvalid, p.Disk)
	}
	if !runRelativePattern.MatchString(p.Workspace) {
		return fmt.Errorf("%w: 工作区相对名 %q", ErrRunProtocolInvalid, p.Workspace)
	}
	if p.Resources.VCPUs <= 0 || p.Resources.MemoryBytes <= 0 || p.Resources.DiskBytes <= 0 || p.Resources.ArtifactBytes <= 0 {
		return fmt.Errorf("%w: 资源预算必须为正", ErrRunProtocolInvalid)
	}
	if !digestPattern.MatchString(p.PolicyDigest) {
		return fmt.Errorf("%w: 策略摘要 %q", ErrRunProtocolInvalid, p.PolicyDigest)
	}
	if len(p.Prompt) > MaxRunPromptBytes {
		return fmt.Errorf("%w: 题面超出上限", ErrRunProtocolInvalid)
	}
	for _, in := range p.Inputs {
		if !runRelativePattern.MatchString(in.Name) || !digestPattern.MatchString(in.Digest) {
			return fmt.Errorf("%w: 输入引用 %q", ErrRunProtocolInvalid, in.Name)
		}
	}
	if p.MCP == nil {
		return fmt.Errorf("%w: 缺少会话 MCP 能力", ErrRunProtocolInvalid)
	}
	if p.MCP.EndpointID != MCPEndpointSession {
		return fmt.Errorf("%w: MCP 端点登记 %q", ErrRunProtocolInvalid, p.MCP.EndpointID)
	}
	if strings.TrimSpace(p.MCP.Token) == "" {
		return fmt.Errorf("%w: 缺少会话令牌", ErrRunProtocolInvalid)
	}
	if p.Model != nil {
		if p.Model.EndpointID != MCPEndpointWorkerModel {
			return fmt.Errorf("%w: 模型端点登记 %q", ErrRunProtocolInvalid, p.Model.EndpointID)
		}
		if strings.TrimSpace(p.Model.Token) == "" {
			return fmt.Errorf("%w: 缺少模型令牌", ErrRunProtocolInvalid)
		}
	}
	if p.TimeoutMS <= 0 || p.Deadline.IsZero() {
		return fmt.Errorf("%w: 缺少超时/截止时间", ErrRunProtocolInvalid)
	}
	return nil
}

type RunClaimRequest struct {
	ProtocolVersion int `json:"protocol_version"`
}

func (r RunClaimRequest) Validate() error {
	if !validRunVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, r.ProtocolVersion)
	}
	return nil
}

type RunClaimResponse struct {
	ProtocolVersion int              `json:"protocol_version"`
	Run             *RunStartPayload `json:"run,omitempty"`
	ServerTime      time.Time        `json:"server_time"`
	WaitMS          int              `json:"wait_ms,omitempty"`
}

// ---------- 输出事件 ----------

type RunEvent struct {
	Seq    int64  `json:"seq"`
	Stream string `json:"stream"`
	Text   string `json:"text"`
}

type RunEventsRequest struct {
	ProtocolVersion int        `json:"protocol_version"`
	SessionID       int64      `json:"session_id"`
	Epoch           int64      `json:"epoch"`
	Events          []RunEvent `json:"events"`
}

func (r RunEventsRequest) Validate() error {
	if !validRunVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return fmt.Errorf("%w: session_id 与 epoch 必填", ErrRunProtocolInvalid)
	}
	if len(r.Events) == 0 {
		return fmt.Errorf("%w: events 不能为空", ErrRunProtocolInvalid)
	}
	if len(r.Events) > MaxRunEventsPerBatch {
		return fmt.Errorf("%w: 单批事件不能超过 %d 条", ErrRunProtocolInvalid, MaxRunEventsPerBatch)
	}
	for _, ev := range r.Events {
		if ev.Seq <= 0 {
			return fmt.Errorf("%w: seq 必须为正", ErrRunProtocolInvalid)
		}
		if ev.Stream != StreamStdout && ev.Stream != StreamStderr {
			return fmt.Errorf("%w: 未知输出流 %q", ErrRunProtocolInvalid, ev.Stream)
		}
		if len(ev.Text) > MaxRunEventTextBytes {
			return fmt.Errorf("%w: 单条事件文本超出上限", ErrRunProtocolInvalid)
		}
	}
	return nil
}

type RunEventsResponse struct {
	ProtocolVersion int       `json:"protocol_version"`
	Accepted        int       `json:"accepted"`
	LastSeq         int64     `json:"last_seq"`
	ServerTime      time.Time `json:"server_time"`
}

// ---------- 租约 ----------

// RunLeaseRequest 兼作执行器的存活心跳：InstanceRef 是执行器自定的运行实例
// 相对引用（不是宿主路径），平台只用它把环境账本从 preparing 推进到 running。
type RunLeaseRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	SessionID       int64  `json:"session_id"`
	Epoch           int64  `json:"epoch"`
	LeaseMS         int    `json:"lease_ms,omitempty"`
	InstanceRef     string `json:"instance_ref,omitempty"`
}

func (r RunLeaseRequest) Validate() error {
	if !validRunVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return fmt.Errorf("%w: session_id 与 epoch 必填", ErrRunProtocolInvalid)
	}
	if r.LeaseMS < 0 {
		return fmt.Errorf("%w: lease_ms 不能为负", ErrRunProtocolInvalid)
	}
	if r.InstanceRef != "" && !runRefPattern.MatchString(r.InstanceRef) {
		return fmt.Errorf("%w: 实例引用 %q", ErrRunProtocolInvalid, r.InstanceRef)
	}
	return nil
}

// RunLeaseResponse 是执行器唯一权威的「还能不能继续跑」判断。
type RunLeaseResponse struct {
	ProtocolVersion  int        `json:"protocol_version"`
	Valid            bool       `json:"valid"`
	Stop             bool       `json:"stop"`
	FinalStatus      string     `json:"final_status,omitempty"`
	Reason           string     `json:"reason,omitempty"`
	EnvironmentState string     `json:"environment_state,omitempty"`
	LeaseExpiresAt   *time.Time `json:"lease_expires_at,omitempty"`
	ServerTime       time.Time  `json:"server_time"`
}

// ---------- 停止确认 ----------

type RunStopRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	SessionID       int64  `json:"session_id"`
	Epoch           int64  `json:"epoch"`
	FinalStatus     string `json:"final_status,omitempty"`
	Reason          string `json:"reason,omitempty"`
	ExitCode        int    `json:"exit_code,omitempty"`
}

func (r RunStopRequest) Validate() error {
	if !validRunVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return fmt.Errorf("%w: session_id 与 epoch 必填", ErrRunProtocolInvalid)
	}
	switch strings.TrimSpace(r.FinalStatus) {
	case "", RunFinalStatusCanceled, RunFinalStatusDone, RunFinalStatusFailed:
	default:
		return fmt.Errorf("%w: %q", ErrRunStopUnsupported, r.FinalStatus)
	}
	if len(r.Reason) > MaxRunReasonBytes {
		return fmt.Errorf("%w: reason 超出上限", ErrRunProtocolInvalid)
	}
	return nil
}

type RunStopResponse struct {
	ProtocolVersion int       `json:"protocol_version"`
	OK              bool      `json:"ok"`
	SessionStatus   string    `json:"session_status"`
	ServerTime      time.Time `json:"server_time"`
}

// ---------- 清理报告 ----------

// CleanupReport 是执行器对「实例已停止、端口与写入已消失、运行盘已清理」的确认。
// 平台在收到它的证据前不会把环境记为 closed。
type CleanupReport struct {
	Outcome     string `json:"outcome"`
	InstanceRef string `json:"instance_ref,omitempty"`
	EvidenceRef string `json:"evidence_ref"`
	Reason      string `json:"reason,omitempty"`
}

type RunCleanupRequest struct {
	ProtocolVersion int           `json:"protocol_version"`
	SessionID       int64         `json:"session_id"`
	Epoch           int64         `json:"epoch"`
	Report          CleanupReport `json:"report"`
}

func (r RunCleanupRequest) Validate() error {
	if !validRunVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: 协议版本 %d", ErrRunProtocolInvalid, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return fmt.Errorf("%w: session_id 与 epoch 必填", ErrRunProtocolInvalid)
	}
	switch r.Report.Outcome {
	case CleanupOutcomeClosed, CleanupOutcomeFailed:
	default:
		return fmt.Errorf("%w: 清理结果 %q", ErrRunProtocolInvalid, r.Report.Outcome)
	}
	if strings.TrimSpace(r.Report.EvidenceRef) == "" {
		return fmt.Errorf("%w: 缺少清理证据", ErrRunProtocolInvalid)
	}
	if r.Report.InstanceRef != "" && !runRefPattern.MatchString(r.Report.InstanceRef) {
		return fmt.Errorf("%w: 实例引用 %q", ErrRunProtocolInvalid, r.Report.InstanceRef)
	}
	if len(r.Report.Reason) > MaxRunReasonBytes {
		return fmt.Errorf("%w: reason 超出上限", ErrRunProtocolInvalid)
	}
	return nil
}

type RunCleanupResponse struct {
	ProtocolVersion  int       `json:"protocol_version"`
	OK               bool      `json:"ok"`
	EnvironmentState string    `json:"environment_state"`
	SessionStatus    string    `json:"session_status"`
	ServerTime       time.Time `json:"server_time"`
}
