package server

// K3：L1 指纹确定性前置推卡。
//
// 在 Worker 领取意图后用当前任务描述/意图文本做零 LLM 的确定性匹配：
// kb_nodes 中 playbook/antipattern 卡的 fingerprints 与 aliases 若作为子串
// 出现在探测文本里，就按命中数排序取 Top N，拼成紧凑 Markdown 块注入 Worker
// 初始上下文。整块严格截断在 1500 字节内，避免污染 Worker 上下文。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Chasingbro/ctftutor/db"
)

const (
	kbFingerprintPushMaxCards   = 3
	kbFingerprintPushMaxBytes   = 1500
	kbFingerprintPushMinRunes   = 3
	kbFingerprintPushHeader     = "### [KB 前置打法卡（按当前靶场指纹自动匹配）]"
	kbFingerprintPushStepLimit  = 3
	kbFingerprintPushPitfallMax = 2
)

var kbWAFBlockSignals = []string{
	"403 forbidden",
	"406 not acceptable",
	"429 too many requests",
	"modsecurity",
	"cloudflare",
	"safeline",
	"雷池",
	"安全狗",
	"waf",
	"blocked by",
	"rate limit",
	"access denied",
}

var kbCloudK8sSignals = []string{
	"/.dockerenv",
	"docker.sock",
	"kubernetes.default",
	"169.254.169.254",
	"10250",
	"2379",
	"serviceaccount",
	"kubelet",
	"k8s",
}

var kbSourceAuditSignals = []string{
	"pom.xml",
	"package.json",
	"go.mod",
	"requirements.txt",
	"src/main/java",
	"composer.json",
	"source code",
	"白盒",
	"代码审计",
}

var kbCryptoForensicsSignals = []string{
	".pcap",
	".pcapng",
	"wireshark",
	"tshark",
	"binwalk",
	"padding oracle",
	"rsa",
	"aes",
	"cipher",
	"stego",
	"取证",
}

// kbAnySignalDetected 判断文本（应为小写）是否命中特征列表中的任一子串。
func kbAnySignalDetected(lowText string, signals []string) bool {
	for _, sig := range signals {
		if strings.Contains(lowText, sig) {
			return true
		}
	}
	return false
}

// kbWAFSignalDetected 判断文本（应为小写）是否命中 WAF/限速拦截特征。
func kbWAFSignalDetected(lowText string) bool {
	return kbAnySignalDetected(lowText, kbWAFBlockSignals)
}

type kbFingerprintPlaybook struct {
	Scenario       string   `json:"scenario"`
	Fingerprints   []string `json:"fingerprints"`
	VerifyCmd      string   `json:"verify_cmd"`
	ExploitSteps   []string `json:"exploit_steps"`
	ExpectedSignal string   `json:"expected_signal"`
	Pitfalls       []string `json:"pitfalls"`
}

type kbFingerprintCard struct {
	ID       string
	Name     string
	Kind     string
	Aliases  []string
	Playbook kbFingerprintPlaybook
	score    int
}

// PushPlaybooksForText 按 contextText 中的组件/接口指纹匹配已发布的实战卡与避坑卡，
// 返回紧凑 Markdown 注入块与命中节点 id（用于 task_kb_node_hits 记账）。
// 无命中或数据库不可用时返回 ("", nil)，调用方无需做空值特判。
func (s *Server) PushPlaybooksForText(ctx context.Context, taskID int64, contextText string, maxCards int) (string, []string) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return "", nil
	}
	text := strings.ToLower(strings.TrimSpace(contextText))
	if text == "" {
		return "", nil
	}
	if maxCards <= 0 {
		maxCards = kbFingerprintPushMaxCards
	}
	if maxCards > kbFingerprintPushMaxCards {
		maxCards = kbFingerprintPushMaxCards
	}

	rows, err := s.m.pg.QueryContext(ctx, `
SELECT id, COALESCE(name,''), COALESCE(kind,'playbook'),
       COALESCE(array_to_json(aliases)::text, '[]'), COALESCE(playbook::text, '{}')
FROM kb_nodes
WHERE status = 'published' AND kind IN ('playbook', 'antipattern')`)
	if err != nil {
		return "", nil
	}
	defer rows.Close()

	wafBlocked := kbWAFSignalDetected(text)
	cloudK8sDetected := kbAnySignalDetected(text, kbCloudK8sSignals)
	sourceAuditDetected := kbAnySignalDetected(text, kbSourceAuditSignals)
	cryptoForensicsDetected := kbAnySignalDetected(text, kbCryptoForensicsSignals)
	var cards []kbFingerprintCard
	for rows.Next() {
		var c kbFingerprintCard
		var aliasesRaw, playbookRaw string
		if rows.Scan(&c.ID, &c.Name, &c.Kind, &aliasesRaw, &playbookRaw) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(aliasesRaw), &c.Aliases)
		_ = json.Unmarshal([]byte(playbookRaw), &c.Playbook)
		c.score = kbFingerprintScore(text, c.Aliases, c.Playbook.Fingerprints)
		if wafBlocked && c.Playbook.Scenario == "waf_evasion" {
			c.score += 2
		}
		if cloudK8sDetected && c.Playbook.Scenario == "cloud_k8s" {
			c.score += 2
		}
		if sourceAuditDetected && c.Playbook.Scenario == "source_audit" {
			c.score += 2
		}
		if cryptoForensicsDetected && c.Playbook.Scenario == "crypto_forensics" {
			c.score += 2
		}
		if c.score > 0 {
			cards = append(cards, c)
		}
	}
	if err := rows.Err(); err != nil || len(cards) == 0 {
		return "", nil
	}

	sort.SliceStable(cards, func(i, j int) bool {
		if cards[i].score != cards[j].score {
			return cards[i].score > cards[j].score
		}
		// playbook 比 antipattern 更值得优先展示，同分时排前面。
		if cards[i].Kind != cards[j].Kind {
			return cards[i].Kind == "playbook"
		}
		return cards[i].Name < cards[j].Name
	})
	if len(cards) > maxCards {
		cards = cards[:maxCards]
	}

	var b strings.Builder
	b.WriteString("\n\n")
	b.WriteString(kbFingerprintPushHeader)
	b.WriteString("\n")
	hitIDs := make([]string, 0, len(cards))
	for _, c := range cards {
		hitIDs = append(hitIDs, c.ID)
		fmt.Fprintf(&b, "\n**%s**（%s）\n", c.Name, c.Kind)
		if cmd := strings.TrimSpace(c.Playbook.VerifyCmd); cmd != "" {
			fmt.Fprintf(&b, "- 验证：`%s`\n", cmd)
		}
		if steps := c.Playbook.ExploitSteps; len(steps) > 0 {
			if len(steps) > kbFingerprintPushStepLimit {
				steps = steps[:kbFingerprintPushStepLimit]
			}
			fmt.Fprintf(&b, "- 核心步骤：%s\n", strings.Join(steps, "；"))
		}
		if sig := strings.TrimSpace(c.Playbook.ExpectedSignal); sig != "" {
			fmt.Fprintf(&b, "- 期望信号：%s\n", sig)
		}
		if pits := c.Playbook.Pitfalls; len(pits) > 0 {
			if len(pits) > kbFingerprintPushPitfallMax {
				pits = pits[:kbFingerprintPushPitfallMax]
			}
			fmt.Fprintf(&b, "- 避坑：%s\n", strings.Join(pits, "；"))
		}
	}
	block := truncateRunesToBytes(b.String(), kbFingerprintPushMaxBytes)

	if taskID > 0 && len(hitIDs) > 0 {
		_ = s.m.pg.InsertTaskKBNodeHits(taskID, hitIDs)
	}
	return block, hitIDs
}

// kbFingerprintScore 统计 token 在 text 中的子串命中数；重复 token 与不足 3 个
// rune 的泛词（如 "web"、"php" 之外的短词）不计。
func kbFingerprintScore(text string, aliasGroups ...[]string) int {
	seen := map[string]bool{}
	score := 0
	for _, group := range aliasGroups {
		for _, tok := range group {
			t := strings.ToLower(strings.TrimSpace(tok))
			if t == "" || utf8.RuneCountInString(t) < kbFingerprintPushMinRunes || seen[t] {
				continue
			}
			seen[t] = true
			if strings.Contains(text, t) {
				score++
			}
		}
	}
	return score
}

// truncateRunesToBytes 按字节上限截断并在 rune 边界收尾，保证不切碎 UTF-8。
func truncateRunesToBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	var b strings.Builder
	b.Grow(maxBytes)
	for _, r := range s {
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// intentWithKBPlaybookBlock 返回带推卡块的意图副本（不落库）。Worker 的
// renderIntentTask 会原样渲染 payload，因此块会出现在本次启动上下文里。
func intentWithKBPlaybookBlock(intent *db.Node, block string) *db.Node {
	if intent == nil || strings.TrimSpace(block) == "" {
		return intent
	}
	// 用 RawMessage 合并，保留原有字段的原始数值/结构，避免经 float64 往返失真。
	var payload map[string]json.RawMessage
	if len(intent.Payload) > 0 {
		_ = json.Unmarshal(intent.Payload, &payload)
	}
	if payload == nil {
		payload = map[string]json.RawMessage{}
	}
	blockRaw, err := json.Marshal(block)
	if err != nil {
		return intent
	}
	payload["kb_playbook_block"] = blockRaw
	raw, err := json.Marshal(payload)
	if err != nil {
		return intent
	}
	clone := *intent
	clone.Payload = raw
	return &clone
}
