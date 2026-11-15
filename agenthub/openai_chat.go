package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIChatAdapter 对接 OpenAI Chat Completions 兼容端点
// （DeepSeek、OpenRouter、vLLM、Ollama openai 模式等）。
// base_url 形如 https://api.deepseek.com 或 https://host/v1。
type OpenAIChatAdapter struct{}

func (a *OpenAIChatAdapter) Kind() string { return KindOpenAIChat }

// Test 用 GET /models 探活：兼容生态里最普遍、且不消耗 token 的端点。
func (a *OpenAIChatAdapter) Test(ctx context.Context, c Connection) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, trimBase(c.BaseURL)+"/models", nil)
	if err != nil {
		return err
	}
	if c.CredentialPlain != "" {
		req.Header.Set("Authorization", "Bearer "+c.CredentialPlain)
	}
	resp, err := httpClient(15 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{StatusVal: resp.StatusCode, Code: "http_" + itoa(resp.StatusCode),
			Message: "GET /models 非 2xx", RetryableVal: resp.StatusCode >= 500}
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return nil
}

type openaiMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (a *OpenAIChatAdapter) SendTurn(ctx context.Context, c Connection, history []TurnInput, _ TurnMeta) (TurnOutput, error) {
	if strings.TrimSpace(c.Model) == "" {
		return TurnOutput{}, errors.New("openai-chat 连接必须配置 model")
	}
	msgs := make([]openaiMessage, 0, len(history))
	for _, t := range history {
		msgs = append(msgs, openaiMessage{Role: t.Role, Content: t.Text})
	}
	body, err := json.Marshal(map[string]any{
		"model":    c.Model,
		"messages": msgs,
		"stream":   false,
	})
	if err != nil {
		return TurnOutput{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, trimBase(c.BaseURL)+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return TurnOutput{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.CredentialPlain != "" {
		req.Header.Set("Authorization", "Bearer "+c.CredentialPlain)
	}
	resp, err := httpClient(120 * time.Second).Do(req)
	if err != nil {
		return TurnOutput{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return TurnOutput{}, &APIError{StatusVal: resp.StatusCode, Code: "http_" + itoa(resp.StatusCode),
			Message: string(raw), RetryableVal: resp.StatusCode >= 500}
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Model string `json:"model"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TurnOutput{}, fmt.Errorf("响应解析失败: %w", err)
	}
	out := TurnOutput{Model: parsed.Model, UsageIn: parsed.Usage.PromptTokens, UsageOut: parsed.Usage.CompletionTokens, RawStatus: resp.StatusCode}
	if len(parsed.Choices) > 0 {
		out.Reply = parsed.Choices[0].Message.Content
	}
	return out, nil
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }
