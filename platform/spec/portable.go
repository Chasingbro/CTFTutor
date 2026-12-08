package spec

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AdapterBundle 是用于快速导入/导出的便携连接器包格式（严禁包含任何 token 或敏感凭证）。
type AdapterBundle struct {
	SchemaVersion int             `json:"schema_version"`
	ExportedAt    string          `json:"exported_at"`
	Adapter       AdapterMeta     `json:"adapter"`
	Spec          json.RawMessage `json:"spec"`
}

// AdapterMeta 记录连接器的非敏感元数据。
type AdapterMeta struct {
	Key             string `json:"key"`
	Label           string `json:"label"`
	Provenance      string `json:"provenance"`
	IntegrationMode string `json:"integration_mode"`
}

var sensitiveHeaderKeys = map[string]bool{
	"authorization": true,
	"cookie":        true,
	"x-api-key":     true,
	"x-auth-token":  true,
	"x-csrf-token":  true,
	"x-access-token": true,
	"proxy-authorization": true,
}

var sensitiveJSONKeys = map[string]bool{
	"token":         true,
	"api_token":     true,
	"api_key":       true,
	"apikey":        true,
	"access_token":  true,
	"refresh_token": true,
	"secret":        true,
	"secret_key":    true,
	"password":      true,
	"passwd":        true,
	"cookie":        true,
	"cookies":       true,
	"cred_enc":      true,
	"credentials":   true,
	"private_key":   true,
	"value":         true,
}

// looksLikeSecretLiteral 判断字符串是否疑似硬编码明文凭据（排除合法占位引用 credential:xxx / {{...}}）。
func looksLikeSecretLiteral(v string) bool {
	s := strings.TrimSpace(v)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "credential:") || (strings.HasPrefix(s, "{{") && strings.HasSuffix(s, "}}")) {
		return false
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"bearer ", "token ", "sk-", "ctfg_", "ghp_", "eyj", "basic "} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.Contains(lower, "sessionid=") || strings.Contains(lower, "csrftoken=") {
		return true
	}
	return false
}

// stripSecretsFromMap 递归清理 spec JSON 中的任何敏感凭据值，保留字段声明与合法占位符。
func stripSecretsFromMap(obj map[string]any, prefix string, notes *[]string) {
	for k, v := range obj {
		lk := strings.ToLower(k)
		// 跳过合法结构字段
		if k == "credential_fields" || k == "env_vars" {
			if list, ok := v.([]any); ok {
				for _, item := range list {
					if m, ok := item.(map[string]any); ok {
						for fk := range m {
							switch fk {
							case "name", "label", "secret", "required_when":
							default:
								delete(m, fk)
								*notes = append(*notes, "导出剥离 "+prefix+k+"."+fk)
							}
						}
					}
				}
			}
			continue
		}
		if k == "headers" {
			if hdrs, ok := v.(map[string]any); ok {
				for hk, hv := range hdrs {
					if sensitiveHeaderKeys[strings.ToLower(hk)] {
						delete(hdrs, hk)
						*notes = append(*notes, "导出剥离敏感请求头 "+prefix+"headers."+hk)
					} else if sv, ok := hv.(string); ok && looksLikeSecretLiteral(sv) {
						delete(hdrs, hk)
						*notes = append(*notes, "导出剥离疑似凭据头 "+prefix+"headers."+hk)
					}
				}
			}
			continue
		}
		if k == "env_map" {
			if envMap, ok := v.(map[string]any); ok {
				for ek, ev := range envMap {
					if sv, ok := ev.(string); ok && looksLikeSecretLiteral(sv) {
						envMap[ek] = "credential:" + strings.ToLower(ek)
						*notes = append(*notes, "导出脱敏环境变量 "+prefix+"env_map."+ek)
					}
				}
			}
			continue
		}
		if sensitiveJSONKeys[lk] {
			if _, isBool := v.(bool); !isBool {
				delete(obj, k)
				*notes = append(*notes, "导出剥离敏感键 "+prefix+k)
				continue
			}
		}
		switch child := v.(type) {
		case map[string]any:
			stripSecretsFromMap(child, prefix+k+".", notes)
		case string:
			if looksLikeSecretLiteral(child) {
				delete(obj, k)
				*notes = append(*notes, "导出剥离疑似凭据值 "+prefix+k)
			}
		}
	}
}

// ExportSanitizedSpec 将原始 spec JSON 执行结构化脱敏，确保导出文本绝对不含 token/cookie/password 等敏感凭证。
func ExportSanitizedSpec(raw []byte) ([]byte, []string, error) {
	var whole map[string]any
	if err := json.Unmarshal(raw, &whole); err != nil {
		return nil, nil, fmt.Errorf("spec 不是合法 JSON: %w", err)
	}
	var notes []string
	stripSecretsFromMap(whole, "", &notes)
	out, err := json.MarshalIndent(whole, "", "  ")
	if err != nil {
		return nil, notes, err
	}
	return out, notes, nil
}

// ExportAdapterBundle 生成可分享、可快速导入的便携连接器包（不含任何 token 或敏感凭证）。
func ExportAdapterBundle(key, label, provenance string, rawSpec []byte) (AdapterBundle, []string, error) {
	cleanSpec, notes, err := ExportSanitizedSpec(rawSpec)
	if err != nil {
		return AdapterBundle{}, notes, err
	}
	mode := "api"
	if parsed, perr := Parse(cleanSpec); perr == nil && parsed.IntegrationMode != "" {
		mode = parsed.IntegrationMode
	}
	return AdapterBundle{
		SchemaVersion: 1,
		ExportedAt:    time.Now().UTC().Format(time.RFC3339),
		Adapter: AdapterMeta{
			Key:             key,
			Label:           label,
			Provenance:      provenance,
			IntegrationMode: mode,
		},
		Spec: json.RawMessage(cleanSpec),
	}, notes, nil
}

// ImportAdapterBundle 解析导入的 AdapterBundle 或裸 Spec JSON，自动执行净化与强校验。
func ImportAdapterBundle(raw []byte) (*Spec, []string, []byte, error) {
	var envelope struct {
		SchemaVersion int             `json:"schema_version"`
		Adapter       *AdapterMeta    `json:"adapter"`
		Spec          json.RawMessage `json:"spec"`
	}
	specRaw := raw
	if err := json.Unmarshal(raw, &envelope); err == nil && len(envelope.Spec) > 0 && string(envelope.Spec) != "null" {
		specRaw = envelope.Spec
	}
	cleanRaw, stripNotes, err := ExportSanitizedSpec(specRaw)
	if err != nil {
		return nil, stripNotes, nil, err
	}
	draft, draftNotes, err := SanitizeDraft(cleanRaw)
	notes := append(stripNotes, draftNotes...)
	if err != nil {
		return nil, notes, nil, err
	}
	if envelope.Adapter != nil {
		if draft.Key == "" && envelope.Adapter.Key != "" {
			draft.Key = envelope.Adapter.Key
		}
		if draft.Label == "" && envelope.Adapter.Label != "" {
			draft.Label = envelope.Adapter.Label
		}
		if draft.Provenance == "" && envelope.Adapter.Provenance != "" {
			draft.Provenance = envelope.Adapter.Provenance
		}
		if draft.IntegrationMode == "" && envelope.Adapter.IntegrationMode != "" {
			draft.IntegrationMode = envelope.Adapter.IntegrationMode
		}
	}
	if draft.SpecVersion == 0 {
		draft.SpecVersion = 1
	}
	if draft.Provenance == "" {
		draft.Provenance = "custom"
	}
	if draft.Unsupported == nil {
		draft.Unsupported = []string{}
	}
	var whole map[string]any
	if err := json.Unmarshal(cleanRaw, &whole); err == nil {
		if _, ok := whole["spec_version"]; !ok {
			whole["spec_version"] = draft.SpecVersion
		}
		if v, ok := whole["provenance"].(string); !ok || strings.TrimSpace(v) == "" {
			whole["provenance"] = draft.Provenance
		}
		if whole["unsupported"] == nil {
			whole["unsupported"] = []string{}
		}
		if patched, merr := json.MarshalIndent(whole, "", "  "); merr == nil {
			cleanRaw = patched
		}
	}
	return draft, notes, cleanRaw, nil
}
