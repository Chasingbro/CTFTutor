package connector

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Claude Code 的 profile 适配（计划 2026-11-20 U4 / KTD7）。
//
// Claude 只说 Anthropic messages：要么 profile 本身就是 anthropic 协议，要么用户
// 明确声明该端点是 Anthropic 转换网关。OpenAI responses、改名复用 OpenAI 端点、
// OAuth/认证 helper 都不迁移。生成物只有 CLAUDE_CONFIG_DIR 下的 settings.json。

const claudeConfigDirVar = "CLAUDE_CONFIG_DIR"

const claudeSettingsFile = "settings.json"

// buildClaudeProfileConfig 生成 Claude 的 env 型 settings.json：
// ANTHROPIC_BASE_URL + 认证变量 + ANTHROPIC_MODEL。
func buildClaudeProfileConfig(p ProfileInput) (*ConfigPlan, error) {
	if strings.TrimSpace(p.Model) == "" {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "model", Reason: "profile 缺少 model，无法生成 Claude 模型配置"},
		}}
	}
	format := strings.ToLower(strings.TrimSpace(p.Format))
	switch format {
	case "anthropic":
	case "openai":
		if !p.DeclaredAnthropicGateway {
			return nil, &IncompatibleProfileError{Issues: []FieldIssue{
				{Field: "format", Reason: "Claude Code 只接受 Anthropic messages 协议；OpenAI chat-completions 端点不能改名复用，需改用 Anthropic 转换网关并在本机明确声明"},
			}}
		}
	case "openai-responses":
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "format", Reason: "OpenAI responses 协议不在首版能力矩阵内，不自动迁移"},
		}}
	default:
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "format", Reason: "未知协议，不自动迁移"},
		}}
	}

	baseURL, err := parseBaseURL(p.BaseURL)
	if err != nil {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "base_url", Reason: err.Error()},
		}}
	}
	if convertingGatewayNeedsBaseURL(format, baseURL) {
		return nil, &IncompatibleProfileError{Issues: []FieldIssue{
			{Field: "base_url", Reason: "声明为 Anthropic 转换网关时必须显式填写 base_url"},
		}}
	}

	plan := &ConfigPlan{
		RuntimeKind:  RuntimeClaude,
		ConfigSource: ConfigSourceProfile,
		APIKind:      APIKindAnthropicMessages,
		ConfigDirVar: claudeConfigDirVar,
	}
	if w := loopbackWarning(baseURL); w != "" {
		plan.Warnings = appendUnique(plan.Warnings, w)
	}
	if format == "openai" {
		plan.Warnings = appendUnique(plan.Warnings, "已按用户声明使用 Anthropic 转换网关：协议转换、认证与计费由该网关负责")
	}
	plan.Unsupported = platformFieldIssues(p)

	env := map[string]string{}
	if baseURL != nil {
		env["ANTHROPIC_BASE_URL"] = strings.TrimSpace(p.BaseURL)
	}
	if p.APIKey != "" {
		env[claudeAuthEnvName(baseURL)] = p.APIKey
	} else {
		plan.Warnings = appendUnique(plan.Warnings, "profile 没有 API 密钥：该连接只能沿用客户端已有的登录态")
	}
	env["ANTHROPIC_MODEL"] = strings.TrimSpace(p.Model)

	content, err := json.MarshalIndent(map[string]any{"env": env}, "", "  ")
	if err != nil {
		return nil, err
	}
	plan.Files = []RenderedFile{{Path: claudeSettingsFile, Content: append(content, '\n'), Mode: 0o600}}
	plan.Fingerprint = SnapshotFingerprint(plan, p.APIKey)
	return plan, nil
}

// convertingGatewayNeedsBaseURL：转换网关声明只在 OpenAI 记录格式下才有意义，必须有地址。
func convertingGatewayNeedsBaseURL(format string, u *url.URL) bool {
	return format == "openai" && u == nil
}

// claudeAuthEnvName 选择 Anthropic 认证变量：官方端点用 x-api-key，第三方网关用
// Bearer（ANTHROPIC_AUTH_TOKEN）。两者都是 Anthropic 协议内的认证，不是 OpenAI 改名。
func claudeAuthEnvName(baseURL *url.URL) string {
	if baseURL == nil || strings.EqualFold(baseURL.Hostname(), "api.anthropic.com") {
		return "ANTHROPIC_API_KEY"
	}
	return "ANTHROPIC_AUTH_TOKEN"
}

// Claude 本地配置只读白名单。凭据文件（.credentials.json）与未知脚本只在
// Skipped 里列名，绝不复制、绝不执行。
const (
	claudeConfigDirRel = ".claude"
	claudeSettingsRel  = ".claude/settings.json"
	claudeHomeJSONRel  = ".claude.json"
)

// claudeAuthHelperKeys 是客户端会自行执行的认证命令配置项；连接器不执行配置内的
// 任意命令，命中即要求人工确认密钥。
var claudeAuthHelperKeys = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport"}

func importClaudeLocalConfig(home string) (*LocalConfigImport, error) {
	out := &LocalConfigImport{
		RuntimeKind:  RuntimeClaude,
		ConfigSource: ConfigSourceClient,
		ConfigDirVar: claudeConfigDirVar,
	}
	settings, hasSettings, err := readLocalFile(home, claudeSettingsRel)
	if err != nil {
		return nil, err
	}
	blocked := false
	staticAuth := false
	if hasSettings && claudeSettingsUsesAuthHelper(settings.Content) {
		blocked = true
		out.ManualLogin = true
		out.ManualReason = "客户端配置使用 apiKeyHelper/云凭据刷新命令；连接器不执行配置内的认证命令，请人工确认 API 密钥"
	}
	if hasSettings && !blocked {
		out.Files = append(out.Files, settings)
		staticAuth = claudeSettingsHasStaticAuth(settings.Content)
	}
	if !blocked {
		legacy, hasLegacy, err := readLocalFile(home, claudeHomeJSONRel)
		if err != nil {
			return nil, err
		}
		if hasLegacy {
			out.Files = append(out.Files, legacy)
		}
		// 静态密钥可直接复用；只有交互式登录凭据时返回需人工登录，不导出凭据文件。
		if !staticAuth {
			if _, err := os.Stat(filepath.Join(home, claudeConfigDirRel, ".credentials.json")); err == nil {
				out.ManualLogin = true
				out.ManualReason = "客户端使用交互式登录凭据（.credentials.json）；连接器不导出凭据，需在客户端完成人工登录"
			}
		}
	}
	switch {
	case blocked:
	case len(out.Files) == 0:
		out.ManualLogin = true
		out.ManualReason = "未找到 Claude 的 settings.json / .claude.json；需先在客户端完成登录"
	default:
		out.Warnings = append(out.Warnings, "已复制本地 Claude 配置副本，仅在本机运行目录使用，不上报平台")
	}
	out.Skipped = listUncopied(filepath.Join(home, claudeConfigDirRel), claudeConfigDirRel,
		map[string]struct{}{"settings.json": {}})
	out.Fingerprint = localImportFingerprint(out.Files)
	return out, nil
}

// claudeSettingsUsesAuthHelper 只看键与「是否非空」，不记录命令正文。
func claudeSettingsUsesAuthHelper(content []byte) bool {
	var doc map[string]any
	if json.Unmarshal(content, &doc) != nil {
		return false
	}
	for _, key := range claudeAuthHelperKeys {
		if v, ok := doc[key].(string); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// claudeSettingsHasStaticAuth 判断副本里是否已有可复用的 Anthropic 静态密钥；
// 没有时只能依赖交互式登录（凭据文件不复制）。
func claudeSettingsHasStaticAuth(content []byte) bool {
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(content, &doc) != nil {
		return false
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.TrimSpace(doc.Env[key]) != "" {
			return true
		}
	}
	return false
}
