package server

import (
	"encoding/json"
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
