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
			if !relevantMatch(ch.Tokens, q) {
				continue
			}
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

// relevantMatch 是相关性门槛，挡住「偶然 2-gram 重合」的噪声命中：
//  1. 命中任一 ASCII 强词元（≥3 字符，如 SSTI/UPX/pcap）即视为强信号直接放行——
//     技术关键词不是噪声；
//  2. 否则查询全是中文 2-gram，要求命中数 ≥2 且覆盖率 ≥1/3，避免「不存在」切出的
//     「存在」单 2-gram 偶然命中正文。
//
// 这样「不存在的词zzz」只共享一个「存在」2-gram，被丢弃；「协议分布」「pcap 流量」
// 「RSA 共模」等真正的领域查询仍稳定命中。
func relevantMatch(tokens, query map[string]int) bool {
	hit, asciiHit := 0, 0
	for tok := range query {
		if _, ok := tokens[tok]; !ok {
			continue
		}
		hit++
		if isASCIIWord(tok) && len(tok) >= 3 {
			asciiHit++
		}
	}
	if hit == 0 {
		return false
	}
	if asciiHit > 0 {
		return true
	}
	if len(query) == 1 {
		return hit == 1
	}
	if hit < 2 {
		return false
	}
	return float64(hit)/float64(len(query)) >= 1.0/3.0
}

// isASCIIWord 报告词元是否全为 ASCII 字母/数字（分词保留的技术关键词形态）。
func isASCIIWord(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}
