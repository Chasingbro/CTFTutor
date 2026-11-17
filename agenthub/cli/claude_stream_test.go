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
