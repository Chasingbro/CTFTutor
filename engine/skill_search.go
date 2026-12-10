package engine

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillSearchHit 是离线技能检索的一条命中：来自 skills/<name>/SKILL.md 的某个小节。
type SkillSearchHit struct {
	ChunkID   string  `json:"chunk_id"`
	SkillName string  `json:"skill_name"`
	Heading   string  `json:"heading"`
	Snippet   string  `json:"snippet"`
	Score     float64 `json:"score"`
}

const skillSnippetMaxRunes = 320

// SearchSkills 在本地 skills/ 目录做确定性关键词检索，零外部依赖。
// 复用 CRAKEN 的 Markdown 切块与中英文分词，只按词元重合度排序，
// 供 remote_offline 模式下 search_local_kb 作为知识兜底。
// 每次调用重新读盘：playbook 规模小（十余个文件），不做缓存以免读到旧内容。
func SearchSkills(skillsDir, query string, limit int) []SkillSearchHit {
	if limit <= 0 || strings.TrimSpace(skillsDir) == "" {
		return nil
	}
	q := tokenizeText(query)
	if len(q) == 0 {
		return nil
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return nil
	}
	type scored struct {
		hit   SkillSearchHit
		score float64
	}
	var cands []scored
	for _, ent := range entries {
		if !ent.IsDir() || !filepath.IsLocal(ent.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(skillsDir, ent.Name(), "SKILL.md"))
		if err != nil || len(raw) == 0 {
			continue
		}
		for _, ch := range splitMarkdownSkill(ent.Name(), string(raw)) {
			sc := overlapScore(ch.Tokens, q)
			if sc <= 0 {
				continue
			}
			cands = append(cands, scored{
				hit: SkillSearchHit{
					ChunkID:   ch.ID,
					SkillName: ch.SkillName,
					Heading:   ch.Heading,
					Snippet:   trimRunes(ch.Body, skillSnippetMaxRunes),
					Score:     math.Round(sc*100) / 100,
				},
				score: sc,
			})
		}
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].hit.ChunkID < cands[j].hit.ChunkID
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]SkillSearchHit, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.hit)
	}
	return out
}

// overlapScore 与 scoreChunk 采用同一词元加权口径（长词元权重更高），
// 但不叠加赛道偏好——离线检索不知道题目赛道，只按文本相关性排序。
func overlapScore(tokens, query map[string]int) float64 {
	var sum float64
	for tok := range query {
		freq, ok := tokens[tok]
		if !ok {
			continue
		}
		w := 1.0
		if len(tok) >= 4 {
			w = 1.5
		}
		sum += w * (1 + math.Log1p(float64(freq)))
	}
	return sum
}
