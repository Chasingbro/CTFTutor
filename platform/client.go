// Package platform 定义 CTF 平台出站接入的中立数据模型与客户端接口。
// 本包不得 import platform/ctf2、platform/align 或任何子包：
// 子包 import 本包，反过来会成环。
package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// ErrCapabilityUnsupported 表示适配器声明不支持该能力（spec 里为 null 或列入 unsupported）。
// 调用方必须据此显示灰态，不得回退到「猜一个端点」。
var ErrCapabilityUnsupported = errors.New("适配器不支持该能力")

type Collection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SubFlag struct {
	ID       string `json:"id"`
	Index    int    `json:"index"`
	Points   int    `json:"points"`
	IsSolved bool   `json:"is_solved"`
}

type AttachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime_type"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

type AttachmentMeta struct {
	Name   string `json:"name"`
	Mime   string `json:"mime_type"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Challenge struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Description        string          `json:"description"`
	Category           string          `json:"category"`
	Difficulty         string          `json:"difficulty"`
	SubmissionType     string          `json:"submission_type"`
	FlagCompletionMode string          `json:"flag_completion_mode"`
	CollectionID       string          `json:"collection_id"`
	Points             int             `json:"points"`
	MaxAttempts        int             `json:"max_attempts"`
	Solved             int             `json:"solved"`
	IsSolved           bool            `json:"is_solved"`
	RequiresTarget     bool            `json:"requires_target"`
	SubFlags           []SubFlag       `json:"sub_flags"`
	Attachments        []AttachmentRef `json:"attachments"`
	Raw                json.RawMessage `json:"-"`
}

type ChallengePage struct {
	Items     []Challenge `json:"items"`
	Page      int         `json:"page"`
	PageSize  int         `json:"page_size"`
	Total     int         `json:"total"`
	TotalPage int         `json:"total_page"`
}

type ChallengeQuery struct {
	Page         int
	Limit        int
	UnsolvedOnly bool
	Category     string
	Difficulty   string
	Search       string
}

type SubmitResult struct {
	Accepted     bool   `json:"accepted"`
	SubmissionID string `json:"submission_id"`
	Attempt      int    `json:"attempt"`
	IsSolved     bool   `json:"is_solved"`
	Message      string `json:"message"`
}

type ProbeStep struct {
	Capability string         `json:"capability"`
	Method     string         `json:"method"`
	URL        string         `json:"url"`
	HTTPStatus int            `json:"http_status"`
	RawSnippet string         `json:"raw_snippet"`
	Extracted  map[string]any `json:"extracted"`
	Err        string         `json:"err,omitempty"`
}

type ProbeReport struct {
	AdapterKey string      `json:"adapter_key"`
	OK         bool        `json:"ok"`
	Steps      []ProbeStep `json:"steps"`
}

// PlatformClient 是平台出站接入的唯一抽象：ctf2adapt（typed 客户端包装）
// 与 spec.Client（数据驱动解释器）各自实现它，server 层按账号所属 adapter 分派。
type PlatformClient interface {
	AdapterKey() string
	Capabilities() []string
	ListCollections(ctx context.Context, limit int, search string) ([]Collection, error)
	ListChallenges(ctx context.Context, collectionID string, q ChallengeQuery) (ChallengePage, error)
	ChallengeDetail(ctx context.Context, collectionID, challengeID string) (Challenge, error)
	OpenAttachment(ctx context.Context, ref AttachmentRef) (io.ReadCloser, AttachmentMeta, error)
	SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (SubmitResult, error)
	DryRun(ctx context.Context) (ProbeReport, error)
}

// RawToString 把平台返回的 description 归一成字符串：JSON 字符串去引号并解转义，
// 对象/数组原样保留，非法 JSON 当纯文本。
func RawToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return ""
	}
	var out string
	if err := json.Unmarshal(raw, &out); err == nil {
		return out
	}
	return s
}

// Snippet 截断响应片段并脱敏：creds 里出现过的非空值全部替换成 ***。
// 体检结果会原样回给前端，凭据绝不能随着响应回显（有些平台会把 token 回在 body 里）。
func Snippet(raw []byte, max int, creds map[string]string) string {
	s := string(raw)
	for _, v := range creds {
		v = strings.TrimSpace(v)
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	runes := []rune(s)
	if max > 0 && len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return s
}
