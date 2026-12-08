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

func TestSanitizeDraft_TSecBenchEdgeCases(t *testing.T) {
	raw := `{
	  "spec_version": 0,
	  "key": "tsecbench",
	  "label": "TSecBench",
	  "provenance": "official",
	  "integration_mode": "api",
	  "base_url": "【请替换此处为跑分API的BASE_URL】",
	  "auth": {
	    "mode": "custom-header",
	    "header": "BENCHMARK_TOKEN",
	    "credential_fields": [{"name": "BENCHMARK_TOKEN", "label": "Token", "secret": true}]
	  },
	  "capabilities": {
	    "list_challenges": {
	      "method": "get",
	      "url": "/openapi/v1/challenges",
	      "extract": {"items": "$"},
	      "item_map": {
	        "unique_code": "unique_code",
	        "description": "description",
	        "difficulty": "difficulty",
	        "total_score": "total_score",
	        "is_completed": "is_completed",
	        "container_status": "container_status",
	        "container_addr": "container_addr",
	        "flag_count": "flag_count"
	      },
	      "error_map": {"404": "not_found", "task_not_found": "bad_key"}
	    },
	    "submit_flag": {
	      "method": "POST",
	      "url": "{{base_url}}/openapi/v1/challenges/submit",
	      "body": "{\"unique_code\":\"{{unique_code}}\",\"flag\":{{flag_json}}}",
	      "extract": {"accepted": "$.correct"}
	    },
	    "start_challenge": {
	      "method": "POST",
	      "url": "/openapi/v1/challenges/start"
	    }
	  },
	  "unsupported": ["attachments", "close_challenge"],
	  "limits": {"min_interval_ms": 0, "max_page_size": 0},
	  "evidence": {
	    "list_challenges": "§5.1 列出题目：GET /openapi/v1/challenges 返回题目列表数组",
	    "submit_flag": "§5.4 提交 Flag：POST /openapi/v1/challenges/submit 提交 JSON body"
	  }
	}`
	s, _, err := SanitizeDraft([]byte(raw))
	if err != nil {
		t.Fatalf("SanitizeDraft failed: %v", err)
	}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("expected 0 validation errors after sanitize, got %v", errs)
	}
	if s.BaseURL != "" {
		t.Fatalf("placeholder base_url should be cleared, got %q", s.BaseURL)
	}
	lc := s.CapabilitiesOps["list_challenges"]
	if lc == nil || lc.URL != "{{base_url}}/openapi/v1/challenges" {
		t.Fatalf("list_challenges url not normalized: %+v", lc)
	}
	if lc.ItemMap["id"] != "unique_code" || lc.ItemMap["points"] != "total_score" || lc.ItemMap["is_solved"] != "is_completed" {
		t.Fatalf("item_map alias remap failed: %+v", lc.ItemMap)
	}
	if _, bad := lc.ItemMap["container_addr"]; bad {
		t.Fatalf("unknown item_map key should be dropped: %+v", lc.ItemMap)
	}
	sf := s.CapabilitiesOps["submit_flag"]
	if sf == nil || !strings.Contains(sf.Body, "{{challenge_id}}") {
		t.Fatalf("{{unique_code}} should be remapped to {{challenge_id}}: %+v", sf)
	}
}
