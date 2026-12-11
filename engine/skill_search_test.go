package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSearchSkills_RanksRelevantChunk(t *testing.T) {
	dir := t.TempDir()
	webDir := filepath.Join(dir, "ctf-web")
	pwnDir := filepath.Join(dir, "ctf-pwn")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pwnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	webMD := `---
name: ctf-web
---
# Web Playbook

## SSTI 模板注入排查
Jinja2 渲染用户输入时先测 {{7*7}}，再用 __class__.__mro__ 链绕过黑名单。

## JWT 鉴权绕过
检查 alg=none、弱密钥爆破与 kid 目录穿越。
`
	pwnMD := `
## 栈溢出与 ROP
先查保护(Canary/NX/PIE)，再定位溢出点构造 ROP 链调用 system。
`
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"), []byte(webMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pwnDir, "SKILL.md"), []byte(pwnMD), 0o644); err != nil {
		t.Fatal(err)
	}

	hits := SearchSkills(dir, "Jinja2 SSTI 模板注入", 5)
	if len(hits) == 0 {
		t.Fatal("expected hits for Jinja2 SSTI")
	}
	top := hits[0]
	if top.SkillName != "ctf-web" {
		t.Fatalf("top hit skill = %q, want ctf-web", top.SkillName)
	}
	if top.Heading != "SSTI 模板注入排查" {
		t.Fatalf("top heading = %q", top.Heading)
	}
	if top.Snippet == "" || top.Score <= 0 {
		t.Fatalf("empty snippet or non-positive score: %+v", top)
	}
}

func TestSearchSkills_NoMatchAndEmpty(t *testing.T) {
	dir := t.TempDir()
	if got := SearchSkills(dir, "anything", 5); len(got) != 0 {
		t.Fatalf("empty dir should yield no hits, got %d", len(got))
	}
	if got := SearchSkills("", "anything", 5); got != nil {
		t.Fatalf("empty dir path should yield nil")
	}
	if got := SearchSkills(dir, "   ", 5); got != nil {
		t.Fatalf("blank query should yield nil")
	}

	webDir := filepath.Join(dir, "ctf-web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "SKILL.md"),
		[]byte("## UPX 脱壳\n先用 upx -d 解压，再对解压后的二进制做静态分析与动态调试，定位校验逻辑。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := SearchSkills(dir, "zzzz-不存在的词元", 5); len(got) != 0 {
		t.Fatalf("unmatched query should yield no hits, got %d", len(got))
	}
	if got := SearchSkills(dir, "UPX", 5); len(got) != 1 {
		t.Fatalf("UPX query should hit exactly one chunk, got %d", len(got))
	}
}

func TestSearchSkills_RespectsLimit(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"s1", "s2", "s3"} {
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "## 通用漏洞\nSQL 注入 与 XSS 与 SSRF 与 反序列化 与 命令注入 的排查要点说明。\n"
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := SearchSkills(dir, "SQL 注入", 2); len(got) != 2 {
		t.Fatalf("limit=2 should cap results, got %d", len(got))
	}
}

// TestSearchSkills_RejectsNoiseMatches 钉住相关性门槛：查询里的偶然 2-gram 重合
// （如「不存在」切出「存在」在正文出现一次）不应产生命中——这是噪声，不是知识。
func TestSearchSkills_RejectsNoiseMatches(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "ctf-forensics")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "## 识别证据类型\n先看协议分布，注意文件是否存在截断，再提取对象。\n"
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// 「不存在的词zzz」只与正文共享一个偶然 2-gram「存在」，应判为无命中。
	if got := SearchSkills(dir, "不存在的词zzz", 5); len(got) != 0 {
		t.Fatalf("noise query should yield no hits, got %d: %+v", len(got), got)
	}
	// 真正的领域词仍应命中。
	if got := SearchSkills(dir, "协议分布", 5); len(got) == 0 {
		t.Fatalf("real query should hit, got none")
	}
}
