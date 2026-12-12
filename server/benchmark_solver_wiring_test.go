package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 本文件是 Task 3 修复轮的调用链集成证据：用本地假 TSecBench（零外网）贯穿
// prepareBenchmarkWorkerRun 的 start→release close 与 getTaskBenchmarkStatus 的 list 汇总。

const benchmarkWiringToken = "tok-wiring"

// fakeTSecBenchPlatform 是本地假平台：记录 start/close/list 调用并按用例配置回包。
type fakeTSecBenchPlatform struct {
	srv *httptest.Server

	mu         sync.Mutex
	starts     []string
	closes     []string
	listCalls  int
	listStatus int
	listBody   string
	startBody  string
	closeHold  time.Duration // >0 时 close 挂起，等客户端放弃请求（观测外层超时）
}

func newFakeTSecBenchPlatform(t *testing.T) *fakeTSecBenchPlatform {
	t.Helper()
	f := &fakeTSecBenchPlatform{
		listStatus: http.StatusOK,
		listBody:   `[]`,
		// start 默认不回 container_addr：prepareBenchmarkWorkerRun 在地址非空时会起
		// 后台 runDeterministicL1Scout，经真实 Docker（inspect/exec）探活，测试无法隔离
		// 该执行边界。地址解析语义由 platform/solver 的单测覆盖，服务端集成用例只验接线。
		startBody: `{}`,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("BENCHMARK_TOKEN"); got != benchmarkWiringToken {
			t.Errorf("%s missing BENCHMARK_TOKEN, got %q", r.URL.Path, got)
		}
		switch r.URL.Path {
		case "/openapi/v1/challenges":
			f.mu.Lock()
			f.listCalls++
			status, body := f.listStatus, f.listBody
			f.mu.Unlock()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case "/openapi/v1/challenges/start":
			f.mu.Lock()
			f.starts = append(f.starts, r.URL.Query().Get("unique_code"))
			body := f.startBody
			f.mu.Unlock()
			_, _ = io.WriteString(w, body)
		case "/openapi/v1/challenges/close":
			f.mu.Lock()
			f.closes = append(f.closes, r.URL.Query().Get("unique_code"))
			hold := f.closeHold
			f.mu.Unlock()
			if hold > 0 {
				select {
				case <-time.After(hold):
				case <-r.Context().Done():
				}
				return
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTSecBenchPlatform) setListBody(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listBody = body
}

func (f *fakeTSecBenchPlatform) setCloseHold(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeHold = d
}

func (f *fakeTSecBenchPlatform) snapshot() (starts, closes []string, lists int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.starts...), append([]string(nil), f.closes...), f.listCalls
}

// seedBenchmarkWiringTask 建一个指向本地假平台的 benchmark 任务，返回任务 id 与活 Task。
func seedBenchmarkWiringTask(t *testing.T, s *Server, baseURL string) (string, *Task) {
	t.Helper()
	seedPlatformKey(t, s)
	box, err := s.platformBox()
	if err != nil {
		t.Fatalf("platformBox: %v", err)
	}
	creds, _ := json.Marshal(map[string]string{"BENCHMARK_TOKEN": benchmarkWiringToken})
	enc, err := box.Encrypt(string(creds))
	if err != nil {
		t.Fatalf("encrypt creds: %v", err)
	}
	acctID, err := s.m.pg.CreatePlatformAccount("benchmark wiring 测试账号", "pat", enc, "", baseURL, 0, 1)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{
			Category: "web",
			Benchmark: &db.BenchmarkEvalConfig{
				Enabled:             true,
				AccountID:           acctID,
				MaxActiveChallenges: 3,
			},
		},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatalf("task %s not registered in manager", taskID)
	}
	return taskID, task
}

// clearBenchmarkLeases 防止用例中途失败把租约留进全局表污染后续用例。
func clearBenchmarkLeases(t *testing.T, taskID int64) {
	t.Cleanup(func() {
		globalBenchmarkLeases.mu.Lock()
		defer globalBenchmarkLeases.mu.Unlock()
		for k := range globalBenchmarkLeases.leases {
			if k.taskID == taskID {
				delete(globalBenchmarkLeases.leases, k)
			}
		}
	})
}

// start→release：首次领题确定性 start 一次；release 归零时 close 一次且幂等。
func TestBenchmarkSolverWiringStartRelease(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fake := newFakeTSecBenchPlatform(t)
	taskIDStr, task := seedBenchmarkWiringTask(t, s, fake.srv.URL)
	taskID := mustParseInt64(taskIDStr)
	clearBenchmarkLeases(t, taskID)

	intent := &db.Node{Kind: "intent", Payload: json.RawMessage(`{"summary":"解决 c-06（easy 100 分）"}`)}
	_, release := s.prepareBenchmarkWorkerRun(context.Background(), task, intent)

	starts, closes, _ := fake.snapshot()
	if len(starts) != 1 || starts[0] != "c-06" {
		t.Fatalf("start calls = %v, want exactly one for c-06", starts)
	}
	if len(closes) != 0 {
		t.Fatalf("close must wait for release, got %v", closes)
	}

	release()
	release() // 幂等：重复 release 不得再打平台

	starts, closes, _ = fake.snapshot()
	if len(starts) != 1 {
		t.Fatalf("starts after double release = %v, want 1", starts)
	}
	if len(closes) != 1 || closes[0] != "c-06" {
		t.Fatalf("close calls = %v, want exactly one for c-06", closes)
	}
}

// release 的 close 使用外层 10s 上下文（内层 15s 请求超时被外层截短）：
// 平台永不回包时 release 应在 ~10s 返回。
func TestBenchmarkSolverWiringReleaseCloseTimeout(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fake := newFakeTSecBenchPlatform(t)
	fake.setCloseHold(30 * time.Second)
	taskIDStr, task := seedBenchmarkWiringTask(t, s, fake.srv.URL)
	clearBenchmarkLeases(t, mustParseInt64(taskIDStr))

	intent := &db.Node{Kind: "intent", Payload: json.RawMessage(`{"summary":"解决 c-06（easy）"}`)}
	_, release := s.prepareBenchmarkWorkerRun(context.Background(), task, intent)

	start := time.Now()
	release()
	elapsed := time.Since(start)
	if elapsed < 9*time.Second || elapsed > 12*time.Second {
		t.Fatalf("release close elapsed = %v, want ~10s outer timeout", elapsed)
	}
}

// list 汇总：解析成功时按平台数据聚合 solved/score/flag 与活跃容器数。
func TestBenchmarkSolverWiringStatusAggregation(t *testing.T) {
	s, do := newCTFTestServer(t)
	fake := newFakeTSecBenchPlatform(t)
	fake.setListBody(`[
		{"unique_code":"c-06","description":"签到题","total_score":100,
		 "flag_count":1,"correct_flag_count":1,"is_completed":true,"container_status":"stopped"},
		{"unique_code":"f1-05","total_score":500,"flag_count":2,"correct_flag_count":0,
		 "is_completed":false,"container_status":"running","container_addr":["10.0.0.9:443"]}
	]`)
	taskIDStr, _ := seedBenchmarkWiringTask(t, s, fake.srv.URL)

	code, out := do("GET", "/api/tasks/"+taskIDStr+"/benchmark/status", nil)
	if code != http.StatusOK {
		t.Fatalf("status code = %d %v", code, out)
	}
	if out["fetch_error"] != "" {
		t.Fatalf("unexpected fetch_error = %v", out["fetch_error"])
	}
	if _, _, lists := fake.snapshot(); lists != 1 {
		t.Fatalf("list calls = %d, want 1", lists)
	}
	want := map[string]float64{
		"total_challenges":      2,
		"solved_count":          1,
		"total_score":           100,
		"total_flags":           3,
		"total_correct_flags":   1,
		"active_containers":     1,
		"max_active_containers": 3,
	}
	for k, v := range want {
		if got, _ := out[k].(float64); got != v {
			t.Fatalf("%s = %v, want %v", k, out[k], v)
		}
	}
	challenges, _ := out["challenges"].([]any)
	if len(challenges) != 2 {
		t.Fatalf("challenges = %v, want 2 entries", out["challenges"])
	}
	first, _ := challenges[0].(map[string]any)
	if first["unique_code"] != "c-06" || first["description"] != "签到题" {
		t.Fatalf("first challenge = %v", first)
	}
}

// 下发形状回归：[] 输出 []，合法 null 与坏 JSON 均输出 null。
// 坏 JSON 按主树冷却+快照收口后的新语义设 fetch_error，且无快照可回退时
// challenges 保持解析失败留下的 nil（JSON null），不伪造空列表。
func TestBenchmarkSolverWiringStatusListBodyShapes(t *testing.T) {
	cases := []struct {
		name            string
		body            string
		wantNull        bool
		wantFetchErrMsg string
	}{
		{"empty array", `[]`, false, ""},
		{"json null", `null`, true, ""},
		{"bad json", `{`, true, "平台题单解析失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			fake := newFakeTSecBenchPlatform(t)
			fake.setListBody(tc.body)
			taskIDStr, _ := seedBenchmarkWiringTask(t, s, fake.srv.URL)

			code, out := do("GET", "/api/tasks/"+taskIDStr+"/benchmark/status", nil)
			if code != http.StatusOK {
				t.Fatalf("status code = %d %v", code, out)
			}
			gotErr, _ := out["fetch_error"].(string)
			if tc.wantFetchErrMsg == "" {
				if gotErr != "" {
					t.Fatalf("parse outcomes must not set fetch_error, got %v", gotErr)
				}
			} else if !strings.Contains(gotErr, tc.wantFetchErrMsg) {
				t.Fatalf("fetch_error = %q, want containing %q", gotErr, tc.wantFetchErrMsg)
			}
			if got, _ := out["total_challenges"].(float64); got != 0 {
				t.Fatalf("total_challenges = %v, want 0", out["total_challenges"])
			}
			raw, present := out["challenges"]
			if !present {
				t.Fatalf("challenges field missing")
			}
			if tc.wantNull {
				if raw != nil {
					t.Fatalf("challenges = %v, want null", raw)
				}
				return
			}
			arr, ok := raw.([]any)
			if !ok || len(arr) != 0 {
				t.Fatalf("challenges = %v, want empty array", raw)
			}
		})
	}
}
