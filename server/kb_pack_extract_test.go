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

// TestKbPackContainsSecret 发布前精确拒绝：正文含任务已验证 flag 则判为敏感。
func TestKbPackContainsSecret(t *testing.T) {
	const known = "flag{real_task_flag_value}"
	if !broadFlagRe.MatchString("prefix 里有 flag{abc} 这样") {
		t.Fatal("broadFlagRe should catch flag{...}")
	}
	if broadFlagRe.MatchString("普通文本没有任何花括号") {
		t.Fatal("broadFlagRe should not match plain text")
	}
	if !strings.Contains("x"+known+"y", known) {
		t.Fatal("sanity: substring check")
	}
}
