package connector

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
)

// pi 的 profile 适配（计划 2026-11-20 U4 / KTD7）。
//
// pi 首版只写两类已声明的 API：OpenAI chat-completions 与 Anthropic messages。
// 生成物是 PI_CODING_AGENT_DIR 下的静态 models.json provider 片段 + 只选中该
// provider/model 的 settings.json；不写 auth.json，也不搬迁平台调度字段。

const (
	piConfigDirVar = "PI_CODING_AGENT_DIR"
	piModelsFile   = "models.json"
	piSettingsFile = "settings.json"
)

// piAPIKind 把平台 profile 的 format 映射为 pi models.json 的 api 枚举。
func piAPIKind(format string) (string, bool) {
	switch format {
	case "openai":
		return APIKindOpenAIChat, true
	case "anthropic":
		return APIKindAnthropicMessages, true
	default:
		return "", false
	}
}

func buildPiProfileConfig(p ProfileInput) (*ConfigPlan, error) {
	model := strings.TrimSpace(p.Model)
	if model == "" {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "model", Reason: "profile 缺少 model，无法生成 pi provider 模型项"},
		}}
	}
	format := strings.ToLower(strings.TrimSpace(p.Format))
	apiKind, ok := piAPIKind(format)
	if !ok {
		reason := "pi 首版只支持 openai chat-completions 与 anthropic messages"
		if format == "openai-responses" {
			reason = "OpenAI responses 协议不在首版能力矩阵内，不自动迁移"
		}
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{{Field: "format", Reason: reason}}}
	}

	baseURL, err := parseBaseURL(p.BaseURL)
	if err != nil {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "base_url", Reason: err.Error()},
		}}
	}
	if baseURL == nil {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "base_url", Reason: "pi 的自定义 provider 需要显式 baseUrl"},
		}}
	}

	providerID := profileProviderID(p)
	provider := map[string]any{
		"baseUrl": strings.TrimSpace(p.BaseURL),
		"api":     apiKind,
		"models": []map[string]any{
			{"id": model, "name": model},
		},
	}
	if p.APIKey != "" {
		provider["apiKey"] = p.APIKey
	}

	modelsJSON, err := json.MarshalIndent(map[string]any{
		"providers": map[string]any{providerID: provider},
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	settingsJSON, err := json.MarshalIndent(map[string]any{
		"defaultProvider": providerID,
		"defaultModel":    model,
	}, "", "  ")
	if err != nil {
		return nil, err
	}

	plan := &ConfigPlan{
		RuntimeKind:  RuntimePi,
		ConfigSource: ConfigSourceProfile,
		APIKind:      apiKind,
		ProviderID:   providerID,
		ConfigDirVar: piConfigDirVar,
		Files: []RenderedFile{
			{Path: piModelsFile, Content: append(modelsJSON, '\n'), Mode: 0o600},
			{Path: piSettingsFile, Content: append(settingsJSON, '\n'), Mode: 0o600},
		},
	}
	if w := loopbackWarning(baseURL); w != "" {
		plan.Warnings = appendUnique(plan.Warnings, w)
	}
	if p.APIKey == "" {
		plan.Warnings = appendUnique(plan.Warnings, "profile 没有 API 密钥：pi 只能沿用客户端 auth.json 的登录态")
	}
	plan.Unsupported = platformFieldIssues(p)
	plan.Fingerprint = SnapshotFingerprint(plan, p.APIKey)
	return plan, nil
}

// pi 本地配置只读白名单：auth.json、settings.json 与 models.json 的 provider 定义。
// 未知扩展/脚本只在 Skipped 里列名，不复制、不执行。
const (
	piAgentDirRel = ".pi/agent"
	piAuthRel     = ".pi/agent/auth.json"
	piSettingsRel = ".pi/agent/settings.json"
	piModelsRel   = ".pi/agent/models.json"
)

func importPiLocalConfig(home string) (*LocalConfigImport, error) {
	out := &LocalConfigImport{
		RuntimeKind:  RuntimePi,
		ConfigSource: ConfigSourceClient,
		ConfigDirVar: piConfigDirVar,
	}
	auth, hasAuth, err := readLocalFile(home, piAuthRel)
	if err != nil {
		return nil, err
	}
	if hasAuth {
		out.Files = append(out.Files, auth)
		out.Warnings = append(out.Warnings, "已复制 pi 本地 auth.json 凭据副本，仅在本机运行目录使用，不上报平台")
	}
	settings, hasSettings, err := readLocalFile(home, piSettingsRel)
	if err != nil {
		return nil, err
	}
	if hasSettings {
		out.Files = append(out.Files, settings)
	}
	models, hasModels, err := readLocalFile(home, piModelsRel)
	if err != nil {
		return nil, err
	}
	if hasModels {
		// 只保留必要 provider 定义：models.json 还可能带注释性/实验性顶层键。
		providersOnly, kept, note := piProvidersOnly(models.Content)
		if note != "" {
			out.Skipped = append(out.Skipped, piModelsRel+"（"+note+"）")
		}
		if kept {
			out.Files = append(out.Files, RenderedFile{Path: piModelsRel, Content: providersOnly, Mode: 0o600})
		}
	}
	if len(out.Files) == 0 {
		out.ManualLogin = true
		out.ManualReason = "未找到 pi 的 agent/auth.json、settings.json 或 models.json；需先在 pi 客户端登录或配置 provider"
	}
	out.Skipped = append(out.Skipped, listUncopied(filepath.Join(home, filepath.FromSlash(piAgentDirRel)), piAgentDirRel,
		map[string]struct{}{"auth.json": {}, "settings.json": {}, "models.json": {}})...)
	sort.Strings(out.Skipped)
	out.Fingerprint = localImportFingerprint(out.Files)
	return out, nil
}

// piProvidersOnly 提取 models.json 的 providers 对象；provider 定义按原文保留，
// 不解析、不改写其中的认证字段。
func piProvidersOnly(content []byte) ([]byte, bool, string) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(content, &doc); err != nil {
		return nil, false, "无法解析，未复制"
	}
	raw, ok := doc["providers"]
	if !ok {
		return nil, false, "没有 providers 定义，未复制"
	}
	var providers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &providers); err != nil || len(providers) == 0 {
		return nil, false, "providers 为空或无法解析，未复制"
	}
	out, err := json.MarshalIndent(map[string]any{"providers": providers}, "", "  ")
	if err != nil {
		return nil, false, "providers 序列化失败，未复制"
	}
	return append(out, '\n'), true, ""
}
