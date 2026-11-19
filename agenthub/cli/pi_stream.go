package cli

import (
	"encoding/json"
	"strings"

	"github.com/Chasingbro/ctftutor/agenthub"
)

// PiEvent 是 pi JSON / RPC 模式一行事件的归一结果。
// 依据随包 1.5.2 文档 docs/json.md：首条 session 头、message_end 是最终消息、
// agent_settled 表示不再自动继续。delta 只用于临时展示，不单独落库。
type PiEvent struct {
	Type      string // session | message | tool_start | settled
	SessionID string
	Role      string
	Text      string
	Tools     []agenthub.ToolEvent
	Aborted   bool
}

type piLine struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Session    string          `json:"sessionId"`
	Message    json.RawMessage `json:"message"`
	ToolName   string          `json:"toolName"`
	ToolCallID string          `json:"toolCallId"`
	Args       json.RawMessage `json:"args"`
	Aborted    bool            `json:"aborted"`
}

type piMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type piContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	ToolName  string          `json:"toolName"`
	Input     json.RawMessage `json:"input"`
	Arguments json.RawMessage `json:"arguments"`
}

// ParsePiLine 解析一行 JSONL；第二返回值 false 表示该行不参与聚合
// （delta、未知类型、坏 JSON），不是错误。
func ParsePiLine(line []byte) (PiEvent, bool) {
	raw := strings.TrimSpace(string(line))
	if raw == "" {
		return PiEvent{}, false
	}
	var l piLine
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return PiEvent{}, false
	}
	switch l.Type {
	case "session":
		id := l.ID
		if id == "" {
			id = l.Session
		}
		if id == "" {
			return PiEvent{}, false
		}
		return PiEvent{Type: "session", SessionID: id}, true
	case "message_end":
		var m piMessage
		if len(l.Message) == 0 || json.Unmarshal(l.Message, &m) != nil {
			return PiEvent{}, false
		}
		text, tools := piContent(m.Content)
		if m.Role != "assistant" || (text == "" && len(tools) == 0) {
			return PiEvent{}, false
		}
		return PiEvent{Type: "message", Role: m.Role, Text: text, Tools: tools}, true
	case "tool_execution_start":
		if l.ToolName == "" {
			return PiEvent{}, false
		}
		return PiEvent{Type: "tool_start", Tools: []agenthub.ToolEvent{{Name: l.ToolName, Input: string(l.Args)}}}, true
	case "agent_settled":
		return PiEvent{Type: "settled", Aborted: l.Aborted}, true
	default:
		return PiEvent{}, false
	}
}

// piContent 从字符串或内容块数组里取出 assistant 文本与工具调用。
// 具体块字段名随版本可能不同，这里只认文档与常见变体（text / toolCall / tool_use）。
func piContent(raw json.RawMessage) (string, []agenthub.ToolEvent) {
	if len(raw) == 0 {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []piContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", nil
	}
	var b strings.Builder
	var think strings.Builder
	tools := []agenthub.ToolEvent{}
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			b.WriteString(blk.Text)
		case "thinking":
			// 工具驱动回合常只有 thinking + toolCall；无 text 时回退为正文。
			think.WriteString(blk.Thinking)
		case "toolCall", "tool_call", "tool_use":
			name := blk.Name
			if name == "" {
				name = blk.ToolName
			}
			if name == "" {
				continue
			}
			input := blk.Input
			if len(input) == 0 {
				input = blk.Arguments
			}
			tools = append(tools, agenthub.ToolEvent{Name: name, Input: string(input)})
		}
	}
	text := b.String()
	if text == "" {
		text = think.String()
	}
	return text, tools
}

// PiCollector 聚合一次 pi 输出的助手消息与工具事件。
// 工具事件先暂存，随后到的 assistant message_end 一并成为一条回合；
// agent_settled 单独记录，供收尾原因参考，不当作解题证据。
type PiCollector struct {
	SessionID string
	pending   []agenthub.ToolEvent
	settled   bool
	aborted   bool
}

// Feed 返回需要落库的回合（目前只有 assistant 消息）。
func (c *PiCollector) Feed(ev PiEvent) []TurnRecord {
	switch ev.Type {
	case "session":
		c.SessionID = ev.SessionID
		return nil
	case "tool_start":
		c.pending = append(c.pending, ev.Tools...)
		return nil
	case "message":
		tools := append([]agenthub.ToolEvent{}, c.pending...)
		tools = append(tools, ev.Tools...)
		c.pending = nil
		rec := TurnRecord{Role: "assistant", Content: ev.Text, ToolEvents: tools}
		if rec.Content == "" && len(rec.ToolEvents) == 0 {
			return nil
		}
		return []TurnRecord{rec}
	case "settled":
		c.settled = true
		c.aborted = ev.Aborted
		return nil
	}
	return nil
}

// Settled 报告是否收到 agent_settled，Aborted 报告其是否中止。
func (c *PiCollector) Settled() (bool, bool) { return c.settled, c.aborted }
