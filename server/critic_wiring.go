package server

import (
	"fmt"
	"strings"

	"github.com/Chasingbro/ctftutor/engine"
)

// criticSkillSearch 返回一个绑定到给定 skills 目录的检索函数，供 Worker 实例级
// 注入（SetSkillSearch）。skillsDir 为空时返回 nil（关闭）。
// 用实例级注入而非包级全局，避免多 Server 实例互相覆盖目录。
func criticSkillSearch(skillsDir string) func(query string) string {
	dir := strings.TrimSpace(skillsDir)
	if dir == "" {
		return nil
	}
	return func(query string) string {
		if strings.TrimSpace(query) == "" {
			return ""
		}
		hits := engine.SearchSkills(dir, query, 3)
		if len(hits) == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("【本地 skills 检索命中】")
		for _, h := range hits {
			fmt.Fprintf(&b, "\n- [%s / %s] %s", h.SkillName, h.Heading, h.Snippet)
		}
		return b.String()
	}
}
