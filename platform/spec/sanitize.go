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
	for cap := range s.CapabilitiesOps {
		if utf8.RuneCountInString(strings.TrimSpace(s.Evidence[cap])) < 20 {
			delete(s.CapabilitiesOps, cap)
			s.Unsupported = append(s.Unsupported, cap)
			notes = append(notes, cap+" 无证据，已降级为 unsupported")
		}
	}
	if s.Attachments != nil && utf8.RuneCountInString(strings.TrimSpace(s.Evidence["attachments"])) < 20 {
		s.Attachments = nil
		s.Unsupported = append(s.Unsupported, "attachments")
		notes = append(notes, "attachments 无证据，已降级为 unsupported")
	}
	return s, notes, nil
}
