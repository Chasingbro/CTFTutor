package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agenthub"
)

// ---------- LLM 一句话构建接入（P3） ----------
//
// 产物是草稿：只回传前端回填表单，不落库、不写日志（设计稿 §7）。
// 凭据永远手输——LLM 输出里的任何 key 形态字段都不进入创建流程。

const suggestSystemPrompt = `你是 CTFTutor 的接入配置助手。用户会用一句话描述他想接入的"线上 agent 平台"。
你的任务是把描述转换成下面 JSON 草稿（只输出 JSON，不要输出其他文字）：

{
  "adapter_kind": "openai-chat" | "anthropic" | "http-template",
  "base_url": "端点基址（openai-chat 形如 https://host 或 https://host/v1；anthropic 形如 https://host；http-template 为模板里的 {{base_url}}）",
  "model": "模型名（平台不区分模型时留空字符串）",
  "auth_style": "bearer | x-api-key | custom | none",
  "template": null 或 http-template 对象,
  "notes": "一句话说明（中文，给填表人看的提示）"
}

三种 adapter 的形状：
- openai-chat：POST {base_url}/chat/completions，Authorization: Bearer。适用于任何 OpenAI Chat Completions 兼容服务（DeepSeek、OpenRouter、vLLM、Ollama openai 模式等）。
- anthropic：POST {base_url}/v1/messages，x-api-key + anthropic-version: 2023-06-01。适用于 Anthropic Messages API 及其兼容端点。
- http-template：任意 HTTP 端点，用 template 对象声明：
  {"method":"POST","url":"{{base_url}}/path","headers":{"Authorization":"Bearer {{credential}}"},
   "body":"{\"prompt\": {{message_json}}, \"sessionId\": {{session_key | 不支持管道，直接用 {{session_key}}}}",
   "reply_extract":"$.output.text","done_extract":"$.status == 'completed'" 或省略,
   "poll":{"url":"{{base_url}}/run/{{id}}","id_extract":"$.id","interval_ms":3000,"max_polls":60}（可选）}
  模板变量白名单：base_url、credential、model、message、message_json（已 JSON 转义）、session_key、poll.url 里额外允许 id。
  reply_extract 必填，是极简 JSONPath（$.a.b[0].c）。

选择原则：能明确判断是 OpenAI 兼容就用 openai-chat；Anthropic Messages 就用 anthropic；
都不是（自定义 RPC/私有 agent 服务）才用 http-template。base_url 用户没给就填空字符串，
在 notes 里提示需要用户补充。绝不编造具体 API key。`

type agentHubSuggestDraft struct {
	AdapterKind string          `json:"adapter_kind"`
	BaseURL     string          `json:"base_url"`
	Model       string          `json:"model"`
	AuthStyle   string          `json:"auth_style,omitempty"`
	Template    json.RawMessage `json:"template,omitempty"`
	Notes       string          `json:"notes,omitempty"`
}

func (s *Server) ahSuggest(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" || len(text) > 2000 {
		writeErr(w, 400, "text 必填且不超过 2000 字")
		return
	}
	prov, _, ok := s.globalProvider()
	if !ok {
		writeErr(w, 503, "未配置 LLM，无法生成接入草稿；请先在 LLM 设置里配置模型")
		return
	}
	maxTokens := 1500
	reqMsg := llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock(text)}}
	completionReq := llm.CompletionRequest{
		System:    []string{suggestSystemPrompt},
		Messages:  []llm.Message{reqMsg},
		MaxTokens: maxTokens,
	}
	msg, _, _, err := prov.Complete(r.Context(), completionReq)
	if err != nil {
		writeErr(w, 502, "LLM 调用失败: "+err.Error())
		return
	}
	var sb strings.Builder
	for _, blk := range msg.Content {
		if blk.Type == llm.BlockText {
			sb.WriteString(blk.Text)
		}
	}
	draft, err := parseSuggestDraft(sb.String())
	if err != nil {
		writeErr(w, 502, "草稿解析失败（模型未返回合法 JSON）: "+err.Error())
		return
	}
	if err := validateSuggestDraft(draft); err != nil {
		writeErr(w, 502, "草稿校验失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"draft": draft})
}

// parseSuggestDraft 从回复中截取第一段完整 JSON 对象。
func parseSuggestDraft(reply string) (*agentHubSuggestDraft, error) {
	reply = strings.TrimSpace(reply)
	reply = strings.TrimPrefix(reply, "```json")
	reply = strings.TrimPrefix(reply, "```")
	reply = strings.TrimSuffix(reply, "```")
	start := strings.Index(reply, "{")
	end := strings.LastIndex(reply, "}")
	if start < 0 || end <= start {
		return nil, errNoJSON
	}
	var d agentHubSuggestDraft
	if err := json.Unmarshal([]byte(reply[start:end+1]), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// validateSuggestDraft 服务端硬校验：kind 合法、URL 可解析、模板变量在
// 白名单内。base_url 允许为空（用户没给时由前端提示补充）。
func validateSuggestDraft(d *agentHubSuggestDraft) error {
	if !agenthub.KnownKind(d.AdapterKind) {
		return errBadKind
	}
	if strings.TrimSpace(d.BaseURL) != "" {
		if err := validateAgentHubBaseURL(d.BaseURL, true); err != nil {
			return errBadURL
		}
	}
	if d.AdapterKind == agenthub.KindHTTPTemplate {
		if len(d.Template) == 0 {
			return errNoTemplate
		}
		if _, err := agenthub.ValidateHTTPTemplate(d.Template); err != nil {
			return errBadTemplate
		}
	}
	return nil
}

type suggestErr string

func (e suggestErr) Error() string { return string(e) }

const (
	errNoJSON      = suggestErr("模型回复中没有 JSON")
	errBadKind     = suggestErr("adapter_kind 不合法")
	errBadURL      = suggestErr("base_url 不合法（http 明文/内网端点仍需人工勾选）")
	errNoTemplate  = suggestErr("http-template 缺少 template")
	errBadTemplate = suggestErr("template 校验失败（字段缺失或变量越界）")
)
