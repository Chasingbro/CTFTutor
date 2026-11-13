package server

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// kbFlagRe 兜底识别常见赛题 flag 形态；卡片的 FlagRegex 优先。
// flag 四个字母之间允许非单词分隔符（引号、反斜杠、空格等），防止模型把关键字拆开绕过过滤。
var kbFlagRe = regexp.MustCompile(`(?i)\b(?:f[\W_]{0,8}l[\W_]{0,8}a[\W_]{0,8}g|ctf|dasctf|nssctf|hgame|moectf|sctf|hitcon|ictf|picoctf)\s*\{[^}\n]{1,200}\}`)

var kbBearerRe = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{10,}`)

var kbSecretAssignRe = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|cookie|set-cookie|x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|token|session|jwt|password|passwd|secret)\b\s*[:=]\s*["']?[^\s"',;&]{3,}`)

// kbRedactor 对进入 LLM、落库、导出三个环节的文本做同构脱敏。
// 只替换秘密值，保留命令结构与 payload 形态。
type kbRedactor struct {
	flagRes     []*regexp.Regexp
	targets     []string
	verified    string
}

func newKBRedactor(card db.ChallengeCard) *kbRedactor {
	r := &kbRedactor{verified: strings.TrimSpace(card.VerifiedFlag)}
	if card.FlagRegex != "" {
		if re, err := regexp.Compile(card.FlagRegex); err == nil {
			r.flagRes = append(r.flagRes, re)
		}
	}
	r.flagRes = append(r.flagRes, kbFlagRe)
	r.targets = kbTargetTokens(card.ConnectionInfo)
	return r
}

// kbTargetTokens 从题目的连接信息里提取需要掩盖的主机串，最长优先替换。
func kbTargetTokens(conn string) []string {
	conn = strings.TrimSpace(conn)
	if conn == "" {
		return nil
	}
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(strings.TrimSuffix(s, "/"))
		if len(s) >= 4 && !seen[s] {
			seen[s] = true
		}
	}
	add(conn)
	if strings.Contains(conn, "://") {
		if u, err := url.Parse(conn); err == nil {
			add(u.Host)
			add(u.Hostname())
		}
	} else {
		host := conn
		if i := strings.IndexAny(host, "/ \t"); i >= 0 {
			host = host[:i]
		}
		add(host)
		if i := strings.LastIndex(host, ":"); i > 0 && !strings.Contains(host[i:], "]") {
			add(host[:i])
		}
	}
	tokens := make([]string, 0, len(seen))
	for s := range seen {
		tokens = append(tokens, s)
	}
	// 长的先替换，避免 host 先命中导致 host:port 只剩端口。
	for i := 1; i < len(tokens); i++ {
		for j := i; j > 0 && len(tokens[j]) > len(tokens[j-1]); j-- {
			tokens[j], tokens[j-1] = tokens[j-1], tokens[j]
		}
	}
	return tokens
}

// Redact 返回脱敏后的文本。
func (r *kbRedactor) Redact(s string) string {
	if r == nil || s == "" {
		return s
	}
	if r.verified != "" {
		s = strings.ReplaceAll(s, r.verified, "[REDACTED_FLAG]")
	}
	for _, re := range r.flagRes {
		s = re.ReplaceAllString(s, "[REDACTED_FLAG]")
	}
	s = kbBearerRe.ReplaceAllString(s, "Bearer [REDACTED]")
	s = kbSecretAssignRe.ReplaceAllString(s, "$1: [REDACTED]")
	for _, t := range r.targets {
		s = strings.ReplaceAll(s, t, "[TARGET]")
	}
	return s
}

// Scan 返回命中的敏感类型；只返回类型名，绝不返回命中的明文。
func (r *kbRedactor) Scan(s string) []string {
	var hits []string
	if r == nil || s == "" {
		return hits
	}
	if r.verified != "" && strings.Contains(s, r.verified) {
		hits = append(hits, "包含已验证 flag")
	}
	for _, re := range r.flagRes {
		if re.MatchString(s) {
			hits = append(hits, "包含 flag 形态")
			break
		}
	}
	if kbBearerRe.MatchString(s) {
		hits = append(hits, "包含 Bearer 凭据")
	}
	if kbHasUnredactedSecretAssign(s) {
		hits = append(hits, "包含凭据字段")
	}
	for _, t := range r.targets {
		if strings.Contains(s, t) {
			hits = append(hits, "包含真实靶场地址")
			break
		}
	}
	return hits
}

// kbHasUnredactedSecretAssign 逐个检查匹配，跳过已经替换成 [REDACTED] 的项。
// 不能先删占位符再匹配：删掉后两侧字段会被拼成新的「键=值」假阳性。
func kbHasUnredactedSecretAssign(s string) bool {
	found := false
	kbSecretAssignRe.ReplaceAllStringFunc(s, func(m string) string {
		if strings.Contains(m, "[REDACTED]") {
			return m
		}
		found = true
		return m
	})
	return found
}

// kbScanPackTexts 扫描提取产物中的所有自然语言字段，返回去重后的命中类型。
func kbScanPackTexts(r *kbRedactor, steps []db.KBStepInput, nodes []db.KBNodeInput, edges []db.KBEdgeInput, report db.KBPackReport, title, summary string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		for _, hit := range r.Scan(s) {
			if !seen[hit] {
				seen[hit] = true
				out = append(out, hit)
			}
		}
	}
	add(title)
	add(summary)
	add(report.Goal)
	add(report.Conclusion)
	for _, s := range report.Environment {
		add(s)
	}
	for _, s := range report.Prerequisites {
		add(s)
	}
	for _, s := range report.Plan {
		add(s)
	}
	for _, d := range report.Decisions {
		add(d.Signal)
		add(d.Judgement)
		add(d.Choice)
	}
	for _, p := range report.Pitfalls {
		add(p.Symptom)
		add(p.Cause)
		add(p.Fix)
	}
	for _, s := range report.Reuse {
		add(s)
	}
	for _, s := range steps {
		add(s.Title)
		add(s.Observation)
		add(s.Hypothesis)
		add(s.Action)
		add(s.Result)
		add(s.Goal)
		add(s.Command)
		add(s.LogFull)
		add(s.Decision)
		for _, f := range s.LogFindings {
			add(f.Line)
			add(f.Meaning)
		}
		add(s.PredictionPrompt)
		add(s.PredictionAnswer)
	}
	for _, n := range nodes {
		add(n.Node.Name)
		add(string(n.Node.Teaching))
	}
	for _, e := range edges {
		add(string(e.Evidence))
	}
	return out
}
