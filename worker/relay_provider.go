// Package worker 是隔离环境内的完整 LLM worker 运行时（计划 2026-11-23 U5）。
// 它复用 norma agentcore（与宿主同一 SDK 框架），不依赖平台 db 包：模型经受限
// 中继（RelayProvider→U4 /worker/model），协作经 MCP（U3 /mcp/worker）。原始
// provider key/DB 凭据不入 guest。
package worker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/executor"
)

// RelayProvider 是 guest 侧 llm.Provider：把 norma 请求转成私有 DTO 发往平台受限
// 中继，回传 DTO 转回 norma 事件。它不持有 provider key/URL/profile——只持本轮
// 模型能力令牌与中继地址（由 supervisor 固定配置）。中继不执行工具，工具由 guest
// SDK 本地执行。
type RelayProvider struct {
	baseURL    string // 平台中继基址（executor 固定配置，guest 不可改写）
	token      string // aud=worker_model 能力令牌
	intentID   int64
	generation int64
	http       *http.Client
}

// NewRelayProvider 构造中继 provider。baseURL/token 来自 supervisor 握手，不由 LLM 提供。
func NewRelayProvider(baseURL, token string, intentID, generation int64) *RelayProvider {
	return &RelayProvider{baseURL: strings.TrimRight(baseURL, "/"), token: token,
		intentID: intentID, generation: generation, http: &http.Client{}}
}

func relayCallID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return "wc-" + hex.EncodeToString(buf)
}

// ErrRelayRejected 表示中继拒绝（预算/停止/轮换/协议），guest 应停止或交 planner。
var ErrRelayRejected = errors.New("model relay rejected")

func (p *RelayProvider) endpoint(stream bool) string {
	u := p.baseURL + "/worker/model?intent_id=" + strconv.FormatInt(p.intentID, 10) +
		"&generation=" + strconv.FormatInt(p.generation, 10)
	if stream {
		u += "&stream=1"
	}
	return u
}

func (p *RelayProvider) post(ctx context.Context, stream bool, dto executor.CompletionRequestDTO) (*http.Response, error) {
	body, err := executor.EncodeModelFrame(dto)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(stream), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	res, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%w: status %d", ErrRelayRejected, res.StatusCode)
	}
	return res, nil
}

// Complete 经中继完成一次非流式调用。
func (p *RelayProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	dto := requestToDTO(relayCallID(), req)
	res, err := p.post(ctx, false, dto)
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	defer res.Body.Close()
	out, err := executor.DecodeModelCompleteResponse(io.LimitReader(res.Body, executor.MaxModelCallBytes))
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	return messageFromDTO(out.Message), out.FinishReason, usageFromDTO(out.Usage), nil
}

// Stream 经中继流式调用，解析 SSE DTO 帧转回 norma 事件。
func (p *RelayProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		dto := requestToDTO(relayCallID(), req)
		res, err := p.post(ctx, true, dto)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		defer res.Body.Close()
		reader := newSSEReader(io.LimitReader(res.Body, executor.MaxModelCallBytes))
		for {
			frame, readErr := reader.next()
			if readErr == io.EOF {
				return
			}
			if readErr != nil {
				yield(llm.StreamEvent{}, readErr)
				return
			}
			ev, decErr := executor.DecodeModelStreamEvent(bytes.NewReader(frame))
			if decErr != nil {
				yield(llm.StreamEvent{}, decErr)
				return
			}
			if ev.Type == executor.ModelEventError {
				code := ""
				if ev.Error != nil {
					code = ev.Error.Code
				}
				yield(llm.StreamEvent{}, fmt.Errorf("%w: %s", ErrRelayRejected, code))
				return
			}
			if !yield(streamEventFromDTO(ev), nil) {
				return
			}
		}
	}
}

// ---- DTO ↔ norma 转换（guest 侧，与 server 中继互逆）----

func requestToDTO(callID string, req llm.CompletionRequest) executor.CompletionRequestDTO {
	dto := executor.CompletionRequestDTO{
		ProtocolVersion: executor.ModelProtocolVersion,
		CallID:          callID, AttemptNo: 1,
		System: req.System, MaxTokens: req.MaxTokens, Temperature: req.Temperature,
		Stop: req.Stop, Thinking: req.Thinking,
	}
	for _, m := range req.Messages {
		dto.Messages = append(dto.Messages, executor.ModelMessageDTO{Role: string(m.Role), Content: blocksToDTO(m.Content)})
	}
	for _, t := range req.Tools {
		schema, _ := json.Marshal(t.InputSchema)
		dto.Tools = append(dto.Tools, executor.ModelToolDTO{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	return dto
}

func blocksToDTO(in []llm.ContentBlock) []executor.ModelContentBlockDTO {
	var out []executor.ModelContentBlockDTO
	for _, b := range in {
		out = append(out, executor.ModelContentBlockDTO{
			Type: string(b.Type), Text: b.Text, Thinking: b.Thinking, Signature: b.Signature,
			ToolID: b.ID, ToolName: b.Name, ToolInput: b.Input,
			ToolUseID: b.ToolUseID, Content: blocksToDTO(b.Content), IsError: b.IsError,
		})
	}
	return out
}

func messageFromDTO(m executor.ModelMessageDTO) llm.Message {
	return llm.Message{Role: llm.Role(m.Role), Content: blocksFromDTO(m.Content)}
}

func blocksFromDTO(in []executor.ModelContentBlockDTO) []llm.ContentBlock {
	var out []llm.ContentBlock
	for _, b := range in {
		out = append(out, llm.ContentBlock{
			Type: llm.BlockType(b.Type), Text: b.Text, Thinking: b.Thinking, Signature: b.Signature,
			ID: b.ToolID, Name: b.ToolName, Input: b.ToolInput,
			ToolUseID: b.ToolUseID, Content: blocksFromDTO(b.Content), IsError: b.IsError,
		})
	}
	return out
}

func usageFromDTO(u executor.ModelUsageDTO) llm.Usage {
	return llm.Usage{InputTokens: int(u.InputTokens), OutputTokens: int(u.OutputTokens),
		CacheReadTokens: int(u.CacheReadTokens), CacheWriteTokens: int(u.CacheWriteTokens)}
}

func streamEventFromDTO(ev executor.StreamEventDTO) llm.StreamEvent {
	out := llm.StreamEvent{Type: llm.StreamEventType(ev.Type), Text: ev.Text,
		ToolID: ev.ToolID, ToolName: ev.ToolName, StopReason: ev.StopReason}
	if ev.Usage != nil {
		out.Usage = usageFromDTO(*ev.Usage)
	}
	return out
}