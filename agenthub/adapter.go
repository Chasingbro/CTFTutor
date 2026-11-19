// Package agenthub 定义线上 agent 平台的适配器标准（AgentPlatformHub）。
// 连接凭据仅在 adapter 执行路径内以明文存在，不落日志；flag 裁决不在这里，
// 一律由 server 侧送本地探针。
package agenthub

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

const (
	KindOpenAIChat = "openai-chat"
	KindAnthropic  = "anthropic"
	// CLI 型智能体：不走上面的 HTTP adapter 接口，由 server 侧 spawn 子进程。
	KindClaudeCLI = "claude-cli"
	KindPiCLI     = "pi-cli"
	KindCustomCLI = "custom-cli"
)

// Connection 是一条已解密连接的内存态；CredentialPlain 只在 adapter
// 执行期传递，禁止序列化或写日志。
type Connection struct {
	ID              int64
	Label           string
	AdapterKind     string
	BaseURL         string
	Model           string
	CredentialPlain string
	IsLocalEndpoint bool
	// TemplateRaw 仅 http-template 使用（template JSONB 原文）。
	TemplateRaw []byte
}

// TurnInput 是会话历史的一条输入；第一版只有 user/assistant 文本回合。
type TurnInput struct {
	Role string // "user" | "assistant"
	Text string
}

// ToolEvent 是外部平台回复中带出的工具调用镜像；允许为空。
type ToolEvent struct {
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
}

type TurnOutput struct {
	Reply      string
	ToolEvents []ToolEvent
	Model      string
	UsageIn    int
	UsageOut   int
	RawStatus  int
}

// TurnMeta 是会话级元数据；openai-chat/anthropic 忽略，http-template 用
// SessionKey 透传给外部平台的会话字段。
type TurnMeta struct {
	SessionKey string
}

// Adapter 是平台协议适配的标准面。SendTurn 收完整历史、发一次请求、
// 返回完整回复（回合制，不做流式）。
type Adapter interface {
	Kind() string
	Test(ctx context.Context, c Connection) error
	SendTurn(ctx context.Context, c Connection, history []TurnInput, meta TurnMeta) (TurnOutput, error)
}

// APIError 是适配器层面的 HTTP 错误；实现 gateway.StatusError 参与熔断统计。
type APIError struct {
	StatusVal    int
	Code         string
	Message      string
	RetryableVal bool
	RetryAfter   int
}

func (e *APIError) Error() string     { return fmt.Sprintf("agenthub %d %s", e.StatusVal, e.Code) }
func (e *APIError) HTTPStatus() int   { return e.StatusVal }
func (e *APIError) ErrCode() string   { return e.Code }
func (e *APIError) IsRetryable() bool { return e.RetryableVal }
func (e *APIError) RetryAfterMs() int { return e.RetryAfter }

// ForKind 返回适配器；未知 kind 返回 nil（调用方负责校验）。
func ForKind(kind string) Adapter {
	switch kind {
	case KindOpenAIChat:
		return &OpenAIChatAdapter{}
	case KindAnthropic:
		return &AnthropicAdapter{}
	case KindHTTPTemplate:
		return &HTTPTemplateAdapter{}
	default:
		return nil
	}
}

// KnownKind 校验 kind 合法性。
func KnownKind(kind string) bool { return ForKind(kind) != nil }

// httpClient 供各适配器复用：SendTurn 允许长生成，Test 短超时。
func httpClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

// trimBase 去掉末尾斜杠，统一拼接路径。
func trimBase(base string) string {
	for len(base) > 0 && base[len(base)-1] == '/' {
		base = base[:len(base)-1]
	}
	return base
}
