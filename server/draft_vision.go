package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// 视觉适配层：norma v0.4.3 的 ContentBlock 没有 image 字段，所以这一条边界自己
// 拼 OpenAI / Anthropic 的原始请求。约束：
//   - 只认全局 LLM 配置；没有配置或不支持的格式一律降级为 errVisionUnavailable，
//     由填题助手回固定文案，不把整次请求做失败。
//   - 图片先按 owner 从库里取，只读服务端路径；读盘有大小上限。
//   - 失败只报状态码，不把响应体（可能含 key 回显/提示词）或图片路径写进错误与日志。

var errVisionUnavailable = errors.New("vision unavailable")

const (
	draftVisionPrompt    = "提取图片中与 CTF 题目有关的信息（题名、题面、地址、提示），只输出纯文本要点；不要推测不存在的内容。"
	draftVisionMaxTokens = 800
	draftVisionTimeout   = 60 * time.Second
	draftVisionBodyLimit = 1 << 20
)

// draftVisionFormatSupported 只接受实现了多模态消息的两种协议。
func draftVisionFormatSupported(format llm.Format) bool {
	return format == llm.FormatOpenAI || format == llm.FormatAnthropic
}

func (s *Server) DescribeDraftImages(ctx context.Context, draftID string, ownerID int64, imageIDs []string) (string, error) {
	if len(imageIDs) == 0 {
		return "", errors.New("没有可识别的图片")
	}
	_, cfg, ok := s.globalProvider()
	return s.describeDraftImages(ctx, draftID, ownerID, imageIDs, cfg, ok)
}

func (s *Server) describeDraftImages(ctx context.Context, draftID string, ownerID int64, imageIDs []string, cfg agent.Config, ready bool) (string, error) {
	if !ready || strings.TrimSpace(cfg.Model) == "" || !draftVisionFormatSupported(cfg.Format) {
		return "", errVisionUnavailable
	}

	images := make([]draftVisionImage, 0, len(imageIDs))
	for _, imageID := range imageIDs {
		img, err := s.m.pg.DraftImageForOwner(draftID, imageID, ownerID)
		if err != nil {
			return "", err
		}
		data, err := readDraftImageBytes(s.dataDir, img)
		if err != nil {
			return "", err
		}
		images = append(images, draftVisionImage{mime: img.Mime, data: data})
	}

	body, err := draftVisionPayload(cfg, images)
	if err != nil {
		return "", err
	}
	resp, err := s.postDraftVision(ctx, cfg, body)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(extractDraftVisionText(cfg.Format, resp))
	if text == "" {
		return "", errors.New("图片识别未返回文本")
	}
	return text, nil
}

type draftVisionImage struct {
	mime string
	data []byte
}

// readDraftImageBytes 按库里的相对路径读图，先 stat 卡大小再读，避免超大文件进内存。
func readDraftImageBytes(dataDir string, img db.DraftImage) ([]byte, error) {
	full, err := resolveDraftImagePath(dataDir, img.StoredPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, errors.New("读取图片失败")
	}
	if info.Size() > draftImageMaxBytes {
		return nil, errors.New("图片超过大小上限")
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, errors.New("读取图片失败")
	}
	return data, nil
}

// draftVisionPayload 按协议拼请求体：图片在前提要，提示词收尾。
func draftVisionPayload(cfg agent.Config, images []draftVisionImage) ([]byte, error) {
	content := make([]any, 0, len(images)+1)
	for _, img := range images {
		encoded := base64.StdEncoding.EncodeToString(img.data)
		if cfg.Format == llm.FormatAnthropic {
			content = append(content, map[string]any{
				"type":   "image",
				"source": map[string]any{"type": "base64", "media_type": img.mime, "data": encoded},
			})
			continue
		}
		content = append(content, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": "data:" + img.mime + ";base64," + encoded},
		})
	}
	content = append(content, map[string]any{"type": "text", "text": draftVisionPrompt})
	return json.Marshal(map[string]any{
		"model":      cfg.Model,
		"max_tokens": draftVisionMaxTokens,
		"messages": []any{map[string]any{
			"role":    "user",
			"content": content,
		}},
	})
}

func draftVisionEndpoint(cfg agent.Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.Format == llm.FormatAnthropic {
		return base + "/v1/messages"
	}
	return base + "/chat/completions"
}

// postDraftVision 发一次识别请求，返回响应体。错误只带状态码。
func (s *Server) postDraftVision(ctx context.Context, cfg agent.Config, body []byte) ([]byte, error) {
	endpoint := draftVisionEndpoint(cfg)
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("视觉模型地址无效")
	}
	ctx, cancel := context.WithTimeout(ctx, draftVisionTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("构造视觉请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Format == llm.FormatAnthropic {
		req.Header.Set("x-api-key", cfg.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	client := &http.Client{
		Timeout: draftVisionTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			// 图片与认证只发送到配置的端点，3xx 交给下方状态码检查。
			return http.ErrUseLastResponse
		},
	}
	if cfg.Proxy != "" {
		proxyURL, err := url.Parse(cfg.Proxy)
		if err != nil {
			return nil, errors.New("视觉代理配置无效")
		}
		client.Transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("视觉模型请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("视觉模型返回状态 %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, draftVisionBodyLimit))
	if err != nil {
		return nil, errors.New("读取视觉模型响应失败")
	}
	return raw, nil
}

// extractDraftVisionText 取模型正文：OpenAI 读 choices[0].message.content，
// Anthropic 拼接 content 里 type=text 的块。
func extractDraftVisionText(format llm.Format, raw []byte) string {
	if format == llm.FormatAnthropic {
		var out struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return ""
		}
		var sb strings.Builder
		for _, blk := range out.Content {
			if blk.Type == "text" {
				sb.WriteString(blk.Text)
			}
		}
		return sb.String()
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return ""
	}
	return out.Choices[0].Message.Content
}
