package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// 替身密钥：任何预览 DTO、指纹或错误都不得回显它。
const bindingStandinKey = "sk-standin-BINDING-SECRET-0001"

func bindingProfile() db.LLMProfile {
	return db.LLMProfile{
		ID:         42,
		Name:       "deepseek",
		Format:     "openai",
		BaseURL:    "https://api.example.com/v1",
		Model:      "deepseek-chat",
		APIKey:     bindingStandinKey,
		APIKeyHint: "…0001",
		Streaming:  true,
		MaxTokens:  0,
		Priority:   0,
	}
}

func bindingProfileFieldNames(preview ProfileBindingPreview) []string {
	out := make([]string, 0, len(preview.UnsupportedFields))
	for _, iss := range preview.UnsupportedFields {
		out = append(out, iss.Field)
	}
	return out
}

// AE2：Claude 对 OpenAI-only profile 明确拒绝，响应不含密钥。
func TestProfileBindingPreviewClaudeRejectsOpenAIOnly(t *testing.T) {
	preview, err := BuildProfileBindingPreview(bindingProfile(), connector.RuntimeClaude)
	if err != nil {
		t.Fatalf("BuildProfileBindingPreview: %v", err)
	}
	if preview.Compatible {
		t.Fatal("Claude 不应接受 OpenAI-only profile")
	}
	if len(preview.UnsupportedFields) == 0 || preview.UnsupportedFields[0].Field != "format" {
		t.Fatalf("unsupported fields = %+v", preview.UnsupportedFields)
	}
	if !strings.Contains(strings.Join(preview.Warnings, " / "), "Anthropic") {
		t.Fatalf("warnings = %v", preview.Warnings)
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), bindingStandinKey) || strings.Contains(string(raw), "api_key") {
		t.Fatalf("预览 DTO 泄漏密钥: %s", raw)
	}
	if preview.SecretHint != "…0001" {
		t.Fatalf("secret hint = %q", preview.SecretHint)
	}
}

// pi 接受 OpenAI chat-completions，给出 API 类型与 provider；DTO 无密钥。
func TestProfileBindingPreviewPiOpenAIChat(t *testing.T) {
	preview, err := BuildProfileBindingPreview(bindingProfile(), connector.RuntimePi)
	if err != nil {
		t.Fatalf("BuildProfileBindingPreview: %v", err)
	}
	if !preview.Compatible {
		t.Fatalf("pi 应接受 openai，warnings=%v", preview.Warnings)
	}
	if preview.APIKind != connector.APIKindOpenAIChat {
		t.Fatalf("api kind = %q", preview.APIKind)
	}
	if preview.ProviderID != "ctftutor-profile-42" {
		t.Fatalf("provider = %q", preview.ProviderID)
	}
	if preview.ConfigDirVar != "PI_CODING_AGENT_DIR" {
		t.Fatalf("config dir var = %q", preview.ConfigDirVar)
	}
	if preview.Fingerprint == "" {
		t.Fatal("缺少结构指纹")
	}
	if !bindingHasString(preview.Fields, "models.json") || !bindingHasString(preview.Fields, "settings.json") {
		t.Fatalf("fields = %v", preview.Fields)
	}
	raw, _ := json.Marshal(preview)
	if strings.Contains(string(raw), bindingStandinKey) {
		t.Fatalf("预览 DTO 泄漏密钥: %s", raw)
	}
}

// 字段级不支持提示随运行时给出，不改判兼容性。
func TestProfileBindingPreviewFieldLevelIssues(t *testing.T) {
	profile := bindingProfile()
	profile.Format = "anthropic"
	profile.BaseURL = "https://gateway.example.com"
	profile.ReasoningEffort = "high"
	profile.MaxTokens = 4096
	profile.Proxy = "http://127.0.0.1:7897"
	profile.Priority = 3

	preview, err := BuildProfileBindingPreview(profile, connector.RuntimeClaude)
	if err != nil {
		t.Fatalf("BuildProfileBindingPreview: %v", err)
	}
	if !preview.Compatible {
		t.Fatalf("anthropic profile 应兼容: %+v", preview)
	}
	fields := bindingProfileFieldNames(preview)
	for _, want := range []string{"max_tokens", "proxy", "reasoning_effort", "scheduling"} {
		if !bindingHasString(fields, want) {
			t.Fatalf("缺少字段级提示 %s: %v", want, fields)
		}
	}
	joined := strings.Join(preview.Warnings, " / ")
	if !strings.Contains(joined, "proxy") || strings.Contains(joined, bindingStandinKey) {
		t.Fatalf("warnings = %v", preview.Warnings)
	}
}

func TestProfileBindingPreviewUnknownRuntime(t *testing.T) {
	_, err := BuildProfileBindingPreview(bindingProfile(), "cursor")
	if !errors.Is(err, ErrBindingRuntimeUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

// 指纹只绑定结构：不同密钥同指纹；换模型/地址即变。
func TestProfileBindingFingerprintExcludesSecret(t *testing.T) {
	a := bindingProfile()
	b := bindingProfile()
	b.APIKey = "sk-standin-OTHER-9999"
	fpA, err := BindingProfileFingerprint(a, connector.RuntimePi)
	if err != nil {
		t.Fatal(err)
	}
	fpB, err := BindingProfileFingerprint(b, connector.RuntimePi)
	if err != nil {
		t.Fatal(err)
	}
	if fpA == "" || fpA != fpB {
		t.Fatalf("换密钥改变了指纹: %q vs %q", fpA, fpB)
	}
	c := bindingProfile()
	c.Model = "deepseek-reasoner"
	fpC, err := BindingProfileFingerprint(c, connector.RuntimePi)
	if err != nil {
		t.Fatal(err)
	}
	if fpC == fpA {
		t.Fatal("换模型未改变指纹")
	}
	if strings.Contains(fpA, bindingStandinKey) {
		t.Fatal("指纹含密钥正文")
	}
	// Claude 对 OpenAI-only 的拒绝同样经纯逻辑暴露（不是内部错误）。
	if _, err := BindingProfileFingerprint(a, connector.RuntimeClaude); !connector.IsProfileIncompatible(err) {
		t.Fatalf("err = %v", err)
	}
}

func activeBinding() BindingAuthorization {
	return BindingAuthorization{
		ID:                 7,
		OwnerID:            3,
		ConnectionID:       11,
		ConnectorID:        5,
		ConfigSource:       connector.ConfigSourceProfile,
		LLMProfileID:       42,
		Status:             "active",
		ExpiresAt:          time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC),
		ProfileFingerprint: "fp-structure-a",
	}
}

func bindingRequest(now time.Time) BindingRequest {
	return BindingRequest{
		ConnectionID:       11,
		ConnectorID:        5,
		ConfigSource:       connector.ConfigSourceProfile,
		LLMProfileID:       42,
		ProfileFingerprint: "fp-structure-a",
		Now:                now,
	}
}

// AE4：跨 owner 一律按不存在处理，不区分「无权」。
func TestProfileBindingAuthorizationOwnerIsolation(t *testing.T) {
	auth := activeBinding()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if err := CheckBindingAuthorization(3, auth, bindingRequest(now)); err != nil {
		t.Fatalf("同 owner 授权应通过: %v", err)
	}
	if err := CheckBindingAuthorization(4, auth, bindingRequest(now)); !errors.Is(err, ErrBindingNotFound) {
		t.Fatalf("跨 owner err = %v, want ErrBindingNotFound", err)
	}
	if err := CheckBindingAuthorization(0, auth, bindingRequest(now)); !errors.Is(err, ErrBindingNotFound) {
		t.Fatalf("缺 owner err = %v", err)
	}
}

func TestProfileBindingAuthorizationStateChecks(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

	mismatch := activeBinding()
	mismatch.ConnectorID = 6
	if err := CheckBindingAuthorization(3, mismatch, bindingRequest(now)); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("连接器不一致 err = %v", err)
	}

	revoked := activeBinding()
	revoked.Status = "revoked"
	if err := CheckBindingAuthorization(3, revoked, bindingRequest(now)); !errors.Is(err, ErrBindingRevoked) {
		t.Fatalf("撤销 err = %v", err)
	}

	unknown := activeBinding()
	unknown.Status = "pending"
	if err := CheckBindingAuthorization(3, unknown, bindingRequest(now)); !errors.Is(err, ErrBindingRevoked) {
		t.Fatalf("未知状态 err = %v", err)
	}

	expired := activeBinding()
	expired.ExpiresAt = now.Add(-time.Second)
	if err := CheckBindingAuthorization(3, expired, bindingRequest(now)); !errors.Is(err, ErrBindingExpired) {
		t.Fatalf("过期 err = %v", err)
	}

	otherProfile := bindingRequest(now)
	otherProfile.LLMProfileID = 43
	if err := CheckBindingAuthorization(3, activeBinding(), otherProfile); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("profile 不一致 err = %v", err)
	}

	changed := bindingRequest(now)
	changed.ProfileFingerprint = "fp-structure-b"
	if err := CheckBindingAuthorization(3, activeBinding(), changed); !errors.Is(err, ErrBindingProfileChanged) {
		t.Fatalf("快照变化 err = %v", err)
	}

	unpinned := activeBinding()
	unpinned.ProfileFingerprint = ""
	if err := CheckBindingAuthorization(3, unpinned, bindingRequest(now)); !errors.Is(err, ErrBindingProfileChanged) {
		t.Fatalf("未钉指纹 err = %v", err)
	}

	clientAuth := activeBinding()
	clientAuth.ConfigSource = connector.ConfigSourceClient
	clientAuth.LLMProfileID = 0
	clientAuth.ProfileFingerprint = ""
	clientReq := BindingRequest{ConnectionID: 11, ConnectorID: 5, ConfigSource: connector.ConfigSourceClient, Now: now}
	if err := CheckBindingAuthorization(3, clientAuth, clientReq); err != nil {
		t.Fatalf("沿用客户端配置应通过: %v", err)
	}
	withProfile := clientReq
	withProfile.LLMProfileID = 42
	if err := CheckBindingAuthorization(3, clientAuth, withProfile); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("客户端来源夹带 profile err = %v", err)
	}
	wrongSource := bindingRequest(now)
	wrongSource.ConfigSource = connector.ConfigSourceClient
	if err := CheckBindingAuthorization(3, activeBinding(), wrongSource); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("来源不一致 err = %v", err)
	}

	// 到期时刻本身视为过期（不给出边界后一瞬的宽限）。
	boundary := activeBinding()
	boundary.ExpiresAt = now
	if err := CheckBindingAuthorization(3, boundary, bindingRequest(now)); !errors.Is(err, ErrBindingExpired) {
		t.Fatalf("到期边界 err = %v", err)
	}
}

func TestProfileBindingConfigSourceNormalization(t *testing.T) {
	for _, raw := range []string{"profile", " profile ", "PROFILE"} {
		got, err := NormalizeConfigSource(raw)
		if err != nil || got != connector.ConfigSourceProfile {
			t.Fatalf("%q → %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "server", "bogus"} {
		if _, err := NormalizeConfigSource(raw); !errors.Is(err, ErrBindingMismatch) {
			t.Fatalf("%q 应被拒绝，err = %v", raw, err)
		}
	}
}

func bindingHasString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
