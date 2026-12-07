package engine

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// DefaultMaxReflections 是单个分支最多触发 CRAKEN 自反思技能检索的次数。
const DefaultMaxReflections = 3

// DefaultHintMaxRunes 限制单次注入的提示字符数，防止上下文膨胀。
const DefaultHintMaxRunes = 900

// SkillChunk 是从 skills/*/SKILL.md 切分出的单条攻防技巧片段。
type SkillChunk struct {
	ID        string
	SkillName string
	Heading   string
	Body      string
	Tokens    map[string]int
}

// ReflectionMatch 描述一次 CRAKEN 检索命中的结果与来源证据。
type ReflectionMatch struct {
	ChunkID   string  `json:"chunk_id"`
	SkillName string  `json:"skill_name"`
	Heading   string  `json:"heading"`
	Score     float64 `json:"score"`
	HintText  string  `json:"hint_text"`
}

// SkillHintProvider 实现 CRAKEN 范式的确定性自反思技能检索（零外部向量库依赖）。
// 它扫描本地 skills/ 目录的攻防手册，结合赛道策略加权与词元/术语相关性，
// 在子 Agent 连续卡壳时动态注入未曾使用过的高相关技巧。
type SkillHintProvider struct {
	mu             sync.Mutex
	skillsDir      string
	chunks         []SkillChunk
	loaded         bool
	maxReflections int
	topK           int
	maxRunes       int
	usedByScope    map[string]map[string]bool
	countByScope   map[string]int
}

// SkillHintOption 配置 SkillHintProvider 的参数。
type SkillHintOption func(*SkillHintProvider)

// WithMaxReflections 设置单个分支/作用域的最大反思注入次数。
func WithMaxReflections(n int) SkillHintOption {
	return func(p *SkillHintProvider) {
		if n > 0 {
			p.maxReflections = n
		}
	}
}

// WithTopK 设置单次检索合并的最大片段数。
func WithTopK(k int) SkillHintOption {
	return func(p *SkillHintProvider) {
		if k > 0 {
			p.topK = k
		}
	}
}

// WithMaxHintRunes 设置单次返回提示的最大字符长度。
func WithMaxHintRunes(n int) SkillHintOption {
	return func(p *SkillHintProvider) {
		if n > 0 {
			p.maxRunes = n
		}
	}
}

// NewSkillHintProvider 创建一个基于本地 skills/ 目录的 CRAKEN 提示提供器。
func NewSkillHintProvider(skillsDir string, opts ...SkillHintOption) *SkillHintProvider {
	p := &SkillHintProvider{
		skillsDir:      strings.TrimSpace(skillsDir),
		maxReflections: DefaultMaxReflections,
		topK:           2,
		maxRunes:       DefaultHintMaxRunes,
		usedByScope:    make(map[string]map[string]bool),
		countByScope:   make(map[string]int),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// SuggestHint 实现 engine.HintProvider 接口（按 taskID+strategy 作用域去重）。
func (p *SkillHintProvider) SuggestHint(ctx context.Context, taskID int64, strategy Strategy, stallSummary string) (string, error) {
	scope := fmt.Sprintf("task:%d:%s", taskID, strategy)
	matches, text, err := p.SuggestForBranch(ctx, scope, strategy, stallSummary)
	if err != nil || len(matches) == 0 {
		return "", err
	}
	return text, nil
}

// SuggestForBranch 按指定分支作用域执行 CRAKEN 检索，返回命中的结构化来源和拼接后的提示文本。
func (p *SkillHintProvider) SuggestForBranch(ctx context.Context, scopeKey string, strategy Strategy, stallSummary string) ([]ReflectionMatch, string, error) {
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.loaded {
		p.loadLocked()
	}
	if len(p.chunks) == 0 {
		return nil, "", nil
	}
	if scopeKey == "" {
		scopeKey = string(strategy)
	}
	if p.countByScope[scopeKey] >= p.maxReflections {
		return nil, "", nil
	}

	used := p.usedByScope[scopeKey]
	if used == nil {
		used = make(map[string]bool)
		p.usedByScope[scopeKey] = used
	}

	queryTokens := tokenizeText(stallSummary)
	type scored struct {
		chunk SkillChunk
		score float64
	}
	var candidates []scored

	for _, ch := range p.chunks {
		if used[ch.ID] {
			continue
		}
		sc := scoreChunk(ch, strategy, queryTokens)
		if sc <= 0 {
			continue
		}
		candidates = append(candidates, scored{chunk: ch, score: sc})
	}

	if len(candidates) == 0 {
		return nil, "", nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].chunk.ID < candidates[j].chunk.ID
	})

	limit := p.topK
	if limit > len(candidates) {
		limit = len(candidates)
	}

	matches := make([]ReflectionMatch, 0, limit)
	var sb strings.Builder
	sb.WriteString("【CRAKEN 自反思技能检索提示】针对当前卡点，建议尝试以下高相关攻防思路：\n")
	for i := 0; i < limit; i++ {
		c := candidates[i]
		used[c.chunk.ID] = true
		snippet := trimRunes(c.chunk.Body, p.maxRunes/limit)
		matches = append(matches, ReflectionMatch{
			ChunkID:   c.chunk.ID,
			SkillName: c.chunk.SkillName,
			Heading:   c.chunk.Heading,
			Score:     math.Round(c.score*100) / 100,
			HintText:  snippet,
		})
		fmt.Fprintf(&sb, "- [%s / %s] %s\n", c.chunk.SkillName, c.chunk.Heading, snippet)
	}
	p.countByScope[scopeKey]++

	return matches, trimRunes(strings.TrimSpace(sb.String()), p.maxRunes+180), nil
}

// ReflectionCount 返回指定分支已触发的反思次数。
func (p *SkillHintProvider) ReflectionCount(scopeKey string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.countByScope[scopeKey]
}

// ChunkCount 返回已索引的知识片段总数。
func (p *SkillHintProvider) ChunkCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.loaded {
		p.loadLocked()
	}
	return len(p.chunks)
}

func (p *SkillHintProvider) loadLocked() {
	p.loaded = true
	if p.skillsDir == "" {
		return
	}
	entries, err := os.ReadDir(p.skillsDir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		skillName := ent.Name()
		mdPath := filepath.Join(p.skillsDir, skillName, "SKILL.md")
		raw, err := os.ReadFile(mdPath)
		if err != nil || len(raw) == 0 {
			continue
		}
		p.chunks = append(p.chunks, splitMarkdownSkill(skillName, string(raw))...)
	}
}

func splitMarkdownSkill(skillName, content string) []SkillChunk {
	// 去除 YAML frontmatter
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "---") {
		if idx := strings.Index(trimmed[3:], "\n---"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[3+idx+4:])
		}
	}

	lines := strings.Split(trimmed, "\n")
	var chunks []SkillChunk
	curHeading := "概览"
	var buf []string
	seq := 0

	flush := func() {
		body := strings.TrimSpace(strings.Join(buf, "\n"))
		buf = nil
		if len([]rune(body)) < 24 {
			return
		}
		seq++
		// 压缩多余空行
		compact := strings.Join(strings.Fields(body), " ")
		chunks = append(chunks, SkillChunk{
			ID:        fmt.Sprintf("%s#%d", skillName, seq),
			SkillName: skillName,
			Heading:   curHeading,
			Body:      compact,
			Tokens:    tokenizeText(skillName + " " + curHeading + " " + compact),
		})
	}

	for _, line := range lines {
		st := strings.TrimSpace(line)
		if strings.HasPrefix(st, "## ") || strings.HasPrefix(st, "### ") {
			flush()
			curHeading = strings.TrimSpace(strings.TrimLeft(st, "#"))
			continue
		}
		if strings.HasPrefix(st, "# ") {
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return chunks
}

func strategySkillBoost(strategy Strategy, skillName string) float64 {
	name := strings.ToLower(skillName)
	switch strategy {
	case StrategyWeb:
		if strings.Contains(name, "web") {
			return 2.5
		}
	case StrategyPwnRev:
		if strings.Contains(name, "pwn") || strings.Contains(name, "rev") {
			return 2.5
		}
	case StrategyCrypto:
		if strings.Contains(name, "crypto") {
			return 2.5
		}
	case StrategyMiscForensics:
		if strings.Contains(name, "misc") || strings.Contains(name, "forensic") {
			return 2.5
		}
	case StrategyRecon:
		if strings.Contains(name, "intel") || strings.Contains(name, "web") {
			return 1.5
		}
		return 1.0
	}
	if strings.Contains(name, "intel") {
		return 0.6
	}
	return 0.2
}

func scoreChunk(ch SkillChunk, strategy Strategy, queryTokens map[string]int) float64 {
	boost := strategySkillBoost(strategy, ch.SkillName)
	if len(queryTokens) == 0 {
		if boost >= 1.0 {
			return boost
		}
		return 0
	}
	var overlap float64
	for tok := range queryTokens {
		if freq, ok := ch.Tokens[tok]; ok {
			weight := 1.0
			if len(tok) >= 4 {
				weight = 1.5
			}
			overlap += weight * (1.0 + math.Log1p(float64(freq)))
		}
	}
	if overlap == 0 && boost < 2.0 {
		return 0
	}
	return overlap + boost
}

// tokenizeText 提取中英文关键词（ASCII 词元 + 中文 2-gram），用于轻量确定性匹配。
func tokenizeText(s string) map[string]int {
	out := make(map[string]int)
	var asciiBuf strings.Builder
	var cjkRunes []rune

	flushASCII := func() {
		if asciiBuf.Len() >= 2 {
			tok := strings.ToLower(asciiBuf.String())
			if !isStopToken(tok) {
				out[tok]++
			}
		}
		asciiBuf.Reset()
	}
	flushCJK := func() {
		for i := 0; i+1 < len(cjkRunes); i++ {
			out[string(cjkRunes[i:i+2])]++
		}
		cjkRunes = cjkRunes[:0]
	}

	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			asciiBuf.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkRunes = append(cjkRunes, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func isStopToken(tok string) bool {
	switch tok {
	case "the", "and", "for", "with", "from", "that", "this", "have", "not", "are", "you", "use", "can", "all", "http", "https":
		return true
	default:
		return false
	}
}

func trimRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
