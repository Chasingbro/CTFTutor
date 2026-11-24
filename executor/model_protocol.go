package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// 私有版本化模型协议（计划 2026-11-23 U4 / KTD5 / Model Relay Contract）。
//
// guest worker 只在帧里发这些 DTO；平台中继按能力对应的角色快照 profile 翻译成既有
// norma adapter 请求，再把结果回传成同一套 DTO。平台不执行模型返回的工具：
// tool_use / tool_input_delta 只是事件，工具执行留在 guest SDK。
//
// 协议有意不做通用厂商透传：DTO 显式列出 messages/system/tools/生成参数，不含 URL、
// provider key、headers、profile/model 覆盖或 redirect。解码用 DisallowUnknownFields，
// 出现这类字段即整帧拒绝，而不是被忽略后悄悄生效。

const (
	// ModelProtocolVersion 是模型中继协议的独立版本号，与 RunProtocolVersion 无关。
	ModelProtocolVersion = 1

	// MaxModelFrameBytes 是单帧上限（含 JSON 外壳）：请求、事件、完整响应各自适用。
	MaxModelFrameBytes = 256 << 10

	// MaxModelCallBytes 是单次调用请求与响应各自的累计上限；中继超过它须先取消上游，
	// 不把积压帧继续转发给 guest。
	MaxModelCallBytes = 8 << 20

	// ModelMessageAssistant 是完整响应里唯一合法的角色：中继只回传模型产出。
	ModelMessageAssistant = "assistant"
	ModelMessageUser      = "user"

	ModelBlockText       = "text"
	ModelBlockThinking   = "thinking"
	ModelBlockToolUse    = "tool_use"
	ModelBlockToolResult = "tool_result"

	ModelEventMessageStart      = "message_start"
	ModelEventTextDelta         = "text_delta"
	ModelEventThinkingDelta     = "thinking_delta"
	ModelEventThinkingSignature = "thinking_signature"
	ModelEventToolUseStart      = "tool_use_start"
	ModelEventToolInputDelta    = "tool_input_delta"
	ModelEventMessageDelta      = "message_delta"
	ModelEventMessageStop       = "message_stop"
	ModelEventError             = "error"

	// 错误码是固定枚举：guest 据此决定重试/结束，不能靠解析自由文本。
	ModelErrorUpstream       = "upstream_error"
	ModelErrorOutcomeUnknown = "outcome_unknown"
	ModelErrorBudget         = "budget_exhausted"
	ModelErrorCanceled       = "canceled"
	ModelErrorProtocol       = "protocol_error"

	MaxModelErrorTextBytes = 512
	MaxModelStopSeqs       = 8
	MaxModelStopSeqBytes   = 64
)

// ErrModelProtocolInvalid 表示模型帧版本/形状非法；中继据此拒绝整帧且不发上游请求。
var ErrModelProtocolInvalid = errors.New("model relay protocol invalid")

var (
	// modelRefPattern 是 call_id / tool_id / tool_use_id 的安全形态：无路径分隔符、
	// 协议前缀或空白，避免被当成 URL 片段或日志注入载体。
	modelRefPattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	modelToolNamePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	modelStopReasonPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

// ModelUsageDTO 是可信 usage 计数，不含金额：厂商分词与隐藏 token 仍可能与平台估算不同。
type ModelUsageDTO struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

func (u ModelUsageDTO) Validate() error {
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheReadTokens < 0 || u.CacheWriteTokens < 0 {
		return fmt.Errorf("%w: usage 不能为负", ErrModelProtocolInvalid)
	}
	return nil
}

// ModelContentBlockDTO 是显式内容块（不做任意 JSON 透传）。
// ToolID/ToolName/ToolInput 对应厂商 tool_use 的 id/name/input，ToolUseID 对应 tool_result。
type ModelContentBlockDTO struct {
	Type      string                 `json:"type"`
	Text      string                 `json:"text,omitempty"`
	Thinking  string                 `json:"thinking,omitempty"`
	Signature string                 `json:"signature,omitempty"`
	ToolID    string                 `json:"tool_id,omitempty"`
	ToolName  string                 `json:"tool_name,omitempty"`
	ToolInput json.RawMessage        `json:"tool_input,omitempty"`
	ToolUseID string                 `json:"tool_use_id,omitempty"`
	Content   []ModelContentBlockDTO `json:"content,omitempty"`
	IsError   bool                   `json:"is_error,omitempty"`
}

func (b ModelContentBlockDTO) Validate() error {
	switch b.Type {
	case ModelBlockText:
		if b.ToolID != "" || b.ToolName != "" || b.ToolUseID != "" {
			return fmt.Errorf("%w: text 块携带工具字段", ErrModelProtocolInvalid)
		}
	case ModelBlockThinking:
		if b.Thinking == "" {
			return fmt.Errorf("%w: thinking 块缺内容", ErrModelProtocolInvalid)
		}
		if b.ToolID != "" || b.ToolName != "" || b.ToolUseID != "" {
			return fmt.Errorf("%w: thinking 块携带工具字段", ErrModelProtocolInvalid)
		}
	case ModelBlockToolUse:
		if !modelRefPattern.MatchString(b.ToolID) || !modelToolNamePattern.MatchString(b.ToolName) {
			return fmt.Errorf("%w: tool_use 块的 id/name 非法", ErrModelProtocolInvalid)
		}
		if !validJSONObject(b.ToolInput) {
			return fmt.Errorf("%w: tool_use 的 input 必须是 JSON 对象", ErrModelProtocolInvalid)
		}
		if b.Text != "" || b.Thinking != "" || b.ToolUseID != "" || len(b.Content) > 0 {
			return fmt.Errorf("%w: tool_use 块混入其他字段", ErrModelProtocolInvalid)
		}
	case ModelBlockToolResult:
		if !modelRefPattern.MatchString(b.ToolUseID) {
			return fmt.Errorf("%w: tool_result 块缺 tool_use_id", ErrModelProtocolInvalid)
		}
		if b.Text != "" || b.Thinking != "" || b.ToolID != "" || b.ToolName != "" || len(b.ToolInput) > 0 {
			return fmt.Errorf("%w: tool_result 块混入其他字段", ErrModelProtocolInvalid)
		}
		for _, c := range b.Content {
			if c.Type != ModelBlockText {
				return fmt.Errorf("%w: tool_result 只能嵌文本块", ErrModelProtocolInvalid)
			}
			if err := c.Validate(); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%w: 未知内容块 %q", ErrModelProtocolInvalid, b.Type)
	}
	return nil
}

func validJSONObject(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	if !json.Valid(raw) {
		return false
	}
	var probe any
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	_, ok := probe.(map[string]any)
	return ok
}

// ModelMessageDTO 是一条对话轮次。system 单独成字段，不混进 messages。
type ModelMessageDTO struct {
	Role    string                 `json:"role"`
	Content []ModelContentBlockDTO `json:"content"`
}

func (m ModelMessageDTO) Validate() error {
	if m.Role != ModelMessageUser && m.Role != ModelMessageAssistant {
		return fmt.Errorf("%w: 消息角色 %q", ErrModelProtocolInvalid, m.Role)
	}
	if len(m.Content) == 0 {
		return fmt.Errorf("%w: 消息内容为空", ErrModelProtocolInvalid)
	}
	for _, b := range m.Content {
		if err := b.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// ModelToolDTO 是暴露给模型的工具声明：只有名字、说明与输入 schema。
type ModelToolDTO struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (t ModelToolDTO) Validate() error {
	if !modelToolNamePattern.MatchString(t.Name) {
		return fmt.Errorf("%w: 工具名 %q", ErrModelProtocolInvalid, t.Name)
	}
	if !validJSONObject(t.InputSchema) {
		return fmt.Errorf("%w: 工具 %q 的 input_schema 必须是 JSON 对象", ErrModelProtocolInvalid, t.Name)
	}
	return nil
}

// CompletionRequestDTO 是一次模型调用的全部输入。call_id + attempt_no 是账本键，
// 由 guest SDK 逐 attempt 生成；平台不接受角色、profile 或端点覆盖。
type CompletionRequestDTO struct {
	ProtocolVersion int               `json:"protocol_version"`
	CallID          string            `json:"call_id"`
	AttemptNo       int               `json:"attempt_no"`
	System          []string          `json:"system,omitempty"`
	Messages        []ModelMessageDTO `json:"messages"`
	Tools           []ModelToolDTO    `json:"tools,omitempty"`
	MaxTokens       int               `json:"max_tokens,omitempty"`
	Temperature     *float64          `json:"temperature,omitempty"`
	Stop            []string          `json:"stop,omitempty"`
	Thinking        string            `json:"thinking,omitempty"`
}

func (r CompletionRequestDTO) Validate() error {
	if r.ProtocolVersion != ModelProtocolVersion {
		return fmt.Errorf("%w: 协议版本 %d", ErrModelProtocolInvalid, r.ProtocolVersion)
	}
	if !modelRefPattern.MatchString(r.CallID) {
		return fmt.Errorf("%w: call_id %q", ErrModelProtocolInvalid, r.CallID)
	}
	if r.AttemptNo <= 0 {
		return fmt.Errorf("%w: attempt_no 必须为正", ErrModelProtocolInvalid)
	}
	if len(r.Messages) == 0 {
		return fmt.Errorf("%w: messages 不能为空", ErrModelProtocolInvalid)
	}
	for _, m := range r.Messages {
		if err := m.Validate(); err != nil {
			return err
		}
	}
	for _, t := range r.Tools {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	if r.MaxTokens < 0 {
		return fmt.Errorf("%w: max_tokens 不能为负", ErrModelProtocolInvalid)
	}
	if r.Temperature != nil && (*r.Temperature < 0 || *r.Temperature > 2) {
		return fmt.Errorf("%w: temperature 超出 0..2", ErrModelProtocolInvalid)
	}
	for _, s := range r.Stop {
		if s == "" || len(s) > MaxModelStopSeqBytes {
			return fmt.Errorf("%w: stop 序列非法", ErrModelProtocolInvalid)
		}
	}
	if len(r.Stop) > MaxModelStopSeqs {
		return fmt.Errorf("%w: stop 序列过多", ErrModelProtocolInvalid)
	}
	switch r.Thinking {
	case "", "enabled", "disabled":
	default:
		return fmt.Errorf("%w: thinking %q", ErrModelProtocolInvalid, r.Thinking)
	}
	return nil
}

// ModelErrorDTO 是 error 事件的载荷；message 由中继脱敏后填写，不含 key 或提示正文。
type ModelErrorDTO struct {
	Code      string `json:"code"`
	Message   string `json:"message,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
}

func (e ModelErrorDTO) Validate() error {
	switch e.Code {
	case ModelErrorUpstream, ModelErrorOutcomeUnknown, ModelErrorBudget, ModelErrorCanceled, ModelErrorProtocol:
	default:
		return fmt.Errorf("%w: 错误码 %q", ErrModelProtocolInvalid, e.Code)
	}
	if len(e.Message) > MaxModelErrorTextBytes {
		return fmt.Errorf("%w: 错误文本超限", ErrModelProtocolInvalid)
	}
	return nil
}

// StreamEventDTO 是流式增量事件：文本/thinking/tool-call 增量、usage、finish 与 error。
// seq 在单次调用内单调递增，由 StreamSeqGuard 强制。
type StreamEventDTO struct {
	ProtocolVersion int            `json:"protocol_version"`
	CallID          string         `json:"call_id"`
	Seq             int64          `json:"seq"`
	Type            string         `json:"type"`
	Text            string         `json:"text,omitempty"`
	ToolID          string         `json:"tool_id,omitempty"`
	ToolName        string         `json:"tool_name,omitempty"`
	StopReason      string         `json:"stop_reason,omitempty"`
	Usage           *ModelUsageDTO `json:"usage,omitempty"`
	Error           *ModelErrorDTO `json:"error,omitempty"`
}

func (e StreamEventDTO) Validate() error {
	if e.ProtocolVersion != ModelProtocolVersion {
		return fmt.Errorf("%w: 协议版本 %d", ErrModelProtocolInvalid, e.ProtocolVersion)
	}
	if !modelRefPattern.MatchString(e.CallID) {
		return fmt.Errorf("%w: call_id %q", ErrModelProtocolInvalid, e.CallID)
	}
	if e.Seq <= 0 {
		return fmt.Errorf("%w: seq 必须为正", ErrModelProtocolInvalid)
	}
	if e.Usage != nil {
		if err := e.Usage.Validate(); err != nil {
			return err
		}
	}
	switch e.Type {
	case ModelEventMessageStart, ModelEventMessageDelta, ModelEventMessageStop:
		if e.Text != "" || e.ToolID != "" || e.ToolName != "" {
			return fmt.Errorf("%w: %s 事件携带增量字段", ErrModelProtocolInvalid, e.Type)
		}
		if e.StopReason != "" && !modelStopReasonPattern.MatchString(e.StopReason) {
			return fmt.Errorf("%w: stop_reason %q", ErrModelProtocolInvalid, e.StopReason)
		}
	case ModelEventTextDelta, ModelEventThinkingDelta, ModelEventThinkingSignature:
		if e.Text == "" {
			return fmt.Errorf("%w: %s 缺增量文本", ErrModelProtocolInvalid, e.Type)
		}
		if e.ToolID != "" || e.ToolName != "" || e.StopReason != "" {
			return fmt.Errorf("%w: %s 携带工具字段", ErrModelProtocolInvalid, e.Type)
		}
	case ModelEventToolUseStart:
		if !modelRefPattern.MatchString(e.ToolID) || !modelToolNamePattern.MatchString(e.ToolName) {
			return fmt.Errorf("%w: tool_use_start 的 id/name 非法", ErrModelProtocolInvalid)
		}
		if e.Text != "" || e.StopReason != "" {
			return fmt.Errorf("%w: tool_use_start 携带其他字段", ErrModelProtocolInvalid)
		}
	case ModelEventToolInputDelta:
		if e.Text == "" {
			return fmt.Errorf("%w: tool_input_delta 缺 JSON 片段", ErrModelProtocolInvalid)
		}
		if e.ToolID != "" || e.ToolName != "" || e.StopReason != "" {
			return fmt.Errorf("%w: tool_input_delta 携带其他字段", ErrModelProtocolInvalid)
		}
	case ModelEventError:
		if e.Error == nil {
			return fmt.Errorf("%w: error 事件缺错误载荷", ErrModelProtocolInvalid)
		}
		if err := e.Error.Validate(); err != nil {
			return err
		}
		if e.Text != "" || e.ToolID != "" || e.ToolName != "" || e.StopReason != "" {
			return fmt.Errorf("%w: error 事件携带增量字段", ErrModelProtocolInvalid)
		}
	default:
		return fmt.Errorf("%w: 未知事件 %q", ErrModelProtocolInvalid, e.Type)
	}
	return nil
}

// CompleteResponseDTO 是一次非流式调用的完整结果：assistant 消息 + finish + usage。
type CompleteResponseDTO struct {
	ProtocolVersion int             `json:"protocol_version"`
	CallID          string          `json:"call_id"`
	Message         ModelMessageDTO `json:"message"`
	FinishReason    string          `json:"finish_reason,omitempty"`
	Usage           ModelUsageDTO   `json:"usage"`
}

func (r CompleteResponseDTO) Validate() error {
	if r.ProtocolVersion != ModelProtocolVersion {
		return fmt.Errorf("%w: 协议版本 %d", ErrModelProtocolInvalid, r.ProtocolVersion)
	}
	if !modelRefPattern.MatchString(r.CallID) {
		return fmt.Errorf("%w: call_id %q", ErrModelProtocolInvalid, r.CallID)
	}
	if r.Message.Role != ModelMessageAssistant {
		return fmt.Errorf("%w: 响应消息角色必须是 assistant", ErrModelProtocolInvalid)
	}
	if err := r.Message.Validate(); err != nil {
		return err
	}
	if r.FinishReason != "" && !modelStopReasonPattern.MatchString(r.FinishReason) {
		return fmt.Errorf("%w: finish_reason %q", ErrModelProtocolInvalid, r.FinishReason)
	}
	return r.Usage.Validate()
}

// StreamSeqGuard 强制同一调用的 seq 单调递增：乱序、重放或跨调用混入一律拒绝。
type StreamSeqGuard struct {
	callID  string
	lastSeq int64
}

// Accept 校验并推进序号；返回错误表示该帧不得继续转发。
func (g *StreamSeqGuard) Accept(ev StreamEventDTO) error {
	if ev.CallID != g.callID {
		if g.callID != "" {
			return fmt.Errorf("%w: 调用 %q 的事件与 %q 混流", ErrModelProtocolInvalid, ev.CallID, g.callID)
		}
		g.callID = ev.CallID
		g.lastSeq = 0
	}
	if ev.Seq <= g.lastSeq {
		return fmt.Errorf("%w: seq 必须单调递增（上次 %d，收到 %d）", ErrModelProtocolInvalid, g.lastSeq, ev.Seq)
	}
	g.lastSeq = ev.Seq
	return nil
}

// DecodeModelRequest 严格解码一帧完成请求：未知字段、多个 JSON 值、超长帧均拒绝。
func DecodeModelRequest(r io.Reader) (CompletionRequestDTO, error) {
	var v CompletionRequestDTO
	if err := decodeModelFrame(r, &v); err != nil {
		return v, err
	}
	return v, v.Validate()
}

// DecodeModelStreamEvent 严格解码一帧流式事件。
func DecodeModelStreamEvent(r io.Reader) (StreamEventDTO, error) {
	var v StreamEventDTO
	if err := decodeModelFrame(r, &v); err != nil {
		return v, err
	}
	return v, v.Validate()
}

// DecodeModelCompleteResponse 严格解码一帧完整响应。
func DecodeModelCompleteResponse(r io.Reader) (CompleteResponseDTO, error) {
	var v CompleteResponseDTO
	if err := decodeModelFrame(r, &v); err != nil {
		return v, err
	}
	return v, v.Validate()
}

// EncodeModelFrame 序列化一帧并检查大小上限；超限即协议错误，调用方应先取消上游。
func EncodeModelFrame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrModelProtocolInvalid, err)
	}
	if len(b) > MaxModelFrameBytes {
		return nil, fmt.Errorf("%w: 帧超过 %d 字节", ErrModelProtocolInvalid, MaxModelFrameBytes)
	}
	return b, nil
}

func decodeModelFrame(r io.Reader, v any) error {
	if r == nil {
		return fmt.Errorf("%w: 空帧", ErrModelProtocolInvalid)
	}
	raw, err := io.ReadAll(io.LimitReader(r, MaxModelFrameBytes+1))
	if err != nil {
		return fmt.Errorf("%w: 读取失败", ErrModelProtocolInvalid)
	}
	if len(raw) > MaxModelFrameBytes {
		return fmt.Errorf("%w: 帧超过 %d 字节", ErrModelProtocolInvalid, MaxModelFrameBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrModelProtocolInvalid, err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: 帧必须只含一个 JSON 值", ErrModelProtocolInvalid)
	}
	return nil
}
