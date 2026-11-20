// Package connector 是 Windows 本机连接器与平台之间的协议合同与客户端骨架。
//
// U1 只定义消息类型与版本规则；U2 落地配对、心跳与控制长轮询；发现内容（U3）、
// 配置适配（U4）、运行生命周期（U5）在本包里只保留类型占位，不代表已实现。
//
// 纪律：连接器长期 token、LLM 密钥等秘密不得出现在 Envelope 之外的日志/DTO；
// 平台回复里的错误码是可定位的非秘密原因。
package connector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ProtocolVersion 是平台↔连接器的协议版本。双方都必须显式声明；
// 未知版本一律拒绝，不做「尽力兼容」的猜测。
const ProtocolVersion = 1

var (
	ErrUnsupportedProtocolVersion = errors.New("协议版本不支持")
	ErrUnknownMessageType         = errors.New("未知消息类型")
	ErrUnsupportedPlatform        = errors.New("当前平台不支持 DPAPI 保护")
	ErrPlaintextNonLoopback       = errors.New("非回环地址必须使用 https")
	ErrCrossHostRedirect          = errors.New("重定向到其他主机已拒绝")
	ErrInsecureTLS                = errors.New("不允许关闭 TLS 证书校验")
)

// 消息类型。HTTP 端点直接承载下面对应的 payload 结构，Envelope 供后续
// 同一条通道上复用消息类型时使用。
const (
	MsgPairRedeem          = "pair.redeem"
	MsgPairRedeemResult    = "pair.redeem.result"
	MsgHeartbeat           = "heartbeat"
	MsgHeartbeatAck        = "heartbeat.ack"
	MsgDiscoveryRequest    = "discovery.request"
	MsgDiscoveryResult     = "discovery.result"
	MsgConfigPreview       = "config.preview"
	MsgConfigPreviewResult = "config.preview.result"
	MsgRunStart            = "run.start"
	MsgRunOutput           = "run.output"
	MsgRunCancel           = "run.cancel"
	MsgAuditSummary        = "audit.summary"
	MsgError               = "error"
)

// knownMessageTypes 是拒绝未知类型的白名单；新增类型先加这里再实现语义。
var knownMessageTypes = map[string]struct{}{
	MsgPairRedeem:          {},
	MsgPairRedeemResult:    {},
	MsgHeartbeat:           {},
	MsgHeartbeatAck:        {},
	MsgDiscoveryRequest:    {},
	MsgDiscoveryResult:     {},
	MsgConfigPreview:       {},
	MsgConfigPreviewResult: {},
	MsgRunStart:            {},
	MsgRunOutput:           {},
	MsgRunCancel:           {},
	MsgAuditSummary:        {},
	MsgError:               {},
}

// Envelope 是消息外层：版本 + 类型 + 可选关联 id + 原始 payload。
type Envelope struct {
	Version int             `json:"version"`
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// NewEnvelope 构造当前协议版本的消息并编码 payload。
func NewEnvelope(msgType, id string, payload any) (Envelope, error) {
	if _, ok := knownMessageTypes[msgType]; !ok {
		return Envelope{}, fmt.Errorf("%w: %s", ErrUnknownMessageType, msgType)
	}
	env := Envelope{Version: ProtocolVersion, Type: msgType, ID: id}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
		env.Payload = raw
	}
	return env, nil
}

// DecodeEnvelope 解析并校验版本与类型；未知版本优先于未知类型报错。
func DecodeEnvelope(data []byte) (Envelope, error) {
	var env Envelope
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&env); err != nil {
		return Envelope{}, fmt.Errorf("解析消息失败: %w", err)
	}
	if env.Version != ProtocolVersion {
		return Envelope{}, fmt.Errorf("%w: 收到 %d，期望 %d", ErrUnsupportedProtocolVersion, env.Version, ProtocolVersion)
	}
	if _, ok := knownMessageTypes[env.Type]; !ok {
		return Envelope{}, fmt.Errorf("%w: %q", ErrUnknownMessageType, env.Type)
	}
	return env, nil
}

// ---------- 配对 ----------

// PairingPreviewRequest 只带配对码；用于兑换前在终端显示账户与部署指纹。
type PairingPreviewRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	Code            string `json:"code"`
}

// PairingPreview 是唯一允许在「尚未持有设备 token」时返回的账户信息。
type PairingPreview struct {
	ProtocolVersion       int       `json:"protocol_version"`
	OwnerUsername         string    `json:"owner_username"`
	DeploymentFingerprint string    `json:"deployment_fingerprint"`
	ExpiresAt             time.Time `json:"expires_at"`
}

// PairRedeemRequest 兑换配对码。DeploymentFingerprint 必须是用户在终端确认过的
// 值；平台侧不匹配即拒绝且不消耗配对码。
type PairRedeemRequest struct {
	ProtocolVersion       int    `json:"protocol_version"`
	Code                  string `json:"code"`
	DeploymentFingerprint string `json:"deployment_fingerprint"`
	Label                 string `json:"label,omitempty"`
	Hostname              string `json:"hostname,omitempty"`
	OS                    string `json:"os,omitempty"`
	Version               string `json:"version,omitempty"`
}

func (r PairRedeemRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if r.Code == "" {
		return errors.New("配对码不能为空")
	}
	if r.DeploymentFingerprint == "" {
		return errors.New("部署指纹不能为空")
	}
	return nil
}

// PairRedeemResponse 携带一次性长期 token；只在兑换响应里出现，不落库、
// 不复述进日志。String 会打码，避免随手 fmt 泄漏。
type PairRedeemResponse struct {
	ProtocolVersion       int    `json:"protocol_version"`
	ConnectorID           int64  `json:"connector_id"`
	OwnerID               int64  `json:"owner_id"`
	OwnerUsername         string `json:"owner_username"`
	DeploymentFingerprint string `json:"deployment_fingerprint"`
	ConnectorToken        string `json:"connector_token"`
}

func (r PairRedeemResponse) String() string {
	return fmt.Sprintf("PairRedeemResponse{connector_id:%d owner:%s token:%s}",
		r.ConnectorID, r.OwnerUsername, "***")
}

// ---------- 心跳与控制通道 ----------

type HeartbeatRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	ConnectorID     int64  `json:"connector_id,omitempty"`
	Version         string `json:"version,omitempty"`
}

func (r HeartbeatRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	return nil
}

type HeartbeatResponse struct {
	ProtocolVersion int       `json:"protocol_version"`
	ConnectorID     int64     `json:"connector_id"`
	ServerTime      time.Time `json:"server_time"`
	NextPollMS      int       `json:"next_poll_ms"`
}

// ControlRequest 是控制通道长轮询：AfterID 是连接器最后 ack 的命令 id，
// WaitMS 有界（平台侧上限 25s）。连接断开不改变任何命令状态。
type ControlRequest struct {
	ProtocolVersion int   `json:"protocol_version"`
	AfterID         int64 `json:"after_id"`
	WaitMS          int   `json:"wait_ms"`
}

func (r ControlRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if r.WaitMS < 0 {
		return errors.New("wait_ms 不能为负")
	}
	return nil
}

// Command 是平台下发的调度命令；payload 只放非秘密参数。
type Command struct {
	ID      int64           `json:"id"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type ControlResponse struct {
	ProtocolVersion int       `json:"protocol_version"`
	Commands        []Command `json:"commands"`
	TimedOut        bool      `json:"timed_out"`
	ServerTime      time.Time `json:"server_time"`
}

type AckRequest struct {
	ProtocolVersion int     `json:"protocol_version"`
	CommandIDs      []int64 `json:"command_ids"`
}

func (r AckRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if len(r.CommandIDs) == 0 {
		return errors.New("command_ids 不能为空")
	}
	return nil
}

// ---------- 发现（U3 填充内容，U2 只保证通道与引用） ----------

type DiscoveryRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	RequestID       string `json:"request_id"`
}

// MaxDiscoveryReasonRunes 是发现项 reason 的长度上限：它是给页面看的短提示，
// 不是日志，不能承载诊断正文。
const MaxDiscoveryReasonRunes = 200

// discoveryStateWhitelist 是发现项 state 的允许集合。空值在归一化时视为 discovered
// （兼容不报 state 的旧连接器），其余未知值一律拒绝，不做「尽力保存」。
var discoveryStateWhitelist = map[string]struct{}{
	DiscoverStateDiscovered:         {},
	DiscoverStateUnsupported:        {},
	DiscoverStateVersionUnavailable: {},
}

// NormalizeDiscoveryState 归一化 state：空值 → discovered，白名单内原样返回。
// 第二返回值为 false 表示未知状态，调用方必须拒绝或丢弃该项。
func NormalizeDiscoveryState(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return DiscoverStateDiscovered, true
	}
	_, ok := discoveryStateWhitelist[s]
	return s, ok
}

// DiscoveredClient 是一条上报平台的发现项。State/Reason 说明「可运行性」：
// 只有 discovered 能用于添加连接，unsupported/version_unavailable 仅作提示；
// Reason 是非秘密短原因，不得带凭据、配置正文或权限类判断。
type DiscoveredClient struct {
	ClientKey      string   `json:"client_key"`
	RuntimeKind    string   `json:"runtime_kind"`
	Label          string   `json:"label"`
	Version        string   `json:"version"`
	IdentitySHA256 string   `json:"identity_sha256,omitempty"`
	Argv           []string `json:"argv,omitempty"`
	State          string   `json:"state,omitempty"`
	Reason         string   `json:"reason,omitempty"`
}

type DiscoveryResult struct {
	ProtocolVersion int                `json:"protocol_version"`
	RequestID       string             `json:"request_id"`
	Clients         []DiscoveredClient `json:"clients"`
}

// ---------- 配置预览与一次性启动（U4/U5；本单元只有合同） ----------

// ConfigPreviewRequest 描述要预览的配置来源；密钥不在请求里。
type ConfigPreviewRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	RuntimeKind     string `json:"runtime_kind"`
	ConfigSource    string `json:"config_source"`
	LLMProfileID    int64  `json:"llm_profile_id,omitempty"`
}

// ConfigPreview 是非秘密结构预览：只给字段名与 hint，不含密钥正文。
type ConfigPreview struct {
	ProtocolVersion int      `json:"protocol_version"`
	RuntimeKind     string   `json:"runtime_kind"`
	ConfigSource    string   `json:"config_source"`
	Fields          []string `json:"fields"`
	SecretHint      string   `json:"secret_hint,omitempty"`
	Fingerprint     string   `json:"fingerprint,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// StartCommand 是一次性启动授权（U5 执行）；本单元不对它做任何执行承诺。
type StartCommand struct {
	ProtocolVersion   int       `json:"protocol_version"`
	SessionID         int64     `json:"session_id"`
	Epoch             int64     `json:"epoch"`
	Deadline          time.Time `json:"deadline"`
	ConfigFingerprint string    `json:"config_fingerprint,omitempty"`
}

// OutputEvent 是运行输出的序号事件；正文脱敏在 U5 落地。
type OutputEvent struct {
	ProtocolVersion int    `json:"protocol_version"`
	SessionID       int64  `json:"session_id"`
	Epoch           int64  `json:"epoch"`
	Seq             int64  `json:"seq"`
	Stream          string `json:"stream"`
	Text            string `json:"text"`
}

type CancelCommand struct {
	ProtocolVersion int    `json:"protocol_version"`
	SessionID       int64  `json:"session_id"`
	Epoch           int64  `json:"epoch"`
	Reason          string `json:"reason"`
}

// AuditSummary 是无秘密审计摘要：只允许事件名、计数、结果与定位 id。
// 任何 token/密钥/flag 候选都不得写进这里。
type AuditSummary struct {
	ProtocolVersion int    `json:"protocol_version"`
	Event           string `json:"event"`
	Outcome         string `json:"outcome"`
	ConnectorID     int64  `json:"connector_id,omitempty"`
	SessionID       int64  `json:"session_id,omitempty"`
	Epoch           int64  `json:"epoch,omitempty"`
	Count           int    `json:"count,omitempty"`
}

// ErrorResponse 是平台对设备端请求的统一错误体；Code 供连接器定位原因，
// Message 不含任何秘密。
type ErrorResponse struct {
	ProtocolVersion int    `json:"protocol_version,omitempty"`
	Code            string `json:"code,omitempty"`
	Error           string `json:"error"`
}

func validVersion(v int) bool { return v == ProtocolVersion }
