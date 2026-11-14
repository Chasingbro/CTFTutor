// Package ctf2 是 CTF2 OpenAPI 的类型化客户端：只做 HTTP、DTO 与错误映射，
// 不碰 DB、不写日志（请求体含 flag 的任务由调用方保证不外泄）。
package ctf2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// DefaultBaseURL 是 CTF2 OpenAPI 用户端基址（D2 spec §8）。
const DefaultBaseURL = "https://ctf2.dasctf.com"

type Client struct {
	base  string
	token string
	hc    *http.Client
}

func New(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{base: baseURL, token: token, hc: hc}
}

// do 发出请求并把 {data,success} 信封解包到 out；错误按顶层
// {code,message,retryable,retry_after_ms} 映射为 *APIError。
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(buf)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		ae := &APIError{HTTPStatus: resp.StatusCode}
		var p struct {
			Code         string `json:"code"`
			Message      string `json:"message"`
			Retryable    bool   `json:"retryable"`
			RetryAfterMs int    `json:"retry_after_ms"`
		}
		_ = json.Unmarshal(raw, &p)
		ae.Code, ae.Message, ae.Retryable, ae.RetryAfterMs = p.Code, p.Message, p.Retryable, p.RetryAfterMs
		return ae
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data    json.RawMessage `json:"data"`
		Success bool            `json:"success"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("解析响应信封失败: %w", err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

func (c *Client) AgentMe(ctx context.Context) (AgentMe, error) {
	var me AgentMe
	err := c.do(ctx, "GET", "/api/open/v1/user/agent/me/", nil, nil, &me)
	return me, err
}

func (c *Client) UserProfile(ctx context.Context) error {
	return c.do(ctx, "GET", "/api/open/v1/user/profile/", nil, nil, nil)
}

func (c *Client) PracticeList(ctx context.Context, limit int, search string) (PracticeList, error) {
	var pl PracticeList
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if search != "" {
		q.Set("search", search)
	}
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/", q, nil, &pl)
	return pl, err
}

func (c *Client) PracticeChallenges(ctx context.Context, ground string, cq ChallengeQuery) (ChallengePage, error) {
	var cp ChallengePage
	q := url.Values{"page": {strconv.Itoa(cq.Page)}, "limit": {strconv.Itoa(cq.Limit)}}
	if cq.UnsolvedOnly {
		q.Set("unsolved_only", "true")
	}
	if cq.Category != "" {
		q.Set("category", cq.Category)
	}
	if cq.Difficulty != "" {
		q.Set("difficulty", cq.Difficulty)
	}
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/", q, nil, &cp)
	return cp, err
}

func (c *Client) ChallengeDetail(ctx context.Context, ground, id string) (Challenge, error) {
	var ch Challenge
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/", nil, nil, &ch)
	return ch, err
}

// SubmitFlag 的 confirmation 恒为 true——它是本地人工审批后的固定值，不是可传参数。
func (c *Client) SubmitFlag(ctx context.Context, ground, id, flag, subFlagID string) (SubmitResult, error) {
	var sr SubmitResult
	body := map[string]any{"flag": flag, "confirmation": true}
	if subFlagID != "" {
		body["sub_flag_id"] = subFlagID
	}
	err := c.do(ctx, "POST", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/submit/", nil, body, &sr)
	return sr, err
}

func (c *Client) EnvStart(ctx context.Context, ground, id string) (Environment, error) {
	var env Environment
	err := c.do(ctx, "POST", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/environment/start/", nil, nil, &env)
	return env, err
}

func (c *Client) EnvGet(ctx context.Context, ground, id string) (Environment, error) {
	var env Environment
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/environment/", nil, nil, &env)
	return env, err
}

func (c *Client) EnvExtend(ctx context.Context, ground, id string) (Environment, error) {
	var env Environment
	err := c.do(ctx, "POST", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/environment/extend/", nil, nil, &env)
	return env, err
}

func (c *Client) EnvStop(ctx context.Context, ground, id string) error {
	return c.do(ctx, "DELETE", "/api/open/v1/user/practice/"+ground+"/challenges/"+id+"/environment/", nil, nil, nil)
}

func (c *Client) FileDownload(ctx context.Context, ground, challengeID, fileID string) (FileDownload, error) {
	var fd FileDownload
	err := c.do(ctx, "GET", "/api/open/v1/user/practice/"+ground+"/challenges/"+challengeID+"/files/"+fileID+"/download/", nil, nil, &fd)
	return fd, err
}
