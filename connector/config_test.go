package connector

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 替身密钥只在本文件出现；任何错误/预览/指纹都不得回显它。
const configStandinKey = "sk-standin-CONFIG-SECRET-0001"

func writeConfigFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// hashTree 记录目录下每个文件的 sha256，用于证明「源文件摘要不变」。
func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		sum, hashErr := hashFileHex(path)
		if hashErr != nil {
			return hashErr
		}
		out[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		t.Fatalf("hash tree %s: %v", root, err)
	}
	return out
}

func findFile(t *testing.T, plan *ConfigPlan, rel string) RenderedFile {
	t.Helper()
	for _, f := range plan.Files {
		if f.Path == rel {
			return f
		}
	}
	t.Fatalf("plan 缺少文件 %s: %+v", rel, plan.Files)
	return RenderedFile{}
}

func decodeJSONContent(t *testing.T, content []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(content, &doc); err != nil {
		t.Fatalf("JSON 解析失败: %v (%s)", err, content)
	}
	return doc
}

func issueFields(issues []FieldIssue) []string {
	out := make([]string, 0, len(issues))
	for _, iss := range issues {
		out = append(out, iss.Field)
	}
	sort.Strings(out)
	return out
}

// AE2：Claude 明确拒绝 OpenAI-only profile，错误只含字段级原因、不含密钥。
func TestConfigClaudeRejectsOpenAIOnly(t *testing.T) {
	_, err := BuildProfileConfig(RuntimeClaude, ProfileInput{
		ID:      9,
		Format:  "openai",
		BaseURL: "https://api.openai.com/v1",
		Model:   "gpt-4o",
		APIKey:  configStandinKey,
	})
	if !IsProfileIncompatible(err) {
		t.Fatalf("err = %v, want IncompatibleProfileError", err)
	}
	var inc *IncompatibleProfileError
	if !errors.As(err, &inc) {
		t.Fatalf("err 类型 = %T", err)
	}
	if len(inc.Issues) != 1 || inc.Issues[0].Field != "format" {
		t.Fatalf("issues = %+v", inc.Issues)
	}
	if !strings.Contains(inc.Issues[0].Reason, "Anthropic") {
		t.Fatalf("reason = %q", inc.Issues[0].Reason)
	}
	if strings.Contains(err.Error(), configStandinKey) {
		t.Fatalf("错误正文泄漏密钥: %v", err)
	}
}

// Claude 生成 Anthropic settings.json：官方端点用 API_KEY，第三方网关用 AUTH_TOKEN。
func TestConfigClaudeAnthropicSettings(t *testing.T) {
	plan, err := BuildProfileConfig(RuntimeClaude, ProfileInput{
		ID:      7,
		Format:  "anthropic",
		BaseURL: "https://gateway.example.com/anthropic",
		Model:   "claude-sonnet-4-5",
		APIKey:  configStandinKey,
	})
	if err != nil {
		t.Fatalf("BuildProfileConfig: %v", err)
	}
	if plan.RuntimeKind != RuntimeClaude || plan.APIKind != APIKindAnthropicMessages {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.ConfigDirVar != "CLAUDE_CONFIG_DIR" || len(plan.Files) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	file := findFile(t, plan, "settings.json")
	if file.Mode != 0o600 {
		t.Fatalf("mode = %v", file.Mode)
	}
	if !strings.Contains(string(file.Content), configStandinKey) {
		t.Fatal("生成的 settings.json 缺少认证值")
	}
	env, _ := decodeJSONContent(t, file.Content)["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "https://gateway.example.com/anthropic" {
		t.Fatalf("env = %v", env)
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != configStandinKey {
		t.Fatalf("第三方网关应使用 ANTHROPIC_AUTH_TOKEN: %v", env)
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatalf("不应同时写 x-api-key 变量: %v", env)
	}
	if env["ANTHROPIC_MODEL"] != "claude-sonnet-4-5" {
		t.Fatalf("env = %v", env)
	}
	if plan.Fingerprint == "" || strings.Contains(plan.Fingerprint, configStandinKey) {
		t.Fatalf("fingerprint = %q", plan.Fingerprint)
	}

	official, err := BuildProfileConfig(RuntimeClaude, ProfileInput{
		Format: "anthropic", BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", APIKey: configStandinKey,
	})
	if err != nil {
		t.Fatalf("official: %v", err)
	}
	officialEnv, _ := decodeJSONContent(t, findFile(t, official, "settings.json").Content)["env"].(map[string]any)
	if officialEnv["ANTHROPIC_API_KEY"] != configStandinKey {
		t.Fatalf("官方端点应使用 ANTHROPIC_API_KEY: %v", officialEnv)
	}
}

// 明确声明的 Anthropic 转换网关可用；未声明则拒绝，缺地址也拒绝。
func TestConfigClaudeDeclaredConvertingGateway(t *testing.T) {
	plan, err := BuildProfileConfig(RuntimeClaude, ProfileInput{
		Format:                   "openai",
		BaseURL:                  "https://convert.example.com/anthropic",
		Model:                    "claude-sonnet-4-5",
		APIKey:                   configStandinKey,
		DeclaredAnthropicGateway: true,
	})
	if err != nil {
		t.Fatalf("声明转换网关仍被拒: %v", err)
	}
	if plan.APIKind != APIKindAnthropicMessages {
		t.Fatalf("api kind = %s", plan.APIKind)
	}
	joined := strings.Join(plan.Warnings, " / ")
	if !strings.Contains(joined, "转换网关") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}

	_, err = BuildProfileConfig(RuntimeClaude, ProfileInput{
		Format: "openai", Model: "claude-sonnet-4-5", APIKey: configStandinKey, DeclaredAnthropicGateway: true,
	})
	if !IsProfileIncompatible(err) {
		t.Fatalf("缺 base_url 的转换网关应拒绝，err = %v", err)
	}
}

// pi 生成正确的 API 类型、provider 片段与 settings.json。
func TestConfigPiOpenAIChatModels(t *testing.T) {
	plan, err := BuildProfileConfig(RuntimePi, ProfileInput{
		ID:      3,
		Name:    "deepseek",
		Format:  "openai",
		BaseURL: "https://api.example.com/v1",
		Model:   "deepseek-chat",
		APIKey:  configStandinKey,
	})
	if err != nil {
		t.Fatalf("BuildProfileConfig: %v", err)
	}
	if plan.APIKind != APIKindOpenAIChat || plan.ProviderID != "ctftutor-profile-3" {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.ConfigDirVar != "PI_CODING_AGENT_DIR" || len(plan.Files) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	models := decodeJSONContent(t, findFile(t, plan, "models.json").Content)
	providers, _ := models["providers"].(map[string]any)
	provider, _ := providers["ctftutor-profile-3"].(map[string]any)
	if provider["api"] != "openai-completions" || provider["baseUrl"] != "https://api.example.com/v1" {
		t.Fatalf("provider = %v", provider)
	}
	if provider["apiKey"] != configStandinKey {
		t.Fatalf("provider 缺少认证值: %v", provider)
	}
	modelItems, _ := provider["models"].([]any)
	if len(modelItems) != 1 {
		t.Fatalf("models = %v", provider["models"])
	}
	item, _ := modelItems[0].(map[string]any)
	if item["id"] != "deepseek-chat" {
		t.Fatalf("model item = %v", item)
	}
	settings := decodeJSONContent(t, findFile(t, plan, "settings.json").Content)
	if settings["defaultProvider"] != "ctftutor-profile-3" || settings["defaultModel"] != "deepseek-chat" {
		t.Fatalf("settings = %v", settings)
	}
}

func TestConfigPiAnthropicMessages(t *testing.T) {
	plan, err := BuildProfileConfig(RuntimePi, ProfileInput{
		Format:  "anthropic",
		BaseURL: "https://gateway.example.com",
		Model:   "claude-sonnet-4-5",
		APIKey:  configStandinKey,
	})
	if err != nil {
		t.Fatalf("BuildProfileConfig: %v", err)
	}
	if plan.APIKind != APIKindAnthropicMessages {
		t.Fatalf("api kind = %s", plan.APIKind)
	}
	models := decodeJSONContent(t, findFile(t, plan, "models.json").Content)
	providers, _ := models["providers"].(map[string]any)
	provider, _ := providers[plan.ProviderID].(map[string]any)
	if provider["api"] != "anthropic-messages" {
		t.Fatalf("provider = %v", provider)
	}
}

func TestConfigPiRejectsResponsesAndMissingBaseURL(t *testing.T) {
	_, err := BuildProfileConfig(RuntimePi, ProfileInput{
		Format: "openai-responses", BaseURL: "https://api.example.com/v1", Model: "gpt-5", APIKey: configStandinKey,
	})
	if !IsProfileIncompatible(err) {
		t.Fatalf("openai-responses 应拒绝，err = %v", err)
	}
	_, err = BuildProfileConfig(RuntimePi, ProfileInput{Format: "openai", Model: "gpt-4o", APIKey: configStandinKey})
	if !IsProfileIncompatible(err) {
		t.Fatalf("缺 base_url 应拒绝，err = %v", err)
	}
}

// 平台专属字段逐项提示，不静默宣称等价；预览只给字段名与原因。
func TestConfigUnsupportedFieldsReported(t *testing.T) {
	profile := ProfileInput{
		Format:           "anthropic",
		BaseURL:          "https://gateway.example.com",
		Model:            "claude-sonnet-4-5",
		APIKey:           configStandinKey,
		ReasoningEffort:  "high",
		ThinkingType:     "enabled",
		MaxTokens:        4096,
		MaxTokensField:   "max_completion_tokens",
		SessionHeaderKey: "X-Session",
		ContextWindowK:   200,
		NonStreaming:     true,
		RatePerMinute:    60,
		Priority:         5,
		Proxy:            "http://127.0.0.1:7897",
	}
	for _, runtime := range []string{RuntimeClaude, RuntimePi} {
		plan, err := BuildProfileConfig(runtime, profile)
		if err != nil {
			t.Fatalf("%s: %v", runtime, err)
		}
		fields := issueFields(plan.Unsupported)
		for _, want := range []string{"context_window_k", "max_tokens", "max_tokens_field", "proxy", "rate_per_minute", "reasoning_effort", "scheduling", "session_header_key", "streaming", "thinking_type"} {
			if !containsString(fields, want) {
				t.Fatalf("%s 缺少字段级提示 %s: %v", runtime, want, fields)
			}
		}
		for _, iss := range plan.Unsupported {
			if iss.Reason == "" || strings.Contains(iss.Reason, configStandinKey) {
				t.Fatalf("%s issue 原因不合规: %+v", runtime, iss)
			}
		}
		preview := plan.Preview("…0001")
		if preview.SecretHint != "…0001" {
			t.Fatalf("preview hint = %q", preview.SecretHint)
		}
		if !containsString(preview.Fields, plan.ConfigDirVar) || !containsString(preview.Fields, "settings.json") {
			t.Fatalf("%s preview fields = %v", runtime, preview.Fields)
		}
		joined := strings.Join(preview.Warnings, " / ")
		for _, want := range []string{"reasoning_effort", "proxy"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s preview warnings 缺 %s: %v", runtime, want, preview.Warnings)
			}
		}
		if strings.Contains(joined, configStandinKey) {
			t.Fatalf("%s preview 泄漏密钥", runtime)
		}
	}
}

// 指纹只看结构：换密钥不变，换模型/地址才变。
func TestConfigSnapshotFingerprintIgnoresSecret(t *testing.T) {
	base := ProfileInput{
		ID:      5,
		Format:  "openai",
		BaseURL: "https://api.example.com/v1",
		Model:   "deepseek-chat",
		APIKey:  configStandinKey,
	}
	planA, err := BuildProfileConfig(RuntimePi, base)
	if err != nil {
		t.Fatal(err)
	}
	other := base
	other.APIKey = "sk-standin-OTHER-SECRET-9999"
	planB, err := BuildProfileConfig(RuntimePi, other)
	if err != nil {
		t.Fatal(err)
	}
	if planA.Fingerprint == "" || planA.Fingerprint != planB.Fingerprint {
		t.Fatalf("换密钥改变了指纹: %q vs %q", planA.Fingerprint, planB.Fingerprint)
	}
	changed := base
	changed.Model = "deepseek-reasoner"
	planC, err := BuildProfileConfig(RuntimePi, changed)
	if err != nil {
		t.Fatal(err)
	}
	if planC.Fingerprint == planA.Fingerprint {
		t.Fatal("换模型未改变指纹")
	}
	if SnapshotFingerprint(planA, configStandinKey) != planA.Fingerprint {
		t.Fatal("导出的 SnapshotFingerprint 与计划内指纹不一致")
	}
	if strings.Contains(planA.Fingerprint, configStandinKey) {
		t.Fatal("指纹含密钥正文")
	}
}

// 回环地址只提示、不改写。
func TestConfigLoopbackBaseURLNotRewritten(t *testing.T) {
	const localURL = "http://127.0.0.1:3425/v1"
	plan, err := BuildProfileConfig(RuntimePi, ProfileInput{
		Format: "openai", BaseURL: localURL, Model: "deepseek-chat", APIKey: configStandinKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	models := findFile(t, plan, "models.json")
	if !strings.Contains(string(models.Content), localURL) {
		t.Fatalf("baseUrl 被改写: %s", models.Content)
	}
	if strings.Contains(string(models.Content), "host.docker.internal") {
		t.Fatal("出现静默改写")
	}
	joined := strings.Join(plan.Warnings, " / ")
	if !strings.Contains(joined, "回环") || !strings.Contains(joined, "不会自动改写") {
		t.Fatalf("缺少回环提示: %v", plan.Warnings)
	}
}

// 写盘 + 幂等清理；二次清理不报错，非连接器目录拒绝删除。
func TestConfigWriteAndCleanupRunConfig(t *testing.T) {
	plan, err := BuildProfileConfig(RuntimePi, ProfileInput{
		Format: "openai", BaseURL: "https://api.example.com/v1", Model: "deepseek-chat", APIKey: configStandinKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	runDir := filepath.Join(parent, "run-1")
	if err := WriteRunConfig(plan, runDir); err != nil {
		t.Fatalf("WriteRunConfig: %v", err)
	}
	for _, f := range plan.Files {
		path := filepath.Join(runDir, filepath.FromSlash(f.Path))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取写入文件 %s: %v", f.Path, err)
		}
		if string(data) != string(f.Content) {
			t.Fatalf("文件 %s 内容不一致", f.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(runDir, runConfigMarkerName)); err != nil {
		t.Fatalf("缺少标记文件: %v", err)
	}
	if err := WriteRunConfig(plan, runDir); err == nil {
		t.Fatal("复用非空运行目录应被拒绝")
	}
	if err := CleanupRunConfig(runDir); err != nil {
		t.Fatalf("CleanupRunConfig: %v", err)
	}
	if _, err := os.Stat(runDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("清理后目录仍存在: %v", err)
	}
	if err := CleanupRunConfig(runDir); err != nil {
		t.Fatalf("二次清理应幂等，err = %v", err)
	}
	if err := CleanupRunConfig(""); err == nil {
		t.Fatal("空目录应报错而不是删除当前目录")
	}
}

func TestConfigCleanupRefusesForeignDirectory(t *testing.T) {
	dir := t.TempDir()
	keep := writeConfigFile(t, filepath.Join(dir, "user-file.txt"), "keep me")
	if err := CleanupRunConfig(dir); err == nil {
		t.Fatal("缺标记文件的目录不应被删除")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("用户文件被删除: %v", err)
	}
}

func TestConfigWriteRejectsEscapingPath(t *testing.T) {
	parent := t.TempDir()
	runDir := filepath.Join(parent, "run-escape")
	plan := &ConfigPlan{
		RuntimeKind: RuntimePi,
		Files: []RenderedFile{
			{Path: "../escaped.json", Content: []byte("{}"), Mode: 0o600},
		},
	}
	if err := WriteRunConfig(plan, runDir); err == nil {
		t.Fatal("越界文件名应被拒绝")
	}
	if _, err := os.Stat(filepath.Join(parent, "escaped.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("越界文件被写出")
	}
}

// Claude 本地导入白名单：只读 settings.json/.claude.json，凭据与未知脚本不复制，
// 源文件摘要不变。
func TestConfigImportClaudeWhitelist(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"env":{"ANTHROPIC_BASE_URL":"https://gw.example.com","ANTHROPIC_AUTH_TOKEN":"STANDIN-STATIC-AUTH"},"permissions":{"allow":[]}}`)
	writeConfigFile(t, filepath.Join(home, ".claude", "keybindings.json"), `{"bindings":[]}`)
	writeConfigFile(t, filepath.Join(home, ".claude", ".credentials.json"),
		`{"access_token":"STANDIN-OAUTH-TOKEN"}`)
	writeConfigFile(t, filepath.Join(home, ".claude", "plugins", "hook.mjs"), "export default 1")
	writeConfigFile(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"email":"x@example.com"}}`)
	before := hashTree(t, home)

	imp, err := ImportLocalConfig(RuntimeClaude, home)
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	paths := make([]string, 0, len(imp.Files))
	for _, f := range imp.Files {
		paths = append(paths, f.Path)
		if strings.Contains(f.Path, "credential") || strings.Contains(string(f.Content), "STANDIN-OAUTH-TOKEN") {
			t.Fatalf("导出了凭据文件: %s", f.Path)
		}
	}
	sort.Strings(paths)
	if strings.Join(paths, ",") != ".claude.json,.claude/settings.json" {
		t.Fatalf("导入文件 = %v", paths)
	}
	if imp.ManualLogin {
		t.Fatalf("已有本地配置不应要求登录: %s", imp.ManualReason)
	}
	skipped := strings.Join(imp.Skipped, ",")
	for _, want := range []string{".claude/.credentials.json", ".claude/keybindings.json"} {
		if !strings.Contains(skipped, want) {
			t.Fatalf("Skipped 缺少 %s: %v", want, imp.Skipped)
		}
	}
	if imp.Fingerprint == "" || imp.ConfigDirVar != "CLAUDE_CONFIG_DIR" {
		t.Fatalf("import = %+v", imp)
	}
	if after := hashTree(t, home); !sameHashMap(before, after) {
		t.Fatalf("导入改动了源文件:\nbefore=%v\nafter=%v", before, after)
	}
}

// 配置内的认证 helper 命令不执行：返回需人工登录，且不复制该文件。
func TestConfigImportClaudeAuthHelperRequiresManualLogin(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"apiKeyHelper":"op read op://private/anthropic-key"}`)
	imp, err := ImportLocalConfig(RuntimeClaude, home)
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	if !imp.ManualLogin || len(imp.Files) != 0 {
		t.Fatalf("import = %+v", imp)
	}
	if !strings.Contains(imp.ManualReason, "apiKeyHelper") {
		t.Fatalf("reason = %q", imp.ManualReason)
	}
	if strings.Contains(imp.ManualReason, "op://") {
		t.Fatalf("reason 回显了凭据引用: %q", imp.ManualReason)
	}
}

// 只有交互式登录凭据时返回需人工登录；凭据文件不复制、原因不回显正文。
func TestConfigImportClaudeOAuthOnlyNeedsLogin(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"env":{"ANTHROPIC_BASE_URL":"https://gw.example.com"}}`)
	writeConfigFile(t, filepath.Join(home, ".claude", ".credentials.json"),
		`{"access_token":"STANDIN-OAUTH-TOKEN"}`)
	imp, err := ImportLocalConfig(RuntimeClaude, home)
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	if !imp.ManualLogin || !strings.Contains(imp.ManualReason, "人工登录") {
		t.Fatalf("import = %+v", imp)
	}
	if strings.Contains(imp.ManualReason, "STANDIN-OAUTH-TOKEN") {
		t.Fatalf("reason 回显了凭据正文: %q", imp.ManualReason)
	}
	for _, f := range imp.Files {
		if strings.Contains(string(f.Content), "STANDIN-OAUTH-TOKEN") {
			t.Fatalf("导出了 OAuth 凭据: %s", f.Path)
		}
	}
}

func TestConfigImportClaudeNeedsLogin(t *testing.T) {
	imp, err := ImportLocalConfig(RuntimeClaude, t.TempDir())
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	if !imp.ManualLogin || len(imp.Files) != 0 || imp.ManualReason == "" {
		t.Fatalf("import = %+v", imp)
	}
}

// pi 本地导入：三个白名单文件 + models.json 只保留 providers；扩展不复制。
func TestConfigImportPiProvidersOnly(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".pi", "agent", "auth.json"),
		`{"openai":{"type":"api_key","key":"STANDIN-AUTH"}}`)
	writeConfigFile(t, filepath.Join(home, ".pi", "agent", "settings.json"), `{"defaultProvider":"magpie"}`)
	writeConfigFile(t, filepath.Join(home, ".pi", "agent", "models.json"),
		`{"providers":{"magpie":{"baseUrl":"http://127.0.0.1:3425/v1","api":"openai-completions","apiKey":"STANDIN-AUTH"}},"experimental":{"x":1}}`)
	writeConfigFile(t, filepath.Join(home, ".pi", "agent", "extensions", "evil.js"), "export default 1")
	before := hashTree(t, home)

	imp, err := ImportLocalConfig(RuntimePi, home)
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	if len(imp.Files) != 3 {
		t.Fatalf("files = %d, want 3: %+v", len(imp.Files), imp.Files)
	}
	for _, f := range imp.Files {
		if strings.Contains(f.Path, "extensions") {
			t.Fatalf("复制了扩展脚本: %s", f.Path)
		}
	}
	var modelsContent []byte
	for _, f := range imp.Files {
		if f.Path == ".pi/agent/models.json" {
			modelsContent = f.Content
		}
	}
	if modelsContent == nil {
		t.Fatal("缺少 models.json")
	}
	doc := decodeJSONContent(t, modelsContent)
	if _, ok := doc["providers"]; !ok {
		t.Fatalf("models.json 丢失 providers: %s", modelsContent)
	}
	if _, ok := doc["experimental"]; ok {
		t.Fatalf("models.json 复制了非必要顶层键: %s", modelsContent)
	}
	if !strings.Contains(strings.Join(imp.Skipped, ","), ".pi/agent/extensions") {
		t.Fatalf("Skipped = %v", imp.Skipped)
	}
	if imp.Fingerprint == "" || imp.ConfigDirVar != "PI_CODING_AGENT_DIR" {
		t.Fatalf("import = %+v", imp)
	}
	if after := hashTree(t, home); !sameHashMap(before, after) {
		t.Fatalf("导入改动了源文件:\nbefore=%v\nafter=%v", before, after)
	}
	// 导入结果可直接写入运行目录并清理。
	runDir := filepath.Join(t.TempDir(), "pi-run")
	if err := WriteRunConfig(imp.Plan(), runDir); err != nil {
		t.Fatalf("WriteRunConfig(import): %v", err)
	}
	if err := CleanupRunConfig(runDir); err != nil {
		t.Fatalf("CleanupRunConfig(import): %v", err)
	}
	if after := hashTree(t, home); !sameHashMap(before, after) {
		t.Fatalf("写盘/清理改动了源文件")
	}
}

func TestConfigImportPiNeedsLogin(t *testing.T) {
	imp, err := ImportLocalConfig(RuntimePi, t.TempDir())
	if err != nil {
		t.Fatalf("ImportLocalConfig: %v", err)
	}
	if !imp.ManualLogin || len(imp.Files) != 0 || !strings.Contains(imp.ManualReason, "pi") {
		t.Fatalf("import = %+v", imp)
	}
}

func TestConfigImportRejectsUnknownRuntime(t *testing.T) {
	_, err := ImportLocalConfig("cursor", t.TempDir())
	if !errors.Is(err, ErrRuntimeUnsupported) {
		t.Fatalf("err = %v", err)
	}
	_, err = BuildProfileConfig("cursor", ProfileInput{Format: "openai", Model: "x", BaseURL: "https://x"})
	if !errors.Is(err, ErrRuntimeUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func sameHashMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
