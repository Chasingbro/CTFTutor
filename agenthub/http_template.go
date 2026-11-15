package agenthub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// KindHTTPTemplate 是规则适配：任意 HTTP 端点用模板声明请求与回复提取，
// 作为协议多样性兜底（设计稿 §3.2）。
const KindHTTPTemplate = "http-template"

// HTTPTemplate 存于 agent_connections.template（JSONB）。模板变量白名单：
// base_url / credential / model / message / message_json / session_key，
// 轮询阶段额外允许 id。禁止任意环境变量注入。
type HTTPTemplate struct {
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	ReplyText   string            `json:"reply_extract"`
	DoneExtract string            `json:"done_extract,omitempty"`
	Poll        *HTTPTemplatePoll `json:"poll,omitempty"`
}

type HTTPTemplatePoll struct {
	URL        string `json:"url"`
	IDExtract  string `json:"id_extract"`
	IntervalMs int    `json:"interval_ms,omitempty"`
	MaxPolls   int    `json:"max_polls,omitempty"`
}

var templateVarRe = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)

var allowedTemplateVars = map[string]bool{
	"base_url": true, "credential": true, "model": true,
	"message": true, "message_json": true, "session_key": true,
	// 轮询 URL 专用；SendTurn 渲染阶段不会出现。
	"id": true,
}

// ValidateHTTPTemplate 解析并校验模板；返回解析结果供适配器复用。
func ValidateHTTPTemplate(raw []byte) (*HTTPTemplate, error) {
	var t HTTPTemplate
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("template 不是合法 JSON: %w", err)
	}
	if strings.TrimSpace(t.URL) == "" {
		return nil, errors.New("template.url 必填")
	}
	if strings.TrimSpace(t.ReplyText) == "" {
		return nil, errors.New("template.reply_extract 必填")
	}
	if t.Method == "" {
		t.Method = http.MethodPost
	}
	t.Method = strings.ToUpper(t.Method)
	switch t.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, fmt.Errorf("template.method 不支持: %s", t.Method)
	}
	for _, field := range []string{t.URL, t.Body, t.ReplyText, t.DoneExtract} {
		if err := checkTemplateVars(field, false); err != nil {
			return nil, err
		}
	}
	for k, v := range t.Headers {
		_ = k
		if err := checkTemplateVars(v, false); err != nil {
			return nil, err
		}
	}
	if t.Poll != nil {
		if strings.TrimSpace(t.Poll.URL) == "" || strings.TrimSpace(t.Poll.IDExtract) == "" {
			return nil, errors.New("template.poll.url 与 id_extract 必填")
		}
		if err := checkTemplateVars(t.Poll.URL, true); err != nil {
			return nil, err
		}
	}
	return &t, nil
}

// checkTemplateVars 校验模板串里出现的变量都在白名单内。
func checkTemplateVars(s string, allowID bool) error {
	for _, m := range templateVarRe.FindAllStringSubmatch(s, -1) {
		name := m[1]
		if name == "id" {
			if allowID {
				continue
			}
			return errors.New("{{id}} 只能出现在 poll.url")
		}
		if !allowedTemplateVars[name] {
			return fmt.Errorf("模板变量不支持: %s", name)
		}
	}
	return nil
}

// renderTemplate 替换白名单变量；message_json 做 JSON 字符串转义。
func renderTemplate(s string, vars map[string]string) string {
	return templateVarRe.ReplaceAllStringFunc(s, func(m string) string {
		name := templateVarRe.FindStringSubmatch(m)[1]
		if v, ok := vars[name]; ok {
			return v
		}
		return m
	})
}

// HTTPTemplateAdapter 规则适配器。
type HTTPTemplateAdapter struct{}

func (a *HTTPTemplateAdapter) Kind() string { return KindHTTPTemplate }

func (a *HTTPTemplateAdapter) template(c Connection) (*HTTPTemplate, error) {
	if len(c.TemplateRaw) == 0 {
		return nil, errors.New("http-template 连接缺少 template")
	}
	return ValidateHTTPTemplate(c.TemplateRaw)
}

// Test 用模板声明的请求探活（不带 message）：2xx 即视为可达。
func (a *HTTPTemplateAdapter) Test(ctx context.Context, c Connection) error {
	t, err := a.template(c)
	if err != nil {
		return err
	}
	vars := baseTemplateVars(c)
	body := renderTemplate(t.Body, vars)
	req, err := http.NewRequestWithContext(ctx, t.Method, renderTemplate(t.URL, vars), strings.NewReader(body))
	if err != nil {
		return err
	}
	a.applyHeaders(req, t, vars)
	resp, err := httpClient(15 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{StatusVal: resp.StatusCode, Code: "http_" + strconv.Itoa(resp.StatusCode),
			RetryableVal: resp.StatusCode >= 500}
	}
	return nil
}

func baseTemplateVars(c Connection) map[string]string {
	return map[string]string{
		"base_url":     trimBase(c.BaseURL),
		"credential":   c.CredentialPlain,
		"model":        c.Model,
		"message":      "",
		"message_json": `""`,
		"session_key":  "",
	}
}

func (a *HTTPTemplateAdapter) applyHeaders(req *http.Request, t *HTTPTemplate, vars map[string]string) {
	for k, v := range t.Headers {
		req.Header.Set(k, renderTemplate(v, vars))
	}
	if t.Body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
}

// lastUserText 取最后一条 user 消息；http-template 的 message 变量语义。
func lastUserText(history []TurnInput) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			return history[i].Text
		}
	}
	return ""
}

func (a *HTTPTemplateAdapter) SendTurn(ctx context.Context, c Connection, history []TurnInput, meta TurnMeta) (TurnOutput, error) {
	t, err := a.template(c)
	if err != nil {
		return TurnOutput{}, err
	}
	msg := lastUserText(history)
	msgJSON, _ := json.Marshal(msg)
	vars := map[string]string{
		"base_url":     trimBase(c.BaseURL),
		"credential":   c.CredentialPlain,
		"model":        c.Model,
		"message":      msg,
		"message_json": string(msgJSON),
		"session_key":  meta.SessionKey,
	}
	respObj, status, err := a.doJSON(ctx, t.Method, renderTemplate(t.URL, vars), t, vars)
	if err != nil {
		return TurnOutput{}, err
	}
	out := TurnOutput{RawStatus: status}
	reply, done := t.extract(respObj)
	if t.Poll != nil && (!done || reply == "") {
		pollVars := map[string]string{}
		for k, v := range vars {
			pollVars[k] = v
		}
		id, _ := jsonPathGet(respObj, t.Poll.IDExtract)
		idStr := fmt.Sprintf("%v", id)
		if idStr == "" || idStr == "<nil>" {
			return TurnOutput{}, errors.New("poll.id_extract 未取到任务 id")
		}
		pollVars["id"] = idStr
		interval := time.Duration(t.Poll.IntervalMs) * time.Millisecond
		if interval <= 0 {
			interval = 3 * time.Second
		}
		maxPolls := t.Poll.MaxPolls
		if maxPolls <= 0 {
			maxPolls = 60
		}
		for i := 0; i < maxPolls; i++ {
			select {
			case <-ctx.Done():
				return TurnOutput{}, ctx.Err()
			case <-time.After(interval):
			}
			pollObj, pstatus, perr := a.doJSON(ctx, http.MethodGet, renderTemplate(t.Poll.URL, pollVars), t, pollVars)
			if perr != nil {
				return TurnOutput{}, perr
			}
			out.RawStatus = pstatus
			reply, done = t.extract(pollObj)
			if done && reply != "" {
				break
			}
		}
	}
	out.Reply = reply
	return out, nil
}

// extract 按 reply_extract / done_extract 取值；done_extract 支持
// `$.path == 'literal'` 或纯路径（非空且非 false 即 done）。
func (t *HTTPTemplate) extract(obj any) (reply string, done bool) {
	if v, ok := jsonPathGet(obj, t.ReplyText); ok {
		switch vv := v.(type) {
		case string:
			reply = vv
		default:
			reply = fmt.Sprintf("%v", vv)
		}
	}
	if t.DoneExtract == "" {
		return reply, reply != ""
	}
	de := strings.TrimSpace(t.DoneExtract)
	if lit, ok2 := splitDoneLiteral(de); ok2 {
		if v, ok3 := jsonPathGet(obj, lit.path); ok3 {
			return reply, fmt.Sprintf("%v", v) == lit.value
		}
		return reply, false
	}
	if v, ok2 := jsonPathGet(obj, de); ok2 {
		switch vv := v.(type) {
		case bool:
			return reply, vv
		case string:
			return reply, vv != "" && vv != "false"
		case nil:
			return reply, false
		default:
			return reply, true
		}
	}
	return reply, false
}

type doneLiteral struct{ path, value string }

func splitDoneLiteral(de string) (doneLiteral, bool) {
	i := strings.Index(de, "==")
	if i < 0 {
		return doneLiteral{}, false
	}
	path := strings.TrimSpace(de[:i])
	value := strings.Trim(strings.TrimSpace(de[i+2:]), `"'`)
	return doneLiteral{path, value}, true
}

func (a *HTTPTemplateAdapter) doJSON(ctx context.Context, method, url string, t *HTTPTemplate, vars map[string]string) (any, int, error) {
	var bodyReader io.Reader
	if t.Body != "" && method != http.MethodGet && method != http.MethodDelete {
		bodyReader = strings.NewReader(renderTemplate(t.Body, vars))
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	a.applyHeaders(req, t, vars)
	resp, err := httpClient(120 * time.Second).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, &APIError{StatusVal: resp.StatusCode,
			Code: "http_" + strconv.Itoa(resp.StatusCode), Message: string(raw),
			RetryableVal: resp.StatusCode >= 500}
	}
	var obj any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("响应不是合法 JSON: %w", err)
	}
	return obj, resp.StatusCode, nil
}

// jsonPathGet 极简 JSONPath：$.a.b[0].c；不支持通配、过滤与递归。
func jsonPathGet(obj any, path string) (any, bool) {
	p := strings.TrimSpace(path)
	if !strings.HasPrefix(p, "$") {
		return nil, false
	}
	p = strings.TrimPrefix(p, "$")
	cur := obj
	for _, seg := range splitJSONPath(p) {
		switch {
		case seg.index >= 0:
			arr, ok := cur.([]any)
			if !ok || seg.index >= len(arr) {
				return nil, false
			}
			cur = arr[seg.index]
		default:
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			v, ok := m[seg.name]
			if !ok {
				return nil, false
			}
			cur = v
		}
	}
	return cur, true
}

type jsonPathSeg struct {
	name  string
	index int
}

func splitJSONPath(p string) []jsonPathSeg {
	out := []jsonPathSeg{}
	for _, part := range strings.Split(p, ".") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i := strings.IndexByte(part, '['); i >= 0 && strings.HasSuffix(part, "]") {
			name := part[:i]
			idx, err := strconv.Atoi(part[i+1 : len(part)-1])
			if err != nil {
				continue
			}
			if name != "" {
				out = append(out, jsonPathSeg{name: name, index: -1})
			}
			out = append(out, jsonPathSeg{index: idx})
			continue
		}
		out = append(out, jsonPathSeg{name: part, index: -1})
	}
	return out
}
