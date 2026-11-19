package cli

import (
	"strings"
	"testing"
)

const sampleLines = `{"type":"system","subtype":"init","session_id":"s1"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"flag is "}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"near"}}}
{"type":"result","subtype":"success","result":"final answer"}`

func TestClaudeStreamAggregates(t *testing.T) {
	acc := &TurnAccumulator{}
	for _, l := range strings.Split(sampleLines, "\n") {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			acc.Feed(ev)
		}
	}
	recs := acc.Flush()
	if len(recs) == 0 || recs[0].Role != "assistant" || recs[0].Content != "flag is near" {
		t.Fatalf("聚合不符: %+v", recs)
	}
}

func TestClaudeStreamToolEvents(t *testing.T) {
	lines := []string{
		`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","name":"Bash","input":{"command":"ls"}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"列目录"}}}`,
	}
	acc := &TurnAccumulator{}
	for _, l := range lines {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil || !ok {
			t.Fatalf("解析失败: %v ok=%v line=%s", err, ok, l)
		}
		acc.Feed(ev)
	}
	recs := acc.Flush()
	if len(recs) == 0 || len(recs[0].ToolEvents) != 1 || recs[0].ToolEvents[0].Name != "Bash" {
		t.Fatalf("tool 事件不符: %+v", recs)
	}
	if recs[0].Content != "列目录" {
		t.Fatalf("文本不符: %+v", recs)
	}
}

func TestClaudeStreamErrorAndUnknown(t *testing.T) {
	ev, ok, err := ParseClaudeLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
	if err != nil || !ok || !ev.IsError {
		t.Fatalf("错误结果解析不符: %+v ok=%v err=%v", ev, ok, err)
	}
	if _, ok, err := ParseClaudeLine([]byte(`not json`)); err != nil || ok {
		t.Fatalf("坏行应静默忽略: ok=%v err=%v", ok, err)
	}
	if _, ok, err := ParseClaudeLine([]byte(`{"type":"mystery"}`)); err != nil || ok {
		t.Fatalf("未知类型应忽略: ok=%v err=%v", ok, err)
	}
}

// claude 2.1.218 默认（无 --include-partial-messages）的真实行形态。
func TestClaudeStreamMessageFormat(t *testing.T) {
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s2"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":""}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`,
		`{"is_error":false,"result":"ok","type":"result"}`,
	}
	acc := &TurnAccumulator{}
	for _, l := range lines {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			acc.Feed(ev)
		}
	}
	recs := acc.Flush()
	if len(recs) != 1 || recs[0].Content != "ok" {
		t.Fatalf("message 形态聚合不符: %+v", recs)
	}
}

func TestClaudeMessagePreservesMultipleBlocks(t *testing.T) {
	line := `{"type":"assistant","message":{"content":[{"type":"text","text":"first"},{"type":"tool_use","name":"Read","input":{"path":"example"}},{"type":"text","text":"second"}]}}`
	ev, ok, err := ParseClaudeLine([]byte(line))
	if err != nil || !ok {
		t.Fatalf("parse: %v %v", ok, err)
	}
	acc := &TurnAccumulator{}
	acc.Feed(ev)
	records := acc.Flush()
	if len(records) != 1 || records[0].Content != "firstsecond" || len(records[0].ToolEvents) != 1 {
		t.Fatalf("message lost content blocks: %+v", records)
	}
}

func TestClaudeStreamMessageToolUse(t *testing.T) {
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__ctftutor__submit_flag","input":{"flag":"flag{x}"}}]}}`
	ev, ok, err := ParseClaudeLine([]byte(line))
	if err != nil || !ok || ev.Type != "tool" || ev.ToolName == "" || !strings.Contains(ev.ToolInput, "flag{x}") {
		t.Fatalf("tool_use 解析不符: %+v ok=%v err=%v", ev, ok, err)
	}
}

// 真实 2.1.326 抓包：解题回合常只有 thinking 与 tool_use，没有 text 块；
// 没有 text 时正文回退到 thinking，避免 assistant 回合正文为空。
func TestClaudeThinkingFallbackWhenNoText(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先读题面再调工具"}]},"session_id":"s1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]},"session_id":"s1"}`,
	}
	acc := &TurnAccumulator{}
	for _, l := range lines {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil || !ok {
			continue
		}
		acc.Feed(ev)
	}
	recs := acc.Flush()
	if len(recs) != 1 || recs[0].Content != "先读题面再调工具" || len(recs[0].ToolEvents) != 1 {
		t.Fatalf("thinking 回退不符: %+v", recs)
	}
}

// 有 text 时以 text 为准，thinking 不重复进正文。
func TestClaudeTextWinsOverThinking(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"内部推理"}],"role":"assistant"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"最终答复"}],"role":"assistant"}}`,
	}
	acc := &TurnAccumulator{}
	for _, l := range lines {
		ev, ok, err := ParseClaudeLine([]byte(l))
		if err != nil || !ok {
			continue
		}
		acc.Feed(ev)
	}
	recs := acc.Flush()
	if len(recs) != 1 || recs[0].Content != "最终答复" {
		t.Fatalf("text 应优先于 thinking: %+v", recs)
	}
}

// 真实抓包里 thinking 文本常为空、只带 signature：这种块不能造出空正文回合。
func TestClaudeEmptyThinkingIgnored(t *testing.T) {
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig-1"}]},"session_id":"s1"}`
	if ev, ok, err := ParseClaudeLine([]byte(line)); err != nil || ok {
		t.Fatalf("空 thinking 不应参与聚合: ev=%+v ok=%v err=%v", ev, ok, err)
	}
	acc := &TurnAccumulator{}
	if recs := acc.Flush(); len(recs) != 0 {
		t.Fatalf("空 thinking 不应产出回合: %+v", recs)
	}
}
