package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Windows 运行生命周期协议（计划 2026-11-20 U5 / KTD5 / KTD6）。
//
// 与 U2 的控制长轮询互补：
//   - 启动授权由连接器主动 claim，一次性载荷里带本次运行的 argv/prompt 与配置快照；
//   - 运行输出、租约校验、停止确认各走一个设备端点，全部用长期设备 token 鉴权；
//   - 停止命令仍走控制通道（cancel_run），设备 ack 之后平台才落终态。
//
// 纪律：RunStartPayload 里的 MCP 令牌与 profile 密钥只在 claim 响应里出现一次，
// 连接器只在内存与本次运行目录里使用；不进日志、不落库、不进 argv。
// 设备端的每条运行消息都必须带 session_id + epoch，平台按归属与 epoch 校验。

const (
	// RunStopCommandKind 是停止命令的 kind，与 agent_connector_commands 的既有取值一致。
	RunStopCommandKind = "cancel_run"

	StreamStdout = "stdout"
	StreamStderr = "stderr"

	MaxRunEventsPerBatch = 200
	MaxRunEventTextBytes = 16 << 10
	MaxRunPromptBytes    = 256 << 10

	// 停止命令可携带的平台终态；done 只能由平台裁决后下发（flag 唯一裁决通道）。
	RunFinalStatusCanceled = "canceled"
	RunFinalStatusDone     = "done"
	RunFinalStatusFailed   = "failed"
)

var (
	ErrRunNotClaimable    = errors.New("没有可领取的启动授权")
	ErrRunStopUnsupported = errors.New("停止终态不被接受")
)

// ---------- 领取启动授权 ----------

type RunClaimRequest struct {
	ProtocolVersion int `json:"protocol_version"`
}

func (r RunClaimRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	return nil
}

// RunConfigFile 是平台 profile 渲染出的配置文件；Content 在 JSON 里是 base64，
// 只在本通道传输，连接器写进本次运行目录。
type RunConfigFile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
	Mode    uint32 `json:"mode,omitempty"`
}

// RunConfigPayload 是 profile 来源的一次性配置快照；SecretHint 只用于界面/日志定位。
type RunConfigPayload struct {
	RuntimeKind  string          `json:"runtime_kind"`
	ConfigSource string          `json:"config_source"`
	ConfigDirVar string          `json:"config_dir_var"`
	APIKind      string          `json:"api_kind,omitempty"`
	ProviderID   string          `json:"provider_id,omitempty"`
	Files        []RunConfigFile `json:"files"`
	Fingerprint  string          `json:"fingerprint"`
	SecretHint   string          `json:"secret_hint,omitempty"`
	Warnings     []string        `json:"warnings,omitempty"`
}

// RunMCPPayload 是本会话的受限工具端点：连接器的每次运行中继把调用转发到这里，
// 令牌是平台会话级令牌，只存在连接器内存。
type RunMCPPayload struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func (m RunMCPPayload) String() string {
	return fmt.Sprintf("RunMCPPayload{url:%s token:***}", m.URL)
}

// RunStartPayload 是一次性启动授权。Prompt 是首条 stdin；Argv 来自本机发现项。
type RunStartPayload struct {
	ProtocolVersion   int               `json:"protocol_version"`
	SessionID         int64             `json:"session_id"`
	Epoch             int64             `json:"epoch"`
	ConnectionID      int64             `json:"connection_id"`
	TaskID            int64             `json:"task_id,omitempty"`
	ConnectorID       int64             `json:"connector_id"`
	RuntimeKind       string            `json:"runtime_kind"`
	Argv              []string          `json:"argv"`
	Prompt            string            `json:"prompt"`
	TimeoutMS         int               `json:"timeout_ms"`
	Deadline          time.Time         `json:"deadline"`
	ConfigSource      string            `json:"config_source"`
	ConfigFingerprint string            `json:"config_fingerprint,omitempty"`
	RunConfig         *RunConfigPayload `json:"run_config,omitempty"`
	MCP               *RunMCPPayload    `json:"mcp,omitempty"`
	BypassPerms       bool              `json:"bypass_perms"`
}

func (p *RunStartPayload) Validate() error {
	if p == nil {
		return ErrRunNotClaimable
	}
	if !validVersion(p.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, p.ProtocolVersion)
	}
	if p.SessionID <= 0 || p.Epoch <= 0 {
		return errors.New("启动授权缺少 session/epoch")
	}
	if len(p.Argv) == 0 {
		return errors.New("启动授权缺少 argv")
	}
	if len(p.Prompt) > MaxRunPromptBytes {
		return errors.New("prompt 超出上限")
	}
	switch strings.ToLower(strings.TrimSpace(p.RuntimeKind)) {
	case RuntimeClaude, RuntimePi:
	default:
		return fmt.Errorf("%w: %q", ErrRuntimeUnsupported, p.RuntimeKind)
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
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return errors.New("session_id 与 epoch 必填")
	}
	if len(r.Events) == 0 {
		return errors.New("events 不能为空")
	}
	if len(r.Events) > MaxRunEventsPerBatch {
		return fmt.Errorf("单批事件不能超过 %d 条", MaxRunEventsPerBatch)
	}
	for _, ev := range r.Events {
		if ev.Stream != StreamStdout && ev.Stream != StreamStderr {
			return fmt.Errorf("未知输出流: %q", ev.Stream)
		}
		if len(ev.Text) > MaxRunEventTextBytes {
			return errors.New("单条事件文本超出上限")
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

// ---------- 租约校验 ----------

type RunLeaseRequest struct {
	ProtocolVersion int   `json:"protocol_version"`
	SessionID       int64 `json:"session_id"`
	Epoch           int64 `json:"epoch"`
	LeaseMS         int   `json:"lease_ms,omitempty"`
}

func (r RunLeaseRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return errors.New("session_id 与 epoch 必填")
	}
	if r.LeaseMS < 0 {
		return errors.New("lease_ms 不能为负")
	}
	return nil
}

// RunLeaseResponse 是设备端唯一权威的「还能不能继续跑」判断：
// Valid=false 连同 Stop=true 表示平台要求停止，FinalStatus 是平台侧终态。
type RunLeaseResponse struct {
	ProtocolVersion int        `json:"protocol_version"`
	Valid           bool       `json:"valid"`
	Stop            bool       `json:"stop"`
	FinalStatus     string     `json:"final_status,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	LeaseExpiresAt  *time.Time `json:"lease_expires_at,omitempty"`
	ServerTime      time.Time  `json:"server_time"`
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
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if r.SessionID <= 0 || r.Epoch <= 0 {
		return errors.New("session_id 与 epoch 必填")
	}
	switch strings.TrimSpace(r.FinalStatus) {
	case "", RunFinalStatusCanceled, RunFinalStatusDone, RunFinalStatusFailed:
	default:
		return fmt.Errorf("%w: %q", ErrRunStopUnsupported, r.FinalStatus)
	}
	return nil
}

type RunStopResponse struct {
	ProtocolVersion int       `json:"protocol_version"`
	OK              bool      `json:"ok"`
	SessionStatus   string    `json:"session_status"`
	ServerTime      time.Time `json:"server_time"`
}

// RunStopCommandPayload 是控制通道 cancel_run 命令的 payload（非秘密）。
type RunStopCommandPayload struct {
	SessionID   int64  `json:"session_id"`
	Epoch       int64  `json:"epoch"`
	FinalStatus string `json:"final_status"`
	Reason      string `json:"reason,omitempty"`
}

// DecodeRunStopCommand 只解析 cancel_run 的 payload；其余命令返回 ok=false。
func DecodeRunStopCommand(kind string, payload json.RawMessage) (RunStopCommandPayload, bool) {
	if kind != RunStopCommandKind || len(payload) == 0 {
		return RunStopCommandPayload{}, false
	}
	var p RunStopCommandPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return RunStopCommandPayload{}, false
	}
	if p.SessionID <= 0 || p.Epoch <= 0 {
		return RunStopCommandPayload{}, false
	}
	if p.FinalStatus == "" {
		p.FinalStatus = RunFinalStatusCanceled
	}
	return p, true
}
