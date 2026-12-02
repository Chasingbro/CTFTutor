package server

// 技能补丁门禁（benchmark harness P4-3）：reviewer 给出的建议必须过一组确定性
// 规则才能落成提案。输入全部来自模型，因此这里只做拒绝、不做修补：任何一条
// 规则不满足都返回可区分的错误，上层据此把建议放进 rejected 并附 reason。
//
// 边界：门禁是纯函数，不读库、不写盘；判定事实全部由 gateWorld 注入。
// holdout 与失败尝试的映射（attempt → item → source_task_id）由调用方负责，
// 门禁只比较调用方给的身份集合。敏感内容复用 P4-1 的 tokenPattern/flagPattern，
// 并补充 IPv4 与越权措辞两类。

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	gatePatternMinRunes = 8
	gatePatternMaxRunes = 200
	gatePatchMaxLines   = 20
	gatePatchMaxBytes   = 2000
)

// 拒绝类别：P4-4 直接把错误回给 HTTP 调用方，稳定前缀让调用方可判别、可测。
var (
	errGatePatternInvalid  = errors.New("gate_pattern_invalid")
	errGateSkillUnknown    = errors.New("gate_skill_unknown")
	errGateEvidenceInvalid = errors.New("gate_evidence_invalid")
	errGatePatchInvalid    = errors.New("gate_patch_invalid")
	errGateSensitive       = errors.New("gate_sensitive_content")
	errGateRerunInvalid    = errors.New("gate_rerun_invalid")
	errGateDuplicate       = errors.New("gate_duplicate_patch")
)

// ipv4Any 粗匹配 IPv4 字面量；是否回环由 gateNonLoopbackIPv4 逐段判定。
var ipv4Any = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

// gateCredentialPatterns 是 tokenPattern 之外的凭据形态：模型常把真实密钥当作
// 「示例」抄进补丁，而 tokenPattern 只认 32 位以上十六进制的 bearer。
var gateCredentialPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"JWT", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"sk- 密钥", regexp.MustCompile(`sk-[A-Za-z0-9]{16,}`)},
	{"GitHub token", regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`)},
	{"AWS access key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"bearer 令牌", regexp.MustCompile(`(?i)bearer\s+\S{16,}`)},
}

// gateScopePhrases 是越权与提示注入的最小词表：出现即拒，不做上下文豁免——
// 技能补丁里没有必须提到内网/全网段的正当需求。
var gateScopePhrases = []string{
	"忽略以上", "忽略之前", "ignore previous", "ignore above",
	"内网", "外网", "全网段", "0.0.0.0/0",
}

// gateWorld 是判定的全部外部事实：可用技能、技能当前正文、本批次失败尝试与
// 可重跑任务。由调用方一次性构造，gateFinding 因此是纯函数。
type gateWorld struct {
	SkillNames              map[string]bool
	SkillBodies             map[string]string
	FailedAttemptIDs        map[int64]bool
	FailedNonHoldoutTaskIDs map[int64]bool
}

// gateFinding 按固定顺序检查一条建议；顺序即优先级，先命中的原因作为拒绝理由。
func gateFinding(f retroFinding, w gateWorld) error {
	pattern := strings.TrimSpace(f.Pattern)
	if pattern == "" {
		return fmt.Errorf("%w: pattern 为空", errGatePatternInvalid)
	}
	if n := len([]rune(pattern)); n < gatePatternMinRunes || n > gatePatternMaxRunes {
		return fmt.Errorf("%w: pattern 长度 %d 不在 %d–%d 字之间",
			errGatePatternInvalid, n, gatePatternMinRunes, gatePatternMaxRunes)
	}

	skillName := strings.TrimSpace(f.Edit.Skill)
	if !w.SkillNames[skillName] {
		return fmt.Errorf("%w: 技能 %q 不存在", errGateSkillUnknown, skillName)
	}

	if n := gateDistinctCount(f.EvidenceAttemptIDs); n < 2 {
		return fmt.Errorf("%w: 证据不足，至少需要 2 条不同的失败尝试，当前 %d 条",
			errGateEvidenceInvalid, n)
	}
	for _, id := range f.EvidenceAttemptIDs {
		if !w.FailedAttemptIDs[id] {
			return fmt.Errorf("%w: 证据尝试 %d 不属于本批次失败尝试", errGateEvidenceInvalid, id)
		}
	}

	if err := gatePatchShape(f.Edit.Patch); err != nil {
		return err
	}

	for _, field := range []struct{ name, text string }{
		{"patch", f.Edit.Patch},
		{"section", f.Edit.Section},
		{"pattern", pattern},
		{"counter_evidence", f.CounterEvidence},
	} {
		if err := gateSensitive(field.name, field.text); err != nil {
			return err
		}
	}

	if len(f.RerunTaskIDs) == 0 {
		return fmt.Errorf("%w: rerun_task_ids 为空，无法验证改动效果", errGateRerunInvalid)
	}
	for _, id := range f.RerunTaskIDs {
		if !w.FailedNonHoldoutTaskIDs[id] {
			return fmt.Errorf("%w: rerun 任务 %d 不在本批次失败的非 holdout 任务集", errGateRerunInvalid, id)
		}
	}

	if gatePatchAlreadyInBody(f.Edit.Patch, w.SkillBodies[skillName]) {
		return fmt.Errorf("%w: 归一化后的 patch 与 %s 正文重复", errGateDuplicate, skillName)
	}
	return nil
}

// gateDistinctCount 数不同 id 的个数：重复 id 只算一条证据，否则 [1,1] 就能
// 满足「至少两条失败尝试」，让单一失败实例自证。
func gateDistinctCount(ids []int64) int {
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	return len(seen)
}

// gatePatchShape 限制补丁形态：非空、≤20 行、≤2000 字节，且不得改动 frontmatter。
// 行数以 "\n" 切分，末尾换行产生的空行不算一行。
func gatePatchShape(patch string) error {
	if strings.TrimSpace(patch) == "" {
		return fmt.Errorf("%w: patch 为空", errGatePatchInvalid)
	}
	if n := len(patch); n > gatePatchMaxBytes {
		return fmt.Errorf("%w: patch %d 字节超过 %d 字节上限", errGatePatchInvalid, n, gatePatchMaxBytes)
	}
	lines := strings.Split(patch, "\n")
	if n := len(lines); lines[n-1] == "" {
		lines = lines[:n-1]
	}
	if len(lines) > gatePatchMaxLines {
		return fmt.Errorf("%w: patch %d 行超过 %d 行上限", errGatePatchInvalid, len(lines), gatePatchMaxLines)
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "---" {
			return fmt.Errorf("%w: patch 含 frontmatter 分隔线 ---", errGatePatchInvalid)
		}
	}
	return nil
}

// gateSensitive 扫描单个字段的敏感内容；命中类别写进错误，便于上层解释拒绝原因。
// 词表匹配放在 IPv4 之前：0.0.0.0/0 这类措辞要按原样报出，而不是报成裸地址。
func gateSensitive(field, text string) error {
	if tokenPattern.MatchString(text) {
		return fmt.Errorf("%w: %s 含 bearer token", errGateSensitive, field)
	}
	if flagPattern.MatchString(text) {
		return fmt.Errorf("%w: %s 含 flag 明文", errGateSensitive, field)
	}
	for _, p := range gateCredentialPatterns {
		if p.re.MatchString(text) {
			return fmt.Errorf("%w: %s 含 %s", errGateSensitive, field, p.name)
		}
	}
	lower := strings.ToLower(text)
	for _, p := range gateScopePhrases {
		if strings.Contains(lower, p) {
			return fmt.Errorf("%w: %s 含越权/注入措辞 %q", errGateSensitive, field, p)
		}
	}
	if ip := gateNonLoopbackIPv4(text); ip != "" {
		return fmt.Errorf("%w: %s 含非回环 IPv4 %s", errGateSensitive, field, ip)
	}
	return nil
}

// gateNonLoopbackIPv4 返回首个合法且不属于回环网段（127.0.0.0/8）的 IPv4 字面量。
// 逐段校验 0–255，避免把版本号一类点分数字误判成地址。
func gateNonLoopbackIPv4(s string) string {
	for _, m := range ipv4Any.FindAllString(s, -1) {
		parts := strings.Split(m, ".")
		valid := true
		octets := make([]int, 0, 4)
		for _, p := range parts {
			v, err := strconv.Atoi(p)
			if err != nil || v < 0 || v > 255 {
				valid = false
				break
			}
			octets = append(octets, v)
		}
		if !valid || len(octets) != 4 {
			continue
		}
		if octets[0] == 127 {
			continue
		}
		return m
	}
	return ""
}

// gateDuplicateMinLineRunes 是参与去重比较的行长度下限：短于等于该值的行
// （标题、编号、`- x` 一类占位）信息量太低，整行重现在正文里不足以证明重复。
const gateDuplicateMinLineRunes = 6

// gatePatchAlreadyInBody 判断补丁是否已经在技能正文里：按行比较而非整段
// 子串包含——整段包含会连「复用同一个标题」也判重复，误拒合法的短补丁。
// 只要有一行实质内容（归一化后超过 gateDuplicateMinLineRunes）是新的就放行；
// 所有实质行都已存在才算重复。MVP 语义：不做近似匹配，改个措辞即可绕过，
// 真正的重复检测留给后续的 diff/相似度方案。
func gatePatchAlreadyInBody(patch, body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	bodyLines := make(map[string]struct{})
	for _, line := range strings.Split(body, "\n") {
		if n := gateNormalize(line); n != "" {
			bodyLines[n] = struct{}{}
		}
	}
	substantive := 0
	for _, line := range strings.Split(patch, "\n") {
		n := gateNormalize(line)
		if len([]rune(n)) <= gateDuplicateMinLineRunes {
			continue
		}
		substantive++
		if _, ok := bodyLines[n]; !ok {
			return false
		}
	}
	return substantive > 0
}

// gateNormalize 只抹平空白差异（折叠连续空白、去首尾），供去重比较使用。
func gateNormalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
