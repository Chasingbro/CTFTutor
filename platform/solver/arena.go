package solver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Arena 是长亭 Cyber Arena solver 面（/openapi/v1）的 Solver 实现。
//
// 与 TSecBench 的差别只在端点：solver 面用 BENCHMARK_TOKEN 头鉴权、错误信封为
// {code,message}。它与 TSecBench 不共用 base URL——hosted_agent 场景下 worker
// 从平台注入的环境变量拿到基址与凭据。
//
// 交 flag 的路径与请求体、提交结果字段都是 **P1 假设**：solver 面目前只公开了
// 题单端点（计划 §2），/challenges/submit 与 {correct} 结果形状待 P1 契约实测校准。
const (
	pathSubmit = "/openapi/v1/challenges/submit" // P1 假设：提交端点
	// errorBodyLimit 是错误信息里保留的平台原文上限；超出只截断，不丢状态码。
	errorBodyLimit = 512
)

// ArenaError 是 solver 面非 2xx 的统一错误：保留状态码与平台原文，
// 不折叠成「一个错误」。原文出界前按 token 脱敏（网关可能回显凭据）。
type ArenaError struct {
	StatusCode int
	Body       string
}

func (e *ArenaError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("arena solver %d", e.StatusCode)
	}
	return fmt.Sprintf("arena solver %d: %s", e.StatusCode, e.Body)
}

// ArenaSubmitResult 是一次交 flag 调用的结果。Correct 为平台判定的直接结论；
// 字段名同样是 P1 假设，解析失败时 Correct 为 false、Body 保留原文。
type ArenaSubmitResult struct {
	StatusCode int
	Body       []byte
	Correct    bool
	Message    string
}

// Arena 是 solver 面客户端。token 为空时不发认证头；hc 为 nil 时使用与
// TSecBench 相同的 15s 超时且显式禁用代理的默认客户端。
type Arena struct {
	base  string
	token string
	hc    *http.Client
}

// NewArena 构造 solver 面客户端。baseURL/token 由构造方注入（worker 从 env 读），
// 调用方不自行拼 URL。
func NewArena(baseURL, token string, hc *http.Client) *Arena {
	if hc == nil {
		hc = &http.Client{
			Timeout:   requestTimeout,
			Transport: &http.Transport{Proxy: nil},
		}
	}
	return &Arena{
		base:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token: strings.TrimSpace(token),
		hc:    hc,
	}
}

// redact 把正文里出现的凭据替换掉；错误信息会进日志，不能带出 token。
func (c *Arena) redact(body []byte) []byte {
	if c.token == "" {
		return body
	}
	return bytes.ReplaceAll(body, []byte(c.token), []byte("***"))
}

// doRequest 发一次请求并读回状态码与正文；>=400 统一转成 *ArenaError。
func (c *Arena) doRequest(ctx context.Context, method, path string, body any) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if c.token != "" {
		req.Header.Set("BENCHMARK_TOKEN", c.token)
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	raw = c.redact(raw)
	if resp.StatusCode >= 400 {
		text := strings.TrimSpace(string(raw))
		if len(text) > errorBodyLimit {
			text = text[:errorBodyLimit]
		}
		return resp.StatusCode, raw, &ArenaError{StatusCode: resp.StatusCode, Body: text}
	}
	return resp.StatusCode, raw, nil
}

// Challenge 拉单题状态。平台按 unique_code 过滤；响应既可能是裸数组，也可能是
// {items:[...]}（P1 待校准），两种都接受，再按 unique_code 匹配取本题。
func (c *Arena) Challenge(ctx context.Context, uniqueCode string) (ChallengeStatus, error) {
	code, raw, err := c.doRequest(ctx, http.MethodGet, challengePath(pathChallenges, uniqueCode), nil)
	if err != nil {
		return ChallengeStatus{}, err
	}
	if code != http.StatusOK {
		return ChallengeStatus{}, &ArenaError{StatusCode: code}
	}
	list, err := parseChallengeList(raw)
	if err != nil {
		return ChallengeStatus{}, fmt.Errorf("arena solver: 解析题单失败: %w", err)
	}
	for _, ch := range list {
		if ch.UniqueCode == uniqueCode {
			return ch, nil
		}
	}
	// 平台不回显 unique_code 时，单题查询只有一个元素即本题（P1 容忍分支）。
	if len(list) == 1 && list[0].UniqueCode == "" {
		return list[0], nil
	}
	return ChallengeStatus{}, fmt.Errorf("arena solver: 题单里没有 unique_code=%s 的题目", uniqueCode)
}

// parseChallengeList 兼容裸数组与 {items:[...]} 两种题单形状。
func parseChallengeList(raw []byte) ([]ChallengeStatus, error) {
	var list []ChallengeStatus
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var wrapped struct {
		Items []ChallengeStatus `json:"items"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Items, nil
}

// Submit 交一个 flag 候选。平台判定 rejected 是正常 200 结果，不转成 error。
func (c *Arena) Submit(ctx context.Context, uniqueCode, flag string) (ArenaSubmitResult, error) {
	body := map[string]string{"unique_code": uniqueCode, "flag": flag} // P1 假设：请求体字段
	_, raw, err := c.doRequest(ctx, http.MethodPost, pathSubmit, body)
	if err != nil {
		var ae *ArenaError
		if errors.As(err, &ae) {
			return ArenaSubmitResult{StatusCode: ae.StatusCode, Body: []byte(ae.Body)}, err
		}
		return ArenaSubmitResult{}, err
	}
	res := ArenaSubmitResult{StatusCode: http.StatusOK, Body: raw}
	var parsed struct {
		Correct bool   `json:"correct"` // P1 假设
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		res.Correct = parsed.Correct
		res.Message = parsed.Message
	}
	return res, nil
}

// Start 幂等启动单题环境。solver 模式的 worker 不调用它（hosted_agent 的环境
// 由 attempt 侧启动），保留实现只为满足 Solver 契约、供 interactive/后续复用。
func (c *Arena) Start(ctx context.Context, uniqueCode string) (StartResult, error) {
	code, raw, err := c.doRequest(ctx, http.MethodPost, challengePath(pathStart, uniqueCode), nil)
	if err != nil {
		var ae *ArenaError
		if errors.As(err, &ae) {
			return StartResult{StatusCode: ae.StatusCode, Body: []byte(ae.Body)}, err
		}
		return StartResult{}, err
	}
	var parsed struct {
		ContainerAddr []string `json:"container_addr"`
	}
	_ = json.Unmarshal(raw, &parsed)
	return StartResult{StatusCode: code, Body: raw, ContainerAddr: parsed.ContainerAddr}, nil
}

// List 拉取题单（不带 unique_code 过滤）。语义与 TSecBench.List 一致：
// 非 200 与解析失败都不返回 error，由调用方按 StatusCode、Parsed 处理。
func (c *Arena) List(ctx context.Context) (ListResult, error) {
	code, raw, err := c.doRequest(ctx, http.MethodGet, pathChallenges, nil)
	if err != nil {
		// 与 TSecBench.List 一致：非 2xx 只是状态码，不是传输错误。
		var ae *ArenaError
		if errors.As(err, &ae) {
			return ListResult{StatusCode: ae.StatusCode}, nil
		}
		return ListResult{}, err
	}
	res := ListResult{StatusCode: code}
	if code == http.StatusOK {
		if list, perr := parseChallengeList(raw); perr == nil {
			res.Challenges = list
			res.Parsed = true
		}
	}
	return res, nil
}

// Close 关闭单题环境；返回平台状态码。与 TSecBench.Close 同语义。
func (c *Arena) Close(ctx context.Context, uniqueCode string) (int, error) {
	code, _, err := c.doRequest(ctx, http.MethodPost, challengePath(pathClose, uniqueCode), nil)
	return code, err
}

var _ Solver = (*Arena)(nil)
