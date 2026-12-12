package platform

import (
	"context"
	"encoding/json"
)

// 平台可选能力接口：适配器实现其中任意子集，server 层用类型断言启用；
// 未实现的能力一律以 ErrCapabilityUnsupported 呈现，调用方显示灰态。
//
// 刻意不并入 PlatformClient：ctfd/gzctf/rctf/nssctf 等既有适配器零改动。
// 四个接口的签名在 docs/plans/2026-12-10-arena-participant-attempt.md §3.1 冻结，
// 改动前先改计划书，避免下游 server 断言静默失效。

// ControlEnvironment 的 action 取值。平台以路径段区分，不接受其它值。
const (
	EnvironmentStart = "start"
	EnvironmentClose = "close"
)

// AttemptClient 是 attempt 生命周期能力（首次实现：长亭 Cyber Arena）。
type AttemptClient interface {
	RegisterParticipant(ctx context.Context, competitionID string, req ParticipantRequest) (Participant, error)
	CreateAttempt(ctx context.Context, competitionID string, req CreateAttemptRequest) (Attempt, error)
	GetAttempt(ctx context.Context, attemptID string) (Attempt, error)
	ListMyAttempts(ctx context.Context, limit int) ([]Attempt, error)
	CloseAttempt(ctx context.Context, attemptID string) error
}

// EnvironmentClient 是 attempt 内靶场环境能力。
type EnvironmentClient interface {
	ListEnvironments(ctx context.Context, attemptID string) ([]Environment, error)
	ControlEnvironment(ctx context.Context, attemptID, challengeID, action string) (Environment, error)
}

// AccessProvider 返回 attempt 的网络接入信息（WireGuard / SOCKS5 等）。
type AccessProvider interface {
	GetAttemptAccess(ctx context.Context, attemptID string) (AttemptAccess, error)
}

// ReportReader 返回 attempt 的平台侧成绩报告。
type ReportReader interface {
	GetAttemptReport(ctx context.Context, attemptID string) (AttemptReport, error)
}

// ParticipantRequest 是比赛报名请求。
// 字段名按 REST 惯例取名，未实测：平台只公开了 MCP tool 名 registerParticipant，
// REST 路径与 body 待 P1 实测后收窄（见计划 §2「待实测补证」）。
type ParticipantRequest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Participant 是报名结果。ID 是后续建 attempt 的唯一入参（平台 body 键为 participantId）。
type Participant struct {
	ID            string `json:"id"`
	CompetitionID string `json:"competition_id"`
	Name          string `json:"name"`
	Status        string `json:"status"`
}

// CreateAttemptRequest 建 attempt 的入参；平台 body 目前只接受 participantId。
type CreateAttemptRequest struct {
	ParticipantID string `json:"participant_id"`
}

// Attempt 是一次平台侧解题会话，覆盖整场比赛（配额按 attempt 计，不按题计）。
// 2026-12-12 Task 11 实测：线上字段为 camelCase，运行态 status=running；
// arena 客户端的 toAttempt 把 running 归一成 AttemptActive，其余状态原样透传。
type Attempt struct {
	ID            string `json:"id"`
	CompetitionID string `json:"competitionId"`
	ParticipantID string `json:"participantId"`
	Mode          string `json:"mode"` // hosted_model | hosted_agent | interactive
	Status        string `json:"status"`
	ExpiresAt     string `json:"expiresAt"`
	CreatedAt     string `json:"createdAt"`
}

// AttemptActive 是 attempt 可用于继续解题的状态标记。
const AttemptActive = "active"

// Environment 是单题靶场环境。2026-12-12 实测：字段为 camelCase（challengeId/status
// 已验证；close 响应回带的是动作前状态，判定终态以列表/报告为准）。
type Environment struct {
	ID          string `json:"id"`
	AttemptID   string `json:"attemptId"`
	ChallengeID string `json:"challengeId"`
	Status      string `json:"status"`
	AccessType  string `json:"accessType"`
	ExpiresAt   string `json:"expiresAt"`
}

// WireGuardConfig 是 WireGuard 通道参数。
// PrivateKey 属凭据：调用方不得写入日志、事件流或导出文件（计划 §4）。
type WireGuardConfig struct {
	Endpoint   string `json:"endpoint"`
	PublicKey  string `json:"public_key"`
	Address    string `json:"address"`
	PrivateKey string `json:"private_key"`
}

// SOCKS5Endpoint 是 SOCKS5 通道参数；Password 同属凭据，处理规则同上。
type SOCKS5Endpoint struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// AttemptAccess 是 attempt 的网络接入信息。
// 结构未实测；Raw 保留平台原文，供 P1 实测后在不改接口的前提下补字段解析。
type AttemptAccess struct {
	AttemptID string           `json:"attempt_id"`
	WireGuard *WireGuardConfig `json:"wireguard"`
	SOCKS5    []SOCKS5Endpoint `json:"socks5"`
	Raw       json.RawMessage  `json:"-"`
}

// ReportEntry 是报告里的单题条目。字段名为假设值。
type ReportEntry struct {
	ChallengeID string `json:"challenge_id"`
	Name        string `json:"name"`
	Solved      bool   `json:"solved"`
	Points      int    `json:"points"`
}

// AttemptReport 是平台侧成绩报告。字段名为假设值；Raw 用于兜住未建模字段。
type AttemptReport struct {
	AttemptID  string          `json:"attempt_id"`
	Score      float64         `json:"score"`
	MaxScore   float64         `json:"max_score"`
	Solved     int             `json:"solved"`
	Total      int             `json:"total"`
	Challenges []ReportEntry   `json:"challenges"`
	Raw        json.RawMessage `json:"-"`
}
