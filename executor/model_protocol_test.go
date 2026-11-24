package executor

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// U4 纯逻辑测试：版本化模型协议 DTO 的解码严格性与事件/完整响应形状。
// 不需要数据库，也不启动任何上游 provider。

func validRequestJSON() string {
	return `{
		"protocol_version": 1,
		"call_id": "c-8f2e",
		"attempt_no": 1,
		"system": ["你是接线员", "只回报事实"],
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "列出目录"},
				{"type": "tool_result", "tool_use_id": "toolu_01", "content": [{"type": "text", "text": "a.txt"}]}
			]},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "先看根目录", "signature": "sig"},
				{"type": "tool_use", "tool_id": "toolu_02", "tool_name": "list_dir", "tool_input": {"path": "."}}
			]}
		],
		"tools": [{"name": "list_dir", "description": "列目录", "input_schema": {"type": "object"}}],
		"max_tokens": 1024,
		"temperature": 0.2,
		"stop": ["</done>"],
		"thinking": "enabled"
	}`
}

// 完整请求可往返，且序列化结果只有显式字段（无端点/凭据键）。
func TestModelRequestRoundTrip(t *testing.T) {
	req, err := DecodeModelRequest(strings.NewReader(validRequestJSON()))
	if err != nil {
		t.Fatalf("合法请求被拒: %v", err)
	}
	if req.CallID != "c-8f2e" || req.AttemptNo != 1 || len(req.Messages) != 2 || req.Temperature == nil {
		t.Fatalf("解码结果不符: %+v", req)
	}
	frame, err := EncodeModelFrame(req)
	if err != nil {
		t.Fatalf("合法请求无法编码: %v", err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(frame, &probe); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"url", "base_url", "api_key", "headers", "model", "profile_id", "redirect"} {
		if _, ok := probe[forbidden]; ok {
			t.Fatalf("协议帧泄漏端点字段 %q: %s", forbidden, frame)
		}
	}
}

// 未知字段整帧拒绝：自由 URL / provider key / headers / profile 覆盖不能借 JSON 透传。
func TestModelRequestRejectsUnknownFields(t *testing.T) {
	for _, extra := range []string{
		`"url": "http://127.0.0.1:3425/v1"`,
		`"base_url": "https://api.example.com"`,
		`"api_key": "dummy-key-value"`,
		`"headers": {"Authorization": "Bearer x"}`,
		`"model": "other-model"`,
		`"profile_id": 9`,
		`"redirect": true`,
		`"stream": false`,
	} {
		doc := `{"protocol_version":1,"call_id":"c1","attempt_no":1,` +
			`"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` + extra + `}`
		if _, err := DecodeModelRequest(strings.NewReader(doc)); !errors.Is(err, ErrModelProtocolInvalid) {
			t.Fatalf("%s 必须被拒，得到 %v", extra, err)
		}
	}
}

func TestModelRequestValidation(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{
			"protocol_version": 1,
			"call_id":          "c1",
			"attempt_no":       1,
			"messages": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
			},
		}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"version", func(m map[string]any) { m["protocol_version"] = 2 }},
		{"call_id_empty", func(m map[string]any) { m["call_id"] = "" }},
		{"call_id_url", func(m map[string]any) { m["call_id"] = "http://evil/c1" }},
		{"call_id_space", func(m map[string]any) { m["call_id"] = "c 1" }},
		{"attempt_zero", func(m map[string]any) { m["attempt_no"] = 0 }},
		{"messages_empty", func(m map[string]any) { m["messages"] = []any{} }},
		{"role_system", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "system", "content": []any{map[string]any{"type": "text", "text": "x"}}}}
		}},
		{"content_empty", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{}}}
		}},
		{"block_unknown", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "text": "x"}}}}
		}},
		{"tool_use_no_id", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "tool_name": "list_dir", "tool_input": map[string]any{}}}}}
		}},
		{"tool_use_bad_input", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "tool_id": "t1", "tool_name": "list_dir", "tool_input": []any{1}}}}}
		}},
		{"tool_result_no_id", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result"}}}}
		}},
		{"tool_result_nested_tool_use", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": []any{
					map[string]any{"type": "tool_use", "tool_id": "t2", "tool_name": "x"}}}}}}
		}},
		{"thinking_empty", func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking"}}}}
		}},
		{"tool_bad_name", func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "bad name", "input_schema": map[string]any{}}}
		}},
		{"tool_bad_schema", func(m map[string]any) {
			m["tools"] = []any{map[string]any{"name": "ok", "input_schema": []any{}}}
		}},
		{"max_tokens_negative", func(m map[string]any) { m["max_tokens"] = -1 }},
		{"temperature_high", func(m map[string]any) { m["temperature"] = 3 }},
		{"thinking_bad", func(m map[string]any) { m["thinking"] = "always" }},
		{"stop_too_many", func(m map[string]any) {
			m["stop"] = []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
		}},
		{"stop_empty", func(m map[string]any) { m["stop"] = []any{""} }},
	}
	for _, tc := range cases {
		m := base()
		tc.mutate(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeModelRequest(strings.NewReader(string(raw))); !errors.Is(err, ErrModelProtocolInvalid) {
			t.Fatalf("%s 必须被拒，得到 %v", tc.name, err)
		}
	}
}

func TestModelStreamEventValidationAndSeq(t *testing.T) {
	usage := `"usage":{"input_tokens":10,"output_tokens":5}`
	valid := []string{
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"message_start",` + usage + `}`,
		`{"protocol_version":1,"call_id":"c1","seq":2,"type":"thinking_delta","text":"想"}`,
		`{"protocol_version":1,"call_id":"c1","seq":3,"type":"thinking_signature","text":"sig"}`,
		`{"protocol_version":1,"call_id":"c1","seq":4,"type":"text_delta","text":"好"}`,
		`{"protocol_version":1,"call_id":"c1","seq":5,"type":"tool_use_start","tool_id":"t1","tool_name":"list_dir"}`,
		`{"protocol_version":1,"call_id":"c1","seq":6,"type":"tool_input_delta","text":"{\"path\":"}`,
		`{"protocol_version":1,"call_id":"c1","seq":7,"type":"message_delta","stop_reason":"tool_use",` + usage + `}`,
		`{"protocol_version":1,"call_id":"c1","seq":8,"type":"message_stop"}`,
		`{"protocol_version":1,"call_id":"c1","seq":9,"type":"error","error":{"code":"upstream_error","message":"timeout","retryable":true}}`,
	}
	var guard StreamSeqGuard
	for i, doc := range valid {
		ev, err := DecodeModelStreamEvent(strings.NewReader(doc))
		if err != nil {
			t.Fatalf("合法事件 %d 被拒: %v", i, err)
		}
		if err := guard.Accept(ev); err != nil {
			t.Fatalf("合法事件 %d 序号被拒: %v", i, err)
		}
	}

	// 重放/回退/跨调用混流都拒绝。
	replay := StreamEventDTO{ProtocolVersion: 1, CallID: "c1", Seq: 9, Type: ModelEventMessageStop}
	if err := guard.Accept(replay); err == nil {
		t.Fatal("重复 seq 必须被拒")
	}
	if err := guard.Accept(StreamEventDTO{ProtocolVersion: 1, CallID: "c2", Seq: 10, Type: ModelEventMessageStop}); err == nil {
		t.Fatal("跨调用事件必须被拒")
	}
	fresh := StreamSeqGuard{}
	if err := fresh.Accept(StreamEventDTO{ProtocolVersion: 1, CallID: "c1", Seq: 2, Type: ModelEventMessageStop}); err != nil {
		t.Fatalf("新调用首帧: %v", err)
	}
	if err := fresh.Accept(StreamEventDTO{ProtocolVersion: 1, CallID: "c1", Seq: 2, Type: ModelEventMessageStop}); err == nil {
		t.Fatal("乱序 seq 必须被拒")
	}

	invalid := []string{
		`{"protocol_version":1,"call_id":"c1","seq":0,"type":"text_delta","text":"x"}`,
		`{"protocol_version":2,"call_id":"c1","seq":1,"type":"text_delta","text":"x"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"nope"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"text_delta"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"tool_use_start","tool_id":"t1"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"tool_input_delta"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"error"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"error","error":{"code":"boom"}}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"message_delta","stop_reason":"bad reason"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"text_delta","text":"x","tool_id":"t1"}`,
		`{"protocol_version":1,"call_id":"c1","seq":1,"type":"text_delta","text":"x","usage":{"input_tokens":-1}}`,
	}
	for i, doc := range invalid {
		if _, err := DecodeModelStreamEvent(strings.NewReader(doc)); !errors.Is(err, ErrModelProtocolInvalid) {
			t.Fatalf("非法事件 %d 必须被拒，得到 %v", i, err)
		}
	}
}

func TestModelCompleteResponseValidation(t *testing.T) {
	good := `{"protocol_version":1,"call_id":"c1","finish_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":4},
		"message":{"role":"assistant","content":[
			{"type":"text","text":"done"},
			{"type":"tool_use","tool_id":"t1","tool_name":"list_dir","tool_input":{"path":"."}}]}}`
	resp, err := DecodeModelCompleteResponse(strings.NewReader(good))
	if err != nil {
		t.Fatalf("合法完整响应被拒: %v", err)
	}
	if len(resp.Message.Content) != 2 || resp.Usage.OutputTokens != 4 {
		t.Fatalf("解码结果不符: %+v", resp)
	}

	bad := []string{
		`{"protocol_version":1,"call_id":"c1","message":{"role":"user","content":[{"type":"text","text":"x"}]}}`,
		`{"protocol_version":1,"call_id":"c1","message":{"role":"assistant","content":[]}}`,
		`{"protocol_version":1,"call_id":"c1","message":{"role":"assistant","content":[{"type":"text","text":"x"}]},"usage":{"output_tokens":-2}}`,
		`{"protocol_version":1,"call_id":"c1","finish_reason":"bad reason","message":{"role":"assistant","content":[{"type":"text","text":"x"}]}}`,
		`{"protocol_version":1,"call_id":"c1","message":{"role":"assistant","content":[{"type":"text","text":"x"}]},"url":"http://x"}`,
	}
	for i, doc := range bad {
		if _, err := DecodeModelCompleteResponse(strings.NewReader(doc)); !errors.Is(err, ErrModelProtocolInvalid) {
			t.Fatalf("非法完整响应 %d 必须被拒，得到 %v", i, err)
		}
	}
}

func TestModelFrameLimits(t *testing.T) {
	huge := `{"protocol_version":1,"call_id":"c1","attempt_no":1,"messages":[{"role":"user","content":[{"type":"text","text":"` +
		strings.Repeat("x", MaxModelFrameBytes) + `"}]}]}`
	if _, err := DecodeModelRequest(strings.NewReader(huge)); !errors.Is(err, ErrModelProtocolInvalid) {
		t.Fatalf("超长帧必须被拒，得到 %v", err)
	}
	if _, err := EncodeModelFrame(CompletionRequestDTO{
		ProtocolVersion: 1, CallID: "c1", AttemptNo: 1,
		Messages: []ModelMessageDTO{{Role: ModelMessageUser, Content: []ModelContentBlockDTO{
			{Type: ModelBlockText, Text: strings.Repeat("x", MaxModelFrameBytes)}}}},
	}); !errors.Is(err, ErrModelProtocolInvalid) {
		t.Fatalf("编码超长帧必须被拒，得到 %v", err)
	}
	two := `{"protocol_version":1,"call_id":"c1","attempt_no":1,"messages":[{"role":"user","content":[{"type":"text","text":"x"}]}]} {}`
	if _, err := DecodeModelRequest(strings.NewReader(two)); !errors.Is(err, ErrModelProtocolInvalid) {
		t.Fatalf("多值帧必须被拒，得到 %v", err)
	}
	if _, err := DecodeModelRequest(nil); !errors.Is(err, ErrModelProtocolInvalid) {
		t.Fatalf("空帧必须被拒，得到 %v", err)
	}
}
