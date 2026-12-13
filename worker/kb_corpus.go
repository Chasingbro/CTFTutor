package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// kbCorpusMaxBytes 是离线静态语料文件的硬体积上限（M1 契约：≤32MB）。
const kbCorpusMaxBytes = 32 << 20

// KBCorpusEntry 是静态语料 JSONL 的单条记录（由 scripts/export_kb_corpus.go 导出，
// 只含 published kb_nodes 的白名单字段并经脱敏清洗）。
type KBCorpusEntry struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Category string   `json:"category"`
	Name     string   `json:"name"`
	Aliases  []string `json:"aliases,omitempty"`
	Content  string   `json:"content"`
}

// KBCorpusHit 是一条静态语料命中结果。
type KBCorpusHit struct {
	ID       string
	Kind     string
	Category string
	Name     string
	Snippet  string
	Score    float64
}

type kbDoc struct {
	entry       KBCorpusEntry
	titleTokens map[string]struct{}
	bodyTokens  map[string]struct{}
}

// KBCorpusIndex 是启动时一次性构建的只读内存倒排索引：零锁并发安全、毫秒级检索。
type KBCorpusIndex struct {
	docs    []kbDoc
	postings map[string][]int
	idf     map[string]float64
}

// LoadKBCorpus 从 JSONL 文件加载静态语料并构建只读内存倒排索引。
// 文件不存在返回 (nil, os.ErrNotExist)；超过 32MB 拒绝加载防止爆内存。
func LoadKBCorpus(path string) (*KBCorpusIndex, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("kb corpus path is a directory: %s", path)
	}
	if fi.Size() > kbCorpusMaxBytes {
		return nil, fmt.Errorf("kb corpus exceeds max size (%d > %d)", fi.Size(), kbCorpusMaxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []KBCorpusEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e KBCorpusEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue // 容忍个别脏行，不阻断整体加载
		}
		if strings.TrimSpace(e.Name) == "" && strings.TrimSpace(e.Content) == "" {
			continue
		}
		entries = append(entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return BuildKBCorpusIndex(entries), nil
}

// BuildKBCorpusIndex 从条目切片构建只读内存倒排索引（便于测试直接构造）。
func BuildKBCorpusIndex(entries []KBCorpusEntry) *KBCorpusIndex {
	idx := &KBCorpusIndex{
		docs:     make([]kbDoc, 0, len(entries)),
		postings: make(map[string][]int),
		idf:      make(map[string]float64),
	}
	for _, e := range entries {
		titleSrc := e.Name + " " + strings.Join(e.Aliases, " ") + " " + e.Category + " " + e.Kind
		titleToks := kbTokenize(titleSrc)
		bodyToks := kbTokenize(e.Content)
		docID := len(idx.docs)
		idx.docs = append(idx.docs, kbDoc{
			entry:       e,
			titleTokens: titleToks,
			bodyTokens:  bodyToks,
		})
		union := make(map[string]struct{}, len(titleToks)+len(bodyToks))
		for t := range titleToks {
			union[t] = struct{}{}
		}
		for t := range bodyToks {
			union[t] = struct{}{}
		}
		for t := range union {
			idx.postings[t] = append(idx.postings[t], docID)
		}
	}
	n := float64(len(idx.docs))
	for tok, list := range idx.postings {
		idx.idf[tok] = math.Log((n+1.0)/(float64(len(list))+1.0)) + 1.0
	}
	return idx
}

// Count 返回索引内条目总数。
func (idx *KBCorpusIndex) Count() int {
	if idx == nil {
		return 0
	}
	return len(idx.docs)
}

// Search 在只读倒排索引中检索最相关的 limit 条语料（并发安全）。
func (idx *KBCorpusIndex) Search(query string, limit int) []KBCorpusHit {
	if idx == nil || len(idx.docs) == 0 || limit <= 0 {
		return nil
	}
	qToks := kbTokenize(query)
	if len(qToks) == 0 {
		return nil
	}
	scores := make(map[int]float64)
	matched := make(map[int]int)
	for tok := range qToks {
		docIDs, ok := idx.postings[tok]
		if !ok {
			continue
		}
		w := idx.idf[tok]
		if strings.HasPrefix(tok, "cve-") {
			w *= 3.0 // CVE 编号高区分度加权
		}
		for _, id := range docIDs {
			d := idx.docs[id]
			mult := 1.0
			if _, inTitle := d.titleTokens[tok]; inTitle {
				mult = 2.0
			}
			scores[id] += w * mult
			matched[id]++
		}
	}
	if len(scores) == 0 {
		return nil
	}
	type scoredDoc struct {
		id    int
		score float64
	}
	cands := make([]scoredDoc, 0, len(scores))
	for id, sc := range scores {
		// 多词查询至少命中 1 个高权词或 ≥25% 词元，避免单字噪声刷屏。
		if len(qToks) >= 4 && matched[id] < 2 && sc < 4.0 {
			continue
		}
		cands = append(cands, scoredDoc{id: id, score: sc})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].id < cands[j].id
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]KBCorpusHit, 0, len(cands))
	for _, c := range cands {
		e := idx.docs[c.id].entry
		snippet := strings.TrimSpace(e.Content)
		if snippet == "" {
			snippet = e.Name
		}
		out = append(out, KBCorpusHit{
			ID:       e.ID,
			Kind:     e.Kind,
			Category: e.Category,
			Name:     e.Name,
			Snippet:  truncateRunes(snippet, 500),
			Score:    c.score,
		})
	}
	return out
}

// kbTokenize 提取 ASCII 词元（保留 CVE-YYYY-NNNN、下划线与连字符）+ CJK 2-gram。
func kbTokenize(text string) map[string]struct{} {
	out := make(map[string]struct{})
	lower := strings.ToLower(text)
	var asc strings.Builder
	var cjk []rune

	flushAsc := func() {
		if asc.Len() == 0 {
			return
		}
		tok := strings.Trim(asc.String(), "-_.")
		if len(tok) >= 2 {
			out[tok] = struct{}{}
			// 同时拆分连字符子词（如 use-after-free → use, after, free），兼顾精确与泛化。
			if strings.Contains(tok, "-") && !strings.HasPrefix(tok, "cve-") {
				for _, part := range strings.Split(tok, "-") {
					if len(part) >= 2 {
						out[part] = struct{}{}
					}
				}
			}
		}
		asc.Reset()
	}
	flushCJK := func() {
		if len(cjk) == 0 {
			return
		}
		if len(cjk) == 1 {
			out[string(cjk[0])] = struct{}{}
		} else {
			for i := 0; i < len(cjk)-1; i++ {
				out[string(cjk[i:i+2])] = struct{}{}
			}
		}
		cjk = cjk[:0]
	}

	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			asc.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushAsc()
			cjk = append(cjk, r)
		default:
			flushAsc()
			flushCJK()
		}
	}
	flushAsc()
	flushCJK()
	return out
}

// 脱敏正则：剥离真实 flag 字面量、私网 IP:port、URL 内嵌凭据、显式 token/key 赋值。
// 保留通用技术词（如 "token"、"password"、"secret"）以免破坏教学语义。
var (
	reFlagLiteral    = regexp.MustCompile(`(?i)\b(?:flag|ctf|cyberarena)\{[^}\s]{2,200}\}`)
	rePrivateIPPort  = regexp.MustCompile(`\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|127\.0\.0\.1):\d{2,5}\b`)
	reURLCred        = regexp.MustCompile(`(https?|socks5h?)://[^/\s:@]+:[^/\s@]+@`)
	reKeyPrefix      = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,})\b`)
	reEnvSecretValue = regexp.MustCompile(`(?i)\b((?:BENCHMARK_TOKEN|ARENA_SOLVER_TOKEN|API_KEY|SECRET_KEY|ACCESS_TOKEN)\s*[=:]\s*)([^\s"',;]{6,})`)
)

// SanitizeKBText 对导出的知识库文本执行二次脱敏（M1 脱敏红线）。
func SanitizeKBText(s string) string {
	s = reFlagLiteral.ReplaceAllString(s, "[REDACTED_FLAG]")
	s = reURLCred.ReplaceAllString(s, "${1}://[REDACTED_CRED]@")
	s = rePrivateIPPort.ReplaceAllString(s, "[REDACTED_ADDR]")
	s = reKeyPrefix.ReplaceAllString(s, "[REDACTED_SECRET]")
	s = reEnvSecretValue.ReplaceAllString(s, "${1}[REDACTED_SECRET]")
	return s
}
