package server

// 技能补丁门禁（benchmark harness P4-3）：reviewer 给出的建议必须过一组确定性
// 规则才能落成提案。输入全部来自模型，因此这里只做拒绝、不做修补：任何一条
// 规则不满足都返回可区分的错误，上层据此把建议放进 rejected 并附 reason。
//
// 边界：门禁不读库、不写盘（buildGateWorld 例外，它只读取事实）；敏感内容
// 复用 P4-1 的 tokenPattern/flagPattern，并补充 IPv4 与越权措辞两类。

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/skill"
	"github.com/Chasingbro/ctftutor/db"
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

	if len(f.EvidenceAttemptIDs) < 2 {
		return fmt.Errorf("%w: 证据不足，至少需要 2 条失败尝试，当前 %d 条",
			errGateEvidenceInvalid, len(f.EvidenceAttemptIDs))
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

	if body := gateNormalize(w.SkillBodies[skillName]); body != "" {
		if strings.Contains(body, gateNormalize(f.Edit.Patch)) {
			return fmt.Errorf("%w: 归一化后的 patch 与 %s 正文重复", errGateDuplicate, skillName)
		}
	}
	return nil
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

// gateNormalize 只抹平空白差异（折叠连续空白、去首尾），供去重比较使用。
func gateNormalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// buildGateWorld 从数据库与技能目录装配判定事实。holdout 任务由调用方给出：
// 语料层的 holdout 划分不落库，门禁不能自行推断。技能名同时登记 frontmatter
// name（prompt 里展示的名字）与目录名（落盘时的名字），避免同一技能被误拒。
func buildGateWorld(pg *db.DB, batchID int64, skillDir string, holdoutTaskIDs map[int64]bool) (gateWorld, error) {
	w := gateWorld{
		SkillNames:              map[string]bool{},
		SkillBodies:             map[string]string{},
		FailedAttemptIDs:        map[int64]bool{},
		FailedNonHoldoutTaskIDs: map[int64]bool{},
	}
	dir := strings.TrimSpace(skillDir)
	if dir == "" {
		return w, errors.New("门禁世界：技能目录未配置")
	}
	root := filepath.Clean(dir)
	reg, err := skill.LoadDir(dir)
	if err != nil {
		return w, fmt.Errorf("门禁世界：读取技能目录: %w", err)
	}
	for _, sk := range reg.List() {
		if sk.Name != "" {
			w.SkillNames[sk.Name] = true
			w.SkillBodies[sk.Name] = sk.Instructions
		}
		if sk.Dir == "" || filepath.Clean(sk.Dir) == root {
			continue
		}
		if base := filepath.Base(sk.Dir); base != "" {
			w.SkillNames[base] = true
			w.SkillBodies[base] = sk.Instructions
		}
	}
	if pg == nil {
		return w, errors.New("门禁世界：数据库不可用")
	}
	attempts, err := pg.ListBatchAttempts(batchID)
	if err != nil {
		return w, fmt.Errorf("门禁世界：读取批次 %d 尝试: %w", batchID, err)
	}
	for _, a := range attempts {
		if a.Status != "failed" && a.Status != "timeout" {
			continue
		}
		w.FailedAttemptIDs[a.ID] = true
		if a.TaskID != nil && !holdoutTaskIDs[*a.TaskID] {
			w.FailedNonHoldoutTaskIDs[*a.TaskID] = true
		}
	}
	return w, nil
}
