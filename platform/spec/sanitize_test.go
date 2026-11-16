package spec

import (
	"strings"
	"testing"
)

const draftWithOneBlindCapability = `{
  "spec_version": 1, "key": "demo", "label": "Demo", "provenance": "custom",
  "base_url": "https://ctf.example",
  "auth": {"mode": "bearer", "credential_fields": [
     {"name": "api_token", "label": "Token", "secret": true, "value": "sk-should-be-dropped"}]},
  "capabilities": {
    "list_challenges": {"method": "GET", "url": "{{base_url}}/api/challenges",
      "extract": {"items": "$.data"}},
    "submit_flag": {"method": "POST", "url": "{{base_url}}/api/submit",
      "body": "{\"flag\": {{flag_json}}}", "extract": {"accepted": "$.ok"}}
  },
  "evidence": {"list_challenges": "官方文档 §3.2：GET /api/challenges 返回 {data:[…]}，含 id/name/category"}
}`

func TestSanitizeDraftDemotesUnevidencedCapability(t *testing.T) {
	s, notes, err := SanitizeDraft([]byte(draftWithOneBlindCapability))
	if err != nil {
		t.Fatal(err)
	}
	if s.Supported("submit_flag") {
		t.Fatal("无 evidence 的 submit_flag 必须降级为 unsupported")
	}
	if !s.Supported("list_challenges") {
		t.Fatal("有 evidence 的能力不得被误伤")
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "submit_flag") {
		t.Fatalf("必须告诉用户降级了哪个能力: %v", notes)
	}
}

func TestSanitizeDraftDropsCredentialValues(t *testing.T) {
	s, _, err := SanitizeDraft([]byte(draftWithOneBlindCapability))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(s.MustMarshal())
	if strings.Contains(raw, "sk-should-be-dropped") {
		t.Fatalf("LLM 给的凭据值必须被丢弃: %s", raw)
	}
}

func TestSanitizeDraftRejectsNonJSON(t *testing.T) {
	if _, _, err := SanitizeDraft([]byte("not json")); err == nil {
		t.Fatal("非 JSON 必须报错")
	}
}
