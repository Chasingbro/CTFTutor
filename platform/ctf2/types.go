package ctf2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// FlexString 兼容平台自由形态字段（string / number / {name|label|key|zh|en}）。
type FlexString string

func (f *FlexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = FlexString(s)
		return nil
	}
	if b[0] == '{' {
		var obj map[string]any
		if err := json.Unmarshal(b, &obj); err != nil {
			return err
		}
		for _, k := range []string{"name", "label", "key", "zh", "en", "title"} {
			if v, ok := obj[k].(string); ok && v != "" {
				*f = FlexString(v)
				return nil
			}
		}
		*f = ""
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = FlexString(n.String())
	return nil
}

func (f FlexString) String() string { return string(f) }

type APIError struct {
	HTTPStatus   int
	Code         string
	Message      string
	Retryable    bool
	RetryAfterMs int
}

func (e *APIError) Error() string { return fmt.Sprintf("ctf2 %d %s", e.HTTPStatus, e.Code) }

type AgentMe struct {
	Scopes       []string       `json:"scopes"`
	AllowedTools []string       `json:"allowed_tools"`
	Quotas       map[string]any `json:"quotas"`
}

type Practice struct {
	ID   string     `json:"id"`
	Name FlexString `json:"name"`
}

type PracticeList struct {
	Items []Practice `json:"items"`
	Total int        `json:"total"`
}

type ChallengeQuery struct {
	Page, Limit  int
	UnsolvedOnly bool
	Category     string
	Difficulty   string
}

type SubFlag struct {
	ID       string `json:"id"`
	Index    int    `json:"index"`
	Points   int    `json:"points"`
	IsSolved bool   `json:"is_solved"`
}

// Challenge 是题目详情。category/difficulty/files 在 OpenAPI schema 中是自由形态，
// 用 FlexString / RawMessage 承接；submission_type 字段平台未提供（R4 裁定：缺省按 flag）。
type Challenge struct {
	ID                             string          `json:"id"`
	Name                           string          `json:"name"`
	Description                    json.RawMessage `json:"description"`
	Category                       FlexString      `json:"category"`
	Difficulty                     FlexString      `json:"difficulty"`
	SubmissionType                 string          `json:"submission_type"`
	FlagCompletionMode             string          `json:"flag_completion_mode"`
	SubFlags                       []SubFlag       `json:"sub_flags"`
	IsSolved                       bool            `json:"is_solved"`
	HasContainer                   bool            `json:"has_container"`
	RequiresRunningTargetForSubmit bool            `json:"requires_running_target_for_submit"`
	Points                         int             `json:"points"`
	MaxAttempts                    int             `json:"max_attempts"`
	Files                          json.RawMessage `json:"files"`
}

func (c Challenge) EffectiveSubmissionType() string {
	if strings.TrimSpace(c.SubmissionType) == "" {
		return "flag"
	}
	return c.SubmissionType
}

type ChallengePage struct {
	Items     []Challenge `json:"items"`
	Page      int         `json:"page"`
	PageSize  int         `json:"page_size"`
	Total     int         `json:"total"`
	TotalPage int         `json:"total_page"`
}

type SubmitResult struct {
	Accepted     bool   `json:"accepted"`
	SubmissionID string `json:"submission_id"`
	Attempt      int    `json:"attempt"`
	IsSolved     bool   `json:"is_solved"`
}

// AccessURL 兼容平台两种形态：字符串，或对象 {type,url,nc_ssl}。
type AccessURL struct {
	Type  string `json:"type"`
	URL   string `json:"url"`
	NCSsl bool   `json:"nc_ssl"`
}

func (a *AccessURL) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		a.URL = s
		return nil
	}
	type plain AccessURL
	var v plain
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	*a = AccessURL(v)
	return nil
}

func (a AccessURL) String() string { return strings.TrimSpace(a.URL) }

// URLStrings 返回用于展示/存账本的 URL 字符串列表。
func (e Environment) URLStrings() []string {
	out := make([]string, 0, len(e.AccessURLs))
	for _, u := range e.AccessURLs {
		if s := u.String(); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type Environment struct {
	EnvironmentID    string      `json:"environment_id"`
	Status           string      `json:"status"`
	AccessReady      bool        `json:"access_ready"`
	AccessType       string      `json:"access_type"`
	AccessURL        string      `json:"access_url"`
	AccessURLs       []AccessURL `json:"access_urls"`
	NCSsl            bool        `json:"nc_ssl"`
	ExpiresAt        string      `json:"expires_at"`
	RemainingSeconds *int        `json:"remaining_seconds"`
	ExtendedSeconds  int         `json:"extended_seconds"`
	LifecycleFailed  bool        `json:"lifecycle_failed"`
}

type FileDownload struct {
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name"`
	MimeType  string `json:"mime_type"`
	Size      int64  `json:"size"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}
