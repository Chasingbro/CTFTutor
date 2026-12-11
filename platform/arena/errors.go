package arena

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Chasingbro/ctftutor/platform"
)

// PlatformError 是 Arena 的归一化错误。
//
// 平台有两套错误信封，都收进这里：
//   - /v1 面：RFC7807 {title,status,detail}（实测 401 title=Unauthorized）
//   - solver 面（/openapi/v1）：{code,message}
//
// Retryable 只表达「同请求稍后重发可能成功」，不表示客户端会自动重试：
// 401/403 恒为 false（凭据问题重试无意义），429 与 5xx 为 true。
type PlatformError struct {
	HTTPStatus int
	Code       string
	Message    string
	Retryable  bool
}

func (e *PlatformError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "arena %d", e.HTTPStatus)
	if e.Code != "" {
		b.WriteString(" " + e.Code)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	return b.String()
}

// parseError 把两套信封解析成 PlatformError；解析不出的错误体只留状态码。
// 两套字段用一个结构承接：RFC7807 的 title/detail 与 solver 的 code/message
// 不会同时出现，重叠时以显式 code/message 为准。
func parseError(status int, raw []byte) *PlatformError {
	var p struct {
		Title        string `json:"title"`
		Status       int    `json:"status"`
		Detail       string `json:"detail"`
		Code         string `json:"code"`
		Message      string `json:"message"`
		Retryable    bool   `json:"retryable"`
		RetryAfterMs int    `json:"retry_after_ms"`
	}
	_ = json.Unmarshal(raw, &p) // 非 JSON 错误体（网关 HTML 等）只保留状态码
	e := &PlatformError{
		HTTPStatus: status,
		Code:       firstNonEmpty(p.Code, p.Title),
		Message:    firstNonEmpty(p.Message, p.Detail, p.Title),
	}
	switch {
	case status == 401 || status == 403:
		e.Retryable = false
	case p.Retryable:
		e.Retryable = true
	default:
		e.Retryable = status == 429 || status >= 500
	}
	return e
}

// redactPlatformError 用 creds 给平台来源的错误字段脱敏后再出界：网关或平台
// 可能在 title/detail/message 里回显调用方发送的 PAT（计划 §4）。
func redactPlatformError(e *PlatformError, creds map[string]string) *PlatformError {
	if e == nil || len(creds) == 0 {
		return e
	}
	safe := *e
	safe.Code = platform.Snippet([]byte(e.Code), 0, creds)
	safe.Message = platform.Snippet([]byte(e.Message), 0, creds)
	return &safe
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
