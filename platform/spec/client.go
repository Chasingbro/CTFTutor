package spec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/gateway"
	"github.com/Chasingbro/ctftutor/platform/tpl"
)

// ErrReadOnlyWriteMethod 表示只读能力在 spec 里声明了写方法。DryRun 不会替用户
// 发出这类请求：账号测试只能证明「可读」，无法证明连接可用，必须报无法验证。
var ErrReadOnlyWriteMethod = errors.New("只读能力声明了写方法，无法验证")

// APIError 让适配器错误进入既有 gateway 的熔断与流水统计。
type APIError struct {
	HTTPStatusVal int
	Code          string
	Message       string
	RetryableVal  bool
	RetryAfter    int
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatusVal, e.Message)
	}
	return fmt.Sprintf("%s (%d)", e.Code, e.HTTPStatusVal)
}

func (e *APIError) HTTPStatus() int   { return e.HTTPStatusVal }
func (e *APIError) ErrCode() string   { return e.Code }
func (e *APIError) IsRetryable() bool { return e.RetryableVal }
func (e *APIError) RetryAfterMs() int { return e.RetryAfter }

type Client struct {
	spec      *Spec
	creds     map[string]string
	gw        *gateway.Gateway
	accountID int64
	hc        *http.Client

	mu   sync.Mutex
	last map[string]time.Time // 每 Op 上次调用时间，用于 min_interval_ms
}

func New(s *Spec, creds map[string]string, gw *gateway.Gateway, accountID int64, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{
			Timeout: 60 * time.Second,
			// 重定向视为越权：不跟随，避免 base_url 校验被 302 绕到内网。
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Client{spec: s, creds: creds, gw: gw, accountID: accountID, hc: hc,
		last: map[string]time.Time{}}
}

func (c *Client) AdapterKey() string { return c.spec.Key }

func (c *Client) Capabilities() []string { return c.spec.CapabilitiesList() }

// Vars 构造白名单模板变量。credential:<name> 只展开 secret=false 的字段；
// secret 字段由 ApplyAuth / SignParams 在请求构造阶段单独消费，永不进这张表。
func (c *Client) Vars(capability string, extra map[string]string) map[string]string {
	vars := map[string]string{
		"base_url":  strings.TrimRight(c.spec.BaseURL, "/"),
		"timestamp": strconv.FormatInt(time.Now().Unix(), 10),
		"nonce":     strconv.FormatInt(time.Now().UnixNano(), 36),
		"page":      "1", "limit": "50", "search": "", "category": "", "difficulty": "",
		"collection_id": "", "challenge_id": "", "challenge_id_json": "null",
		"file_id": "", "flag": "", "flag_json": `""`,
	}
	for _, f := range c.spec.Auth.CredentialFields {
		if f.Secret {
			continue
		}
		vars["credential:"+f.Name] = c.creds[f.Name]
	}
	for k, v := range extra {
		vars[k] = v
	}
	if id := vars["challenge_id"]; id != "" {
		vars["challenge_id_json"] = jsonNumberOrString(id)
	}
	if f := vars["flag"]; f != "" {
		if b, err := json.Marshal(f); err == nil {
			vars["flag_json"] = string(b)
		}
	}
	return vars
}

func jsonNumberOrString(s string) string {
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return s
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func (c *Client) wait(operation string) {
	iv := time.Duration(c.spec.Limits.MinIntervalMs) * time.Millisecond
	if iv <= 0 {
		return
	}
	c.mu.Lock()
	last := c.last[operation]
	c.last[operation] = time.Now()
	c.mu.Unlock()
	if !last.IsZero() {
		if d := iv - time.Since(last); d > 0 {
			time.Sleep(d)
		}
	}
}

func (c *Client) op(capability string) (*Op, error) {
	if op := c.spec.CapabilitiesOps[capability]; op != nil {
		return op, nil
	}
	return nil, fmt.Errorf("%w: %s", platform.ErrCapabilityUnsupported, capability)
}

// doOpRaw 是唯一出站点：限频 → 渲染 → 认证 → 发送 → 状态码归一，返回原始响应体。
func (c *Client) doOpRaw(ctx context.Context, capability string, extra map[string]string) ([]byte, int, error) {
	op, err := c.op(capability)
	if err != nil {
		return nil, 0, err
	}
	return c.execOp(ctx, op, capability, extra)
}

// execOp 执行一个具体 Op；attachments 这类非能力名的 Op 也复用同一条出站路径。
func (c *Client) execOp(ctx context.Context, op *Op, opName string, extra map[string]string) ([]byte, int, error) {
	if op == nil {
		return nil, 0, fmt.Errorf("%w: %s", platform.ErrCapabilityUnsupported, opName)
	}
	if op.Method == "" {
		op.Method = http.MethodGet
	}
	c.wait(opName)
	vars := c.Vars(opName, extra)

	var body io.Reader
	if op.Body != "" && op.Method != http.MethodGet && op.Method != http.MethodDelete {
		body = strings.NewReader(tpl.Render(op.Body, vars))
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, tpl.Render(op.URL, vars), body)
	if err != nil {
		return nil, 0, err
	}
	if len(op.Query) > 0 {
		q := req.URL.Query()
		for k, v := range op.Query {
			if rv := tpl.Render(v, vars); rv != "" {
				q.Set(k, rv)
			}
		}
		req.URL.RawQuery = q.Encode()
	}
	for k, v := range op.Headers {
		req.Header.Set(k, tpl.Render(v, vars))
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := ApplyAuth(req, c.spec.Auth, req.URL.Path, c.creds); err != nil {
		return nil, 0, err
	}

	var payload []byte
	status := 0
	send := func() error {
		resp, err := c.hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if rerr != nil {
			return rerr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return c.mapHTTPError(op, resp.StatusCode, data)
		}
		payload = data
		return nil
	}
	if c.gw != nil {
		err = c.gw.Do(ctx, c.accountID, "spec."+opName, send)
	} else {
		err = send()
	}
	return payload, status, err
}

// mapHTTPError 按 error_map 归一错误码；未声明的状态码用 http_<code>。
func (c *Client) mapHTTPError(op *Op, status int, body []byte) error {
	code := ""
	if op != nil {
		code = op.ErrorMap[strconv.Itoa(status)]
	}
	if code == "" {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			code = "credential_invalid"
		} else if status == http.StatusTooManyRequests {
			code = "rate_limited"
		} else {
			code = "http_" + strconv.Itoa(status)
		}
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return &APIError{HTTPStatusVal: status, Code: code, Message: msg,
		RetryableVal: status >= 500 || status == http.StatusTooManyRequests}
}

// envelopeRoot 按 ok_path / data_path 取子树：ok=false 直接报错，缺省返回整个响应。
func (c *Client) envelopeRoot(op *Op, payload []byte) (any, error) {
	var obj any
	if err := json.Unmarshal(payload, &obj); err != nil {
		return nil, fmt.Errorf("响应不是合法 JSON: %w", err)
	}
	if op.Envelope != nil {
		if op.Envelope.OKPath != "" {
			// ok_path 同时支持纯 JSONPath 与比较式（如 NSSCTF 的 "$.code == 200"）。
			v, err := tpl.Extract(obj, op.Envelope.OKPath)
			if err != nil {
				return nil, fmt.Errorf("envelope.ok_path 提取失败: %w", err)
			}
			if !truthy(v) {
				return nil, &APIError{HTTPStatusVal: 200, Code: "platform_rejected",
					Message: fmt.Sprintf("ok_path 判定为否: %v", v)}
			}
		}
		if op.Envelope.DataPath != "" {
			v, found := tpl.JSONPathGet(obj, op.Envelope.DataPath)
			if !found {
				return nil, fmt.Errorf("envelope.data_path 取不到: %s", op.Envelope.DataPath)
			}
			return v, nil
		}
	}
	return obj, nil
}

func truthy(v any) bool {
	switch vv := v.(type) {
	case nil:
		return false
	case bool:
		return vv
	case string:
		return vv != "" && vv != "false"
	case float64:
		return vv != 0
	case []any:
		return len(vv) > 0
	case map[string]any:
		return len(vv) > 0
	}
	return true
}

func (c *Client) extractMap(op *Op, root any) (map[string]any, error) {
	out := map[string]any{}
	for k, expr := range op.Extract {
		v, err := tpl.Extract(root, expr)
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

func (c *Client) ListCollections(ctx context.Context, limit int, search string) ([]platform.Collection, error) {
	op, err := c.op("list_collections")
	if err != nil {
		return nil, err
	}
	payload, _, err := c.doOpRaw(ctx, "list_collections", map[string]string{
		"limit": strconv.Itoa(limit), "search": search,
	})
	if err != nil {
		return nil, err
	}
	root, err := c.envelopeRoot(op, payload)
	if err != nil {
		return nil, err
	}
	ex, err := c.extractMap(op, root)
	if err != nil {
		return nil, err
	}
	return collectionsFrom(ex["items"], op.ItemMap), nil
}

func (c *Client) ListChallenges(ctx context.Context, collectionID string, q platform.ChallengeQuery) (platform.ChallengePage, error) {
	op, err := c.op("list_challenges")
	if err != nil {
		return platform.ChallengePage{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > c.spec.Limits.MaxPageSize {
		limit = c.spec.Limits.MaxPageSize
	}
	page := q.Page
	if page <= 0 {
		page = 1
	}
	maxPages := c.spec.Pagination.MaxPages
	if maxPages <= 0 {
		maxPages = 1
	}
	loop := c.spec.Pagination.Mode == "page" || c.spec.Pagination.Mode == "offset"

	out := platform.ChallengePage{Page: page, PageSize: limit}
	for i := 0; i < maxPages; i++ {
		payload, _, err := c.doOpRaw(ctx, "list_challenges", map[string]string{
			"collection_id": collectionID,
			"page":          strconv.Itoa(page + i),
			"limit":         strconv.Itoa(limit),
			"search":        q.Search,
			"category":      q.Category,
			"difficulty":    q.Difficulty,
		})
		if err != nil {
			return platform.ChallengePage{}, err
		}
		root, err := c.envelopeRoot(op, payload)
		if err != nil {
			return platform.ChallengePage{}, err
		}
		ex, err := c.extractMap(op, root)
		if err != nil {
			return platform.ChallengePage{}, err
		}
		items := c.challengesFrom(ex["items"], collectionID, op.ItemMap)
		out.Items = append(out.Items, items...)
		if n, ok := toInt(ex["total"]); ok {
			out.Total = n
		} else if i == 0 {
			out.Total = len(items)
		}
		if !loop || len(items) < limit || (out.Total > 0 && len(out.Items) >= out.Total) {
			break
		}
	}
	if out.PageSize > 0 && out.Total > 0 {
		out.TotalPage = (out.Total + out.PageSize - 1) / out.PageSize
	}
	return out, nil
}

func (c *Client) ChallengeDetail(ctx context.Context, collectionID, challengeID string) (platform.Challenge, error) {
	op, err := c.op("challenge_detail")
	if err != nil {
		return platform.Challenge{}, err
	}
	payload, _, err := c.doOpRaw(ctx, "challenge_detail", map[string]string{
		"collection_id": collectionID, "challenge_id": challengeID,
	})
	if err != nil {
		return platform.Challenge{}, err
	}
	root, err := c.envelopeRoot(op, payload)
	if err != nil {
		return platform.Challenge{}, err
	}
	ex, err := c.extractMap(op, root)
	if err != nil {
		return platform.Challenge{}, err
	}
	ch := c.challengeFromMap(ex, collectionID)
	if ch.ID == "" {
		ch.ID = challengeID
	}
	// 平台常把附件写成相对路径字符串（CTFd）；把解析后的绝对 URL 写回 raw，
	// 账本与后续导入附件都读这份结构化结果。
	if len(ch.Attachments) > 0 {
		ex["attachments"] = ch.Attachments
	}
	ch.Raw, _ = json.Marshal(ex)
	return ch, nil
}

func (c *Client) SubmitFlag(ctx context.Context, collectionID, challengeID, flag, subFlagID string) (platform.SubmitResult, error) {
	if strings.TrimSpace(subFlagID) != "" {
		// spec 的提交模板里没有子 flag 变量：宁可显式拒绝，也不静默按单 flag 提交。
		return platform.SubmitResult{}, fmt.Errorf("%w: spec 适配器暂不支持子 flag 提交", platform.ErrCapabilityUnsupported)
	}
	op, err := c.op("submit_flag")
	if err != nil {
		return platform.SubmitResult{}, err
	}
	payload, _, err := c.doOpRaw(ctx, "submit_flag", map[string]string{
		"collection_id": collectionID, "challenge_id": challengeID, "flag": flag,
	})
	if err != nil {
		return platform.SubmitResult{}, err
	}
	root, err := c.envelopeRoot(op, payload)
	if err != nil {
		return platform.SubmitResult{}, err
	}
	ex, err := c.extractMap(op, root)
	if err != nil {
		return platform.SubmitResult{}, err
	}
	res := platform.SubmitResult{}
	if v, ok := ex["accepted"]; ok {
		if b, isBool := v.(bool); isBool {
			res.Accepted = b
		}
	}
	if v, ok := ex["message"]; ok {
		res.Message = fmt.Sprint(v)
	}
	if v, ok := ex["submission_id"]; ok {
		res.SubmissionID = fmt.Sprint(v)
	}
	if v, ok := ex["attempt"]; ok {
		if n, ok := toInt(v); ok {
			res.Attempt = n
		}
	}
	if v, ok := ex["is_solved"]; ok {
		if b, isBool := v.(bool); isBool {
			res.IsSolved = b
		}
	}
	return res, nil
}

// OpenAttachment 统一附件读取：signed_url 先换短时 URL，direct_url 直接用 ref.URL。
func (c *Client) OpenAttachment(ctx context.Context, ref platform.AttachmentRef) (io.ReadCloser, platform.AttachmentMeta, error) {
	a := c.spec.Attachments
	if a == nil || strings.TrimSpace(a.Mode) == "" {
		return nil, platform.AttachmentMeta{}, fmt.Errorf("%w: attachments", platform.ErrCapabilityUnsupported)
	}
	target := strings.TrimSpace(ref.URL)
	if a.Mode == "signed_url" {
		if a.Op == nil {
			return nil, platform.AttachmentMeta{}, fmt.Errorf("%w: attachments.op 未配置", platform.ErrCapabilityUnsupported)
		}
		payload, _, err := c.execOp(ctx, a.Op, "attachments", map[string]string{"file_id": ref.ID})
		if err != nil {
			return nil, platform.AttachmentMeta{}, err
		}
		root, err := c.envelopeRoot(a.Op, payload)
		if err != nil {
			return nil, platform.AttachmentMeta{}, err
		}
		ex, err := c.extractMap(a.Op, root)
		if err != nil {
			return nil, platform.AttachmentMeta{}, err
		}
		target = strings.TrimSpace(fmt.Sprint(ex["url"]))
		if target == "" {
			return nil, platform.AttachmentMeta{}, fmt.Errorf("attachments.op 未取到 url")
		}
	} else if target == "" {
		return nil, platform.AttachmentMeta{}, fmt.Errorf("附件缺少 URL")
	}

	if err := c.checkAttachmentTarget(target); err != nil {
		return nil, platform.AttachmentMeta{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, platform.AttachmentMeta{}, err
	}
	// signed_url 与调用者绑定，加 Authorization 会被拒（CTF2 实测）；只有 inherit 才带认证。
	if a.Mode != "signed_url" && a.Auth == "inherit" {
		if err := ApplyAuth(req, c.spec.Auth, req.URL.Path, c.creds); err != nil {
			return nil, platform.AttachmentMeta{}, err
		}
	}
	var resp *http.Response
	fetch := func() error {
		r, e := c.hc.Do(req)
		resp = r
		return e
	}
	if c.gw != nil {
		err = c.gw.Do(ctx, c.accountID, "spec.attachments", fetch)
	} else {
		err = fetch()
	}
	if err != nil {
		return nil, platform.AttachmentMeta{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, platform.AttachmentMeta{}, &APIError{HTTPStatusVal: resp.StatusCode,
			Code: "http_" + strconv.Itoa(resp.StatusCode), RetryableVal: resp.StatusCode >= 500}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, platform.AttachmentMeta{}, err
	}
	sum := sha256Hex(data)
	meta := platform.AttachmentMeta{Name: ref.Name, Mime: ref.Mime, Size: int64(len(data)), SHA256: sum}
	return io.NopCloser(bytes.NewReader(data)), meta, nil
}

// DryRun 只打只读能力（list_collections 优先，退化到 list_challenges），
// 把原始响应片段与提取结果并排返回。不发写请求、不提交 flag。
func (c *Client) DryRun(ctx context.Context) (platform.ProbeReport, error) {
	rep := platform.ProbeReport{AdapterKey: c.spec.Key}
	target := ""
	for _, cap := range []string{"list_collections", "list_challenges"} {
		if c.spec.Supported(cap) {
			target = cap
			break
		}
	}
	if target == "" {
		return rep, nil // OK 保持 false：没有只读能力就无法体检
	}
	op, opErr := c.op(target)
	if opErr != nil {
		rep.Steps = append(rep.Steps, platform.ProbeStep{Capability: target, Err: opErr.Error()})
		return rep, nil
	}
	m := strings.ToUpper(strings.TrimSpace(op.Method))
	if m == "" {
		m = "GET"
	}
	if m != http.MethodGet && m != http.MethodHead {
		// 只读体检绝不发写请求：Method 声明错是 spec 的错，账号测试只能证明「可读」。
		rep.Steps = append(rep.Steps, platform.ProbeStep{Capability: target, Method: op.Method, URL: op.URL,
			Err: ErrReadOnlyWriteMethod.Error()})
		return rep, nil
	}
	raw, status, err := c.doOpRaw(ctx, target, map[string]string{"page": "1", "limit": "1"})
	step := platform.ProbeStep{Capability: target, Method: op.Method, URL: op.URL, HTTPStatus: status,
		RawSnippet: platform.Snippet(raw, 2048, c.creds)}
	if err != nil {
		// 有些平台会把 token 回显在错误体里：错误文案同样要脱敏。
		step.Err = platform.Snippet([]byte(err.Error()), 500, c.creds)
	} else if extracted, xerr := c.extractAll(op, raw); xerr != nil {
		step.Err = platform.Snippet([]byte(xerr.Error()), 500, c.creds)
	} else {
		if red, ok := redactAny(extracted, c.creds).(map[string]any); ok {
			step.Extracted = red
		}
	}
	rep.Steps = append(rep.Steps, step)
	rep.OK = step.Err == ""
	return rep, nil
}

func (c *Client) extractAll(op *Op, payload []byte) (map[string]any, error) {
	root, err := c.envelopeRoot(op, payload)
	if err != nil {
		return nil, err
	}
	return c.extractMap(op, root)
}

func collectionsFrom(v any, itemMap map[string]string) []platform.Collection {
	arr, ok := asItemList(v)
	if !ok {
		return nil
	}
	out := make([]platform.Collection, 0, len(arr))
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		c := platform.Collection{}
		c.ID = pickKey(m, "id", itemMap)
		c.Name = pickKey(m, "name", itemMap)
		out = append(out, c)
	}
	return out
}

func (c *Client) challengesFrom(v any, collectionID string, itemMap map[string]string) []platform.Challenge {
	arr, ok := asItemList(v)
	if !ok {
		return nil
	}
	out := make([]platform.Challenge, 0, len(arr))
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, c.challengeFromMap(m, collectionID, itemMap))
	}
	return out
}

func (c *Client) challengeFromMap(m map[string]any, collectionID string, itemMaps ...map[string]string) platform.Challenge {
	baseURL := ""
	if c != nil {
		baseURL = c.spec.BaseURL
	}
	im := map[string]string{}
	if len(itemMaps) > 0 && itemMaps[0] != nil {
		im = itemMaps[0]
	}
	ch := platform.Challenge{CollectionID: collectionID}
	ch.ID = pickKey(m, "id", im)
	ch.Name = pickKey(m, "name", im)
	ch.Description = pickKey(m, "description", im)
	ch.Category = pickKey(m, "category", im)
	ch.Difficulty = pickKey(m, "difficulty", im)
	ch.SubmissionType = pickKey(m, "submission_type", im)
	ch.FlagCompletionMode = pickKey(m, "flag_completion_mode", im)
	if n, ok := toInt(pickAny(m, "points", im)); ok {
		ch.Points = n
	}
	if n, ok := toInt(pickAny(m, "solved", im)); ok {
		ch.Solved = n
	}
	if b, ok := pickAny(m, "is_solved", im).(bool); ok {
		ch.IsSolved = b
	}
	if mode := pickKey(m, "flag_completion_mode", im); mode != "" {
		ch.FlagCompletionMode = mode
	}
	ch.SubFlags = subFlagsFrom(pickAny(m, "sub_flags", im))
	ch.Attachments = attachmentsFrom(pickAny(m, "attachments", im), baseURL)
	return ch
}

func pickKey(m map[string]any, neutral string, im map[string]string) string {
	v := pickAny(m, neutral, im)
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func pickAny(m map[string]any, neutral string, im map[string]string) any {
	src := neutral
	if s, ok := im[neutral]; ok && s != "" {
		src = s
	}
	if v, ok := m[src]; ok {
		return v
	}
	// 嵌套字段（如 NSSCTF 的 problem.title）用相对 JSONPath 取值。
	if strings.Contains(src, ".") || strings.Contains(src, "[") {
		if v, ok := tpl.JSONPathGet(m, "$."+src); ok {
			return v
		}
	}
	return nil
}

// asItemList 接受数组或单对象：有些协议（NSSCTF Arena）一次只返回一条记录。
func asItemList(v any) ([]any, bool) {
	switch vv := v.(type) {
	case []any:
		return vv, true
	case map[string]any:
		if len(vv) == 0 {
			return nil, true
		}
		return []any{vv}, true
	}
	return nil, false
}

// attachmentsFrom 兼容两种真实形态：对象数组（{id,name,url}）与字符串数组（CTFd 的文件路径）。
func attachmentsFrom(v any, baseURL string) []platform.AttachmentRef {
	arr, ok := asItemList(v)
	if !ok || len(arr) == 0 {
		return nil
	}
	if m, isMap := v.(map[string]any); isMap && len(m) == 0 {
		return nil
	}
	out := make([]platform.AttachmentRef, 0, len(arr))
	for _, it := range arr {
		if s, isStr := it.(string); isStr {
			u := strings.TrimSpace(s)
			if u == "" {
				continue
			}
			if strings.HasPrefix(u, "/") && baseURL != "" {
				u = strings.TrimRight(baseURL, "/") + u
			}
			out = append(out, platform.AttachmentRef{URL: u, Name: path.Base(strings.SplitN(u, "?", 2)[0])})
			continue
		}
		b, err := json.Marshal(it)
		if err != nil {
			continue
		}
		var ref platform.AttachmentRef
		if err := json.Unmarshal(b, &ref); err == nil {
			out = append(out, ref)
		}
	}
	return out
}

func subFlagsFrom(v any) []platform.SubFlag {
	arr, ok := asItemList(v)
	if !ok {
		return nil
	}
	out := make([]platform.SubFlag, 0, len(arr))
	for _, it := range arr {
		b, err := json.Marshal(it)
		if err != nil {
			continue
		}
		var sf platform.SubFlag
		if err := json.Unmarshal(b, &sf); err == nil && sf.ID != "" {
			out = append(out, sf)
		}
	}
	return out
}

func toInt(v any) (int, bool) {
	switch vv := v.(type) {
	case float64:
		return int(vv), true
	case int:
		return vv, true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(vv)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// redactAny 递归脱敏提取值里的凭据片段（extracted 也会原样回给前端）。
func redactAny(v any, creds map[string]string) any {
	switch vv := v.(type) {
	case string:
		return platform.Snippet([]byte(vv), 0, creds)
	case []any:
		out := make([]any, len(vv))
		for i := range vv {
			out[i] = redactAny(vv[i], creds)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(vv))
		for k, val := range vv {
			out[k] = redactAny(val, creds)
		}
		return out
	}
	return v
}

// checkAttachmentTarget 拒绝把下载请求打到私网/回环——除非平台本身就是本机 endpoint。
func (c *Client) checkAttachmentTarget(target string) error {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("附件 URL 不合法")
	}
	baseHost := ""
	if b, err := url.Parse(c.spec.BaseURL); err == nil {
		baseHost = b.Hostname()
	}
	if hostIsLocal(baseHost) {
		return nil // 平台本身就在本机/内网：允许它的附件也在同一信任域
	}
	if hostIsLocal(u.Hostname()) {
		return fmt.Errorf("附件 URL 指向私网/回环地址，已拒绝")
	}
	// 域名可能解析到私网：解析一遍再判一次（降低 DNS rebinding 之外的 SSRF 面）。
	if ip := net.ParseIP(u.Hostname()); ip == nil {
		if ips, err := net.LookupIP(u.Hostname()); err == nil {
			for _, resolved := range ips {
				if isPrivateIP(resolved) {
					return fmt.Errorf("附件域名解析到私网地址（%s），已拒绝", resolved)
				}
			}
		}
	}
	return nil
}

func hostIsLocal(host string) bool {
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return isPrivateIP(ip) || ip.IsLinkLocalUnicast()
	}
	return false
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
