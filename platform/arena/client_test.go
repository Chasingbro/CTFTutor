package arena

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
	if pe.HTTPStatus != 401 || pe.Code != "Unauthorized" || pe.Message != "PAT 已过期" || pe.Retryable {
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
				{"id": "a-old", "competition_id": "comp0", "status": "closed"},
				{"id": "a-live", "competition_id": "comp1", "status": "active"},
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
		writeJSON(w, 409, map[string]any{"id": "pt1", "competition_id": "comp1", "status": "registered"})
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
				{"id": "env-other", "challenge_id": "c2", "status": "running"},
				{"id": "env-c1", "challenge_id": "c1", "status": "running"},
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
		if r.URL.Path != "/v1/attempts/a1/submissions" {
			t.Errorf("path=%s", r.URL.Path)
		}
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

func TestSubmitDuplicateIsIdempotentSuccess(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]any{"title": "Conflict", "detail": "flag 已提交"})
	})
	res, err := c.SubmitFlag(context.Background(), "a1", "c1", "flag{x}", "")
	if err != nil {
		t.Fatalf("409 duplicate 应幂等成功: %v", err)
	}
	if res.Message != "duplicate" {
		t.Fatalf("应标记 duplicate: %+v", res)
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
			record(w, r, map[string]any{"id": "a1", "status": "active", "mode": "hosted_agent", "expires_at": "2026-12-11T00:00:00Z"})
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
				"challenges": []map[string]any{{"challenge_id": "c1", "solved": true, "points": 100}}})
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
	var limits []string
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/competitions":
			if r.URL.Query().Get("limit") != "5" || r.URL.Query().Get("search") != "chai" {
				t.Errorf("比赛列表 query: %s", r.URL.RawQuery)
			}
			writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "comp1", "name": "长亭杯"}}})
		case "/v1/competitions/comp1/challenges":
			limits = append(limits, r.URL.Query().Get("limit"))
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
	// 题单分页参数按调用方上送；ChallengeDetail 走整页扫描（limit=200）。
	if strings.Join(limits, ",") != "2,200,200" {
		t.Fatalf("题单 limit 上送不对: %v", limits)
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

func TestOpenAttachmentUnsupported(t *testing.T) {
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("不支持的能力不应发请求")
	})
	_, _, err := c.OpenAttachment(context.Background(), platform.AttachmentRef{ID: "h1"})
	if !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("want ErrCapabilityUnsupported, got %v", err)
	}
}
