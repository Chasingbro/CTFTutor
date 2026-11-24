package worker

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/executor"
)

// fakeWorkerRelay 是 executor 侧 fake 平台中继（MCP/模型），证明 guest stdio 路径
// 不经 HTTP 即可完成 claim 与模型调用（KTD6/C1）。
type fakeWorkerRelay struct{}

func (fakeWorkerRelay) MCP(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	var call struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(params, &call)
	var result any
	switch call.Name {
	case "claim_intent":
		result = Assignment{ID: 1, SessionID: 1, Epoch: 1, IntentID: 7, WorkerSlot: 0, Generation: 1, State: "running"}
	case "complete_intent":
		result = map[string]any{"completed": true}
	default:
		result = map[string]any{}
	}
	text, _ := json.Marshal(result)
	return json.Marshal(map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(text)}},
		"isError": false,
	})
}

func (fakeWorkerRelay) ModelComplete(ctx context.Context, target executor.WorkerModelTarget, req executor.CompletionRequestDTO) (executor.CompleteResponseDTO, error) {
	return executor.CompleteResponseDTO{
		ProtocolVersion: executor.ModelProtocolVersion, CallID: req.CallID,
		Message:      executor.ModelMessageDTO{Role: "assistant", Content: []executor.ModelContentBlockDTO{{Type: "text", Text: "pipe-ok"}}},
		FinishReason: "stop", Usage: executor.ModelUsageDTO{InputTokens: 10, OutputTokens: 5},
	}, nil
}

func (fakeWorkerRelay) ModelStream(ctx context.Context, target executor.WorkerModelTarget, req executor.CompletionRequestDTO) (executor.WorkerStreamCall, error) {
	return nil, io.EOF
}

// U6/C1：guest 经 stdio 帧管道（无 HTTP）完成 claim 与模型 Complete。
func TestStdioTransportEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// guest stdout → executor in；executor out → guest stdin。
	execInReader, guestOutWriter := io.Pipe()
	guestInReader, execOutWriter := io.Pipe()

	sw := executor.NewStdioWorker(guestInReader, guestOutWriter)
	go func() { _ = sw.Pump() }()

	forwarder := &executor.WorkerForwarder{
		Relay:    fakeWorkerRelay{},
		Identity: executor.WorkerIdentity{SessionID: 1, Epoch: 1, Slots: 1, RuntimeKind: executor.KindBuiltinWorker},
		Deadline: time.Now().Add(time.Hour),
	}
	go func() { _ = forwarder.Serve(ctx, execInReader, execOutWriter) }()

	hello := executor.WorkerHello{
		ProtocolVersion: executor.WorkerTransportVersion, Binary: "/ctftutor-worker",
		WorkerVersion: "u5", RuntimeKind: executor.KindBuiltinWorker, Slots: 1, SessionID: 1, Epoch: 1,
		Tools: executor.CollabToolNames(),
	}
	if _, err := sw.Handshake(ctx, hello); err != nil {
		t.Fatalf("handshake: %v", err)
	}

	// 协作 claim 经 stdio。
	client := NewStdioCollabClient(sw, 0)
	a, err := client.ClaimIntent(ctx, "op-1", 0)
	if err != nil || a.IntentID != 7 || a.Generation != 1 {
		t.Fatalf("stdio claim: %+v %v", a, err)
	}

	// 模型 Complete 经 stdio。
	prov := NewStdioRelayProvider(sw, 0, 7, 1)
	msg, stop, usage, err := prov.Complete(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}})
	if err != nil {
		t.Fatalf("stdio model complete: %v", err)
	}
	if msg.Text() != "pipe-ok" || stop != "stop" || usage.OutputTokens != 5 {
		t.Fatalf("stdio model output: %q %q %+v", msg.Text(), stop, usage)
	}
	_ = sw.Close()
}