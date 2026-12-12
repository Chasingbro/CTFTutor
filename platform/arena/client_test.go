package arena

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/platform"
)

// newClient 起一个假服务器并返回不限频的客户端（限频单独测）。
func newClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "pat-token", srv.Client())
	c.MinInterval = 0
	return c, srv
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestRFC7807ErrorNormalized(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 401, map[string]any{"title": "Unauthorized", "status": 401, "detail": "PAT 已过期"})
	})
	_, err := c.GetAttempt(context.Background(), "a1")
	var pe *PlatformError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PlatformError, got %#v", err)
	}
	if pe.Status != 401 || pe.Code != "Unauthorized" || pe.Message != "PAT 已过期" || pe.Retryable {
		t.Fatalf("RFC7807 归一错误: %+v", pe)
	}
	if !strings.Contains(pe.Error(), "401 Unauthorized") {
		t.Fatalf("Error() 缺状态与 code: %q", pe.Error())
	}
}

func TestSolverErrorEnvelopeNormalized(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 401, map[string]any{"code": "invalid_token", "message": "token 无效"})
	})
	_, err := c.GetAttemptReport(context.Background(), "a1")
	var pe *PlatformError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PlatformError, got %#v", err)
	}
	if pe.Code != "invalid_token" || pe.Message != "token 无效" || pe.Retryable {
		t.Fatalf("solver 信封归一错误: %+v", pe)
	}
}

func TestRetryableClassification(t *testing.T) {
	cases := []struct {
		status int
		body   map[string]any
		want   bool
	}{
		{401, map[string]any{"title": "Unauthorized"}, false},
		{403, map[string]any{"title": "Forbidden"}, false},
		{429, map[string]any{"code": "rate_limited"}, true},
		{500, map[string]any{}, true},
		{400, map[string]any{"title": "Bad Request"}, false},
	}
	for _, tc := range cases {
		c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, tc.status, tc.body)
		})
		_, err := c.GetAttempt(context.Background(), "a1")
		var pe *PlatformError
		if !errors.As(err, &pe) || pe.Retryable != tc.want {
			t.Fatalf("status=%d retryable=%v err=%v", tc.status, tc.want, err)
		}
	}
}

// 401/403 属于凭据问题，重试无意义：断言只发一次请求。
func TestNoRetryOnAuthErrors(t *testing.T) {
	for _, status := range []int{401, 403} {
		var calls int32
		c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			writeJSON(w, status, map[string]any{"title": "nope"})
		})
		if _, err := c.ListMyAttempts(context.Background(), 10); err == nil {
			t.Fatalf("status=%d 应返回错误", status)
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Fatalf("status=%d 发了 %d 次请求，不应重试", status, got)
		}
	}
}

func TestCreateAttemptDuplicateReadsBackExisting(t *testing.T) {
	var posts int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/competitions/comp1/attempts":
			atomic.AddInt32(&posts, 1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["participantId"] != "p1" {
				t.Errorf("建 attempt body 应为 participantId: %v", body)
			}
			writeJSON(w, 409, map[string]any{"title": "Conflict", "detail": "attempt 已存在"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/attempts":
			if r.URL.Query().Get("limit") != "50" {
				t.Errorf("limit 未上送: %s", r.URL.RawQuery)
			}
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "a-old", "competitionId": "comp0", "participantId": "p1", "status": "closed"},
				{"id": "a-live", "competitionId": "comp1", "participantId": "p1", "status": "running"},
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})
	got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"})
	if err != nil {
		t.Fatalf("409 应视为幂等成功: %v", err)
	}
	if got.ID != "a-live" {
		t.Fatalf("应读回同比赛的 active attempt, got %+v", got)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("409 后不应再次建 attempt，POST 次数=%d", n)
	}
}

func TestCreateAttempt409WithoutExistingFails(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, 200, map[string]any{"items": []any{}})
			return
		}
		writeJSON(w, 409, map[string]any{"title": "Conflict"})
	})
	if _, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"}); err == nil {
		t.Fatal("409 且读不回既有 attempt 时应报错，不能假装成功")
	}
}

// 409 读回必须同时匹配比赛、participant 与 active 状态：同比赛其他 participant
// 的 attempt 不能被误当成幂等结果。
func TestCreateAttempt409IgnoresOtherParticipant(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			writeJSON(w, 409, map[string]any{"title": "Conflict"})
		case r.Method == http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "a-other", "competitionId": "comp1", "participantId": "p2", "status": "running"},
				{"id": "a-mine-closed", "competitionId": "comp1", "participantId": "p1", "status": "closed"},
				{"id": "a-nopid", "competitionId": "comp1", "status": "running"},
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})
	got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"})
	if err == nil {
		t.Fatalf("没有参与者匹配的 active attempt 时应保留冲突错误, got %+v", got)
	}
	var pe *PlatformError
	if !errors.As(err, &pe) || pe.Status != 409 {
		t.Fatalf("应返回原始 409 冲突, got %v", err)
	}
}

func TestRegisterParticipantDuplicateReturnsExisting(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/competitions/comp1/participants" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["name"] != "bob" || body["email"] != "bob@example.com" {
			t.Errorf("报名 body 不对: %v", body)
		}
		writeJSON(w, 409, map[string]any{"id": "pt1", "competitionId": "comp1", "status": "active"})
	})
	p, err := c.RegisterParticipant(context.Background(), "comp1", platform.ParticipantRequest{Name: "bob", Email: "bob@example.com"})
	if err != nil || p.ID != "pt1" {
		t.Fatalf("已报名应幂等成功: %+v err=%v", p, err)
	}
}

func TestControlEnvironmentStartDuplicateReadsBack(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			if r.URL.Path != "/v1/attempts/a1/environment/start" {
				t.Errorf("path=%s", r.URL.Path)
			}
			if r.URL.Query().Get("challengeId") != "c1" {
				t.Errorf("challengeId 未上送: %s", r.URL.RawQuery)
			}
			writeJSON(w, 409, map[string]any{"detail": "环境已存在"})
		case r.Method == http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "env-other", "challengeId": "c2", "status": "running"},
				{"id": "env-c1", "challengeId": "c1", "status": "running"},
			}})
		}
	})
	env, err := c.ControlEnvironment(context.Background(), "a1", "c1", platform.EnvironmentStart)
	if err != nil {
		t.Fatalf("重复 start 应幂等: %v", err)
	}
	if env.ID != "env-c1" || env.ChallengeID != "c1" {
		t.Fatalf("应读回该题环境: %+v", env)
	}
}

// start 的 409 只有在该题环境确实 running 时才算幂等成功；回带与读回都是
// 已关闭状态时必须保留冲突。
func TestControlEnvironmentStartRejectsClosed(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeJSON(w, 409, map[string]any{"id": "env-c1", "challengeId": "c1", "status": "closed"})
		case http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "env-c1", "challengeId": "c1", "status": "closed"},
			}})
		}
	})
	env, err := c.ControlEnvironment(context.Background(), "a1", "c1", platform.EnvironmentStart)
	if err == nil {
		t.Fatalf("环境已 closed 时 start 不能算成功, got %+v", env)
	}
}

// close 的 409 只有在该题环境已非 running（closed/absent）时才算成功。
func TestControlEnvironmentCloseRejectsRunning(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeJSON(w, 409, map[string]any{"id": "env-c1", "challengeId": "c1", "status": "running"})
		case http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "env-c1", "challengeId": "c1", "status": "running"},
			}})
		}
	})
	env, err := c.ControlEnvironment(context.Background(), "a1", "c1", platform.EnvironmentClose)
	if err == nil {
		t.Fatalf("环境仍 running 时 close 不能算成功, got %+v", env)
	}
}

// close 的 409 + 读回列表里已没有该题环境（absent）= 已关闭，幂等成功。
func TestControlEnvironmentCloseAbsentIsSuccess(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeJSON(w, 409, map[string]any{"title": "Conflict"})
		case http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "env-c2", "challengeId": "c2", "status": "running"},
			}})
		}
	})
	env, err := c.ControlEnvironment(context.Background(), "a1", "c1", platform.EnvironmentClose)
	if err != nil {
		t.Fatalf("该题环境已不存在时 close 应幂等成功: %v", err)
	}
	if env.ChallengeID != "c1" || env.AttemptID != "a1" {
		t.Fatalf("返回的环境应带 attempt/challenge 身份: %+v", env)
	}
}

// close 的 409 + 读回该题为 closed = 已关闭，幂等成功。
func TestControlEnvironmentCloseClosedIsSuccess(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeJSON(w, 409, map[string]any{"id": "env-c1", "challengeId": "c1", "status": "running"})
		case http.MethodGet:
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "env-c1", "challengeId": "c1", "status": "closed"},
			}})
		}
	})
	env, err := c.ControlEnvironment(context.Background(), "a1", "c1", platform.EnvironmentClose)
	if err != nil || env.Status != "closed" {
		t.Fatalf("读回已 closed 应幂等成功: %+v err=%v", env, err)
	}
}

// challengeID 为空会结束整个 attempt，必须在发请求前拒绝。
func TestControlEnvironmentRejectsEmptyChallengeAndUnknownAction(t *testing.T) {
	var calls int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeJSON(w, 200, map[string]any{})
	})
	if _, err := c.ControlEnvironment(context.Background(), "a1", "", platform.EnvironmentClose); err == nil {
		t.Fatal("空 challengeID 必须拒绝")
	}
	if _, err := c.ControlEnvironment(context.Background(), "a1", "c1", "restart"); err == nil {
		t.Fatal("未知 action 必须拒绝")
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("非法参数不应发请求，发了 %d 次", n)
	}
}

func TestSubmitRejectedIsResultNotError(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		assertSubmitShape(t, r)
		writeJSON(w, 200, map[string]any{"accepted": false, "is_solved": false, "message": "rejected"})
	})
	res, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{bad}", "")
	if err != nil {
		t.Fatalf("rejected 是判定结果，不是错误: %v", err)
	}
	if res.Accepted || res.Message != "rejected" {
		t.Fatalf("结果解析不对: %+v", res)
	}
}

// assertSubmitShape 锁住交旗请求形状：POST + JSON + 精确 body（challengeId/flag）。
func assertSubmitShape(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/attempts/a1/submissions" {
		t.Errorf("交旗请求形状不对: %s %s", r.Method, r.URL.Path)
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("交旗 Content-Type=%q", ct)
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("交旗 body 解析失败: %v", err)
	}
	if len(body) != 2 || body["challengeId"] != "c1" || body["flag"] != "flag{bad}" {
		t.Errorf("交旗 body 不对: %v", body)
	}
}

func TestSubmitDuplicateIsIdempotentSuccess(t *testing.T) {
	var posts int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&posts, 1)
		assertSubmitShape(t, r)
		writeJSON(w, 409, map[string]any{"title": "duplicate", "detail": "flag 已提交"})
	})
	res, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{bad}", "")
	if err != nil {
		t.Fatalf("409 duplicate 应幂等成功: %v", err)
	}
	if res.Message != "duplicate" {
		t.Fatalf("应标记 duplicate: %+v", res)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("409 后不应重发，POST 次数=%d", n)
	}
}

func TestEndpointShapes(t *testing.T) {
	var seen []string
	record := func(w http.ResponseWriter, r *http.Request, resp any) {
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		if r.Header.Get("Authorization") != "Bearer pat-token" {
			t.Errorf("缺 Bearer: %q", r.Header.Get("Authorization"))
		}
		if resp != nil {
			writeJSON(w, 200, resp)
		}
	}
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/attempts/a1":
			record(w, r, map[string]any{"id": "a1", "status": "running", "mode": "hosted_agent", "expiresAt": "2026-12-11T00:00:00Z"})
		case "/v1/attempts/a1/close":
			record(w, r, map[string]any{})
		case "/v1/attempts/a1/access":
			record(w, r, map[string]any{
				"attempt_id": "a1",
				"wireguard":  map[string]any{"endpoint": "wg.example:51820", "public_key": "pub", "address": "10.0.0.2/32"},
				"socks5":     []map[string]any{{"host": "proxy.example", "port": 1080}},
			})
		case "/v1/attempts/a1/report":
			record(w, r, map[string]any{"attempt_id": "a1", "score": 300, "max_score": 500, "solved": 2, "total": 5,
				"challenges": []map[string]any{{"challengeId": "c1", "solved": true, "points": 100}}})
		case "/v1/attempts/a1/handouts":
			record(w, r, map[string]any{"items": []map[string]any{{"id": "h1", "name": "a.zip", "size": 12, "content_base64": "AAAA"}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	ctx := context.Background()
	att, err := c.GetAttempt(ctx, "a1")
	if err != nil || att.ID != "a1" || att.Mode != "hosted_agent" || att.ExpiresAt == "" {
		t.Fatalf("attempt: %+v err=%v", att, err)
	}
	if err := c.CloseAttempt(ctx, "a1"); err != nil {
		t.Fatalf("close: %v", err)
	}
	ac, err := c.GetAttemptAccess(ctx, "a1")
	if err != nil || ac.WireGuard == nil || ac.WireGuard.Endpoint != "wg.example:51820" || len(ac.SOCKS5) != 1 || ac.SOCKS5[0].Port != 1080 {
		t.Fatalf("access: %+v err=%v", ac, err)
	}
	if len(ac.Raw) == 0 || !strings.Contains(string(ac.Raw), "wireguard") {
		t.Fatalf("access Raw 未保留原文: %q", ac.Raw)
	}
	rep, err := c.GetAttemptReport(ctx, "a1")
	if err != nil || rep.Score != 300 || rep.Solved != 2 || len(rep.Challenges) != 1 || !rep.Challenges[0].Solved {
		t.Fatalf("report: %+v err=%v", rep, err)
	}
	hs, err := c.Handouts(ctx, "a1", "c1")
	if err != nil || len(hs) != 1 || hs[0].ContentBase64 != "AAAA" {
		t.Fatalf("handouts: %+v err=%v", hs, err)
	}

	want := []string{
		"GET /v1/attempts/a1?",
		"POST /v1/attempts/a1/close?",
		"GET /v1/attempts/a1/access?",
		"GET /v1/attempts/a1/report?",
		"GET /v1/attempts/a1/handouts?challengeId=c1",
	}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("请求形状不对:\n got %v\nwant %v", seen, want)
	}
}

func TestChallengeMapping(t *testing.T) {
	var limits, pages []string
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/competitions":
			if r.URL.Query().Get("limit") != "5" || r.URL.Query().Get("search") != "chai" {
				t.Errorf("比赛列表 query: %s", r.URL.RawQuery)
			}
			writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "comp1", "name": "长亭杯"}}})
		case "/v1/competitions/comp1/challenges":
			limits = append(limits, r.URL.Query().Get("limit"))
			pages = append(pages, r.URL.Query().Get("page"))
			writeJSON(w, 200, map[string]any{
				"items": []map[string]any{
					{"id": "c1", "name": "Web1", "description": "找 flag", "category": "web", "difficulty": "easy", "points": 100},
					{"id": "c2", "name": "Pwn1", "description": map[string]any{"text": "二进制"}, "category": "pwn", "points": 200, "is_solved": true},
				},
				"page": 1, "page_size": 2, "total": 5,
			})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	cols, err := c.ListCollections(context.Background(), 5, "chai")
	if err != nil || len(cols) != 1 || cols[0].ID != "comp1" || cols[0].Name != "长亭杯" {
		t.Fatalf("collections: %+v err=%v", cols, err)
	}
	pg, err := c.ListChallenges(context.Background(), "comp1", platform.ChallengeQuery{Page: 1, Limit: 2})
	if err != nil || len(pg.Items) != 2 || pg.Total != 5 || pg.TotalPage != 3 {
		t.Fatalf("page: %+v err=%v", pg, err)
	}
	if pg.Items[0].Description != "找 flag" || pg.Items[0].CollectionID != "comp1" || pg.Items[0].SubmissionType != "flag" {
		t.Fatalf("题干映射不对: %+v", pg.Items[0])
	}
	if !strings.Contains(pg.Items[1].Description, "二进制") || !pg.Items[1].IsSolved {
		t.Fatalf("对象形态 description 未归一: %+v", pg.Items[1])
	}
	ch, err := c.ChallengeDetail(context.Background(), "comp1", "c2")
	if err != nil || ch.ID != "c2" || ch.Points != 200 {
		t.Fatalf("detail: %+v err=%v", ch, err)
	}
	if _, err := c.ChallengeDetail(context.Background(), "comp1", "nope"); err == nil {
		t.Fatal("题目不存在应报错，不能返回零值")
	}
	// 题单分页参数按调用方上送；ChallengeDetail 从第 1 页起逐页扫描（limit=200），
	// 未命中时按 total=5/page_size=2 一路扫到第 3 页。
	if strings.Join(limits, ",") != "2,200,200,200,200" {
		t.Fatalf("题单 limit 上送不对: %v", limits)
	}
	if strings.Join(pages, ",") != "1,1,1,2,3" {
		t.Fatalf("题单 page 上送不对: %v", pages)
	}
}

// 目标题只在第二页：断言 page 参数递增且能取到详细。
func TestChallengeDetailScansPages(t *testing.T) {
	var pages []string
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/competitions/comp1/challenges" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		pageNo := r.URL.Query().Get("page")
		pages = append(pages, pageNo)
		if r.URL.Query().Get("limit") != "200" {
			t.Errorf("detail 扫描 limit=%s", r.URL.Query().Get("limit"))
		}
		items := []map[string]any{{"id": "c1", "name": "Web1", "points": 100}}
		if pageNo == "2" {
			items = []map[string]any{{"id": "c999", "name": "OnlyOnPage2", "points": 500}}
		}
		writeJSON(w, 200, map[string]any{"items": items, "page": 2, "page_size": 1, "total": 2})
	})
	ch, err := c.ChallengeDetail(context.Background(), "comp1", "c999")
	if err != nil || ch.ID != "c999" || ch.Points != 500 {
		t.Fatalf("第二页的题应能取到: %+v err=%v", ch, err)
	}
	if strings.Join(pages, ",") != "1,2" {
		t.Fatalf("应逐页查找且命中即停: %v", pages)
	}
}

// 默认客户端 200ms 限频：两次请求至少间隔 200ms（含少量容差）。
func TestRateLimitDefaultInterval(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"id": "a1"})
	})
	c.MinInterval = DefaultMinInterval
	if c.MinInterval != 200*time.Millisecond {
		t.Fatalf("默认限频应为 200ms, got %v", c.MinInterval)
	}
	start := time.Now()
	for i := 0; i < 2; i++ {
		if _, err := c.GetAttempt(context.Background(), "a1"); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(start); elapsed < 180*time.Millisecond {
		t.Fatalf("限频未生效，两次请求耗时 %v", elapsed)
	}
}

// recorder 记录服务端实际收到请求的时刻，用于断言到达间隔。
type arrivalRecorder struct {
	mu   sync.Mutex
	when []time.Time
}

func (a *arrivalRecorder) record() {
	a.mu.Lock()
	a.when = append(a.when, time.Now())
	a.mu.Unlock()
}

func (a *arrivalRecorder) snapshot() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Time(nil), a.when...)
}

// assertMinArrivalSpacing 按时间排序后断言相邻到达间隔不小于 want。
func assertMinArrivalSpacing(t *testing.T, arrivals []time.Time, want time.Duration) {
	t.Helper()
	if len(arrivals) != 3 {
		t.Fatalf("应记录 3 次到达, got %d", len(arrivals))
	}
	times := append([]time.Time(nil), arrivals...)
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < want {
			t.Fatalf("第 %d/%d 笔到达间隔 %v < %v（到达 %v）", i+1, len(times), gap, want, times)
		}
	}
}

// 串行三笔：按「实际放行时刻」推进时隙，第三笔也必须等满间隔。
func TestRateLimitSerialSpacing(t *testing.T) {
	rec := &arrivalRecorder{}
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record()
		writeJSON(w, 200, map[string]any{"id": "a1"})
	})
	c.MinInterval = DefaultMinInterval
	for i := 0; i < 3; i++ {
		if _, err := c.GetAttempt(context.Background(), "a1"); err != nil {
			t.Fatalf("第 %d 笔: %v", i+1, err)
		}
	}
	assertMinArrivalSpacing(t, rec.snapshot(), DefaultMinInterval-20*time.Millisecond)
}

// 并发三笔：锁内预留互不重叠的时隙，到达时刻不得重合。
func TestRateLimitConcurrentSlots(t *testing.T) {
	rec := &arrivalRecorder{}
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record()
		writeJSON(w, 200, map[string]any{"id": "a1"})
	})
	c.MinInterval = DefaultMinInterval
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = c.GetAttempt(context.Background(), "a1")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 笔: %v", i+1, err)
		}
	}
	assertMinArrivalSpacing(t, rec.snapshot(), DefaultMinInterval-20*time.Millisecond)
}

func TestRateLimitHonoursContextCancel(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"id": "a1"})
	})
	c.MinInterval = time.Hour
	if _, err := c.GetAttempt(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.GetAttempt(ctx, "a1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("限频等待应响应 ctx 取消, got %v", err)
	}
}

func TestDryRunReportsAuthFailure(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 401, map[string]any{"title": "Unauthorized"})
	})
	rep, err := c.DryRun(context.Background())
	if err != nil {
		t.Fatalf("DryRun 不把体检失败当调用错误: %v", err)
	}
	if rep.OK || len(rep.Steps) != 1 || rep.Steps[0].HTTPStatus != 401 || rep.Steps[0].Err == "" {
		t.Fatalf("体检结果: %+v", rep)
	}
}

// redactingClient 用给定假 PAT 起客户端：错误正文里会回显该 token。
func redactingClient(t *testing.T, token string, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, token, srv.Client())
	c.MinInterval = 0
	return c
}

// 平台在错误正文回显 PAT 时，结构化错误不得带原值（计划 §4）。
func TestPlatformErrorRedactsToken(t *testing.T) {
	const token = "pat-" + "0123456789abcdef" // 假 PAT，仅用于回显脱敏断言
	c := redactingClient(t, token, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 400, map[string]any{
			"code":    "invalid_token",
			"message": "token " + token + " 无效",
			"detail":  "upstream echoed " + token,
		})
	})
	_, err := c.GetAttempt(context.Background(), "a1")
	var pe *PlatformError
	if !errors.As(err, &pe) {
		t.Fatalf("want *PlatformError, got %#v", err)
	}
	if pe.Status != 400 || pe.Code != "invalid_token" {
		t.Fatalf("归一字段被破坏: %+v", pe)
	}
	if strings.Contains(pe.Message, token) || strings.Contains(pe.Error(), token) {
		t.Fatalf("错误回显未脱敏: %q", pe.Error())
	}
	if !strings.Contains(pe.Message, "***") {
		t.Fatalf("应保留脱敏占位: %q", pe.Message)
	}
}

// DryRun 的 ProbeStep.Err 同样不能带出 PAT 原文。
func TestDryRunRedactsToken(t *testing.T) {
	const token = "pat-" + "0123456789abcdef" // 假 PAT，仅用于回显脱敏断言
	c := redactingClient(t, token, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 502, map[string]any{
			"title":  "Bad Gateway",
			"detail": "upstream got Bearer " + token,
		})
	})
	rep, err := c.DryRun(context.Background())
	if err != nil {
		t.Fatalf("DryRun 不返回调用错误: %v", err)
	}
	if rep.OK || len(rep.Steps) != 1 {
		t.Fatalf("体检结果: %+v", rep)
	}
	if strings.Contains(rep.Steps[0].Err, token) || !strings.Contains(rep.Steps[0].Err, "***") {
		t.Fatalf("体检错误未脱敏: %q", rep.Steps[0].Err)
	}
}

func TestOpenAttachmentUnsupported(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("不支持的能力不应发请求")
	})
	_, _, err := c.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "h1"})
	if !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("want ErrCapabilityUnsupported, got %v", err)
	}
}

// 题单条目原文必须保留在 neutral Challenge.Raw 里：建题链路从账本 raw_payload
// 派生题卡 arena 来源段（含 unique_code）。unique_code 的字段位置是 P1 待校准假设。
func TestChallengeDetailKeepsWirePayload(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/competitions/comp1/challenges" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, 200, map[string]any{
			"items": []map[string]any{
				{"id": "c1", "name": "Web1", "description": "找 flag", "unique_code": "UC-1"},
			},
			"page": 1, "page_size": 1, "total": 1,
		})
	})
	ch, err := c.ChallengeDetail(context.Background(), "comp1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		UniqueCode string `json:"unique_code"`
	}
	if err := json.Unmarshal(ch.Raw, &wire); err != nil {
		t.Fatalf("Raw 不是合法 JSON: %v (%s)", err, ch.Raw)
	}
	if wire.UniqueCode != "UC-1" {
		t.Fatalf("Raw 未保留 unique_code: %s", ch.Raw)
	}
}

// TestChallengeDifficultyObjectShape 锁定 2026-12-12 线上实测契约：
// 赛前测试题单 difficulty 是 {"a":0,"b":0,"level":3} 对象（Task 11 只读探针发现），
// 归一为 "level N"；字符串形态保持原样。
func TestChallengeDifficultyObjectShape(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"items": []map[string]any{
				{"id": "c1", "name": "漏洞利用 01", "category": "ctf", "difficulty": map[string]any{"a": 0, "b": -0.137, "level": 3}},
				{"id": "c2", "name": "Web1", "category": "web", "difficulty": "easy"},
				{"id": "c3", "name": "NoDiff", "category": "misc"},
			},
			"page": 1, "page_size": 3, "total": 3,
		})
	})
	pg, err := c.ListChallenges(context.Background(), "comp1", platform.ChallengeQuery{Page: 1, Limit: 3})
	if err != nil {
		t.Fatalf("对象形态 difficulty 不应解析失败: %v", err)
	}
	if got := pg.Items[0].Difficulty; got != "level 3" {
		t.Fatalf("对象难度归一 = %q, want level 3", got)
	}
	if got := pg.Items[1].Difficulty; got != "easy" {
		t.Fatalf("字符串难度 = %q, want easy", got)
	}
	if got := pg.Items[2].Difficulty; got != "" {
		t.Fatalf("缺失难度 = %q, want 空", got)
	}
}

// TestChallengeDetailWithoutTotal 锁定 2026-12-12 实测信封（只有 $schema+items，
// 无 page/total）：满页继续扫、短页停，不依赖 TotalPage。
func TestChallengeDetailWithoutTotal(t *testing.T) {
	var pages []string
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		pageNo := r.URL.Query().Get("page")
		pages = append(pages, pageNo)
		switch pageNo {
		case "1": // 满页：200 条，全部非目标 → 必须翻页
			items := make([]map[string]any, 200)
			for i := range items {
				items[i] = map[string]any{"id": fmt.Sprintf("c%d", i), "name": "N"}
			}
			writeJSON(w, 200, map[string]any{"items": items})
		case "2": // 目标在第二页
			writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "c999", "name": "Last", "points": 500}}})
		default:
			t.Errorf("命中后不应再扫: page=%s", pageNo)
		}
	})
	ch, err := c.ChallengeDetail(context.Background(), "comp1", "c999")
	if err != nil || ch.ID != "c999" || ch.Points != 500 {
		t.Fatalf("无 total 时满页应翻到下一页并命中: %+v err=%v", ch, err)
	}
	if got := strings.Join(pages, ","); got != "1,2" {
		t.Fatalf("应请求 1,2 两页: %v", got)
	}

	// 满页后短页仍未命中：报错且不请求第三页。
	pages = nil
	c2, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		pageNo := r.URL.Query().Get("page")
		pages = append(pages, pageNo)
		switch pageNo {
		case "1":
			items := make([]map[string]any, 200)
			for i := range items {
				items[i] = map[string]any{"id": fmt.Sprintf("c%d", i)}
			}
			writeJSON(w, 200, map[string]any{"items": items})
		case "2":
			writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "cx"}}})
		default:
			t.Errorf("短页后不应再扫: page=%s", pageNo)
		}
	})
	if _, err := c2.ChallengeDetail(context.Background(), "comp1", "c999"); err == nil {
		t.Fatal("无 total 且短页未命中应报错")
	}
	if got := strings.Join(pages, ","); got != "1,2" {
		t.Fatalf("短页后应停止: %v", got)
	}

	// 首页短页直接停，不打第二页。
	pages = nil
	c3, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("page"))
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "other", "name": "O"}}})
	})
	if _, err := c3.ChallengeDetail(context.Background(), "comp1", "c999"); err == nil {
		t.Fatal("无 total 且短页不应命中")
	}
	if strings.Join(pages, ",") != "1" {
		t.Fatalf("短页应只扫一页: %v", pages)
	}
}

// TestRegisterParticipant409FallbackClaimsOwn 锁定 2026-12-12 实测：已报名时
// 平台回 409 participant_limit_reached 且不回带 participant；客户端经
// whoami + 参赛者列表按 ownerId 认领本人，且绝不二次报名。
func TestRegisterParticipant409FallbackClaimsOwn(t *testing.T) {
	var posts int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/competitions/comp1/participants":
			atomic.AddInt32(&posts, 1)
			writeJSON(w, 409, map[string]any{"code": "participant_limit_reached",
				"message": "withdraw your existing participant before registering again"})
		case "GET /v1/whoami":
			writeJSON(w, 200, map[string]any{"id": "oidc-me-1", "name": "Grouel", "roles": []string{"user"}})
		case "GET /v1/competitions/comp1/participants":
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "pt-other", "competitionId": "comp1", "ownerId": "oidc-other", "name": "Other", "status": "active"},
				{"id": "pt-mine", "competitionId": "comp1", "ownerId": "oidc-me-1", "name": "Grouel", "status": "active"},
			}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	p, err := c.RegisterParticipant(context.Background(), "comp1", platform.ParticipantRequest{Name: "Grouel"})
	if err != nil || p.ID != "pt-mine" || p.Status != "active" {
		t.Fatalf("409 后应认领本人参赛者: %+v err=%v", p, err)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("409 后不得二次报名, POST=%d", n)
	}
}

// TestRegisterParticipant409FallbackNotFound：列表里没有本人时明确报错，不猜 id。
func TestRegisterParticipant409FallbackNotFound(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/competitions/comp1/participants":
			writeJSON(w, 409, map[string]any{"code": "participant_limit_reached"})
		case "GET /v1/whoami":
			writeJSON(w, 200, map[string]any{"id": "oidc-me-1"})
		case "GET /v1/competitions/comp1/participants":
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "pt-other", "competitionId": "comp1", "ownerId": "oidc-other"},
			}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	if _, err := c.RegisterParticipant(context.Background(), "comp1", platform.ParticipantRequest{}); err == nil {
		t.Fatal("列表里没有本人应报错")
	}
}

// TestCreateAttemptUnmodeledEnvelopeReadsBack 锁定 2026-12-12 实测：create 200
// 响应信封未与线格式对上（id 为空）时，从我的 attempt 列表只读读回，不重复 POST。
func TestCreateAttemptUnmodeledEnvelopeReadsBack(t *testing.T) {
	var posts int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/competitions/comp1/attempts":
			atomic.AddInt32(&posts, 1)
			writeJSON(w, 200, map[string]any{"$schema": "https://cyber-arena.chaitin.cn/schemas/AttemptResponse.json", "created": true})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/attempts":
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "a-live", "competitionId": "comp1", "participantId": "p1", "status": "running",
					"mode": "interactive", "expiresAt": "2026-12-12T22:46:38+08:00",
					"createdAt": time.Now().Add(-30 * time.Second).Format(time.RFC3339Nano)},
			}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"})
	if err != nil || got.ID != "a-live" || got.Status != platform.AttemptActive || got.Mode != "interactive" {
		t.Fatalf("未建模信封应从列表按 createdAt 窗口读回: %+v err=%v", got, err)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("读回兜底不得重复创建, POST=%d", n)
	}
}

// TestCreateAttemptAttemptWrapperParsed：report 信封同款的 {"attempt": {...}} 包装
// 是 create 响应的最可能形态（Task 11 实测报告信封证明该风格），直接解析出 id
// 时不得再打列表。
func TestCreateAttemptAttemptWrapperParsed(t *testing.T) {
	var lists int32
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/competitions/comp1/attempts" {
			writeJSON(w, 200, map[string]any{"$schema": "x", "attempt": map[string]any{
				"id": "a-new", "competitionId": "comp1", "participantId": "p1", "status": "running",
			}})
			return
		}
		atomic.AddInt32(&lists, 1)
		t.Errorf("包装解析成功后不应再打列表: %s %s", r.Method, r.URL.Path)
	})
	got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"})
	if err != nil || got.ID != "a-new" || got.Status != platform.AttemptActive {
		t.Fatalf("包装信封应直接解析: %+v err=%v", got, err)
	}
	if n := atomic.LoadInt32(&lists); n != 0 {
		t.Fatalf("列表调用 = %d, want 0", n)
	}
}

// TestCreateAttemptUnmodeledSkipsOldActive 锁定 scoped review I1：配额 99 下同
// participant 已有旧 active attempt 时，未建模信封兜底不得把旧会话当本次结果。
func TestCreateAttemptUnmodeledSkipsOldActive(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/competitions/comp1/attempts":
			writeJSON(w, 200, map[string]any{"$schema": "x", "created": true})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/attempts":
			writeJSON(w, 200, map[string]any{"items": []map[string]any{
				{"id": "a-old-active", "competitionId": "comp1", "participantId": "p1", "status": "running",
					"createdAt": "2026-01-01T00:00:00Z"},
				{"id": "a-new", "competitionId": "comp1", "participantId": "p1", "status": "running",
					"createdAt": time.Now().Add(-20 * time.Second).Format(time.RFC3339Nano)},
			}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"})
	if err != nil || got.ID != "a-new" {
		t.Fatalf("旧 active 在列时必须认领本次新建: %+v err=%v", got, err)
	}
}

// TestCreateAttemptUnmodeledAmbiguousFails：窗口内多个候选或零候选都报错，不猜。
func TestCreateAttemptUnmodeledAmbiguousFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []map[string]any
	}{
		{"multi-fresh", []map[string]any{
			{"id": "a1", "competitionId": "comp1", "participantId": "p1", "status": "running",
				"createdAt": time.Now().Add(-10 * time.Second).Format(time.RFC3339Nano)},
			{"id": "a2", "competitionId": "comp1", "participantId": "p1", "status": "running",
				"createdAt": time.Now().Add(-5 * time.Second).Format(time.RFC3339Nano)},
		}},
		{"zero-fresh", []map[string]any{
			{"id": "a-old", "competitionId": "comp1", "participantId": "p1", "status": "running",
				"createdAt": "2026-01-01T00:00:00Z"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/competitions/comp1/attempts":
					writeJSON(w, 200, map[string]any{"created": true})
				case r.Method == http.MethodGet && r.URL.Path == "/v1/attempts":
					writeJSON(w, 200, map[string]any{"items": tc.items})
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			})
			if got, err := c.CreateAttempt(context.Background(), "comp1", platform.CreateAttemptRequest{ParticipantID: "p1"}); err == nil {
				t.Fatalf("%s: 应报错不猜, got %+v", tc.name, got)
			}
		})
	}
}

// TestSubmitFlagEnvironmentStoppedNotDuplicate 锁定 2026-12-12 实测：submissions
// 的 409 environment_stopped 必须作为错误返回，不得吞成幂等 duplicate。
func TestSubmitFlagEnvironmentStoppedNotDuplicate(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/attempts/a1/submissions" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, 409, map[string]any{"title": "environment_stopped", "status": 409,
			"detail": "environment is stopped; start it before submitting"})
	})
	_, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{x}", "")
	if err == nil {
		t.Fatal("environment_stopped 必须报错，不能当 duplicate 吞掉")
	}
	var pe *PlatformError
	if !errors.As(err, &pe) || pe.Code != "environment_stopped" {
		t.Fatalf("应保留结构化冲突: %v", err)
	}
}

// TestSubmitFlagAttemptObjectTolerated 锁定 2026-12-12 实测：成功响应带 attempt
// 对象（非计数），解析不得硬失败；verdict/message 无论在顶层还是嵌套 submission
// 都能归一。
func TestSubmitFlagAttemptObjectTolerated(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"attempt": map[string]any{"id": "a1", "status": "running"},
			"submission": map[string]any{"id": "sub-1", "verdict": "rejected", "message": "flag did not match"},
		})
	})
	res, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{x}", "")
	if err != nil {
		t.Fatalf("attempt 对象不应导致解析失败: %v", err)
	}
	if res.Accepted || res.IsSolved || res.SubmissionID != "sub-1" || res.Message != "flag did not match" {
		t.Fatalf("嵌套 submission 应归一: %+v", res)
	}
}

// TestSubmitFlagDuplicateSubmissionCode 锁定实测重复码 duplicate_submission。
func TestSubmitFlagDuplicateSubmissionCode(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]any{"title": "duplicate_submission", "status": 409,
			"detail": "this value was already submitted"})
	})
	res, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{x}", "")
	if err != nil {
		t.Fatalf("duplicate_submission 应幂等成功: %v", err)
	}
	if res.Accepted || res.Message != "duplicate" {
		t.Fatalf("幂等结果应标 duplicate: %+v", res)
	}
}
