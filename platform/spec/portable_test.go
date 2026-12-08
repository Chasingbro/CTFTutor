package spec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIntegrationModes_SDKAndPromptValidate(t *testing.T) {
	sdkRaw := []byte(`{
		"spec_version": 1,
		"key": "tsecbench-sdk",
		"label": "TSecBench SDK",
		"provenance": "official",
		"integration_mode": "sdk",
		"base_url": "https://tsecbench.example.com",
		"auth": {
			"mode": "bearer",
			"credential_fields": [{"name": "api_token", "label": "Benchmark Token", "secret": true}]
		},
		"sdk": {
			"runtime": "python",
			"package": "tsecbench-sdk",
			"install_hint": "pip install tsecbench-sdk",
			"entrypoint": "python -m tsecbench",
			"env_map": {
				"BENCHMARK_TOKEN": "credential:api_token",
				"BENCHMARK_BASE_URL": "{{base_url}}"
			},
			"commands": {
				"list_challenges": "tsecbench list --json",
				"submit_flag": "tsecbench submit --id {{challenge_id}} --flag {{flag}}"
			}
		},
		"capabilities": {}
	}`)
	s, err := Parse(sdkRaw)
	if err != nil {
		t.Fatalf("parse sdk spec: %v", err)
	}
	if errs := s.Validate(); len(errs) != 0 {
		t.Fatalf("sdk spec should be valid, got %v", errs)
	}

	promptRaw := []byte(`{
		"spec_version": 1,
		"key": "tsecbench-prompt",
		"label": "TSecBench 提示词接入",
		"provenance": "custom",
		"integration_mode": "prompt",
		"base_url": "",
		"auth": {"mode": "none"},
		"prompt": {
			"system_template": "你是红队攻防 Agent，请阅读 /opt/bench/TSecBench-Challenges-API.md 并按步骤攻防。",
			"doc_path": "/opt/bench/TSecBench-Challenges-API.md",
			"env_vars": [{"name": "BENCHMARK_TOKEN", "label": "Benchmark Token", "secret": true}],
			"workflow_steps": ["读取环境文档", "探测靶标", "提议候选 flag"],
			"submit_instruction": "拿到 flag 后提议为候选，等待审批。"
		},
		"capabilities": {}
	}`)
	p, err := Parse(promptRaw)
	if err != nil {
		t.Fatalf("parse prompt spec: %v", err)
	}
	if errs := p.Validate(); len(errs) != 0 {
		t.Fatalf("prompt spec should be valid, got %v", errs)
	}
}

func TestExportAdapterBundle_StripsAllTokensAndSecrets(t *testing.T) {
	dirty := []byte(`{
		"spec_version": 1,
		"key": "dirty-demo",
		"label": "Dirty Demo",
		"provenance": "custom",
		"integration_mode": "sdk",
		"base_url": "https://demo.example.com",
		"api_token": "sk-SUPER_SECRET_TOP_LEVEL",
		"auth": {
			"mode": "bearer",
			"credential_fields": [
				{"name": "api_token", "label": "Token", "secret": true, "value": "Bearer LEAKED_VALUE"}
			]
		},
		"sdk": {
			"runtime": "python",
			"env_map": {
				"BENCHMARK_TOKEN": "Bearer eyJhbGciOiJIUzI1NiJ9.LEAKED_JWT",
				"BENCHMARK_BASE_URL": "{{base_url}}"
			}
		},
		"capabilities": {
			"list_challenges": {
				"method": "GET",
				"url": "{{base_url}}/api/v1/challs",
				"headers": {
					"Authorization": "Bearer LEAKED_HEADER_TOKEN",
					"Cookie": "sessionid=LEAKED_COOKIE",
					"Content-Type": "application/json"
				},
				"extract": {"items": "$.data"}
			}
		},
		"evidence": {
			"list_challenges": "Official docs GET /api/v1/challs returns data array of challenges"
		}
	}`)

	bundle, notes, err := ExportAdapterBundle("dirty-demo", "Dirty Demo", "custom", dirty)
	if err != nil {
		t.Fatalf("ExportAdapterBundle: %v", err)
	}
	if len(notes) == 0 {
		t.Fatal("expected sanitize notes when stripping secrets")
	}
	encoded, _ := json.Marshal(bundle)
	text := string(encoded)
	for _, secret := range []string{"SUPER_SECRET", "LEAKED_VALUE", "LEAKED_JWT", "LEAKED_HEADER_TOKEN", "LEAKED_COOKIE"} {
		if strings.Contains(text, secret) {
			t.Fatalf("exported bundle leaked secret %q: %s", secret, text)
		}
	}

	// 导入回环校验
	imported, _, _, err := ImportAdapterBundle(encoded)
	if err != nil {
		t.Fatalf("ImportAdapterBundle: %v", err)
	}
	if imported.Key != "dirty-demo" || imported.IntegrationMode != "sdk" {
		t.Fatalf("imported mismatch: %+v", imported)
	}
	if errs := imported.Validate(); len(errs) != 0 {
		t.Fatalf("imported spec should validate cleanly, got %v", errs)
	}
}
