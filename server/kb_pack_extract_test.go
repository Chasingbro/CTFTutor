package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func mkNode(kind, state, payload string) *db.Node {
	return &db.Node{Kind: kind, State: state, Payload: json.RawMessage(payload)}
}

func TestExtractKBPackDraft_FactsFirst(t *testing.T) {
	nodes := []*db.Node{
		mkNode("fact", "confirmed", `{"summary":"发现登录接口","detail":"POST /login 可爆破"}`),
		mkNode("fact", "hypothesis", `{"summary":"未证实猜想"}`), // 非 confirmed 跳过
		mkNode("finding", "confirmed", `{"summary":"拿到 flag","detail":"flag 经探针验证"}`),
		mkNode("intent", "done", `{"summary":"某个意图"}`), // 非 fact/finding 跳过
	}
	acts := []db.TaskActivityFullRow{
		{Kind: "tool_use", Tool: "Bash", Input: "sqlmap -u http://x/login", Summary: "运行"},
		{Kind: "tool_result", Tool: "Bash", Summary: "假设命中"},
	}
	draft := extractKBPackDraft("题目A", "拿 flag", acts, nodes)
	if draft.Title != "题目A" || draft.Summary != "拿 flag" {
		t.Fatalf("title/summary mismatch: %+v", draft)
	}
	// 2 个 confirmed 事实 + 1 个 tool_use 动作
	if len(draft.Steps) != 3 {
		t.Fatalf("expected 3 steps, got %d: %+v", len(draft.Steps), draft.Steps)
	}
	if !draft.Steps[1].IsKeyStep {
		t.Errorf("finding step should be key step")
	}
	if draft.Steps[0].Observation != "发现登录接口" {
		t.Errorf("fact observation mismatch: %q", draft.Steps[0].Observation)
	}
	if draft.Steps[2].Action != "sqlmap -u http://x/login" {
		t.Errorf("action step mismatch: %q", draft.Steps[2].Action)
	}
}

func TestExtractKBPackDraft_Empty(t *testing.T) {
	draft := extractKBPackDraft("t", "", nil, nil)
	if len(draft.Steps) != 0 {
		t.Fatalf("empty input should yield no steps, got %d", len(draft.Steps))
	}
}

func TestExtractKBPackDraft_Truncates(t *testing.T) {
	long := make([]byte, kbPackStepMaxRunes*4)
	for i := range long {
		long[i] = 'a'
	}
	nodes := []*db.Node{mkNode("fact", "confirmed", `{"summary":"`+string(long)+`"}`)}
	draft := extractKBPackDraft("t", "", nil, nodes)
	if len(draft.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(draft.Steps))
	}
	if len([]rune(draft.Steps[0].Observation)) > kbPackStepMaxRunes+1 {
		t.Fatalf("observation not truncated: %d runes", len([]rune(draft.Steps[0].Observation)))
	}
}

// TestExtractKBPackDraft_RedactsFlags 钉住脱敏：知识包会发布进已发布知识库，
// 明文 flag 绝不能被抽取进去。覆盖 GPT 审计点出的变形：数字开头前缀、长后缀、
// 空格 flag、纯花括号、base64 变体在「文本层面」不必然被识别，故标题也脱敏。
func TestExtractKBPackDraft_RedactsFlags(t *testing.T) {
	const (
		ctf2Flag = "CTF2{66e89d4a-bf9c-4e89-9930-481f6f0472a3}"
		stdFlag  = "flag{web_upload_symlink}"
		digitFlg = "1CTF{abc123}"
	)
	longFlg := "CTF{" + strings.Repeat("a", 161) + "}"
	nodes := []*db.Node{
		mkNode("fact", "confirmed", `{"summary":"从 environ 读到 flag=`+ctf2Flag+`","detail":"拿到 `+stdFlag+`"}`),
		mkNode("finding", "confirmed", `{"summary":"突破 `+ctf2Flag+` 与 `+digitFlg+` 与 `+longFlg+`"}`),
	}
	acts := []db.TaskActivityFullRow{
		{Kind: "tool_use", Tool: "Bash_" + ctf2Flag, Input: "curl x > /tmp/o; cat /tmp/o  # " + ctf2Flag, Summary: "输出 " + stdFlag},
	}
	draft := extractKBPackDraft("题目 "+ctf2Flag, "摘要含 "+stdFlag, acts, nodes)

	var joined strings.Builder
	joined.WriteString(draft.Title + "\n" + draft.Summary)
	for _, s := range draft.Steps {
		joined.WriteString("\n" + s.Title + "\n" + s.Observation + "\n" + s.Result + "\n" + s.Action)
	}
	out := joined.String()
	for _, f := range []string{ctf2Flag, stdFlag, digitFlg, longFlg} {
		if strings.Contains(out, f) {
			t.Fatalf("明文 flag 泄漏进知识包草稿: %q\n%s", f, out)
		}
	}
	if !strings.Contains(out, "REDACTED_FLAG") {
		t.Fatalf("expected redaction marker in output:\n%s", out)
	}
}

// TestKbPackContainsSecret_Regex 验证正则层（无 DB）：有前缀、裸花括号都应命中，
// 普通文本不应误判。
func TestKbPackContainsSecret_Regex(t *testing.T) {
	if !broadFlagRe.MatchString("prefix flag{abc} 这样") {
		t.Fatal("broadFlagRe should catch flag{...}")
	}
	if !broadFlagRe.MatchString("1CTF{abc123} 数字前缀") {
		t.Fatal("broadFlagRe should catch 1CTF{...}")
	}
	if broadFlagRe.MatchString("普通文本没有任何花括号") {
		t.Fatal("broadFlagRe should not match plain text")
	}
	if !bareBraceFlagRe.MatchString("裸的 {abcdefgh} 串") {
		t.Fatal("bareBraceFlagRe should catch {8+ chars}")
	}
	if bareBraceFlagRe.MatchString("代码 {x} 或 {a b}") {
		t.Fatal("bareBraceFlagRe should not match short/space braces")
	}
}

// TestKbPackContainsSecret_RealTask 用真实 DB 验证发布拒绝路径：任务已验证 flag
// 出现在知识包正文里时 kbPackContainsSecret 返回 true；正常正文返回 false。
func TestKbPackContainsSecret_RealTask(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	pg := m.pg

	const knownFlag = "flag{real_verified_value_42}"
	var ownerID int64
	if err := pg.QueryRow(`INSERT INTO users(username, role, pass_hash) VALUES ('kbsec_owner','owner','x')
		ON CONFLICT (username) DO UPDATE SET role='owner' RETURNING id`).Scan(&ownerID); err != nil {
		t.Fatalf("owner: %v", err)
	}
	var expID int64
	_ = pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('g') RETURNING id`).Scan(&expID)
	var taskID int64
	if err := pg.QueryRow(`INSERT INTO tasks(description,goal,exploration_id,mode,owner_id,status,name)
		VALUES ('d','g',$1,'solve',$2,'done','sec') RETURNING id`, expID, ownerID).Scan(&taskID); err != nil {
		t.Fatalf("task: %v", err)
	}
	// 写入已验证 flag 到 challenge_card。
	if _, err := pg.Exec(`UPDATE tasks SET challenge_card = jsonb_set(COALESCE(challenge_card,'{}'::jsonb),'{verified_flag}',to_jsonb($2::text)) WHERE id=$1`, taskID, knownFlag); err != nil {
		t.Fatalf("set verified flag: %v", err)
	}
	var batchID int64
	_ = pg.QueryRow(`INSERT INTO evaluation_batches(owner_id, attempt_timeout_seconds) VALUES ($1,60) RETURNING id`, ownerID).Scan(&batchID)
	_ = batchID
	// 直接建 pack + 一条含已知 flag 的 step。
	var packID int64
	if err := pg.QueryRow(`INSERT INTO kb_packs(task_id, exploration_id, version, status) VALUES ($1,$2,1,'review') RETURNING id`, taskID, expID).Scan(&packID); err != nil {
		t.Fatalf("pack: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM kb_packs WHERE id=$1`, packID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, ownerID)
	})
	if _, err := pg.Exec(`INSERT INTO kb_steps(pack_id, step_no, title, observation) VALUES ($1,1,'步骤',$2)`, packID, "读到 "+knownFlag); err != nil {
		t.Fatalf("step: %v", err)
	}
	s := &Server{m: m}
	if !s.kbPackContainsSecret(taskID, packID) {
		t.Fatal("expected secret detected: verified flag present in step")
	}
	// 去掉 flag、换成干净正文 → 不命中。
	if _, err := pg.Exec(`UPDATE kb_steps SET observation='干净的正文，无敏感内容' WHERE pack_id=$1`, packID); err != nil {
		t.Fatal(err)
	}
	if s.kbPackContainsSecret(taskID, packID) {
		t.Fatal("expected clean pack to pass")
	}
}

// TestKbRedact_ShortBareBraceInFlagContext 钉住短裸花括号在 flag 上下文中的脱敏：
// {abc12}（6 字符，低于 bareBraceFlagRe 的 8 字符门槛）单独不被识别，但当它紧邻
// flag/答案/提交 等 flag 语义词时，必须按 flag 处理；普通集合记法不受影响。
func TestKbRedact_ShortBareBraceInFlagContext(t *testing.T) {
	cases := []struct {
		in           string
		wantRedacted bool
		desc         string
	}{
		{"flag 是 {abc12}", true, "紧邻 flag 的短裸花括号"},
		{"提交 {abc12} 即可", true, "紧邻 提交 的短裸花括号"},
		{"答案是 {xyz78}", true, "紧邻 答案 的短裸花括号"},
		{"集合取值 {abc12} 只是示例", false, "非 flag 上下文的同形串不应被误杀"},
	}
	for _, c := range cases {
		out := kbRedact(c.in)
		stillPresent := strings.Contains(out, "{abc12}") || strings.Contains(out, "{xyz78}")
		if c.wantRedacted && stillPresent {
			t.Fatalf("%s: 应脱敏但泄漏: %q -> %q", c.desc, c.in, out)
		}
		if !c.wantRedacted && !stillPresent {
			t.Fatalf("%s: 不应脱敏但被脱敏: %q -> %q", c.desc, c.in, out)
		}
	}
}
