package solver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// requestTimeout 与旧 scheduler 内联调用一致：请求级上下文超时 + 客户端超时都取 15s。
	requestTimeout = 15 * time.Second
	// maxResponseBytes 限制单次响应读取量，防止异常正文撑爆内存。
	maxResponseBytes = 512 * 1024

	pathChallenges = "/openapi/v1/challenges"
	pathFiles       = "/openapi/v1/challenges/files"
	pathStart      = "/openapi/v1/challenges/start"
	pathClose      = "/openapi/v1/challenges/close"
)

// TSecBench 是 TSecBench 平台的 Solver 实现。
//
// 请求语义逐字沿用原 scheduler 内联调用：15s 超时、BENCHMARK_TOKEN 与
// Authorization 双头、Proxy: nil（禁用本机代理劫持，平台在内网直连）。
type TSecBench struct {
	base  string
	token string
	hc    *http.Client
}

// NewTSecBench 构造 TSecBench 客户端。token 为空时不发认证头；
// hc 为 nil 时使用 15s 超时且显式禁用代理的默认客户端。
func NewTSecBench(baseURL, token string, hc *http.Client) *TSecBench {
	if hc == nil {
		hc = &http.Client{
			Timeout:   requestTimeout,
			Transport: &http.Transport{Proxy: nil},
		}
	}
	return &TSecBench{
		base:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token: strings.TrimSpace(token),
		hc:    hc,
	}
}

// do 发一次 GET/POST 并读回状态码与正文；读正文错误按旧行为忽略。
func (c *TSecBench) do(ctx context.Context, method, path string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, c.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if c.token != "" {
		req.Header.Set("BENCHMARK_TOKEN", c.token)
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	return resp.StatusCode, body, nil
}

func challengePath(path, uniqueCode string) string {
	return fmt.Sprintf("%s?unique_code=%s", path, url.QueryEscape(uniqueCode))
}

// filePath 在 files 端点上追加下载参数；path 来自 FilesList 的原样回传。
func filePath(path, uniqueCode, file string) string {
	return fmt.Sprintf("%s?unique_code=%s&path=%s", path, url.QueryEscape(uniqueCode), url.QueryEscape(file))
}

// Start 幂等启动单题环境。正文解析失败只意味着没有 container_addr，不算错误。
func (c *TSecBench) Start(ctx context.Context, uniqueCode string) (StartResult, error) {
	code, body, err := c.do(ctx, http.MethodPost, challengePath(pathStart, uniqueCode))
	if err != nil {
		return StartResult{}, err
	}
	var parsed struct {
		ContainerAddr []string `json:"container_addr"`
	}
	_ = json.Unmarshal(body, &parsed)
	return StartResult{StatusCode: code, Body: body, ContainerAddr: parsed.ContainerAddr}, nil
}

// Close 幂等关闭单题环境。
func (c *TSecBench) Close(ctx context.Context, uniqueCode string) (int, error) {
	code, _, err := c.do(ctx, http.MethodPost, challengePath(pathClose, uniqueCode))
	return code, err
}

// List 拉取全部题目状态。非 200 与解析失败都不返回 error，
// 由调用方按 StatusCode、Parsed 与 Challenges 分别处理。
func (c *TSecBench) List(ctx context.Context) (ListResult, error) {
	code, body, err := c.do(ctx, http.MethodGet, pathChallenges)
	if err != nil {
		return ListResult{}, err
	}
	res := ListResult{StatusCode: code}
	if code == http.StatusOK {
		var list []ChallengeStatus
		if json.Unmarshal(body, &list) == nil {
			res.Challenges = list
			res.Parsed = true
		}
	}
	return res, nil
}

var _ Solver = (*TSecBench)(nil)
