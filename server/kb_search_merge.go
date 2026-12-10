package server

import (
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
)

// kbSearchMerged 是「已发布知识库 + 本地 skills playbook」两路检索的合并结果。
// 外部 Agent 的 kb_search 与 intel/kb-matches 都走它，口径与任务内
// search_local_kb 保持一致：数据库之外再补上 skills/ 正文片段。
type kbSearchMerged struct {
	Nodes  []db.SharedKBNode       `json:"nodes"`
	Steps  []db.SharedKBStep       `json:"steps"`
	Skills []engine.SkillSearchHit `json:"skills"`
}

// searchPublishedKBMerged 合并「已发布知识库」与「本地 skills playbook」两路检索。
// query 为空时只返回 DB 结果（skills 需要关键词）。
func (s *Server) searchPublishedKBMerged(category, query string, limit int) (kbSearchMerged, error) {
	out := kbSearchMerged{}
	res, err := s.m.pg.SearchPublishedKB(category, query, limit)
	if err != nil {
		return out, err
	}
	if res != nil {
		out.Nodes = res.Nodes
		out.Steps = res.Steps
	}
	if strings.TrimSpace(query) != "" && strings.TrimSpace(s.skillDir) != "" {
		out.Skills = engine.SearchSkills(s.skillDir, query, limit)
	}
	if out.Nodes == nil {
		out.Nodes = []db.SharedKBNode{}
	}
	if out.Steps == nil {
		out.Steps = []db.SharedKBStep{}
	}
	if out.Skills == nil {
		out.Skills = []engine.SkillSearchHit{}
	}
	return out, nil
}
