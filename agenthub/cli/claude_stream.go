package cli

import (
	"encoding/json"
	"strings"

	"github.com/Chasingbro/ctftutor/agenthub"
)

// claude headless `--output-format stream-json --verbose` 的行事件。
// 样例行以公开文档格式起步，Task 15 真机校准后回写这里与测试。

// ClaudeEvent 是一行 stream-json 里值得聚合的信息。
type ClaudeEvent struct {
	Type      string
	Text      string
	ToolName  string
	ToolInput string
	Result    string
	IsError   bool
	Blocks    []ClaudeEvent
}

type claudeStreamLine struct {
	Type  string `json:"type"`
	Event struct {
		Type         string `json:"type"`
		ContentBlock struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
	Result  string `json:"result"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	// 无 --include-partial-messages 时（claude 2.1.218 默认）文本与工具调用
	// 以整条 assistant 消息给出，而不是 stream_event 增量。
	Message struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

// ParseClaudeLine 解析一行；第二返回值为 false 表示该行不参与聚合
// （system/未知类型/坏 JSON），不是错误。
func ParseClaudeLine(line []byte) (ClaudeEvent, bool, error) {
	raw := strings.TrimSpace(string(line))
	if raw == "" {
		return ClaudeEvent{}, false, nil
	}
	var l claudeStreamLine
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return ClaudeEvent{}, false, nil
	}
	switch l.Type {
	case "assistant":
		var blocks []ClaudeEvent
		for _, blk := range l.Message.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					blocks = append(blocks, ClaudeEvent{Type: "text", Text: blk.Text})
				}
			case "thinking":
				// 真实 2.1.326 在工具驱动回合常只发 thinking + tool_use；
				// thinking 单独聚合，由 TurnAccumulator 在无 text 时回退为正文。
				if blk.Thinking != "" {
					blocks = append(blocks, ClaudeEvent{Type: "thinking", Text: blk.Thinking})
				}
			case "tool_use":
				if blk.Name != "" {
					blocks = append(blocks, ClaudeEvent{Type: "tool", ToolName: blk.Name, ToolInput: string(blk.Input)})
				}
			}
		}
		if len(blocks) == 1 {
			return blocks[0], true, nil
		}
		if len(blocks) > 1 {
			return ClaudeEvent{Type: "message", Blocks: blocks}, true, nil
		}
		return ClaudeEvent{}, false, nil
	case "stream_event":
		switch l.Event.Type {
		case "content_block_delta":
			if l.Event.Delta.Type == "text_delta" && l.Event.Delta.Text != "" {
				return ClaudeEvent{Type: "text", Text: l.Event.Delta.Text}, true, nil
			}
		case "content_block_start":
			if l.Event.ContentBlock.Type == "tool_use" {
				return ClaudeEvent{Type: "tool", ToolName: l.Event.ContentBlock.Name,
					ToolInput: string(l.Event.ContentBlock.Input)}, true, nil
			}
		}
		return ClaudeEvent{}, false, nil
	case "result":
		isErr := l.IsError || (l.Subtype != "" && l.Subtype != "success")
		return ClaudeEvent{Type: "result", Result: l.Result, IsError: isErr}, true, nil
	default:
		return ClaudeEvent{}, false, nil
	}
}

// TurnRecord 是要落库的一轮记录。
type TurnRecord struct {
	Role       string
	Content    string
	ToolEvents []agenthub.ToolEvent
}

// TurnAccumulator 把一行行事件聚合成回合记录；Flush 后重置。
type TurnAccumulator struct {
	text     strings.Builder
	thinking strings.Builder
	tools    []agenthub.ToolEvent
	result   string
	isErr    bool
}

func (a *TurnAccumulator) Feed(ev ClaudeEvent) {
	switch ev.Type {
	case "message":
		for _, block := range ev.Blocks {
			a.Feed(block)
		}
	case "text":
		a.text.WriteString(ev.Text)
	case "thinking":
		a.thinking.WriteString(ev.Text)
	case "tool":
		a.tools = append(a.tools, agenthub.ToolEvent{Name: ev.ToolName, Input: ev.ToolInput})
	case "result":
		a.result = ev.Result
		a.isErr = ev.IsError
	}
}

// Flush 返回本轮记录：正文优先用 text；没有 text 时回退 thinking（真实工具
// 驱动回合常见只有 thinking+tool_use），避免 assistant 回合正文为空。
func (a *TurnAccumulator) Flush() []TurnRecord {
	content := a.text.String()
	if content == "" {
		content = a.thinking.String()
	}
	if content == "" && len(a.tools) == 0 {
		a.Reset()
		return nil
	}
	rec := TurnRecord{Role: "assistant", Content: content, ToolEvents: a.tools}
	a.Reset()
	return []TurnRecord{rec}
}

// ResultIsError 报告本轮 result 事件是否错误（Flush 前有效）。
func (a *TurnAccumulator) ResultIsError() bool { return a.isErr }

// Reset 清空累计状态。
func (a *TurnAccumulator) Reset() {
	a.text.Reset()
	a.thinking.Reset()
	a.tools = nil
	a.result = ""
	a.isErr = false
}
