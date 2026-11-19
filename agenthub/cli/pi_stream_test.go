package cli

import (
	"testing"

	"github.com/Chasingbro/ctftutor/agenthub"
)

// fixture 依据随包 1.5.2 docs/json.md 的事件形态，只保留归一路径用到的字段。
func TestParsePiLine(t *testing.T) {
	t.Run("session header", func(t *testing.T) {
		ev, ok := ParsePiLine([]byte(`{"type":"session","version":3,"id":"sess-abc","cwd":"/tmp"}`))
		if !ok || ev.Type != "session" || ev.SessionID != "sess-abc" {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
	})
	t.Run("assistant message with tool call", func(t *testing.T) {
		line := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"flag is here"},{"type":"toolCall","toolName":"bash","arguments":{"command":"ls"}}]}}`
		ev, ok := ParsePiLine([]byte(line))
		if !ok || ev.Type != "message" || ev.Text != "flag is here" {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
		if len(ev.Tools) != 1 || ev.Tools[0].Name != "bash" {
			t.Fatalf("tools=%+v", ev.Tools)
		}
	})
	t.Run("string content", func(t *testing.T) {
		ev, ok := ParsePiLine([]byte(`{"type":"message_end","message":{"role":"assistant","content":"done"}}`))
		if !ok || ev.Text != "done" {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
	})
	t.Run("user message ignored", func(t *testing.T) {
		if _, ok := ParsePiLine([]byte(`{"type":"message_end","message":{"role":"user","content":"hi"}}`)); ok {
			t.Fatal("user message 不应落成 assistant 回合")
		}
	})
	t.Run("delta ignored", func(t *testing.T) {
		if _, ok := ParsePiLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Hel"}}`)); ok {
			t.Fatal("delta 只用于临时展示，不单独落库")
		}
	})
	t.Run("crlf and blank line", func(t *testing.T) {
		if _, ok := ParsePiLine([]byte("\r\n")); ok {
			t.Fatal("空行应跳过")
		}
		ev, ok := ParsePiLine([]byte("{\"type\":\"session\",\"id\":\"s1\"}\r"))
		if !ok || ev.SessionID != "s1" {
			t.Fatalf("CRLF 行应可解析: %+v", ev)
		}
	})
	t.Run("bad json ignored", func(t *testing.T) {
		if _, ok := ParsePiLine([]byte(`{"type":`)); ok {
			t.Fatal("坏 JSON 不应参与聚合")
		}
	})
	t.Run("settled", func(t *testing.T) {
		ev, ok := ParsePiLine([]byte(`{"type":"agent_settled","aborted":true}`))
		if !ok || ev.Type != "settled" || !ev.Aborted {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
	})
	t.Run("unknown type ignored", func(t *testing.T) {
		if _, ok := ParsePiLine([]byte(`{"type":"turn_start"}`)); ok {
			t.Fatal("未知类型不应参与聚合")
		}
	})
}

func TestPiCollectorMergesToolsAndTracksSettled(t *testing.T) {
	c := &PiCollector{}
	if recs := c.Feed(PiEvent{Type: "session", SessionID: "s1"}); len(recs) != 0 || c.SessionID != "s1" {
		t.Fatalf("session 只记录 id: recs=%v id=%q", recs, c.SessionID)
	}
	c.Feed(PiEvent{Type: "tool_start", Tools: []agenthub.ToolEvent{{Name: "bash", Input: `{"cmd":"ls"}`}}})
	recs := c.Feed(PiEvent{Type: "message", Text: "结果如下"})
	if len(recs) != 1 || recs[0].Content != "结果如下" || len(recs[0].ToolEvents) != 1 {
		t.Fatalf("recs=%+v", recs)
	}
	c.Feed(PiEvent{Type: "settled", Aborted: true})
	if settled, aborted := c.Settled(); !settled || !aborted {
		t.Fatalf("settled=%v aborted=%v", settled, aborted)
	}
}

// pi 1.5.2 的 thinking 块形态为 {"type":"thinking","thinking":"..."}；
// 无 text 时正文回退 thinking，有 text 时 text 优先。
func TestPiThinkingFallback(t *testing.T) {
	t.Run("thinking with tool call", func(t *testing.T) {
		line := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先看任务"},{"type":"toolCall","toolName":"bash","arguments":{"command":"ls"}}]}}`
		ev, ok := ParsePiLine([]byte(line))
		if !ok || ev.Text != "先看任务" || len(ev.Tools) != 1 {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
	})
	t.Run("text wins", func(t *testing.T) {
		line := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"内部推理"},{"type":"text","text":"最终答复"}]}}`
		ev, ok := ParsePiLine([]byte(line))
		if !ok || ev.Text != "最终答复" {
			t.Fatalf("ev=%+v ok=%v", ev, ok)
		}
	})
}
