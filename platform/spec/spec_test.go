package spec

import "testing"

const minimalCTFd = `{
  "spec_version": 1,
  "key": "ctfd",
  "label": "CTFd",
  "provenance": "opensource",
  "base_url": "https://ctf.example.com",
  "auth": {
    "mode": "token-prefix",
    "header": "Authorization",
    "prefix": "Token",
    "credential_fields": [{"name": "api_token", "label": "API Token", "secret": true}]
  },
  "capabilities": {
    "list_collections": null,
    "list_challenges": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges",
      "envelope": {"ok_path": "$.success", "data_path": "$.data"},
      "extract": {"items": "$.data"}
    },
    "challenge_detail": {
      "method": "GET",
      "url": "{{base_url}}/api/v1/challenges/{{challenge_id}}"
    },
    "attachments": {"mode": "direct_url", "auth": "inherit", "op": null},
    "submit_flag": {
      "method": "POST",
      "url": "{{base_url}}/api/v1/challenges/attempt",
      "body": "{\"challenge_id\": {{challenge_id_json}}, \"submission\": {{flag_json}}}",
      "extract": {"accepted": "$.data.status == 'correct'", "message": "$.data.message"},
      "error_map": {"401": "credential_invalid", "429": "rate_limited"}
    }
  },
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "pagination": {"mode": "none"},
  "limits": {"min_interval_ms": 500, "max_page_size": 100},
  "evidence": {"list_challenges": "GET /api/v1/challenges", "challenge_detail": "GET /api/v1/challenges/<id> 返回题面与附件", "submit_flag": "POST /api/v1/challenges/attempt", "attachments": "题面 data.files 直接给出附件下载 URL，按直链下载"}
}`

func TestParseMinimalCTFdIsClean(t *testing.T) {
	s, err := Parse([]byte(minimalCTFd))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("Validate: %v", errs)
	}
	if s.Supported("list_collections") {
		t.Fatal("null capability 必须判为不支持")
	}
	if !s.Supported("submit_flag") {
		t.Fatal("submit_flag 应支持")
	}
}

func TestValidateRejectsUnknownTemplateVar(t *testing.T) {
	s, err := Parse([]byte(minimalCTFd))
	if err != nil {
		t.Fatal(err)
	}
	op := s.CapabilitiesOps["list_challenges"]
	op.URL = "{{base_url}}/api?token={{secret}}"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("白名单外变量必须在校验期报错")
	}
}

func TestValidateRejectsBadAuthMode(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "oauth2"
	if errs := s.Validate(); len(errs) == 0 {
		t.Fatal("未知 auth.mode 必须报错")
	}
}

func TestValidateRequiresCredentialFieldsPerMode(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "signed-query"
	s.Auth.CredentialFields = nil
	errs := s.Validate()
	if len(errs) == 0 {
		t.Fatal("signed-query 缺 key/secret 字段必须报错")
	}
}

func TestValidateCollectsAllProblemsNotJustFirst(t *testing.T) {
	s, _ := Parse([]byte(minimalCTFd))
	s.Auth.Mode = "oauth2"
	s.Key = ""
	if errs := s.Validate(); len(errs) < 2 {
		t.Fatalf("应一次列出全部问题，got %d: %v", len(errs), errs)
	}
}

func TestValidateBaseURLRejectsLoopbackWithoutOptIn(t *testing.T) {
	if err := ValidateBaseURL("http://127.0.0.1:8080", false); err == nil {
		t.Fatal("回环 + http 未勾选本地端点必须拒绝")
	}
	if err := ValidateBaseURL("http://127.0.0.1:8080", true); err != nil {
		t.Fatalf("勾选本地端点后应放行: %v", err)
	}
	if err := ValidateBaseURL("ftp://ctf.example.com", true); err == nil {
		t.Fatal("非 http(s) scheme 必须拒绝")
	}
	if err := ValidateBaseURL("https://ctf.example.com", false); err != nil {
		t.Fatalf("正常 https 应放行: %v", err)
	}
}
