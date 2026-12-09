// Package spec 是平台适配器的数据驱动接口描述（设计稿 §4）：
// 一份 JSON 说明「这个平台怎么调」，运行期由 spec.Client 解释执行。
package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/platform/tpl"
)

type Spec struct {
	SpecVersion     int               `json:"spec_version"`
	Key             string            `json:"key"`
	Label           string            `json:"label"`
	Provenance      string            `json:"provenance"`
	ConfigSource    string            `json:"config_source,omitempty"`    // preset | openapi | doc | prompt | sdk | manual（仅标注配置读取来源，运行形态统一）
	IntegrationMode string            `json:"integration_mode,omitempty"` // 兼容旧字段：api (default) | sdk | prompt
	BaseURL         string            `json:"base_url"`
	Auth            Auth              `json:"auth"`
	SDK             *SDKSpec          `json:"sdk,omitempty"`
	Prompt          *PromptSpec       `json:"prompt,omitempty"`
	Attachments     *Attachments      `json:"-"`
	Unsupported     []string          `json:"unsupported"`
	Pagination      Pagination        `json:"pagination"`
	Limits          Limits            `json:"limits"`
	TermsNote       string            `json:"terms_note"`
	Evidence        map[string]string `json:"evidence"`
	CapabilitiesOps map[string]*Op    `json:"-"`
}

// EffectiveConfigSource 返回统一标注的配置来源（preset / openapi / doc / prompt / sdk / manual）。
func (s Spec) EffectiveConfigSource() string {
	switch strings.ToLower(strings.TrimSpace(s.ConfigSource)) {
	case "preset", "openapi", "doc", "prompt", "sdk", "manual":
		return strings.ToLower(strings.TrimSpace(s.ConfigSource))
	}
	switch strings.ToLower(strings.TrimSpace(s.IntegrationMode)) {
	case "prompt":
		return "prompt"
	case "sdk":
		return "sdk"
	}
	if strings.EqualFold(strings.TrimSpace(s.Provenance), "official") || strings.EqualFold(strings.TrimSpace(s.Provenance), "open_source") {
		return "preset"
	}
	return "manual"
}

// MarshalJSON 把 CapabilitiesOps 与 Attachments 合并回标准 capabilities 对象，
// 保证 json.Marshal(spec) 输出完整的、可重新 Parse 的规范 JSON。
func (s Spec) MarshalJSON() ([]byte, error) {
	type specAlias Spec
	caps := make(map[string]any, len(s.CapabilitiesOps)+1)
	for k, op := range s.CapabilitiesOps {
		caps[k] = op
	}
	if s.Attachments != nil {
		caps["attachments"] = s.Attachments
	}
	return json.Marshal(struct {
		specAlias
		Capabilities map[string]any `json:"capabilities"`
	}{
		specAlias:    specAlias(s),
		Capabilities: caps,
	})
}

// SDKSpec 描述通过平台官方 SDK / CLI 包接入的声明式配置（不存真实凭据值）。
type SDKSpec struct {
	Runtime     string            `json:"runtime"`                // python | node | shell | go
	Package     string            `json:"package,omitempty"`      // 如 tsecbench-sdk
	InstallHint string            `json:"install_hint,omitempty"` // 如 pip install tsecbench
	Entrypoint  string            `json:"entrypoint,omitempty"`   // 如 python -m tsecbench
	EnvMap      map[string]string `json:"env_map,omitempty"`      // 仅允许 credential:<name> / {{base_url}} 等占位引用
	Commands    map[string]string `json:"commands,omitempty"`     // list_challenges / challenge_detail / submit_flag
}

// PromptSpec 描述通过提示词 + 容器内文档/环境变量接入的声明式配置（参考 TSecBench）。
type PromptSpec struct {
	SystemTemplate    string            `json:"system_template"`
	WorkflowSteps     []string          `json:"workflow_steps,omitempty"`
	DocPath           string            `json:"doc_path,omitempty"`           // 如 /opt/bench/TSecBench-Challenges-API.md
	EnvVars           []CredentialField `json:"env_vars,omitempty"`           // 仅字段声明，绝不存明文值
	SubmitInstruction string            `json:"submit_instruction,omitempty"` // 提议候选 flag 时的提示约束
}

type Auth struct {
	Mode             string            `json:"mode"`
	CredentialFields []CredentialField `json:"credential_fields"`
	Header           string            `json:"header"`
	Prefix           string            `json:"prefix"`
	Sign             *SignSpec         `json:"sign"`
}

type CredentialField struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	Secret       bool   `json:"secret"`
	RequiredWhen string `json:"required_when"`
}

type SignSpec struct {
	Algo   string            `json:"algo"`
	Expr   string            `json:"expr"`
	Params map[string]string `json:"params"`
}

type Op struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	Query    map[string]string `json:"query"`
	Body     string            `json:"body"`
	Envelope *Envelope         `json:"envelope"`
	Extract  map[string]string `json:"extract"`
	ItemMap  map[string]string `json:"item_map"` // 列表数组元素 → 中立字段（key=中立字段，value=平台键名）
	ErrorMap map[string]string `json:"error_map"`
}

type Envelope struct {
	OKPath   string `json:"ok_path"`
	DataPath string `json:"data_path"`
}

type Attachments struct {
	Mode string `json:"mode"` // signed_url | direct_url
	Auth string `json:"auth"` // inherit | none
	Op   *Op    `json:"op"`
}

type Pagination struct {
	Mode        string `json:"mode"` // none | page | offset | cursor
	PageSizeKey string `json:"page_size_key"`
	CursorPath  string `json:"cursor_path"`
	MaxPages    int    `json:"max_pages"`
}

type Limits struct {
	MinIntervalMs int `json:"min_interval_ms"`
	MaxPageSize   int `json:"max_page_size"`
}

// Capabilities 是 v1 能力面；unsupported 里还允许出现 v1 之外的两个显式声明。
var Capabilities = []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}

var knownUnsupported = map[string]bool{
	"container_lifecycle": true, "scoreboard": true,
}

// AllowedVars 是模板变量白名单。注意 {{...}} 的字符集是 [a-z_]，所以
// 凭据字段只能以 credential:<name> 的形式出现在请求构造期，不可能写进模板——
// 「secret 不得进模板」这条由字符集结构性保证，Validate 只需查本表。
var AllowedVars = map[string]bool{
	"base_url": true, "collection_id": true, "challenge_id": true, "challenge_id_json": true,
	"file_id": true, "flag": true, "flag_json": true, "page": true, "limit": true,
	"search": true, "category": true, "difficulty": true, "timestamp": true, "nonce": true,
	"sign": true,
}

var (
	keyRe           = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	varNameRe       = regexp.MustCompile(`^[a-z_]{1,32}$`)
	credFieldNameRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
)

// Parse 解析 spec。capabilities 里 attachments 的形状是 {mode,auth,op}，
// 其余四项是 Op；值为 null 时不进 CapabilitiesOps（即不支持）。
func Parse(raw []byte) (*Spec, error) {
	var head Spec
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("spec 不是合法 JSON: %w", err)
	}
	var caps map[string]json.RawMessage
	if err := json.Unmarshal(raw, &struct {
		Capabilities *map[string]json.RawMessage `json:"capabilities"`
	}{Capabilities: &caps}); err != nil {
		return nil, fmt.Errorf("capabilities 解析失败: %w", err)
	}
	head.CapabilitiesOps = map[string]*Op{}
	for name, body := range caps {
		trimmed := strings.TrimSpace(string(body))
		if trimmed == "" || trimmed == "null" {
			continue
		}
		if name == "attachments" {
			var a Attachments
			if err := json.Unmarshal(body, &a); err != nil {
				return nil, fmt.Errorf("capabilities.attachments 解析失败: %w", err)
			}
			head.Attachments = &a
			continue
		}
		var op Op
		if err := json.Unmarshal(body, &op); err != nil {
			return nil, fmt.Errorf("capabilities.%s 解析失败: %w", name, err)
		}
		if op.Method == "" {
			op.Method = "GET"
		}
		op.Method = strings.ToUpper(op.Method)
		head.CapabilitiesOps[name] = &op
	}
	if head.IntegrationMode == "" {
		head.IntegrationMode = "api"
	}
	if head.Limits.MinIntervalMs == 0 {
		head.Limits.MinIntervalMs = 500
	}
	if head.Limits.MaxPageSize == 0 {
		head.Limits.MaxPageSize = 100
	}
	return &head, nil
}

// Supported 判能力：Op 非空，attachments 另按 mode 判。
func (s *Spec) Supported(capability string) bool {
	if capability == "attachments" {
		return s.Attachments != nil && strings.TrimSpace(s.Attachments.Mode) != ""
	}
	return s.CapabilitiesOps[capability] != nil
}

// CapabilitiesList 返回已支持的能力名（顺序固定，便于前端稳定渲染）。
func (s *Spec) CapabilitiesList() []string {
	out := []string{}
	for _, c := range Capabilities {
		if s.Supported(c) {
			out = append(out, c)
		}
	}
	return out
}

// MustMarshal 供测试与调试使用；spec 一定能序列化，错误忽略。
func (s *Spec) MustMarshal() []byte {
	b, _ := json.Marshal(s)
	return b
}

// Validate 返回全部问题（不止第一条）：UI 要一次列全让用户改。
func (s *Spec) Validate() []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if s.SpecVersion != 1 {
		add("spec_version: 必须是 1（当前 %d）", s.SpecVersion)
	}
	if s.Key == "" {
		add("key: 必填")
	} else if !keyRe.MatchString(s.Key) {
		add("key: %q 不合法，要求 ^[a-z0-9][a-z0-9-]{1,40}$", s.Key)
	}
	if strings.TrimSpace(s.Label) == "" {
		add("label: 必填")
	}
	switch s.Provenance {
	case "official", "opensource", "reverse-engineered", "custom":
	default:
		add("provenance: 未知值 %q", s.Provenance)
	}
	switch s.IntegrationMode {
	case "", "api":
	case "sdk":
		if s.SDK == nil {
			add("sdk: integration_mode=sdk 时必须提供 sdk 配置块")
		} else {
			switch s.SDK.Runtime {
			case "python", "node", "shell", "go":
			default:
				add("sdk.runtime: 不支持的运行环境 %q（须为 python/node/shell/go）", s.SDK.Runtime)
			}
			for envKey, envVal := range s.SDK.EnvMap {
				if looksLikeSecretLiteral(envVal) {
					add("sdk.env_map.%s: 禁止写入明文凭据，请使用 credential:<字段名> 占位引用", envKey)
				}
			}
		}
	case "prompt":
		if s.Prompt == nil || strings.TrimSpace(s.Prompt.SystemTemplate) == "" {
			add("prompt.system_template: integration_mode=prompt 时必填")
		}
		if s.Prompt != nil {
			for _, ev := range s.Prompt.EnvVars {
				if strings.TrimSpace(ev.Name) == "" {
					add("prompt.env_vars: 环境变量名不能为空")
				}
			}
		}
	default:
		add("integration_mode: 未知值 %q（须为 api/sdk/prompt）", s.IntegrationMode)
	}
	// base_url 允许暂空（预设留空、用户填实例地址）。这里只查 URL 形态；
	// 私网/回环是否放行是运行期策略，由 specClientForAdapter 按
	// CTF_PLATFORM_ALLOW_LOCAL_BASE 决定（自托管实例常在内网）。
	if strings.TrimSpace(s.BaseURL) != "" {
		if err := validateBaseURLShape(s.BaseURL); err != nil {
			add("base_url: %v", err)
		}
	}

	fieldByName := map[string]CredentialField{}
	for _, f := range s.Auth.CredentialFields {
		if !credFieldNameRe.MatchString(f.Name) {
			add("auth.credential_fields: 字段名 %q 不合法，要求 ^[a-zA-Z_][a-zA-Z0-9_]{0,63}$", f.Name)
		}
		if _, dup := fieldByName[f.Name]; dup {
			add("auth.credential_fields: 字段 %q 重复", f.Name)
		}
		fieldByName[f.Name] = f
	}
	switch s.Auth.Mode {
	case "none", "":
	case "bearer":
		if len(fieldByName) == 0 {
			add("auth.mode: bearer 需要至少一个 secret 凭据字段")
		}
	case "token-prefix":
		if strings.TrimSpace(s.Auth.Header) == "" {
			add("auth.header: token-prefix 必填")
		}
		if strings.TrimSpace(s.Auth.Prefix) == "" {
			add("auth.prefix: token-prefix 必填")
		}
	case "custom-header":
		if strings.TrimSpace(s.Auth.Header) == "" {
			add("auth.header: custom-header 必填")
		}
	case "cookie-csrf":
		if _, ok := fieldByName["cookie"]; !ok {
			add("auth.credential_fields: cookie-csrf 需要 cookie 字段")
		}
		if _, ok := fieldByName["csrf_token"]; !ok {
			add("auth.credential_fields: cookie-csrf 需要 csrf_token 字段")
		}
	case "signed-query":
		if s.Auth.Sign == nil || s.Auth.Sign.Algo != "sha256" {
			add("auth.sign: signed-query 需要 sign.algo=sha256")
		} else {
			if strings.TrimSpace(s.Auth.Sign.Expr) == "" {
				add("auth.sign.expr: signed-query 必填")
			}
			if _, ok := fieldByName["key"]; !ok {
				add("auth.credential_fields: signed-query 需要 key 字段（secret=false）")
			}
			if _, ok := fieldByName["secret"]; !ok {
				add("auth.credential_fields: signed-query 需要 secret 字段（secret=true）")
			}
		}
	default:
		add("auth.mode: 未知值 %q", s.Auth.Mode)
	}

	validateOpAt := func(prefix string, op *Op) {
		if op == nil {
			return
		}
		switch op.Method {
		case "GET", "POST", "PUT", "DELETE":
		default:
			add("%s.method: 不支持 %q", prefix, op.Method)
		}
		if !strings.HasPrefix(op.URL, "{{base_url}}") {
			add("%s.url: 必须以 {{base_url}} 开头", prefix)
		}
		checkVars := func(where, s string) {
			if err := tpl.CheckVars(s, func(v string) error {
				if !AllowedVars[v] {
					return fmt.Errorf("%s: 模板变量不支持: %s", where, v)
				}
				return nil
			}); err != nil {
				add("%s", err.Error())
			}
		}
		checkVars(prefix+".url", op.URL)
		checkVars(prefix+".body", op.Body)
		for k, v := range op.Headers {
			checkVars(prefix+".headers."+k, v)
		}
		for k, v := range op.Query {
			checkVars(prefix+".query."+k, v)
		}
		for target, expr := range op.Extract {
			if !strings.HasPrefix(strings.TrimSpace(expr), "$") {
				add("%s.extract.%s: 必须以 $ 开头的 JSONPath 或比较式", prefix, target)
			}
		}
		for target, src := range op.ItemMap {
			if !isNeutralField(target) {
				add("%s.item_map: 未知目标字段 %q", prefix, target)
			}
			if strings.TrimSpace(src) == "" {
				add("%s.item_map.%s: 平台键名为空", prefix, target)
			}
		}
		for code := range op.ErrorMap {
			if len(code) != 3 {
				add("%s.error_map: key %q 必须是三位 HTTP 状态码", prefix, code)
			}
		}
	}
	for name, op := range s.CapabilitiesOps {
		if !varNameRe.MatchString(name) && name != "" {
			add("capabilities.%s: 能力名不合法", name)
		}
		validateOpAt("capabilities."+name, op)
	}
	// 附件换链 Op 与能力 Op 同等校验（否则可通过它把带认证的请求发到任意地址）。
	if s.Attachments != nil {
		validateOpAt("capabilities.attachments.op", s.Attachments.Op)
	}

	for _, u := range s.Unsupported {
		if !isKnownCapability(u) {
			add("unsupported: 未知能力 %q", u)
		}
	}

	switch s.Pagination.Mode {
	case "", "none", "page":
	case "offset":
		// v1 用 page 参数表达 offset 语义，行为等价但不单独发 offset 参数。
	case "cursor":
		add("pagination.mode: cursor 模式尚未实现，请改用 page/none")
	default:
		add("pagination.mode: 未知值 %q", s.Pagination.Mode)
	}
	if s.Pagination.Mode != "" && s.Pagination.Mode != "none" && s.CapabilitiesOps["list_challenges"] == nil {
		add("pagination: 非 none 模式需要 list_challenges")
	}
	if s.Limits.MinIntervalMs < 0 {
		add("limits.min_interval_ms: 不能为负")
	}
	if s.Limits.MaxPageSize < 1 || s.Limits.MaxPageSize > 200 {
		add("limits.max_page_size: 必须在 1..200")
	}

	// 证据闸门：没有文档原文摘录的能力不允许上线（attachments 与其他能力同等对待）。
	for cap := range s.CapabilitiesOps {
		if utf8.RuneCountInString(strings.TrimSpace(s.Evidence[cap])) < 20 {
			add("evidence.%s: 缺文档原文摘录（≥20 字符），该能力将被降级为 unsupported", cap)
		}
	}
	if s.Attachments != nil && strings.TrimSpace(s.Attachments.Mode) != "" {
		if utf8.RuneCountInString(strings.TrimSpace(s.Evidence["attachments"])) < 20 {
			add("evidence.attachments: 缺文档原文摘录（≥20 字符），该能力将被降级为 unsupported")
		}
	}

	return errs
}

// ValidKey 供 server 侧在落库前校验适配器 key 形态。
func ValidKey(key string) bool { return keyRe.MatchString(strings.TrimSpace(key)) }

func isKnownCapability(name string) bool {
	for _, c := range Capabilities {
		if c == name {
			return true
		}
	}
	return knownUnsupported[name]
}

func isNeutralField(name string) bool {
	switch name {
	case "id", "name", "description", "category", "difficulty", "points", "solved",
		"is_solved", "submission_type", "flag_completion_mode", "attachments", "sub_flags":
		return true
	}
	return false
}

// validateBaseURLShape 只校验形态（scheme + host），不涉及私网策略。
func validateBaseURLShape(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("不是合法 URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme 只允许 http/https，got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("缺少主机名")
	}
	return nil
}

// ValidateBaseURL 是出站平台地址的统一校验：scheme 必须 http/https，
// 私网/回环地址仅在 allowLocal 时放行。
func ValidateBaseURL(raw string, allowLocal bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("不是合法 URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme 只允许 http/https，got %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("缺少主机名")
	}
	if allowLocal {
		return nil
	}
	if host == "localhost" {
		return errors.New("指向本机地址，需显式允许本地端点")
	}
	if ip := net.ParseIP(host); ip != nil && isPrivateIP(ip) {
		return errors.New("指向私网/回环地址，需显式允许本地端点")
	}
	return nil
}

var privateCIDRs = func() []*net.IPNet {
	cidrs := []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128"}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}()

func isPrivateIP(ip net.IP) bool {
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	for _, n := range privateCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
