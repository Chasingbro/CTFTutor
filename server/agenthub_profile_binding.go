package server

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// Windows 连接器的 profile 绑定与授权纯逻辑（计划 2026-11-20 U4 / R5–R7 / R12）。
//
// 本文件不读写数据库、不投递密钥、不启动进程：只把 db 里的 profile 投影成
// 客户端能力矩阵的预览，并判断「连接级一次性授权」是否仍对本连接与本次快照有效。
// handler 必须先做 owner 校验再调用；跨 owner 在纯逻辑层也统一按「不存在」处理，
// 避免 404/403 区分泄漏他机存在性。密钥正文只参与本机指纹计算，不进任何 DTO。

var (
	ErrBindingNotFound           = errors.New("配置绑定不存在")
	ErrBindingRevoked            = errors.New("配置授权已撤销")
	ErrBindingExpired            = errors.New("配置授权已过期")
	ErrBindingMismatch           = errors.New("配置来源与授权不一致")
	ErrBindingProfileChanged     = errors.New("profile 结构已变化，需要在本机重新确认授权")
	ErrBindingRuntimeUnsupported = errors.New("运行时不在首版配置能力矩阵内")
)

// ProfileBindingPreview 是 profile × 运行时的非秘密预览：只有字段名、协议、
// 指纹与字段级原因，绝不含 APIKey 正文。
type ProfileBindingPreview struct {
	ProfileID         int64                  `json:"profile_id"`
	ProfileName       string                 `json:"profile_name"`
	RuntimeKind       string                 `json:"runtime_kind"`
	Compatible        bool                   `json:"compatible"`
	APIKind           string                 `json:"api_kind,omitempty"`
	ProviderID        string                 `json:"provider_id,omitempty"`
	Model             string                 `json:"model"`
	BaseURL           string                 `json:"base_url,omitempty"`
	ConfigDirVar      string                 `json:"config_dir_var,omitempty"`
	Fields            []string               `json:"fields,omitempty"`
	SecretHint        string                 `json:"secret_hint,omitempty"`
	Fingerprint       string                 `json:"fingerprint,omitempty"`
	Warnings          []string               `json:"warnings,omitempty"`
	UnsupportedFields []connector.FieldIssue `json:"unsupported_fields,omitempty"`
}

// BuildProfileBindingPreview 生成非秘密预览。能力不兼容不是内部故障：返回
// Compatible=false 与字段级原因，handler 直接回给前端；只有未知运行时/内部错误才返回 error。
func BuildProfileBindingPreview(profile db.LLMProfile, runtimeKind string) (ProfileBindingPreview, error) {
	runtime := strings.ToLower(strings.TrimSpace(runtimeKind))
	preview := ProfileBindingPreview{
		ProfileID:   profile.ID,
		ProfileName: profile.Name,
		RuntimeKind: runtime,
		Model:       profile.Model,
		BaseURL:     profile.BaseURL,
		SecretHint:  profile.APIKeyHint,
	}
	if runtime != connector.RuntimeClaude && runtime != connector.RuntimePi {
		return preview, fmt.Errorf("%w: %q", ErrBindingRuntimeUnsupported, runtimeKind)
	}
	plan, err := connector.BuildProfileConfig(runtime, profileInputFromDB(profile))
	if err != nil {
		if connector.IsProfileIncompatible(err) {
			var inc *connector.IncompatibleProfileError
			_ = errors.As(err, &inc)
			preview.Compatible = false
			preview.UnsupportedFields = append([]connector.FieldIssue(nil), inc.Issues...)
			for _, iss := range inc.Issues {
				preview.Warnings = append(preview.Warnings, "字段 "+iss.Field+"："+iss.Reason)
			}
			return preview, nil
		}
		return preview, err
	}
	preview.Compatible = true
	preview.APIKind = plan.APIKind
	preview.ProviderID = plan.ProviderID
	preview.ConfigDirVar = plan.ConfigDirVar
	preview.Fields = plan.FieldNames()
	preview.Fingerprint = plan.Fingerprint
	preview.Warnings = append(preview.Warnings, plan.Warnings...)
	preview.UnsupportedFields = plan.Unsupported
	for _, iss := range plan.Unsupported {
		preview.Warnings = append(preview.Warnings, "字段 "+iss.Field+" 未迁移："+iss.Reason)
	}
	if profile.APIKey == "" {
		preview.Warnings = append(preview.Warnings, "未加载 API 密钥：预览只包含结构与非秘密字段")
	}
	return preview, nil
}

// BindingProfileFingerprint 是授权时钉住的快照指纹（不含密钥值）：profile 换了
// 地址/模型/协议后指纹变化，下一次启动必须重新在本机确认授权。
func BindingProfileFingerprint(profile db.LLMProfile, runtimeKind string) (string, error) {
	plan, err := connector.BuildProfileConfig(runtimeKind, profileInputFromDB(profile))
	if err != nil {
		return "", err
	}
	return plan.Fingerprint, nil
}

// profileInputFromDB 只映射模板需要的字段。NonStreaming 取反 Streaming：
// 从 ProfileByID 读出的行已按 COALESCE(streaming,true) 填充，零值结构体不代表
// 用户选择了非流式，测试/调用方应显式设置 Streaming。
// DeclaredAnthropicGateway 没有持久化字段：首版 Claude 只接受 format=anthropic，
// 「Anthropic 转换网关」声明必须由后续 schema/界面显式记录，不能由平台静默假定。
func profileInputFromDB(p db.LLMProfile) connector.ProfileInput {
	return connector.ProfileInput{
		ID:               p.ID,
		Name:             p.Name,
		Format:           p.Format,
		BaseURL:          p.BaseURL,
		Model:            p.Model,
		APIKey:           p.APIKey,
		Proxy:            p.Proxy,
		IsDefault:        p.IsDefault,
		ReasoningEffort:  p.ReasoningEffort,
		ThinkingType:     p.ThinkingType,
		MaxTokens:        p.MaxTokens,
		MaxTokensField:   p.MaxTokensField,
		SessionHeaderKey: p.SessionHeaderKey,
		ContextWindowK:   p.ContextWindowK,
		NonStreaming:     !p.Streaming,
		RatePerSecond:    p.RatePerSecond,
		RatePerMinute:    p.RatePerMinute,
		Priority:         p.Priority,
		PoolExclude:      p.PoolExclude,
	}
}

// NormalizeConfigSource 把连接上的配置来源收敛到两个已知值；未知值拒绝，
// 避免把空/拼写错误当成「沿用客户端配置」而静默使用本地凭据。
func NormalizeConfigSource(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case connector.ConfigSourceClient:
		return connector.ConfigSourceClient, nil
	case connector.ConfigSourceProfile:
		return connector.ConfigSourceProfile, nil
	default:
		return "", fmt.Errorf("%w: 未知配置来源 %q", ErrBindingMismatch, raw)
	}
}

// BindingAuthorization 是连接级一次性授权（R5）的只读快照：owner、连接、连接器、
// 配置来源与授权时的 profile 快照指纹。
type BindingAuthorization struct {
	ID                 int64
	OwnerID            int64
	ConnectionID       int64
	ConnectorID        int64
	ConfigSource       string
	LLMProfileID       int64
	Status             string // active|revoked
	ExpiresAt          time.Time
	ProfileFingerprint string
}

// BindingRequest 是本次启动要用的配置来源。Now 为空时取当前时间（测试显式注入）。
type BindingRequest struct {
	ConnectionID       int64
	ConnectorID        int64
	ConfigSource       string
	LLMProfileID       int64
	ProfileFingerprint string
	Now                time.Time
}

// CheckBindingAuthorization 校验连接级授权是否允许本次启动：
//   - owner 不匹配一律按不存在（handler 回 404）；
//   - 连接/连接器/配置来源不一致按不一致拒绝；
//   - 已撤销/未知状态按撤销，过期按过期；
//   - profile 来源必须带同一 profile id 与同一快照指纹（改 profile 需重新确认）；
//   - 沿用客户端配置时不允许夹带 profile id。
func CheckBindingAuthorization(ownerID int64, auth BindingAuthorization, req BindingRequest) error {
	if ownerID <= 0 || auth.OwnerID != ownerID {
		return ErrBindingNotFound
	}
	if auth.ConnectionID != req.ConnectionID || auth.ConnectorID != req.ConnectorID {
		return ErrBindingMismatch
	}
	if strings.ToLower(strings.TrimSpace(auth.Status)) != "active" {
		return ErrBindingRevoked
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !auth.ExpiresAt.IsZero() && !now.Before(auth.ExpiresAt) {
		return ErrBindingExpired
	}
	source, err := NormalizeConfigSource(req.ConfigSource)
	if err != nil {
		return err
	}
	if source != auth.ConfigSource {
		return fmt.Errorf("%w: 授权来源 %q，本次请求 %q", ErrBindingMismatch, auth.ConfigSource, source)
	}
	switch source {
	case connector.ConfigSourceProfile:
		if req.LLMProfileID <= 0 || req.LLMProfileID != auth.LLMProfileID {
			return fmt.Errorf("%w: 授权 profile 与本次 profile 不同", ErrBindingMismatch)
		}
		if auth.ProfileFingerprint == "" || req.ProfileFingerprint != auth.ProfileFingerprint {
			return ErrBindingProfileChanged
		}
	case connector.ConfigSourceClient:
		if req.LLMProfileID != 0 {
			return fmt.Errorf("%w: 沿用客户端配置时不应携带 profile", ErrBindingMismatch)
		}
	}
	return nil
}
