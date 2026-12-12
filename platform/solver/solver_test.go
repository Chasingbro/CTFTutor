package solver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestSolver 起一个 httptest 平台并把客户端指过去（测试零外网）。
func newTestSolver(t *testing.T, h http.HandlerFunc) (*TSecBench, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewTSecBench(srv.URL, "tok-123", nil), srv
}

// deadlineProbe 记录客户端请求上下文上的剩余超时（服务端 handler 拿到的是
// 自己的 request context，看不到客户端 deadline，只能在 Transport 层观测）。
type deadlineProbe struct {
	left time.Duration
}

func (p *deadlineProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	if dl, ok := r.Context().Deadline(); ok {
		p.left = time.Until(dl)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestTSecBenchStartRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	var gotToken, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotToken = r.Header.Get("BENCHMARK_TOKEN")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"container_addr":["10.0.0.5:8000","10.0.0.5:8001"]}`)
	}))
	defer srv.Close()
	probe := &deadlineProbe{}
	sc := NewTSecBench(srv.URL, "tok-123", &http.Client{Transport: probe})

	res, err := sc.Start(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %s, want POST", gotMethod)
	}
	if gotPath != "/openapi/v1/challenges/start" {
		t.Fatalf("path = %s", gotPath)
	}
	if gotQuery != "unique_code=c-06" {
		t.Fatalf("query = %s", gotQuery)
	}
	if gotToken != "tok-123" || gotAuth != "Bearer tok-123" {
		t.Fatalf("headers = BENCHMARK_TOKEN:%q Authorization:%q", gotToken, gotAuth)
	}
	// 请求级超时 15s：Transport 观测到的剩余时间应收紧在 14–16s（锁住常量本身，
	// 而不是只验证「有一个不超过 15s 的 deadline」）。
	if probe.left < 14*time.Second || probe.left > 16*time.Second {
		t.Fatalf("request deadline left = %v, want ~15s", probe.left)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("StatusCode = %d", res.StatusCode)
	}
	if len(res.ContainerAddr) != 2 || res.ContainerAddr[0] != "10.0.0.5:8000" {
		t.Fatalf("ContainerAddr = %v", res.ContainerAddr)
	}
}

// 默认客户端语义：15s 超时 + 显式 Proxy 为 nil（禁用本机代理劫持）。
func TestNewTSecBenchDefaultClient(t *testing.T) {
	sc := NewTSecBench("http://127.0.0.1:1/", "tok", nil)
	if sc.base != "http://127.0.0.1:1" {
		t.Fatalf("base = %q, want trailing slash trimmed", sc.base)
	}
	if sc.hc.Timeout != 15*time.Second {
		t.Fatalf("client timeout = %v, want 15s", sc.hc.Timeout)
	}
	tr, ok := sc.hc.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", sc.hc.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("transport.Proxy must be nil to bypass local proxy")
	}
}

// 父上下文更短的 deadline 必须被继承：15s 请求超时不能把 10s 父 ctx 拉长。
func TestTSecBenchRequestDeadlineInheritsShorterParent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	probe := &deadlineProbe{}
	sc := NewTSecBench(srv.URL, "tok-123", &http.Client{Transport: probe})
	parent, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := sc.Start(parent, "c-06"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if probe.left > 10*time.Second || probe.left < 9*time.Second {
		t.Fatalf("request deadline left = %v, want inherited ~10s", probe.left)
	}
}

// uniqueCode 必须经 QueryEscape：空格/+/&/? 都不能原样进入查询串。
func TestTSecBenchQueryEscape(t *testing.T) {
	var gotStartQuery, gotCloseQuery string
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi/v1/challenges/start":
			gotStartQuery = r.URL.RawQuery
		case "/openapi/v1/challenges/close":
			gotCloseQuery = r.URL.RawQuery
		}
		_, _ = io.WriteString(w, `{}`)
	})
	const code = "c 06+x&y?z"
	const wantQuery = "unique_code=c+06%2Bx%26y%3Fz"
	if _, err := sc.Start(context.Background(), code); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := sc.Close(context.Background(), code); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if gotStartQuery != wantQuery {
		t.Fatalf("start query = %q, want %q", gotStartQuery, wantQuery)
	}
	if gotCloseQuery != wantQuery {
		t.Fatalf("close query = %q, want %q", gotCloseQuery, wantQuery)
	}
}

func TestTSecBenchStartNonOKKeepsBody(t *testing.T) {
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, "max active challenge instances reached (3)")
	})
	res, err := sc.Start(context.Background(), "f1-05")
	if err != nil {
		t.Fatalf("Start should not fold non-2xx into error: %v", err)
	}
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("StatusCode = %d", res.StatusCode)
	}
	if !strings.Contains(string(res.Body), "reached (3)") {
		t.Fatalf("Body lost platform text: %q", res.Body)
	}
	if len(res.ContainerAddr) != 0 {
		t.Fatalf("ContainerAddr should be empty, got %v", res.ContainerAddr)
	}
}

func TestTSecBenchStartBadJSONIsNotError(t *testing.T) {
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "not-json")
	})
	res, err := sc.Start(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res.StatusCode != http.StatusOK || len(res.ContainerAddr) != 0 {
		t.Fatalf("res = %+v", res)
	}
}

func TestTSecBenchClose(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		w.WriteHeader(http.StatusAccepted)
	})
	code, err := sc.Close(context.Background(), "d-02")
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	if gotMethod != http.MethodPost || gotPath != "/openapi/v1/challenges/close" || gotQuery != "unique_code=d-02" {
		t.Fatalf("request = %s %s?%s", gotMethod, gotPath, gotQuery)
	}
}

func TestTSecBenchListParsesDTO(t *testing.T) {
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/openapi/v1/challenges" || r.URL.RawQuery != "" {
			t.Errorf("unexpected list request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `[
			{"unique_code":"c-06","description":"签到题","difficulty":"easy","total_score":100,
			 "flag_count":1,"correct_flag_count":1,"is_completed":true,
			 "container_status":"stopped","container_addr":[]},
			{"unique_code":"f1-05","total_score":500,"flag_count":2,"correct_flag_count":0,
			 "is_completed":false,"container_status":"running","container_addr":["10.0.0.9:443"]}
		]`)
	})
	res, err := sc.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if res.StatusCode != http.StatusOK || len(res.Challenges) != 2 {
		t.Fatalf("res = status %d, %d challenges", res.StatusCode, len(res.Challenges))
	}
	if !res.Parsed {
		t.Fatalf("Parsed = false for a well-formed challenge list")
	}
	if c := res.Challenges[0]; c.UniqueCode != "c-06" || c.Description != "签到题" || c.Difficulty != "easy" ||
		c.TotalScore != 100 || c.FlagCount != 1 || c.CorrectFlagCount != 1 || !c.IsCompleted ||
		c.ContainerStatus != "stopped" || c.ActiveWorker != "" {
		t.Fatalf("first challenge = %+v", c)
	}
	if c := res.Challenges[1]; c.UniqueCode != "f1-05" || c.TotalScore != 500 || c.FlagCount != 2 ||
		c.IsCompleted || c.ContainerStatus != "running" || len(c.ContainerAddr) != 1 ||
		c.ContainerAddr[0] != "10.0.0.9:443" {
		t.Fatalf("second challenge = %+v", c)
	}
}

func TestTSecBenchListNonOKAndBadJSON(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"http error": {http.StatusBadGateway, "upstream down"},
		"bad json":   {http.StatusOK, "{"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			res, err := sc.List(context.Background())
			if err != nil {
				t.Fatalf("List should not return transport error: %v", err)
			}
			if res.StatusCode != tc.status {
				t.Fatalf("StatusCode = %d, want %d", res.StatusCode, tc.status)
			}
			if res.Challenges != nil {
				t.Fatalf("Challenges should be nil, got %v", res.Challenges)
			}
			if res.Parsed {
				t.Fatalf("Parsed = true, want false for %s", name)
			}
		})
	}
}

// 正文是合法 JSON null：解析成功（Parsed=true）但 Challenges 为 nil，
// 调用方据此区分「平台下发 null」与「解析失败」。
func TestTSecBenchListNullBody(t *testing.T) {
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "null")
	})
	res, err := sc.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if res.StatusCode != http.StatusOK || !res.Parsed {
		t.Fatalf("res = status %d parsed %v, want 200/true", res.StatusCode, res.Parsed)
	}
	if res.Challenges != nil {
		t.Fatalf("Challenges = %v, want nil for JSON null", res.Challenges)
	}
}

func TestTSecBenchResponseReadLimit(t *testing.T) {
	// 独立数值锁定 512KiB 契约：不引用生产常量，常量改了这里就要失败。
	const wantLimit = 512 * 1024
	sc, _ := newTestSolver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("A", wantLimit+1024)))
	})
	res, err := sc.Start(context.Background(), "c-06")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(res.Body) != wantLimit {
		t.Fatalf("body length = %d, want %d", len(res.Body), wantLimit)
	}
}

func TestTSecBenchEmptyTokenSendsNoAuthHeader(t *testing.T) {
	var sawToken, sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawToken = r.Header.Get("BENCHMARK_TOKEN") != ""
		sawAuth = r.Header.Get("Authorization") != ""
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	sc := NewTSecBench(srv.URL+"/", "", nil)
	if _, err := sc.Start(context.Background(), "c-06"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if sawToken || sawAuth {
		t.Fatalf("empty token must not send auth headers")
	}
}

func TestTSecBenchTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := srv.URL
	srv.Close() // 端口已关，连接应失败
	sc := NewTSecBench(addr, "tok", nil)
	if _, err := sc.List(context.Background()); err == nil {
		t.Fatalf("expected transport error from closed server")
	}
	if _, err := sc.Close(context.Background(), "c-06"); err == nil {
		t.Fatalf("expected transport error from closed server")
	}
}
