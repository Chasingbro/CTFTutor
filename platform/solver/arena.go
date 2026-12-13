package solver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Arena 是长亭 Cyber Arena solver 面（/openapi/v1）的 Solver 实现。
//
// 与 TSecBench 的差别只在端点：solver 面用 BENCHMARK_TOKEN 头鉴权、错误信封为
// {code,message}。它与 TSecBench 不共用 base URL——hosted_agent 场景下 worker
// 从平台注入的 ARENA_SOLVER_BASE_URL 拿到根基址，/openapi/v1 由本包拼上。
//
// 端点与字段按平台渲染的 agent bootstrap（arena-agent/1）校准：submit 之前必须
// start，全部做完调 finish；题单与提交响应带 correct_flag_count/total_flag_count。
const (
	pathSubmit = "/openapi/v1/challenges/submit"
	pathFinish = "/openapi/v1/challenges/finish"
	// filesMaxBytes 是单文件下载上限；题面与附件正文可能远大于 JSON 状态。
	filesMaxBytes = 8 << 20
	// solverPrefix 是 solver 面固定前缀；基址误带前缀时剥掉，避免拼出双份路径。
	solverPrefix = "/openapi/v1"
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
// 解析失败时 Correct 为 false、Body 保留原文。
type ArenaSubmitResult struct {
	StatusCode int
	Body       []byte
	Correct    bool
	Message    string
	// HasProgress 非空表示平台在本次提交响应里回了下面的进度字段。
	HasProgress      bool
	CorrectFlagCount int
	TotalFlagCount   int
	// HasMatchedIndex 表示平台回了 matched_flag_index（本次判定命中的槽位，
	// 0 起）；平台 mock 出现过该字段，真实响应未证实，缺失时由调用方按
	// correct_flag_count 差值推断。
	HasMatchedIndex  bool
	MatchedFlagIndex int
}

// Arena 是 solver 面客户端。token 为空时不发认证头；hc 为 nil 时用显式
// 禁用代理的默认客户端，各类请求的时限由请求级 ctx 决定（通用 15s、Start 60s）。
type Arena struct {
	base  string
	token string
	hc    *http.Client
	// generalTimeout/startTimeout 是请求级超时；Start 单独长超时覆盖平台
	// provisioning 预算。取值来自预设（NewArena 默认 cyber-arena，可经
	// NewArenaTuned 覆盖）。
	generalTimeout time.Duration
	startTimeout   time.Duration
}

// NewArena 构造 solver 面客户端。baseURL/token 由构造方注入（worker 从 env 读），
// 调用方不自行拼 URL。
func NewArena(baseURL, token string, hc *http.Client) *Arena {
	return NewArenaTuned(baseURL, token, hc, CyberArenaPreset.RequestTimeout, CyberArenaPreset.StartTimeout)
}

// NewArenaTuned 按预设/覆盖值构造：general 用于通用请求，start 用于
// provisioning 级 Start（> 平台 start_wait 预算）。
func NewArenaTuned(baseURL, token string, hc *http.Client, general, start time.Duration) *Arena {
	if hc == nil {
		// 客户端整体超时取最长的单请求预算（Start 的 60s）：每类请求的
		// 实际时限由 doRequestTimeout 的请求级 ctx 夹逼，客户端层只兜底。
		hc = &http.Client{
			Timeout:   start,
			Transport: &http.Transport{Proxy: nil},
		}
	}
	// 缺省取 Arena 自己的预设值（hardening B1）：不再引用 tsecbench 的 15s 常量，
	// Start 始终用 provisioning 级长超时（平台实测 15–30s），超时弃题会留孤儿环境。
	if general <= 0 {
		general = CyberArenaPreset.RequestTimeout
	}
	if start <= 0 {
		start = CyberArenaPreset.StartTimeout
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, solverPrefix)
	return &Arena{
		base:           base,
		token:          strings.TrimSpace(token),
		hc:             hc,
		generalTimeout: general,
		startTimeout:   start,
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
	return c.doRequestTimeout(ctx, method, path, body, maxResponseBytes, c.generalTimeout)
}

// doRequestLimit 是 doRequest 的变体：正文读取上限由调用方指定（files 下载用大上限）。
func (c *Arena) doRequestLimit(ctx context.Context, method, path string, body any, limit int64) (int, []byte, error) {
	return c.doRequestTimeout(ctx, method, path, body, limit, c.generalTimeout)
}

// doRequestTimeout 是底层请求：正文上限与请求级超时都由调用方指定。
func (c *Arena) doRequestTimeout(ctx context.Context, method, path string, body any, limit int64, timeout time.Duration) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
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
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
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
// {items:[...]}，两种都接受，再按 unique_code 匹配取本题。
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

// submitReason 是判定原文的嵌套形状（participant 侧回执用 submission.message）。
type submitReason struct {
	Message string `json:"message"`
	Reason  string `json:"reason"`
}

// submissionText 取嵌套回执里的判定原文；缺失返回空串。
func submissionText(s *submitReason) string {
	if s == nil {
		return ""
	}
	return firstNonEmpty(s.Message, s.Reason)
}

// firstNonEmpty 返回第一个非空白值，全空返回空串。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// flexInt 宽容解析 JSON 数值：number、数字字符串都接受；null/缺失/其他类型返回 false。
func flexInt(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return int(f), true
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(str)); err == nil {
			return n, true
		}
	}
	return 0, false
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
	return c.SubmitKind(ctx, uniqueCode, flag, "")
}

// SubmitKind 是 Submit 的变体：evaluator 题按平台契约用 kind + value 表达
// （kind: text/file_ref，载荷放 value 而不是 flag）。kind 为空走普通 flag 字段。
func (c *Arena) SubmitKind(ctx context.Context, uniqueCode, flag, kind string) (ArenaSubmitResult, error) {
	var body map[string]string
	if kind != "" {
		body = map[string]string{"unique_code": uniqueCode, "kind": kind, "value": flag}
	} else {
		body = map[string]string{"unique_code": uniqueCode, "flag": flag}
	}
	_, raw, err := c.doRequest(ctx, http.MethodPost, pathSubmit, body)
	if err != nil {
		var ae *ArenaError
		if errors.As(err, &ae) {
			return ArenaSubmitResult{StatusCode: ae.StatusCode, Body: []byte(ae.Body)}, err
		}
		return ArenaSubmitResult{}, err
	}
	res := ArenaSubmitResult{StatusCode: http.StatusOK, Body: raw}
	// 进度字段类型在线上不保证是 number，逐字段宽容解析，任一失败都不影响 Correct。
	var parsed struct {
		Correct bool   `json:"correct"`
		Message string `json:"message"`
		// reason 与 submission.* 是判定原文的另外两种形状：平台轨迹事件用 reason，
		// participant 侧回执用 submission.message。solver 面真实字段名未验证，
		// 四处任一命中即回给模型（hardening D1）。
		Reason     string        `json:"reason"`
		Submission *submitReason `json:"submission"`
		CorrectFlagCount json.RawMessage `json:"correct_flag_count"`
		TotalFlagCount   json.RawMessage `json:"total_flag_count"`
		MatchedFlagIndex json.RawMessage `json:"matched_flag_index"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		res.Correct = parsed.Correct
		res.Message = firstNonEmpty(parsed.Message, parsed.Reason,
			submissionText(parsed.Submission))
		if n, ok := flexInt(parsed.CorrectFlagCount); ok {
			res.CorrectFlagCount = n
			res.HasProgress = true
		}
		if n, ok := flexInt(parsed.TotalFlagCount); ok {
			res.TotalFlagCount = n
			res.HasProgress = true
		}
		if n, ok := flexInt(parsed.MatchedFlagIndex); ok {
			res.MatchedFlagIndex = n
			res.HasMatchedIndex = true
		}
	}
	return res, nil
}

// ChallengeList 拉取整个 attempt 的题单（worker solver 模式的任务来源）。
// 与 List 不同，非 200 直接返回 error：worker 没有「状态码透传给前端」的诉求。
func (c *Arena) ChallengeList(ctx context.Context) ([]ChallengeStatus, error) {
	code, raw, err := c.doRequest(ctx, http.MethodGet, pathChallenges, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, &ArenaError{StatusCode: code}
	}
	list, err := parseChallengeList(raw)
	if err != nil {
		return nil, fmt.Errorf("arena solver: 解析题单失败: %w", err)
	}
	return list, nil
}

// Start 幂等启动单题环境。solver 模式的 worker 交 flag 前必须先调用（平台对未
// start 的题回 409 challenge_not_started）。
func (c *Arena) Start(ctx context.Context, uniqueCode string) (StartResult, error) {
	code, raw, err := c.doRequestTimeout(ctx, http.MethodPost, challengePath(pathStart, uniqueCode), nil, maxResponseBytes, c.startTimeout)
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

// FilesList 拉一题的题面与附件清单。响应形状手册未给，按线上实测教训逐项宽容解析，
// 裸数组与 {items:[...]} 都接受；404（该题没有附件）返回空清单不报错，其余非 2xx
// 保持 *ArenaError 由调用方决定容忍方式。
func (c *Arena) FilesList(ctx context.Context, uniqueCode string) ([]ChallengeFile, error) {
	code, raw, err := c.doRequest(ctx, http.MethodGet, challengePath(pathFiles, uniqueCode), nil)
	if err != nil {
		var ae *ArenaError
		if errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	if code != http.StatusOK {
		return nil, &ArenaError{StatusCode: code}
	}
	list, err := parseFileList(raw)
	if err != nil {
		return nil, fmt.Errorf("arena solver: 解析附件清单失败: %w", err)
	}
	return list, nil
}

// FilesGet 按清单里的 path 下载单个文件。正文既可能是 JSON 信封（encoding 字段标明
// base64 / text），也可能是原始字节：带 encoding 字段的按信封解，其余原样返回。
func (c *Arena) FilesGet(ctx context.Context, uniqueCode, path string) ([]byte, error) {
	code, raw, err := c.doRequestLimit(ctx, http.MethodGet, filePath(pathFiles, uniqueCode, path), nil, filesMaxBytes)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, &ArenaError{StatusCode: code}
	}
	return decodeFileEnvelope(raw), nil
}

// decodeFileEnvelope 识别 JSON 信封并取出正文；不带 encoding 字段的正文原样返回，
// 这样 .json 附件不会被误拆。
func decodeFileEnvelope(raw []byte) []byte {
	var probe struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Data     string `json:"data"`
		Text     string `json:"text"`
		Base64   string `json:"base64"`
	}
	if json.Unmarshal(raw, &probe) != nil || probe.Encoding == "" {
		return raw
	}
	var payload string
	for _, v := range []string{probe.Base64, probe.Content, probe.Data, probe.Text} {
		if v != "" {
			payload = v
			break
		}
	}
	if strings.EqualFold(probe.Encoding, "base64") {
		if out, err := base64.StdEncoding.DecodeString(payload); err == nil {
			return out
		}
		return []byte(payload)
	}
	return []byte(payload)
}

// Finish 结束 attempt；返回平台状态码。
func (c *Arena) Finish(ctx context.Context) (int, error) {
	code, _, err := c.doRequest(ctx, http.MethodPost, pathFinish, nil)
	return code, err
}

var _ Solver = (*Arena)(nil)
