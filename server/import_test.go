package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// 两段式导入的第一段：解析与赛道归一化，不写库（计划书 §12.3）。
func TestParseChallengeImportCTFd(t *testing.T) {
	body := []byte(`{"name":"Web SSRF","category":"WEB","description":"打内网","value":300,
        "files":["app.zip"],"connection_info":"http://web1/"}
`)
	got, err := parseChallengeImport(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("count = %d", len(got))
	}
	p := got[0]
	if p.Category != "web" {
		t.Fatalf("category should normalize to web, got %q", p.Category)
	}
	if p.CategoryRaw != "WEB" {
		t.Fatalf("raw category lost: %q", p.CategoryRaw)
	}
	if p.Source != "ctfd" || p.HintBudget != 5 {
		t.Fatalf("unexpected preview: %+v", p)
	}
	if len(p.Warnings) == 0 {
		t.Fatalf("CTFd import should warn about manual file upload: %+v", p)
	}
}

// 原生 ChallengeCard 带 checkpoint，不应产生「附件需手工上传」的警告。
func TestParseChallengeImportNative(t *testing.T) {
	body := []byte(`{"id":"crypto-rsa-01","name":"RSA 低指数","category":"Crypto",
        "hint_budget":3,"checkpoints":[{"id":"c1","title":"开方","weight":1}]}
`)
	got, err := parseChallengeImport(body)
	if err != nil {
		t.Fatal(err)
	}
	p := got[0]
	if p.Source != "challenge_card" || p.Category != "crypto" || p.HintBudget != 3 {
		t.Fatalf("unexpected preview: %+v", p)
	}
	if len(p.Checkpoints) != 1 || p.Checkpoints[0].ID != "c1" {
		t.Fatalf("checkpoints lost: %+v", p.Checkpoints)
	}
}

func TestParseChallengeImportBatch(t *testing.T) {
	body := []byte(`[{"name":"a","category":"pwn"},{"name":"b","category":"rev"}]`)
	got, err := parseChallengeImport(body)
	if err != nil || len(got) != 2 {
		t.Fatalf("batch parse: %v %v", got, err)
	}
	if got[0].Category != "pwn" || got[1].Category != "rev" {
		t.Fatalf("categories: %+v", got)
	}
}

func TestParseChallengeImportRejectsEmpty(t *testing.T) {
	if _, err := parseChallengeImport([]byte("  ")); err == nil {
		t.Fatal("empty body must be rejected")
	}
	if _, err := parseChallengeImport([]byte("{bad json")); err == nil {
		t.Fatal("bad json must be rejected")
	}
}

// 赛道自由文本必须归一，否则统计会被拆成多类。
func TestCanonicalCategory(t *testing.T) {
	cases := map[string]string{
		"Web": "web", "WEB": "web", "web安全": "web",
		"Pwn": "pwn", "Binary Exploitation": "pwn",
		"Reverse": "rev", "逆向": "rev",
		"Crypto": "crypto", "密码学": "crypto",
		"Forensics": "forensics", "取证": "forensics",
		"Misc": "misc", "杂项": "misc",
	}
	for raw, want := range cases {
		if got, ok := canonicalCategory(raw); !ok || got != want {
			t.Errorf("canonicalCategory(%q) = %q,%v want %q", raw, got, ok, want)
		}
	}
	if _, ok := canonicalCategory("quantum"); ok {
		t.Error("unknown category should not map")
	}
}

// 导入内容不得超限。
func TestReadLimitedBody(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/challenges/import/preview",
		strings.NewReader(strings.Repeat("x", 100)))
	if _, err := readLimitedBody(r, 10); err == nil {
		t.Fatal("oversized body must be rejected")
	}
	r2 := httptest.NewRequest("POST", "/", strings.NewReader("ok"))
	if b, err := readLimitedBody(r2, 10); err != nil || string(b) != "ok" {
		t.Fatalf("small body: %q %v", b, err)
	}
}
