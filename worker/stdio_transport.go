package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/executor"
)

// stdio 传输（计划 2026-11-23 U6 / KTD6，修复 GPT 审查 C1）。隔离模式下 guest 不持
// HTTP 出站能力：模型/MCP 请求经 executor.StdioWorker 写帧到 stdout，由 executor
// 转发到平台固定端点，响应帧回 stdin。URL/平台 token/session/epoch/slots。

// StdioRelayProvider 经 stdio 帧管道实现 llm.Provider（隔离模式替代 HTTP RelayProvider）。
type StdioRelayProvider struct {
	sw         *executor.StdioWorker
	slot       int
	intentID   int64
	generation int64
}

// NewStdioRelayProvider 构造 stdio 模型 provider。
func NewStdioRelayProvider(sw *executor.StdioWorker, slot int, intentID, generation int64) *StdioRelayProvider {
	return &StdioRelayProvider{sw: sw, slot: slot, intentID: intentID, generation: generation}
}

func (p *StdioRelayProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	dto := requestToDTO(relayCallID(), req)
	stream, err := p.sw.Model(ctx, p.slot, p.intentID, p.generation, false, dto)
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	defer stream.Close()
	resp, err := stream.Complete()
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	return messageFromDTO(resp.Message), resp.FinishReason, usageFromDTO(resp.Usage), nil
}

func (p *StdioRelayProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		dto := requestToDTO(relayCallID(), req)
		stream, err := p.sw.Model(ctx, p.slot, p.intentID, p.generation, true, dto)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		defer stream.Close()
		for {
			ev, err := stream.NextEvent()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			if ev.Type == executor.ModelEventError {
				yield(llm.StreamEvent{}, ErrRelayRejected)
				return
			}
			if !yield(streamEventFromDTO(ev), nil) {
				return
			}
		}
	}
}

// StdioCollabClient 经 stdio 帧管道调协作九工具（隔离模式替代 HTTP CollabClient）。
type StdioCollabClient struct {
	sw   *executor.StdioWorker
	slot int
}

// NewStdioCollabClient 构造 stdio 协作客户端。
func NewStdioCollabClient(sw *executor.StdioWorker, slot int) *StdioCollabClient {
	return &StdioCollabClient{sw: sw, slot: slot}
}

func (c *StdioCollabClient) callTool(ctx context.Context, tool string, args any) (json.RawMessage, error) {
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	result, err := c.sw.Call(ctx, c.slot, "tools/call", params)
	if err != nil {
		return nil, err
	}
	return decodeCollabContent(result)
}

func (c *StdioCollabClient) ClaimIntent(ctx context.Context, operationID string, intentID int64) (*Assignment, error) {
	raw, err := c.callTool(ctx, "claim_intent", map[string]any{"operation_id": operationID, "intent_id": intentID})
	if err != nil {
		return nil, err
	}
	var a Assignment
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *StdioCollabClient) RenewWork(ctx context.Context, intentID, generation, ackSeq int64) (*Assignment, error) {
	raw, err := c.callTool(ctx, "renew_work", map[string]any{"intent_id": intentID, "generation": generation, "control_seq": ackSeq})
	if err != nil {
		return nil, err
	}
	var a Assignment
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *StdioCollabClient) RecordFact(ctx context.Context, operationID string, intentID, generation int64, fact map[string]any) (int64, error) {
	raw, err := c.callTool(ctx, "record_fact", map[string]any{"operation_id": operationID, "intent_id": intentID, "generation": generation, "fact": fact})
	if err != nil {
		return 0, err
	}
	var out struct {
		FactID int64 `json:"fact_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, err
	}
	return out.FactID, nil
}

func (c *StdioCollabClient) CompleteIntent(ctx context.Context, operationID string, intentID, generation int64, finalState, summary string) (bool, error) {
	raw, err := c.callTool(ctx, "complete_intent", map[string]any{"operation_id": operationID, "intent_id": intentID, "generation": generation, "final_state": finalState, "summary": summary})
	if err != nil {
		return false, err
	}
	var out struct {
		Completed bool `json:"completed"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, err
	}
	return out.Completed, nil
}

func (c *StdioCollabClient) GetWorkContext(ctx context.Context, intentID, generation int64, cursor string, limit int) (json.RawMessage, error) {
	return c.callTool(ctx, "get_work_context", map[string]any{"intent_id": intentID, "generation": generation, "cursor": cursor, "limit": limit})
}

// decodeCollabContent 从 MCP tools/call 结果信封取 content[0].text 载荷。
func decodeCollabContent(result json.RawMessage) (json.RawMessage, error) {
	var envelope struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		return nil, err
	}
	if envelope.IsError {
		return nil, errors.New("collab tool rejected")
	}
	if len(envelope.Content) == 0 {
		return nil, errors.New("empty collab tool result")
	}
	return json.RawMessage(envelope.Content[0].Text), nil
}