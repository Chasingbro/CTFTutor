package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/skill"
)

// skillRegressionCases 为每个 CVE/渗透专项 Skill 配 3–5 条典型指纹/题面查询。
// 这些查询是「零 LLM 成本」的确定性召回门：新增或修订 Skill 后，只要改动让某类
// 题面不再稳定召回该 Skill，本测试立刻变红，避免「写了 Skill 但检索不到」。
//
// 判据：SearchSkills 必须命中该 Skill，且首次命中排在 Top 3 以内
// （离线检索默认 limit=8，前三条决定 Agent 是否会真的读到它）。
var skillRegressionCases = map[string][]string{
	"cve-fingerprint-nday": {
		"Spring Boot actuator 版本指纹 CVE",
		"ThinkPHP 组件版本 nday nuclei 模板",
		"Apache 组件 Banner 版本确认 CVE 排查",
		"nuclei 离线模板 CVE 扫描",
	},
	"web-deser-expr": {
		"Java 反序列化 rO0AB CommonsCollections",
		"Jinja2 SSTI 模板注入",
		"SpEL OGNL 表达式注入",
		"PHP 反序列化 POP 链 __destruct",
	},
	"web-auth-ssrf-lfi": {
		"JWT alg=none 鉴权绕过",
		"SSRF 内网探测 gopher",
		"任意文件读取 LFI 路径穿越",
		"OAuth state 越权",
	},
	"pwn-crash-poc": {
		"C 堆溢出 ASan 崩溃复现",
		"gdb 栈回溯 崩溃定位",
		"checksec 保护 NX Canary PIE",
		"最小 PoC 触发 exit_code",
	},
	"pentest-privesc-lateral": {
		"SUID 提权 find perm 4000",
		"sudo -l 提权 capabilities",
		"容器逃逸 docker socket",
		"内网横向 信息收集 nmap",
	},
}

// skillRegressionTopN 是「排进 Top 3」的硬门槛（按命中条目的排名，0 起算）。
const skillRegressionTopN = 3

// repoSkillsDir 返回仓库根的 skills/ 目录（engine 包的上一级）。
func repoSkillsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "skills")
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("找不到仓库 skills/ 目录 (%s): %v", dir, err)
	}
	return dir
}

// hitNames 把命中列表压成 "skill#chunk(score)" 字符串，失败时便于定位是谁挤掉了目标。
func hitNames(hits []SkillSearchHit) string {
	parts := make([]string, 0, len(hits))
	for _, h := range hits {
		parts = append(parts, fmt.Sprintf("%s[%s %.2f]", h.SkillName, h.ChunkID, h.Score))
	}
	return strings.Join(parts, " ")
}

// TestSkillRegression 断言每个专项 Skill 对其典型查询都能稳定召回并进入 Top 3。
func TestSkillRegression(t *testing.T) {
	dir := repoSkillsDir(t)
	for skill, queries := range skillRegressionCases {
		if _, err := os.Stat(filepath.Join(dir, skill, "SKILL.md")); err != nil {
			t.Errorf("专项 Skill %s 缺失: %v", skill, err)
			continue
		}
		for _, q := range queries {
			t.Run(skill+"/"+q, func(t *testing.T) {
				hits := SearchSkills(dir, q, 8)
				rank := -1
				for i, h := range hits {
					if h.SkillName == skill {
						rank = i
						break
					}
				}
				// 诊断输出：-v 下能看到真实排位与竞争命中，便于判断门槛是否过松。
				t.Logf("查询 %q -> %s 排名第 %d 位；实际命中: %s", q, skill, rank+1, hitNames(hits))
				if rank < 0 {
					t.Fatalf("查询 %q 未召回 %s；实际命中: %s", q, skill, hitNames(hits))
				}
				if rank >= skillRegressionTopN {
					t.Fatalf("查询 %q 召回了 %s 但排在第 %d 位（要求 Top %d）；实际命中: %s",
						q, skill, rank+1, skillRegressionTopN, hitNames(hits))
				}
			})
		}
	}
}

// TestSkillRegressionLoadable 断言专项 Skill 能被 agent 侧 skill.LoadDir 正常装载：
// frontmatter 的 name 必须等于目录名、description 与正文都必须非空。
// 装载器对坏 frontmatter 是「静默降级成只有名字的技能」而不是报错，
// 这类问题在运行时才会暴露，所以只能靠确定性门禁兜住。
func TestSkillRegressionLoadable(t *testing.T) {
	reg, err := skill.LoadDir(repoSkillsDir(t))
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	for name := range skillRegressionCases {
		s, ok := reg.Get(name)
		if !ok {
			t.Errorf("skill.LoadDir 未按名字装载 %s（frontmatter 的 name 必须与目录名一致）", name)
			continue
		}
		if strings.TrimSpace(s.Description) == "" {
			t.Errorf("%s 的 description 为空：Agent 侧会退化成只有名字的技能", name)
		}
		if strings.TrimSpace(s.Instructions) == "" {
			t.Errorf("%s 的正文为空", name)
		}
	}
}
