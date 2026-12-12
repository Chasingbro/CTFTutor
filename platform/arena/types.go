package arena

import (
	"encoding/json"
	"strconv"

	"github.com/Chasingbro/ctftutor/platform"
)

// 本文件是 Arena 的线上线格式（wire DTO）。列端点的信封假设为 {items:[...]}，
// 单对象端点假设为裸对象；这些形状都未实测（计划 §2「待实测补证」），
// 假服务器契约测试按同一假设断言，P1 实测后集中改这一处。

// AdapterKey 是 Arena 在 platform_accounts.platform / 账本 remote_key 前缀里的键。
// 与 client.go 的 arenaAdapterKey 同值，导出供 server 分派与账号 API 复用。
const AdapterKey = arenaAdapterKey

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
//
// UniqueCode 是「P1 待校准」字段：计划 §3.5 要求题卡来源段带 unique_code，但真实
// 平台把它放在题单/详情响应的哪个字段未经确认；这里按题单条目顶层 unique_code
// 读取，字段位置确定后集中改这一处（server 侧从账本 raw_payload 取，不另建通路）。
type challenge struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Description        json.RawMessage `json:"description"`
	Category           string          `json:"category"`
	Difficulty         json.RawMessage `json:"difficulty"`
	Points             int             `json:"points"`
	MaxAttempts        int             `json:"max_attempts"`
	IsSolved           bool            `json:"is_solved"`
	FlagCompletionMode string          `json:"flag_completion_mode"`
	UniqueCode         string          `json:"unique_code"`
}

// difficultyLabel 归一线上难度字段：实测赛前测试题单返回
// {"a":0,"b":0,"level":3} 对象（types.go P1 校准点），其他环境可能仍是字符串，
// 两种形态都收，对象取 level 转 "level N"。
func difficultyLabel(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var d struct {
		Level int `json:"level"`
	}
	if err := json.Unmarshal(raw, &d); err == nil {
		return "level " + strconv.Itoa(d.Level)
	}
	return ""
}

type challengePage struct {
	Items    []challenge `json:"items"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
	Total    int         `json:"total"`
}

// attemptWire 是线上 attempt 线格式（2026-12-12 Task 11 实测：字段为 camelCase，
// 运行态 status=running；平台.closed 形态未实测，非 running 原样透传由调用方判终态）。
type attemptWire struct {
	ID            string `json:"id"`
	CompetitionID string `json:"competitionId"`
	ParticipantID string `json:"participantId"`
	Mode          string `json:"mode"`
	Status        string `json:"status"`
	ExpiresAt     string `json:"expiresAt"`
	CreatedAt     string `json:"createdAt"`
}

func toAttempt(a attemptWire) platform.Attempt {
	out := platform.Attempt{
		ID: a.ID, CompetitionID: a.CompetitionID, ParticipantID: a.ParticipantID,
		Mode: a.Mode, Status: a.Status, ExpiresAt: a.ExpiresAt, CreatedAt: a.CreatedAt,
	}
	if a.Status == "running" {
		out.Status = platform.AttemptActive
	}
	return out
}

// participantWire 是参赛者线格式（2026-12-12 实测：GET participants 列表条目）。
// ownerId 与 /v1/whoami 的 id 一致，用于「已报名 409」时只读兜底认领本人。
type participantWire struct {
	ID            string `json:"id"`
	CompetitionID string `json:"competitionId"`
	OwnerID       string `json:"ownerId"`
	Name          string `json:"name"`
	Status        string `json:"status"`
}

func toParticipant(p participantWire) platform.Participant {
	return platform.Participant{
		ID: p.ID, CompetitionID: p.CompetitionID, Name: p.Name, Status: p.Status,
	}
}

// submitWire 是交 flag 的响应线格式。2026-12-12 实测：成功响应带 attempt 对象
// （非计数）；重复提交回 409 duplicate_submission。200 成功体的顶层字段未完整
// 捕获（同 flag 重交被平台去重），verdict/message/id 取自报告里的提交记录形态，
// 三种可能位置（顶层 / 嵌套 submission / accepted 布尔）都收，verdict 优先。
type submitWire struct {
	Accepted   *bool  `json:"accepted"`
	Verdict    string `json:"verdict"`
	Message    string `json:"message"`
	ID         string `json:"id"`
	IsSolved   bool   `json:"is_solved"`
	Submission *struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
		Message string `json:"message"`
	} `json:"submission"`
}

func toSubmitResult(w submitWire) platform.SubmitResult {
	out := platform.SubmitResult{IsSolved: w.IsSolved}
	verdict := w.Verdict
	if w.Submission != nil {
		if verdict == "" {
			verdict = w.Submission.Verdict
		}
		out.Message = firstNonEmpty(w.Message, w.Submission.Message)
		out.SubmissionID = firstNonEmpty(w.ID, w.Submission.ID)
	} else {
		out.Message = w.Message
		out.SubmissionID = w.ID
	}
	switch {
	case verdict != "":
		out.Accepted = verdict == "accepted"
	case w.Accepted != nil:
		out.Accepted = *w.Accepted
	}
	return out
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
	// Raw 保留线上条目原文（含 unique_code 等中立 DTO 装不下的字段）：server 预览层
	// 把它整段落进账本 raw_payload，建题时从那里派生题卡来源段。
	raw, _ := json.Marshal(ch)
	return platform.Challenge{
		ID:                 ch.ID,
		Name:               ch.Name,
		Description:        platform.RawToString(ch.Description),
		Category:           ch.Category,
		Difficulty:         difficultyLabel(ch.Difficulty),
		SubmissionType:     "flag", // Arena 只有 flag 题
		FlagCompletionMode: ch.FlagCompletionMode,
		CollectionID:       collectionID,
		Points:             ch.Points,
		MaxAttempts:        ch.MaxAttempts,
		IsSolved:           ch.IsSolved,
		Raw:                raw,
	}
}
