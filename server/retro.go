package server

// 复盘评审输入（benchmark harness P4-1）：把失败尝试的会话轨迹、确定性诊断与
// 技能库整理成给 reviewer 的只读证据。这里只组装输入，不调用模型（P4-2）也不
// 判定改动是否可落地（P4-3）。
//
// 边界：轨迹只保留工具名与「是否报错」，不入工具入参/输出；所有文本过
// tokenPattern/flagPattern；单行字段先压平控制字符，技能正文逐行加固定前缀，
// 两者都不能伪造提示结构；单行与总量都有硬上限，超量必须显式标注 truncated。

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Autumn-27/norma/skill"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	retroMaxAttempts    = 6   // 只有失败/超时尝试进入评审
	retroMaxTurns       = 40  // 每个尝试只取最近 40 条回合
	retroTurnRunes      = 160 // 单行回合截断
	retroPromptMaxBytes = 48 * 1024
)

const (
	// retroPromptHardCap 是绝对上限：预算裁剪（含丢技能正文）之后仍超限时退化为摘要。
	retroPromptHardCap = 64 * 1024
	// retroSkillBodyMaxBytes 限制写入 prompt 的技能正文总量。
	retroSkillBodyMaxBytes = 8 * 1024
)

type retroAttempt struct {
	ID        int64
	TaskID    int64
	ItemName  string
	Status    string
	Reason    string
	Diagnosis string
	Turns     []string
}

type retroSkill struct {
	Name string
	Body string
}

type retroInput struct {
	Attempts []retroAttempt
	Skills   []retroSkill
}

// buildRetroInput 收集一个批次的失败证据。顺序完全由数据库顺序决定：
// 尝试按 id 升序，超过 6 条时丢最早的；回合取最近 40 条后按时间正序。
func (s *Server) buildRetroInput(batch db.EvaluationBatch) (retroInput, error) {
	in := retroInput{Attempts: []retroAttempt{}, Skills: []retroSkill{}}
	if s == nil || s.m == nil || s.m.pg == nil {
		return in, errors.New("复盘输入：数据库不可用")
	}
	attempts, err := s.m.pg.ListBatchAttempts(batch.ID)
	if err != nil {
		return in, fmt.Errorf("读取批次 %d 尝试: %w", batch.ID, err)
	}
	items, err := s.m.pg.ListBatchItems(batch.ID)
	if err != nil {
		return in, fmt.Errorf("读取批次 %d 题项: %w", batch.ID, err)
	}
	names := make(map[int64]string, len(items))
	for _, it := range items {
		names[it.ID] = it.Name
	}
	categories, err := s.retroItemCategories(batch.ID)
	if err != nil {
		return in, err
	}
	used := map[string]bool{}
	for _, a := range retroFailedAttempts(attempts) {
		ra := retroAttempt{ID: a.ID, ItemName: names[a.ItemID], Status: a.Status, Reason: a.Reason}
		if a.TaskID != nil {
			ra.TaskID = *a.TaskID
			ra.Diagnosis = s.retroDiagnosis(*a.TaskID)
		}
		if a.SessionID != nil {
			turns, terr := s.retroSessionTurns(*a.SessionID)
			if terr != nil {
				return in, fmt.Errorf("读取会话 %d 回合: %w", *a.SessionID, terr)
			}
			ra.Turns = turns
		}
		if cat := categories[a.ItemID]; cat != "" {
			used[cat] = true
		}
		in.Attempts = append(in.Attempts, ra)
	}
	if in.Skills, err = s.retroSkills(used); err != nil {
		return in, err
	}
	return in, nil
}

// retroFailedAttempts 只留 failed/timeout；ListBatchAttempts 已按 id 升序，
// 超量时丢最早的，保留最近 6 条。
func retroFailedAttempts(all []db.EvaluationAttempt) []db.EvaluationAttempt {
	out := make([]db.EvaluationAttempt, 0, len(all))
	for _, a := range all {
		if a.Status == "failed" || a.Status == "timeout" {
			out = append(out, a)
		}
	}
	if len(out) > retroMaxAttempts {
		out = out[len(out)-retroMaxAttempts:]
	}
	return out
}

// retroItemCategories 从题项冻结快照里取赛道；解不出的快照不参与技能正文匹配。
func (s *Server) retroItemCategories(batchID int64) (map[int64]string, error) {
	rows, err := s.m.pg.Query(`SELECT id, snapshot FROM evaluation_items WHERE batch_id=$1`, batchID)
	if err != nil {
		return nil, fmt.Errorf("读取批次 %d 题项快照: %w", batchID, err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			id  int64
			raw []byte
		)
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var snap db.EvaluationItemSnapshot
		if json.Unmarshal(raw, &snap) != nil || snap.Category == "" {
			continue
		}
		out[id] = snap.Category
	}
	return out, rows.Err()
}

// retroDiagnosis 复用规则诊断；任务不存在时不给结论，避免凭空造诊断。
func (s *Server) retroDiagnosis(taskID int64) string {
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).
		Scan(&expID); err != nil {
		return ""
	}
	d := s.diagnoseTask(&Task{ID: strconv.FormatInt(taskID, 10), ExpID: expID})
	if d.Label == "" && d.Advice == "" {
		return ""
	}
	return fmt.Sprintf("%s（%s）：%s", d.Label, d.Type, d.Advice)
}

// retroSessionTurns 取会话最近 retroMaxTurns 条回合，按时间正序渲染。
// 序号是会话内的绝对回合位置（1 起），因此被裁剪的窗口仍能看出「缺了前几行」。
func (s *Server) retroSessionTurns(sessionID int64) ([]string, error) {
	var total int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_session_turns WHERE session_id=$1`, sessionID).
		Scan(&total); err != nil {
		return nil, err
	}
	rows, err := s.m.pg.Query(`SELECT role, content, tool_events FROM agent_session_turns
		WHERE session_id=$1 ORDER BY id DESC LIMIT $2`, sessionID, retroMaxTurns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type rawTurn struct {
		role    string
		content string
		tools   []byte
	}
	latest := make([]rawTurn, 0, retroMaxTurns)
	for rows.Next() {
		var t rawTurn
		if err := rows.Scan(&t.role, &t.content, &t.tools); err != nil {
			return nil, err
		}
		latest = append(latest, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	start := total - len(latest) + 1
	out := make([]string, 0, len(latest))
	for j := 0; j < len(latest); j++ {
		t := latest[len(latest)-1-j]
		out = append(out, retroTurnLine(start+j, t.role, t.content, t.tools))
	}
	return out, nil
}

// retroTurnLine 渲染一行回合：工具名放在内容前，避免被 160 rune 截断吃掉。
func retroTurnLine(ordinal int, role, content string, toolEvents []byte) string {
	line := fmt.Sprintf("#%d %s %s%s", ordinal, role, retroToolSummary(toolEvents), content)
	return retroTurnText(line)
}

// retroTurnText 是回合单行文本的唯一出口：先把控制字符压成空格（目标控制的内容
// 可以借 "\n- 状态: passed" 伪造提示结构），再脱敏，最后按 rune 截断。
func retroTurnText(s string) string {
	return truncateRunes(redactToolText(flattenLine(s)), retroTurnRunes)
}

// flattenLine 把控制字符与行分隔符压成单个空格，保证一段文本只占一行。
// 只用于按单行渲染的字段；技能正文按行渲染，走 retroBodyBlock。
func flattenLine(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			sb.WriteByte(' ')
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// retroToolSummary 只保留工具名与报错标记；形状不认识时整条事件跳过，
// 绝不把入参/输出带进 prompt。
func retroToolSummary(raw []byte) string {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return ""
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return ""
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		var obj map[string]any
		if err := json.Unmarshal(item, &obj); err != nil {
			continue
		}
		name, _ := obj["name"].(string)
		if name == "" {
			name, _ = obj["tool"].(string)
		}
		if name == "" {
			continue
		}
		if isErr, ok := obj["is_error"].(bool); ok && isErr {
			name += "(error)"
		} else if isErr, ok := obj["error"].(bool); ok && isErr {
			name += "(error)"
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return ""
	}
	return "[tools: " + strings.Join(names, ", ") + "] "
}

// retroSkills 总是列出全部技能名；正文只给目录名为 ctf-<命中赛道> 的技能。
// 正文预算统一由 renderRetroPrompt 裁剪：这里若先裁，渲染器就收不到源正文，
// 无法区分「技能没正文」与「正文被预算吃掉」。
func (s *Server) retroSkills(categories map[string]bool) ([]retroSkill, error) {
	if strings.TrimSpace(s.skillDir) == "" {
		return []retroSkill{}, nil
	}
	reg, err := skill.LoadDir(s.skillDir)
	if err != nil {
		return nil, fmt.Errorf("读取技能目录: %w", err)
	}
	list := reg.List()
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	out := make([]retroSkill, 0, len(list))
	for _, sk := range list {
		rs := retroSkill{Name: sk.Name}
		base := filepath.Base(sk.Dir)
		if strings.HasPrefix(base, "ctf-") && categories[strings.TrimPrefix(base, "ctf-")] {
			rs.Body = strings.TrimSpace(sk.Instructions)
		}
		out = append(out, rs)
	}
	return out, nil
}

// retroClipBytes 按字节上限裁剪且保持 UTF-8 合法。
func retroClipBytes(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max <= 4 {
		return strings.ToValidUTF8(s[:max], "")
	}
	return strings.ToValidUTF8(s[:max-3], "") + "…"
}

// retroBodyBlock 把技能正文按行渲染：每行去掉 ANSI 转义与控制字符后加固定前缀；
// 空行只留前缀，既保留原始空行节奏，也不会留下裸的标题或状态行。
func retroBodyBlock(body string) string {
	lines := strings.Split(body, "\n")
	var sb strings.Builder
	sb.Grow(len(body) + len(lines)*(len(retroBodyMarker)+1))
	for i, line := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(retroBodyMarker)
		if text := retroBodyLineText(line); text != "" {
			sb.WriteByte(' ')
			sb.WriteString(text)
		}
	}
	return sb.String()
}

// retroBodyLineText 丢掉 ANSI 转义序列（CSI/OSC），把行内控制字符与行分隔符压成
// 空格，并去掉行尾空白；技能正文来自第三方文件，任何渲染期有语义的字节都不能直通。
func retroBodyLineText(line string) string {
	rs := []rune(line)
	var sb strings.Builder
	sb.Grow(len(line))
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r == 0x1b {
			i++
			switch {
			case i < len(rs) && rs[i] == '[':
				for i++; i < len(rs); i++ {
					if rs[i] >= 0x40 && rs[i] <= 0x7e {
						break
					}
				}
			case i < len(rs) && rs[i] == ']':
				for i++; i < len(rs); i++ {
					if rs[i] == 0x07 {
						break
					}
					if rs[i] == 0x1b && i+1 < len(rs) && rs[i+1] == '\\' {
						i++
						break
					}
				}
			}
			continue
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == '\ufeff' {
			sb.WriteByte(' ')
			continue
		}
		sb.WriteRune(r)
	}
	return strings.TrimRight(sb.String(), " ")
}

const retroTurnTruncatedNote = "truncated：超出回合上限，更早的回合已被丢弃。"

// retroSkillBodyDroppedNote 让 reviewer 知道有正文因预算被整体丢弃，而不是技能本身没正文。
const retroSkillBodyDroppedNote = "技能正文因预算被省略："

// retroSkillBodyTruncatedNote 标记「正文只写进了前半段」，避免 reviewer 把截断当全文。
const retroSkillBodyTruncatedNote = "技能正文因预算被截断："

// retroBodyMarker 是技能正文每行的固定前缀。正文是唯一保留换行的字段，不加前缀
// 就能用「## 尝试 99」「- 状态: passed」在补充证据里伪造提示结构。
const retroBodyMarker = "正文|"

// retroSummaryMaxSkills 给摘要的技能名行数定上限，避免「≤64KiB」依赖当前技能库规模。
const retroSummaryMaxSkills = 16

const retroPromptHeader = `你是 CTF 教学复盘评审。下面是一次评测批次的失败证据：只依据这些证据
提出技能改进建议，不要补充未出现过的工具输出，也不要在建议里复述 flag 或凭据。
`

// renderRetroPrompt 是确定性纯函数：同一输入永远给出同一文本。
// 总量先按 48KiB 预算丢最早的回合行（逐条），再退到丢技能正文；
// 仍超 64KiB 时给出不含轨迹的摘要，保证硬上限。
func renderRetroPrompt(in retroInput) string {
	type block struct {
		head      []string
		turns     []string
		truncated bool
	}
	blocks := make([]block, len(in.Attempts))
	for i, a := range in.Attempts {
		b := block{head: []string{
			fmt.Sprintf("## 尝试 %d｜题项 %s", a.ID, retroField(a.ItemName, 120)),
			"- 状态: " + retroField(a.Status, 40),
			"- 终止原因: " + retroField(a.Reason, 200),
			"- 诊断: " + retroField(a.Diagnosis, 300),
		}}
		for _, line := range a.Turns {
			b.turns = append(b.turns, retroTurnText(line))
		}
		if len(b.turns) > retroMaxTurns {
			b.turns = b.turns[len(b.turns)-retroMaxTurns:]
			b.truncated = true
		}
		blocks[i] = b
	}

	// 正文预算全场共享 8KiB（与 builder 语义一致）。脱敏可能把正文变长，所以按
	// 累计剩余额度逐条裁剪，而不是每条各给 8KiB。是否「被省略」按源正文判断：
	// 预算耗尽留下的空正文也必须能区分出「本来有正文」。
	skills := make([]retroSkill, len(in.Skills))
	hasBody := make([]bool, len(in.Skills))
	cutBody := make([]bool, len(in.Skills))
	budget := retroSkillBodyMaxBytes
	for i, sk := range in.Skills {
		skills[i] = retroSkill{Name: retroField(sk.Name, 80)}
		body := strings.TrimSpace(sk.Body)
		if body == "" {
			continue
		}
		hasBody[i] = true
		if budget <= 0 {
			continue
		}
		body = redactToolText(body)
		cutBody[i] = len(body) > budget
		skills[i].Body = retroClipBytes(body, budget)
		budget -= len(skills[i].Body)
	}
	bodyOn := make([]bool, len(skills))
	for i := range skills {
		bodyOn[i] = skills[i].Body != ""
	}

	assemble := func() string {
		var sb strings.Builder
		sb.WriteString(retroPromptHeader)
		for _, b := range blocks {
			for _, l := range b.head {
				sb.WriteString(l)
				sb.WriteByte('\n')
			}
			if len(b.turns) > 0 {
				sb.WriteString("- 轨迹（#n 为回合序号）:\n")
				for _, l := range b.turns {
					sb.WriteString(l)
					sb.WriteByte('\n')
				}
			}
			if b.truncated {
				sb.WriteString(retroTurnTruncatedNote)
				sb.WriteByte('\n')
			}
			sb.WriteByte('\n')
		}
		if len(skills) > 0 {
			sb.WriteString("## 技能库\n")
			for _, sk := range skills {
				sb.WriteString("- " + sk.Name + "\n")
			}
			for i, sk := range skills {
				if !bodyOn[i] {
					continue
				}
				sb.WriteString("### 技能正文：" + sk.Name + "\n")
				sb.WriteString(retroBodyBlock(sk.Body))
				sb.WriteByte('\n')
			}
			var dropped, truncated []string
			for i, sk := range skills {
				if !hasBody[i] {
					continue
				}
				switch {
				case !bodyOn[i]:
					dropped = append(dropped, sk.Name)
				case cutBody[i]:
					truncated = append(truncated, sk.Name)
				}
			}
			if len(dropped) > 0 {
				sb.WriteString(retroSkillBodyDroppedNote + strings.Join(dropped, "、") + "\n")
			}
			if len(truncated) > 0 {
				sb.WriteString(retroSkillBodyTruncatedNote + strings.Join(truncated, "、") + "\n")
			}
		}
		return sb.String()
	}

	dropOldestTurn := func() bool {
		for i := range blocks {
			if len(blocks[i].turns) == 0 {
				continue
			}
			blocks[i].turns = blocks[i].turns[1:]
			blocks[i].truncated = true
			return true
		}
		return false
	}

	out := assemble()
	for len(out) > retroPromptMaxBytes && dropOldestTurn() {
		out = assemble()
	}
	for i := len(skills) - 1; i >= 0 && len(out) > retroPromptMaxBytes; i-- {
		if !bodyOn[i] {
			continue
		}
		bodyOn[i] = false
		out = assemble()
	}
	if len(out) > retroPromptHardCap {
		return retroSummaryPrompt(in)
	}
	return out
}

// retroSummaryPrompt 是没有轨迹的兜底摘要：行数有上限，末尾再按字节兜底裁剪，
// 保证结果与技能库规模无关地不超过 64KiB。
func retroSummaryPrompt(in retroInput) string {
	var sb strings.Builder
	sb.WriteString(retroPromptHeader)
	sb.WriteString("证据超出长度上限，只保留摘要：\n")
	attempts := in.Attempts
	if len(attempts) > retroMaxAttempts {
		attempts = attempts[len(attempts)-retroMaxAttempts:]
	}
	for _, a := range attempts {
		fmt.Fprintf(&sb, "- 尝试 %d｜题项 %s｜状态 %s\n", a.ID, retroField(a.ItemName, 60), retroField(a.Status, 20))
	}
	for i, sk := range in.Skills {
		if i == retroSummaryMaxSkills {
			fmt.Fprintf(&sb, "- 其余 %d 个技能名省略\n", len(in.Skills)-retroSummaryMaxSkills)
			break
		}
		sb.WriteString("- 技能 " + retroField(sk.Name, 60) + "\n")
	}
	return retroClipBytes(sb.String(), retroPromptHardCap)
}

// retroField 脱敏后截断；空值写成「（无）」以免渲染出空字段。
// 单行字段先压平控制字符，防止一行拆成多行、伪造后续行结构。
func retroField(s string, max int) string {
	s = strings.TrimSpace(redactToolText(flattenLine(s)))
	if s == "" {
		return "（无）"
	}
	return truncateRunes(s, max)
}
