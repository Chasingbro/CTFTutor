package arena

import (
	"encoding/json"

	"github.com/Chasingbro/ctftutor/platform"
)

// 本文件是 Arena 的线上线格式（wire DTO）。列端点的信封假设为 {items:[...]}，
// 单对象端点假设为裸对象；这些形状都未实测（计划 §2「待实测补证」），
// 假服务器契约测试按同一假设断言，P1 实测后集中改这一处。

// items 是列端点信封。
type items[T any] struct {
	Items []T `json:"items"`
}

// competition 是比赛。Arena 的比赛列表字段未实测，只取建题链路必需的两项。
type competition struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// challenge 是题单条目。description 形态未实测，按 ctf2 的做法用 RawMessage
// 承接，再由 platform.RawToString 归一。
type challenge struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Description        json.RawMessage `json:"description"`
	Category           string          `json:"category"`
	Difficulty         string          `json:"difficulty"`
	Points             int             `json:"points"`
	MaxAttempts        int             `json:"max_attempts"`
	IsSolved           bool            `json:"is_solved"`
	FlagCompletionMode string          `json:"flag_completion_mode"`
}

type challengePage struct {
	Items    []challenge `json:"items"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
	Total    int         `json:"total"`
}

// Handout 是题目附件。内容以 base64 内联返回（计划 §2）；超过 8 MiB 平台回 413，
// 因此这里不做大小截断，由调用方按 413 提示改用平台页面下载。
type Handout struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	MimeType      string `json:"mime_type"`
	Size          int64  `json:"size"`
	ContentBase64 string `json:"content_base64"`
}

// environmentRunning 是单题环境「已启动」的状态标记。平台没有公开枚举，
// 这里按「start 后 running、close 后非 running（closed/absent）」建模；
// P1 实测确认后集中修正这一处，并同步 client.go 的 environmentSatisfies。
const environmentRunning = "running"

// participantBody 是报名请求的线格式。平台字段名未实测，只上送非空项。
func participantBody(req platform.ParticipantRequest) map[string]string {
	b := map[string]string{}
	if req.Name != "" {
		b["name"] = req.Name
	}
	if req.Email != "" {
		b["email"] = req.Email
	}
	return b
}

func toPage(p challengePage, collectionID string) platform.ChallengePage {
	out := platform.ChallengePage{
		Page: p.Page, PageSize: p.PageSize, Total: p.Total,
		Items: make([]platform.Challenge, 0, len(p.Items)),
	}
	if out.PageSize > 0 && out.Total > 0 {
		out.TotalPage = (out.Total + out.PageSize - 1) / out.PageSize
	}
	for _, ch := range p.Items {
		out.Items = append(out.Items, toChallenge(ch, collectionID))
	}
	return out
}

func toChallenge(ch challenge, collectionID string) platform.Challenge {
	return platform.Challenge{
		ID:                 ch.ID,
		Name:               ch.Name,
		Description:        platform.RawToString(ch.Description),
		Category:           ch.Category,
		Difficulty:         ch.Difficulty,
		SubmissionType:     "flag", // Arena 只有 flag 题
		FlagCompletionMode: ch.FlagCompletionMode,
		CollectionID:       collectionID,
		Points:             ch.Points,
		MaxAttempts:        ch.MaxAttempts,
		IsSolved:           ch.IsSolved,
	}
}
