package connector

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LLM profile → 客户端临时配置的公共合同（计划 2026-11-20 U4 / KTD4 / KTD7）。
//
// 纪律：
//   - 密钥只出现在内存文件内容与本次运行的一次性启动载荷里；预览、指纹、错误、
//     日志与审计摘要一律不含密钥正文。
//   - 能力矩阵按客户端协议裁决，不做逐字段硬拷贝：不兼容时给出字段级原因。
//   - 平台 profile 里的调度/重试/限速字段只作用于平台侧模型调用，不写进客户端配置。
//   - 宿主配置只读；运行副本写在独立目录，退出后由 CleanupRunConfig 幂等清理。

const (
	RuntimeClaude = "claude"
	RuntimePi     = "pi"
)

// 配置来源（与 db 层 agent_connections.config_source 同值）。
const (
	ConfigSourceClient  = "client"
	ConfigSourceProfile = "profile"
)

// 客户端实际使用的 API 协议标识（写入 pi models.json 的 api 字段）。
const (
	APIKindAnthropicMessages = "anthropic-messages"
	APIKindOpenAIChat        = "openai-completions"
)

// runConfigMarkerName 标记目录由连接器生成；CleanupRunConfig 只删带标记的目录。
const runConfigMarkerName = ".ctftutor-run.json"

var ErrRuntimeUnsupported = errors.New("运行时不在首版配置能力矩阵内")

// ProfileInput 是平台 profile 在本机侧的最小投影。只有这里列出的字段会被读取；
// DeclaredAnthropicGateway 表示用户明确声明该端点接受 Anthropic messages 协议
// （可能由网关转换成其他上游）。
type ProfileInput struct {
	ID        int64
	Name      string
	Format    string
	BaseURL   string
	Model     string
	APIKey    string `json:"-"` // 只进本机内存与运行副本，永不出现在任何 DTO
	Proxy     string
	IsDefault bool

	ReasoningEffort  string
	ThinkingType     string
	MaxTokens        int
	MaxTokensField   string
	SessionHeaderKey string
	ContextWindowK   int
	NonStreaming     bool
	RatePerSecond    float64
	RatePerMinute    float64
	Priority         int
	PoolExclude      bool

	DeclaredAnthropicGateway bool
}

// FieldIssue 是字段级不支持提示：只写字段名与原因，不含字段值。
type FieldIssue struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// RenderedFile 是内存中的配置文件。Path 相对运行配置目录，不得为绝对路径或越界。
type RenderedFile struct {
	Path    string
	Content []byte
	Mode    os.FileMode
}

// ConfigPlan 是本机生成的运行配置：文件集合 + 环境变量名 + 非秘密预览信息。
type ConfigPlan struct {
	RuntimeKind  string
	ConfigSource string
	APIKind      string
	ProviderID   string
	// ConfigDirVar 是客户端读取该目录的环境变量名（CLAUDE_CONFIG_DIR /
	// PI_CODING_AGENT_DIR）；调用方在启动前把它指向实际运行目录。
	ConfigDirVar string
	Files        []RenderedFile
	Warnings     []string
	Unsupported  []FieldIssue
	// Fingerprint 是对结构（含已脱敏文件内容）的 sha256，不含密钥值。
	Fingerprint string
}

// IncompatibleProfileError 表示 profile 与客户端协议能力不兼容；Issues 是字段级原因。
type IncompatibleProfileError struct {
	Issues []FieldIssue
}

func (e *IncompatibleProfileError) Error() string {
	parts := make([]string, 0, len(e.Issues))
	for _, iss := range e.Issues {
		parts = append(parts, iss.Field+": "+iss.Reason)
	}
	return "profile 与运行时不兼容：" + strings.Join(parts, "；")
}

// IsProfileIncompatible 判断错误是否属于能力矩阵拒绝（可展示原因，不是内部故障）。
func IsProfileIncompatible(err error) bool {
	var inc *IncompatibleProfileError
	return errors.As(err, &inc)
}

// BuildProfileConfig 按客户端协议能力生成运行配置。cli 之外的运行时直接拒绝。
func BuildProfileConfig(runtimeKind string, p ProfileInput) (*ConfigPlan, error) {
	switch strings.ToLower(strings.TrimSpace(runtimeKind)) {
	case RuntimeClaude:
		return buildClaudeProfileConfig(p)
	case RuntimePi:
		return buildPiProfileConfig(p)
	default:
		return nil, fmt.Errorf("%w: %q", ErrRuntimeUnsupported, runtimeKind)
	}
}

// SnapshotFingerprint 对结构做 sha256：运行时、API 类型、provider、目录变量与每个
// 文件（密钥值替换为固定占位）的内容摘要。换密钥不改变指纹，改地址/模型才改变。
func SnapshotFingerprint(plan *ConfigPlan, secret string) string {
	if plan == nil {
		return ""
	}
	files := append([]RenderedFile(nil), plan.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	parts := []string{
		"ctftutor.config.v1",
		plan.RuntimeKind,
		plan.ConfigSource,
		plan.APIKind,
		plan.ProviderID,
		plan.ConfigDirVar,
	}
	for _, f := range files {
		sum := sha256.Sum256(redactSecret(f.Content, secret))
		parts = append(parts, f.Path, f.Mode.String(), hex.EncodeToString(sum[:]))
	}
	return digestOf(parts...)
}

func redactSecret(content []byte, secret string) []byte {
	if secret == "" || len(secret) < 4 {
		return content
	}
	return bytes.ReplaceAll(content, []byte(secret), []byte("<api-key>"))
}

// FieldNames 是非秘密预览字段：环境变量名 + 相对文件名。
func (p *ConfigPlan) FieldNames() []string {
	out := make([]string, 0, len(p.Files)+1)
	if p.ConfigDirVar != "" {
		out = append(out, p.ConfigDirVar)
	}
	for _, f := range p.Files {
		out = append(out, f.Path)
	}
	return out
}

// Preview 生成协议层的非秘密预览；字段级不支持提示折进 Warnings 供界面直显。
func (p *ConfigPlan) Preview(secretHint string) ConfigPreview {
	warnings := append([]string(nil), p.Warnings...)
	for _, iss := range p.Unsupported {
		warnings = append(warnings, "字段 "+iss.Field+" 未迁移："+iss.Reason)
	}
	return ConfigPreview{
		ProtocolVersion: ProtocolVersion,
		RuntimeKind:     p.RuntimeKind,
		ConfigSource:    p.ConfigSource,
		Fields:          p.FieldNames(),
		SecretHint:      secretHint,
		Fingerprint:     p.Fingerprint,
		Warnings:        warnings,
	}
}

// runConfigMarker 记录目录用途，供清理时区分连接器副本与用户目录。
type runConfigMarker struct {
	Purpose     string    `json:"purpose"`
	RuntimeKind string    `json:"runtime_kind"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
}

// WriteRunConfig 把计划写入独立运行目录：目录 0700、文件 0600，并写标记文件。
// 目录已存在且非空时拒绝，避免复用上一次的密钥副本。
func WriteRunConfig(plan *ConfigPlan, runDir string) error {
	if plan == nil {
		return errors.New("配置计划为空")
	}
	if len(plan.Files) == 0 {
		return errors.New("配置计划没有文件")
	}
	dir, err := absCleanPath(runDir)
	if err != nil {
		return fmt.Errorf("运行配置目录无效: %w", err)
	}
	if info, statErr := os.Stat(dir); statErr == nil {
		if !info.IsDir() {
			return fmt.Errorf("运行配置路径不是目录: %s", dir)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return readErr
		}
		if len(entries) > 0 {
			return fmt.Errorf("运行配置目录已存在且非空: %s", dir)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fail := func(err error) error {
		// 只可能是本次新建或空目录：写失败时不留半截密钥副本。
		_ = os.RemoveAll(dir)
		return err
	}
	root := dir + string(filepath.Separator)
	for _, f := range plan.Files {
		rel := filepath.Clean(f.Path)
		if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fail(fmt.Errorf("配置文件名越界: %q", f.Path))
		}
		target := filepath.Join(dir, rel)
		if !strings.HasPrefix(target, root) {
			return fail(fmt.Errorf("配置文件名越界: %q", f.Path))
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fail(err)
		}
		mode := f.Mode
		if mode == 0 {
			mode = 0o600
		}
		if err := os.WriteFile(target, f.Content, mode); err != nil {
			return fail(err)
		}
	}
	marker, err := json.MarshalIndent(runConfigMarker{
		Purpose:     "ctftutor-run-config",
		RuntimeKind: plan.RuntimeKind,
		Fingerprint: plan.Fingerprint,
		CreatedAt:   time.Now().UTC(),
	}, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(dir, runConfigMarkerName), marker, 0o600); err != nil {
		return fail(err)
	}
	return nil
}

// CleanupRunConfig 幂等删除连接器生成的运行配置副本：目录不存在返回 nil；
// 缺少标记文件的目录拒绝删除，避免误删用户配置。二次调用同样返回 nil。
func CleanupRunConfig(runDir string) error {
	if strings.TrimSpace(runDir) == "" {
		return errors.New("运行配置目录为空")
	}
	dir, err := absCleanPath(runDir)
	if err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("运行配置路径不是目录: %s", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, runConfigMarkerName)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("拒绝删除非连接器生成的目录（缺少标记文件）: %s", dir)
		}
		return err
	}
	return os.RemoveAll(dir)
}

// LocalConfigImport 是「沿用客户端配置」的只读导入结果：只含白名单文件副本，
// 凭据正文永不上报平台；未知扩展/脚本只记录相对路径，不复制内容、不执行。
type LocalConfigImport struct {
	RuntimeKind  string
	ConfigSource string
	ConfigDirVar string
	Files        []RenderedFile
	// ManualLogin 表示无法静态导出可运行配置：需要用户在客户端完成登录或确认密钥。
	ManualLogin  bool
	ManualReason string
	Skipped      []string
	Warnings     []string
	Fingerprint  string
}

// FieldNames 是非秘密预览字段（导入结果同样只暴露文件名）。
func (l *LocalConfigImport) FieldNames() []string {
	out := make([]string, 0, len(l.Files)+1)
	if l.ConfigDirVar != "" {
		out = append(out, l.ConfigDirVar)
	}
	for _, f := range l.Files {
		out = append(out, f.Path)
	}
	return out
}

// Plan 把导入结果转成可写盘的运行配置计划（复用 WriteRunConfig/CleanupRunConfig）。
func (l *LocalConfigImport) Plan() *ConfigPlan {
	return &ConfigPlan{
		RuntimeKind:  l.RuntimeKind,
		ConfigSource: l.ConfigSource,
		ConfigDirVar: l.ConfigDirVar,
		Files:        append([]RenderedFile(nil), l.Files...),
		Warnings:     append([]string(nil), l.Warnings...),
		Fingerprint:  l.Fingerprint,
	}
}

// ImportLocalConfig 按运行时白名单只读导入：Claude 只读 settings.json/.claude.json；
// pi 只读 agent/auth.json、agent/settings.json 与 agent/models.json 的 provider 定义。
// homeDir 是用户主目录；返回的相对路径保持原位置，由运行器复制到受控副本。
func ImportLocalConfig(runtimeKind, homeDir string) (*LocalConfigImport, error) {
	home, err := absCleanPath(homeDir)
	if err != nil {
		return nil, fmt.Errorf("用户主目录无效: %w", err)
	}
	info, err := os.Stat(home)
	if err != nil {
		return nil, fmt.Errorf("用户主目录不可读: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("用户主目录不是目录")
	}
	switch strings.ToLower(strings.TrimSpace(runtimeKind)) {
	case RuntimeClaude:
		return importClaudeLocalConfig(home)
	case RuntimePi:
		return importPiLocalConfig(home)
	default:
		return nil, fmt.Errorf("%w: %q", ErrRuntimeUnsupported, runtimeKind)
	}
}

// readLocalFile 只读拷贝一个白名单文件；不存在时返回 ok=false（不是错误）。
func readLocalFile(home, rel string) (RenderedFile, bool, error) {
	path := filepath.Join(home, filepath.FromSlash(rel))
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return RenderedFile{}, false, nil
	}
	if err != nil {
		return RenderedFile{}, false, err
	}
	return RenderedFile{Path: rel, Content: data, Mode: 0o600}, true, nil
}

// listUncopied 列出目录下未复制的条目名（只读 metadata，不读内容），用于提示
// 「未知扩展/脚本不复制」。allowed 是白名单文件名。
func listUncopied(dir, relPrefix string, allowed map[string]struct{}) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if _, ok := allowed[e.Name()]; ok {
			continue
		}
		out = append(out, filepath.ToSlash(filepath.Join(relPrefix, e.Name())))
		if len(out) >= 20 {
			break
		}
	}
	sort.Strings(out)
	return out
}

// localImportFingerprint 对白名单副本做结构摘要；只暴露摘要，不含文件正文。
func localImportFingerprint(files []RenderedFile) string {
	sorted := append([]RenderedFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	parts := []string{"ctftutor.localimport.v1"}
	for _, f := range sorted {
		sum := sha256.Sum256(f.Content)
		parts = append(parts, f.Path, hex.EncodeToString(sum[:]))
	}
	return digestOf(parts...)
}

// hashFileHex 流式计算文件 sha256，用于安装身份与源文件摘要对比。
func hashFileHex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// profileProviderID 是写入 pi models.json 的稳定 provider id；不取 base URL 或密钥。
func profileProviderID(p ProfileInput) string {
	if p.ID > 0 {
		return fmt.Sprintf("ctftutor-profile-%d", p.ID)
	}
	return "ctftutor-profile"
}

// parseBaseURL 校验 profile 地址；空地址表示沿用客户端默认端点。
func parseBaseURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("base_url 无法解析")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("base_url 需要 http/https")
	}
	if u.Host == "" {
		return nil, errors.New("base_url 缺少 host")
	}
	if u.User != nil {
		return nil, errors.New("base_url 不能内嵌凭据")
	}
	return u, nil
}

// loopbackWarning 只提示，不改写：Windows 与平台容器的 127.0.0.1 不是同一台主机。
func loopbackWarning(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return "base_url 指向本机回环地址；请确认 Windows 端能访问该地址（不会自动改写为 host.docker.internal）"
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "base_url 指向本机回环地址；请确认 Windows 端能访问该地址（不会自动改写为 host.docker.internal）"
	}
	return ""
}

// platformFieldIssues 逐项说明平台专属字段为何不写入客户端配置。
func platformFieldIssues(p ProfileInput) []FieldIssue {
	issues := make([]FieldIssue, 0, 8)
	add := func(set bool, field, reason string) {
		if set {
			issues = append(issues, FieldIssue{Field: field, Reason: reason})
		}
	}
	add(strings.TrimSpace(p.ReasoningEffort) != "", "reasoning_effort", "客户端不接受由平台指定的推理强度，未迁移")
	add(strings.TrimSpace(p.ThinkingType) != "", "thinking_type", "思考开关未在客户端模板中验证，未迁移")
	add(p.MaxTokens != 0, "max_tokens", "输出上限由客户端管理，未迁移")
	add(strings.TrimSpace(p.MaxTokensField) != "", "max_tokens_field", "输出上限字段名只对平台 OpenAI 调用有效，未迁移")
	add(strings.TrimSpace(p.SessionHeaderKey) != "", "session_header_key", "客户端不发送自定义会话请求头，未迁移")
	add(p.ContextWindowK != 0, "context_window_k", "上下文窗口取客户端内置值，未迁移")
	add(p.NonStreaming, "streaming", "客户端固定流式输出，非流式设置未迁移")
	add(p.RatePerSecond != 0, "rate_per_second", "限速只作用于平台侧模型调用，未迁移")
	add(p.RatePerMinute != 0, "rate_per_minute", "限速只作用于平台侧模型调用，未迁移")
	add(p.Priority != 0 || p.PoolExclude || p.IsDefault, "scheduling", "默认/优先级/池排除是平台调度字段，与客户端配置无关，未迁移")
	add(strings.TrimSpace(p.Proxy) != "", "proxy", "代理地址在 Windows 上的语义需单独确认，首版不写入客户端配置")
	return issues
}

func appendUnique(warnings []string, msg string) []string {
	msg = strings.TrimSpace(msg)
	if msg == "" || hasWarning(warnings, msg) {
		return warnings
	}
	return append(warnings, msg)
}

func hasWarning(warnings []string, msg string) bool {
	for _, w := range warnings {
		if w == msg {
			return true
		}
	}
	return false
}
