package spec

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SanitizeDraft 净化 LLM 草稿：丢凭据值、按证据闸门降级能力，返回可解释的处置清单。
// 这是防幻觉的核心闸门，不可配置、不可跳过。
func SanitizeDraft(raw []byte) (*Spec, []string, error) {
	notes := []string{}
	var whole map[string]any
	if err := json.Unmarshal(raw, &whole); err != nil {
		return nil, notes, fmt.Errorf("草稿不是合法 JSON: %w", err)
	}
	if auth, ok := whole["auth"].(map[string]any); ok {
		if fields, ok := auth["credential_fields"].([]any); ok {
			for _, f := range fields {
				m, ok := f.(map[string]any)
				if !ok {
					continue
				}
				// LLM 可能把示例 token 写进 value/token/secret 之类的键，一律丢弃。
				for k := range m {
					switch k {
					case "name", "label", "secret", "required_when":
					default:
						delete(m, k)
						notes = append(notes, "凭据字段丢弃了非法键 "+k)
					}
				}
			}
		}
	}
	if promptObj, ok := whole["prompt"].(map[string]any); ok {
		if envVars, ok := promptObj["env_vars"].([]any); ok {
			for _, f := range envVars {
				m, ok := f.(map[string]any)
				if !ok {
					continue
				}
				for k := range m {
					switch k {
					case "name", "label", "secret", "required_when":
					default:
						delete(m, k)
						notes = append(notes, "prompt.env_vars 丢弃了非法键 "+k)
					}
				}
			}
		}
	}
	if sdkObj, ok := whole["sdk"].(map[string]any); ok {
		if envMap, ok := sdkObj["env_map"].(map[string]any); ok {
			for k, rawVal := range envMap {
				if strVal, ok := rawVal.(string); ok && looksLikeSecretLiteral(strVal) {
					envMap[k] = "credential:" + strings.ToLower(k)
					notes = append(notes, "sdk.env_map."+k+" 疑似明文凭据，已替换为占位引用")
				}
			}
		}
	}
	clean, err := json.Marshal(whole)
	if err != nil {
		return nil, notes, err
	}
	s, err := Parse(clean)
	if err != nil {
		return nil, notes, err
	}
	if s.IntegrationMode == "prompt" || s.IntegrationMode == "sdk" {
		// prompt / sdk 模式不依赖声明式 HTTP capabilities，清空多余能力与 unsupported 避免校验冲突。
		s.CapabilitiesOps = map[string]*Op{}
		s.Attachments = nil
		s.Unsupported = []string{}
		s.Pagination.Mode = "none"
	} else {
		for cap, op := range s.CapabilitiesOps {
			if !isKnownCapability(cap) {
				delete(s.CapabilitiesOps, cap)
				notes = append(notes, "capabilities."+cap+" 不是标准能力名，已移除（请在提示词或自定义工作流中使用）")
				continue
			}
			if utf8.RuneCountInString(strings.TrimSpace(s.Evidence[cap])) < 20 {
				delete(s.CapabilitiesOps, cap)
				s.Unsupported = append(s.Unsupported, cap)
				notes = append(notes, cap+" 无证据，已降级为 unsupported")
				continue
			}
			sanitizeOp("capabilities."+cap, op, &notes)
		}
		if s.Attachments != nil && utf8.RuneCountInString(strings.TrimSpace(s.Evidence["attachments"])) < 20 {
			s.Attachments = nil
			s.Unsupported = append(s.Unsupported, "attachments")
			notes = append(notes, "attachments 无证据，已降级为 unsupported")
		} else if s.Attachments != nil && s.Attachments.Op != nil {
			sanitizeOp("capabilities.attachments.op", s.Attachments.Op, &notes)
		}
	}
	if s.SpecVersion == 0 {
		s.SpecVersion = 1
	}
	switch s.Provenance {
	case "official", "opensource", "reverse-engineered", "custom":
	default:
		s.Provenance = "custom"
	}
	// 过滤并去重 unsupported：只保留已知能力名，防止出现未知能力校验报错。
	seenUnsup := map[string]bool{}
	cleanUnsup := make([]string, 0, len(s.Unsupported))
	for _, u := range s.Unsupported {
		if !isKnownCapability(u) {
			notes = append(notes, "unsupported 丢弃了非标准能力名 "+u)
			continue
		}
		if !seenUnsup[u] {
			seenUnsup[u] = true
			cleanUnsup = append(cleanUnsup, u)
		}
	}
	s.Unsupported = cleanUnsup
	if s.Pagination.Mode != "" && s.Pagination.Mode != "none" && s.CapabilitiesOps["list_challenges"] == nil {
		s.Pagination.Mode = "none"
	}
	if s.Limits.MinIntervalMs < 0 {
		s.Limits.MinIntervalMs = 500
	}
	if s.Limits.MaxPageSize < 1 || s.Limits.MaxPageSize > 200 {
		s.Limits.MaxPageSize = 100
	}
	// 凭据字段去重与默认 label。
	if len(s.Auth.CredentialFields) > 0 {
		seenCred := map[string]bool{}
		dedupCreds := make([]CredentialField, 0, len(s.Auth.CredentialFields))
		for _, f := range s.Auth.CredentialFields {
			f.Name = strings.TrimSpace(f.Name)
			if f.Name == "" || seenCred[f.Name] {
				continue
			}
			if strings.TrimSpace(f.Label) == "" {
				f.Label = f.Name
			}
			seenCred[f.Name] = true
			dedupCreds = append(dedupCreds, f)
		}
		s.Auth.CredentialFields = dedupCreds
	}
	if strings.TrimSpace(s.BaseURL) != "" {
		if err := validateBaseURLShape(s.BaseURL); err != nil {
			s.BaseURL = ""
			notes = append(notes, "base_url 为占位文本或非 http(s) 地址，已清空（绑定账号时填写实际地址）")
		}
	}
	return s, notes, nil
}

// sanitizeOp 对单个能力 Op 执行确定性规整：补全 {{base_url}}、替换常见变量别名、清理 error_map 与 item_map。
func sanitizeOp(prefix string, op *Op, notes *[]string) {
	if op == nil {
		return
	}
	op.Method = strings.ToUpper(strings.TrimSpace(op.Method))
	if op.Method == "" {
		op.Method = "GET"
	}
	op.URL = strings.TrimSpace(op.URL)
	if strings.HasPrefix(op.URL, "/") {
		op.URL = "{{base_url}}" + op.URL
		*notes = append(*notes, prefix+".url 已自动补全 {{base_url}} 前缀")
	}
	replaceAliases := func(in string) string {
		r := strings.NewReplacer(
			"{{unique_code}}", "{{challenge_id}}",
			"{{chal_id}}", "{{challenge_id}}",
			"{{problem_id}}", "{{challenge_id}}",
			"{{task_id}}", "{{challenge_id}}",
			"{{answer}}", "{{flag}}",
		)
		return r.Replace(in)
	}
	op.URL = replaceAliases(op.URL)
	op.Body = replaceAliases(op.Body)
	for k, v := range op.Query {
		op.Query[k] = replaceAliases(v)
	}
	for k, v := range op.Headers {
		op.Headers[k] = replaceAliases(v)
	}
	for code := range op.ErrorMap {
		if len(code) != 3 {
			delete(op.ErrorMap, code)
			*notes = append(*notes, prefix+".error_map 丢弃了非三位状态码键 "+code)
		}
	}
	sanitizeOpItemMap(prefix, op, notes)
}

// sanitizeOpItemMap 清理 LLM 在 item_map 中生成的非标准目标字段：常见别名自动映射到中立字段，
// 其余平台私有字段丢弃并记录处置说明，避免 API 模式草稿因未知目标字段卡住校验。
func sanitizeOpItemMap(prefix string, op *Op, notes *[]string) {
	if op == nil || len(op.ItemMap) == 0 {
		return
	}
	aliases := map[string]string{
		"total_score":  "points",
		"score":        "points",
		"is_completed": "is_solved",
		"completed":    "is_solved",
		"title":        "name",
		"unique_code":  "id",
	}
	for target, src := range op.ItemMap {
		if isNeutralField(target) {
			continue
		}
		delete(op.ItemMap, target)
		if mapped, ok := aliases[strings.ToLower(target)]; ok {
			if _, exists := op.ItemMap[mapped]; !exists && strings.TrimSpace(src) != "" {
				op.ItemMap[mapped] = src
				*notes = append(*notes, prefix+".item_map 将 "+target+" 自动映射为标准字段 "+mapped)
				continue
			}
		}
		*notes = append(*notes, prefix+".item_map 丢弃了非标准目标字段 "+target)
	}
}
