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

// AnthropicAdapter 对接 Anthropic Messages API 及其兼容端点
// （api.anthropic.com、DeepSeek anthropic 兼容路径等）。
// base_url 形如 https://api.anthropic.com；路径固定 /v1/messages。
type AnthropicAdapter struct{}

const anthropicVersion = "2023-06-01"

func (a *AnthropicAdapter) Kind() string { return KindAnthropic }

// Test 用 max_tokens=1 的最小 messages 调用：兼容端点对 /v1/models 支持
// 不齐，真实收一个 completion 才能确认凭据与模型都可用。
func (a *AnthropicAdapter) Test(ctx context.Context, c Connection) error {
	if strings.TrimSpace(c.Model) == "" {
		return errors.New("anthropic 连接必须配置 model")
	}
	body, err := json.Marshal(map[string]any{
		"model":      c.Model,
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, trimBase(c.BaseURL)+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", anthropicVersion)
	if c.CredentialPlain != "" {
		req.Header.Set("x-api-key", c.CredentialPlain)
	}
	resp, err := httpClient(30 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{StatusVal: resp.StatusCode, Code: "http_" + fmt.Sprintf("%d", resp.StatusCode),
			Message: string(raw), RetryableVal: resp.StatusCode >= 500}
	}
	return nil
}

func (a *AnthropicAdapter) SendTurn(ctx context.Context, c Connection, history []TurnInput, _ TurnMeta) (TurnOutput, error) {
	if strings.TrimSpace(c.Model) == "" {
		return TurnOutput{}, errors.New("anthropic 连接必须配置 model")
	}
	msgs := make([]map[string]string, 0, len(history))
	for _, t := range history {
		msgs = append(msgs, map[string]string{"role": t.Role, "content": t.Text})
	}
	body, err := json.Marshal(map[string]any{
		"model":      c.Model,
		"max_tokens": 8192,
		"messages":   msgs,
		"stream":     false,
	})
	if err != nil {
		return TurnOutput{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, trimBase(c.BaseURL)+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return TurnOutput{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", anthropicVersion)
	if c.CredentialPlain != "" {
		req.Header.Set("x-api-key", c.CredentialPlain)
	}
	resp, err := httpClient(120 * time.Second).Do(req)
	if err != nil {
		return TurnOutput{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return TurnOutput{}, &APIError{StatusVal: resp.StatusCode, Code: "http_" + fmt.Sprintf("%d", resp.StatusCode),
			Message: string(raw), RetryableVal: resp.StatusCode >= 500}
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Model string `json:"model"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TurnOutput{}, fmt.Errorf("响应解析失败: %w", err)
	}
	out := TurnOutput{Model: parsed.Model, UsageIn: parsed.Usage.InputTokens, UsageOut: parsed.Usage.OutputTokens, RawStatus: resp.StatusCode}
	var sb strings.Builder
	for _, blk := range parsed.Content {
		if blk.Type == "text" {
			sb.WriteString(blk.Text)
		}
	}
	out.Reply = sb.String()
	return out, nil
}
