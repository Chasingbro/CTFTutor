package server

import (
	"fmt"
	"strings"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/engine"
)

// mountCriticSkillSearch 把 skills 目录检索注入 critic 的证伪提醒。
// skillsDir 为空时置 nil（关闭）。返回 cleanup 以便复位。
func mountCriticSkillSearch(skillsDir string) (cleanup func()) {
	prev := agent.SkillHintSearch
	dir := strings.TrimSpace(skillsDir)
	if dir == "" {
		agent.SkillHintSearch = nil
		return func() { agent.SkillHintSearch = prev }
	}
	agent.SkillHintSearch = func(query string) string {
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
	return func() { agent.SkillHintSearch = prev }
}
