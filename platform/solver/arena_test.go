package solver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newTestArena 起一个 fake solver 面并把客户端指过去（测试零外网）。
func newTestArena(t *testing.T, h http.HandlerFunc) (*Arena, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewArena(srv.URL, "tok-arena", nil), srv
}

func TestArenaChallengeRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotToken, gotAuth string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotToken, gotAuth = r.Header.Get("BENCHMARK_TOKEN"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"unique_code":"c-06","description":"签到题","difficulty":"easy","total_score":100,"flag_count":1,"container_status":"running"}]`)
	})

	ch, err := sc.Challenge(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/openapi/v1/challenges" || gotQuery != "unique_code=c-06" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
	if gotToken != "tok-arena" || gotAuth != "Bearer tok-arena" {
		t.Fatalf("headers = BENCHMARK_TOKEN:%q Authorization:%q", gotToken, gotAuth)
	}
	if ch.UniqueCode != "c-06" || ch.FlagCount != 1 || ch.Description != "签到题" {
		t.Fatalf("challenge = %+v", ch)
	}
}

// 题单信封两种形状都要接受：裸数组与 {items:[...]}；平台不回显 unique_code
// 时单元素回答算本题（P1 容忍分支）。
func TestArenaChallengeEnvelopeTolerance(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"items-wrapper", `{"items":[{"unique_code":"c-1","total_score":50}]}`},
		{"no-unique-code", `[{"description":"only one","total_score":50}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			ch, err := sc.Challenge(context.Background(), "c-1")
			if err != nil {
				t.Fatalf("Challenge: %v", err)
			}
			if ch.TotalScore != 50 {
				t.Fatalf("challenge = %+v", ch)
			}
		})
	}
}

// 题单里没有本题时必须报错，不能拿别的题顶替。
func TestArenaChallengeNotFound(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"unique_code":"other","total_score":10},{"unique_code":"c-1","total_score":20}]`)
	})
	if _, err := sc.Challenge(context.Background(), "c-1"); err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	sc2, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"unique_code":"other","total_score":10},{"unique_code":"third","total_score":20}]`)
	})
	if _, err := sc2.Challenge(context.Background(), "c-1"); err == nil {
		t.Fatal("missing unique_code must error")
	}
}

// P1 假设形状：POST /openapi/v1/challenges/submit，body {unique_code,flag}。
func TestArenaSubmitRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotToken string
	var body map[string]string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotToken = r.Header.Get("BENCHMARK_TOKEN")
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"correct":true,"message":"accepted"}`)
	})

	res, err := sc.Submit(context.Background(), "c-06", "flag{abc}")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/submit" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotToken != "tok-arena" {
		t.Fatalf("token header = %q", gotToken)
	}
	if body["unique_code"] != "c-06" || body["flag"] != "flag{abc}" {
		t.Fatalf("body = %v", body)
	}
	if !res.Correct || res.Message != "accepted" || res.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v", res)
	}
}

// 平台判 rejected 是 200 正文，不是错误。
func TestArenaSubmitRejectedIsNotError(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"correct":false,"message":"wrong flag"}`)
	})
	res, err := sc.Submit(context.Background(), "c-06", "flag{bad}")
	if err != nil {
		t.Fatalf("Submit returned error: %v", err)
	}
	if res.Correct {
		t.Fatal("rejected flag must not report correct")
	}
	if res.Message != "wrong flag" {
		t.Fatalf("message = %q", res.Message)
	}
}

// 非 2xx 保留平台原文，并把可能回显的凭据脱敏。
func TestArenaErrorKeepsBodyAndRedactsToken(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"invalid_token","message":"bad token tok-arena"}`)
	})
	_, err := sc.Challenge(context.Background(), "c-06")
	var ae *ArenaError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *ArenaError", err)
	}
	if ae.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", ae.StatusCode)
	}
	if !strings.Contains(ae.Body, "invalid_token") {
		t.Fatalf("body must keep platform text: %q", ae.Body)
	}
	if strings.Contains(ae.Body, "tok-arena") {
		t.Fatalf("body must not echo token: %q", ae.Body)
	}
}

func TestArenaCloseRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `{}`)
	})
	code, err := sc.Close(context.Background(), "d-02")
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/close" || gotQuery != "unique_code=d-02" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
}

// List 语义与 TSecBench 一致：非 200 与解析失败都不返回 error。
func TestArenaList(t *testing.T) {
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Errorf("List must not filter: query = %q", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `[{"unique_code":"c-1","total_score":10}]`)
	})
	res, err := sc.List(context.Background())
	if err != nil || !res.Parsed || len(res.Challenges) != 1 || res.Challenges[0].UniqueCode != "c-1" {
		t.Fatalf("list = %+v err=%v", res, err)
	}

	bad, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"code":"boom","message":"internal"}`)
	})
	res, err = bad.List(context.Background())
	if err != nil {
		t.Fatalf("non-200 List must not error: %v", err)
	}
	if res.StatusCode != http.StatusInternalServerError || res.Parsed {
		t.Fatalf("list = %+v", res)
	}
}

func TestArenaStartRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	sc, _ := newTestArena(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = io.WriteString(w, `{"container_addr":["10.1.0.9:8080"]}`)
	})
	res, err := sc.Start(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/start" || gotQuery != "unique_code=c-06" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
	if len(res.ContainerAddr) != 1 || res.ContainerAddr[0] != "10.1.0.9:8080" {
		t.Fatalf("container addr = %v", res.ContainerAddr)
	}
}
