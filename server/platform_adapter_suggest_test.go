package server

import (
	"strings"
	"testing"
)

func TestSuggestRouteRejectsOversizedDocs(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	big := strings.Repeat("a", 65*1024)
	code, out := do("POST", "/api/platform/adapters/suggest", map[string]any{"text": "接一下", "docs": big})
	if code != 422 {
		t.Fatalf("超限必须 422 并说明上限，got %d %v", code, out)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "64") {
		t.Fatalf("错误必须说明 64KB 上限: %s", msg)
	}
}

func TestSuggestRouteIs503WithoutLLM(t *testing.T) {
	s, do := newCTFTestServer(t) // 测试 server 不配 LLM
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.adapters_enabled", "1")

	code, out := do("POST", "/api/platform/adapters/suggest",
		map[string]any{"text": "接一下 CTFd", "docs": "GET /api/v1/challenges 返回题目列表"})
	if code != 503 {
		t.Fatalf("无 LLM 应 503，got %d %v", code, out)
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "LLM") {
		t.Fatalf("必须说明缺 LLM: %s", msg)
	}
}

func TestStripJSONFence(t *testing.T) {
	cases := map[string]string{
		"{\"a\":1}":                   "{\"a\":1}",
		"```json\n{\"a\":1}\n```":     "{\"a\":1}",
		"```\n{\"a\":1}\n```":         "{\"a\":1}",
		"  ```json\n{\"a\":1}\n```  ": "{\"a\":1}",
	}
	for in, want := range cases {
		if got := stripJSONFence(in); got != want {
			t.Errorf("stripJSONFence(%q) = %q, want %q", in, got, want)
		}
	}
}
