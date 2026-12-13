package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/worker"
)

// Arena solver 模式的端到端 fixture：worker 二进制子进程 + fake solver 面 +
// fake model-proxy / fake 外部 LLM。不触网、不起容器、不碰真实 Arena 平台。

var (
	buildOnce sync.Once
	workerBin string
	buildErr  error
	binDir    string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ctftutor-worker-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "temp dir:", err)
		os.Exit(1)
	}
	binDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// workerBinary 按需编译一次 worker 二进制；子进程运行的是真实 cmd 入口。
func workerBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		name := "ctftutor-worker"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		workerBin = filepath.Join(binDir, name)
		cmd := exec.Command("go", "build", "-o", workerBin, ".")
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("%v", buildErr)
	}
	return workerBin
}

// childEnv 去掉会被测进程继承的 ARENA_*/BENCHMARK_TOKEN/CTF_WORKER_*/OPENAI_* 变量，再叠加用例变量，
// 保证「缺变量」用例真的缺、模型出口只能用显式配置。
func childEnv(overrides map[string]string) []string {
	blocked := []string{"ARENA_", "BENCHMARK_TOKEN=", "CTF_WORKER_", "OPENAI_"}
	var env []string
	for _, kv := range os.Environ() {
		skip := false
		for _, p := range blocked {
			if strings.HasPrefix(kv, p) {
				skip = true
				break
			}
		}
		if !skip {
			env = append(env, kv)
		}
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}

func runWorker(t *testing.T, env map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, workerBinary(t))
	cmd.Env = childEnv(env)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("worker timed out; output:\n%s", buf.String())
	}
	if err == nil {
		return 0, buf.String()
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("run worker: %v; output:\n%s", err, buf.String())
	}
	return ee.ExitCode(), buf.String()
}

// solverFixture 是 fake solver 面：题单 / 启动 / 提交 / 关闭 / finish 五个端点。
type solverFixture struct {
	code    string
	token   string
	correct string // 只有这个 flag 判 correct

	mu        sync.Mutex
	total     int
	headers   []string
	submits   []string
	order     []string
	submitted bool
	closes    int
	finish    int
	srv       *httptest.Server
}

func newSolverFixture(t *testing.T) *solverFixture {
	t.Helper()
	fx := &solverFixture{code: "arena-fixture-1", token: "arena-fixture-token", correct: "flag{arena_fixture_ok}"}
	fx.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.mu.Lock()
		fx.total++
		fx.mu.Unlock()
		switch r.URL.Path {
		case "/openapi/v1/challenges":
			fx.mu.Lock()
			fx.headers = append(fx.headers, r.Header.Get("BENCHMARK_TOKEN"))
			fx.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			completed := false
			fx.mu.Lock()
			completed = fx.submitted
			fx.mu.Unlock()
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"unique_code": fx.code, "description": "Find the flag served by the local web app.",
				"difficulty": "easy", "total_score": 100, "flag_count": 1,
				"is_completed": completed,
			}})
		case "/openapi/v1/challenges/start":
			fx.mu.Lock()
			fx.order = append(fx.order, "start")
			fx.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		case "/openapi/v1/challenges/finish":
			fx.mu.Lock()
			fx.order = append(fx.order, "finish")
			fx.finish++
			fx.mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		case "/openapi/v1/challenges/submit":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			fx.mu.Lock()
			fx.order = append(fx.order, "submit")
			fx.submits = append(fx.submits, body["flag"])
			ok := body["flag"] == fx.correct
			if ok {
				// C3 扫尾会重拉题单：成功提交后置完成位。
				fx.submitted = true
			}
			fx.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			correct := 0
			if ok {
				correct = 1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"correct": ok, "message": "judged",
				"correct_flag_count": correct, "total_flag_count": 1,
			})
		case "/openapi/v1/challenges/close":
			fx.mu.Lock()
			fx.order = append(fx.order, "close")
			fx.closes++
			fx.mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fx.srv.Close)
	return fx
}

func (f *solverFixture) snapshot() (total, closes int, headers, submits, order []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.total, f.closes, append([]string(nil), f.headers...),
		append([]string(nil), f.submits...), append([]string(nil), f.order...)
}

// modelProxy 是 OpenAI 兼容的 fake 模型出口（SSE 流式 chat completions）。
type modelProxy struct {
	wantModel string
	wantAuth  string // 非空时校验 Authorization 头
	text      string

	requests int32
	mu       sync.Mutex
	auths    []string
	models   []string
	srv      *httptest.Server
}

func newModelProxy(t *testing.T, wantModel, wantAuth, text string) *modelProxy {
	t.Helper()
	mp := &modelProxy{wantModel: wantModel, wantAuth: wantAuth, text: text}
	mp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		atomic.AddInt32(&mp.requests, 1)
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mp.mu.Lock()
		mp.auths = append(mp.auths, r.Header.Get("Authorization"))
		mp.models = append(mp.models, body.Model)
		mp.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeFrame := func(v any) {
			raw, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeFrame(map[string]any{"choices": []map[string]any{{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": mp.text}, "finish_reason": nil,
		}}})
		writeFrame(map[string]any{
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 21, "completion_tokens": 9},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(mp.srv.Close)
	return mp
}

func (m *modelProxy) seen() (int, []string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int(atomic.LoadInt32(&m.requests)), append([]string(nil), m.auths...), append([]string(nil), m.models...)
}

func hostedEnv(fx *solverFixture, mp *modelProxy) map[string]string {
	return map[string]string{
		"ARENA_SOLVER_BASE_URL":   fx.srv.URL,
		"BENCHMARK_TOKEN":         fx.token,
		"ARENA_MODEL_PROXY_URL":   mp.srv.URL + "/v1",
		"ARENA_MODEL_PROXY_MODEL": mp.wantModel,
	}
}

// 出口①：hosted 全链路 —— 带 token 拉题单 → start → 经 fake model-proxy 跑 LLM →
// 交 flag → 关环境 → finish → exit 0，且输出不含 token/flag。
func TestSolverModeHostedChain(t *testing.T) {
	fx := newSolverFixture(t)
	mp := newModelProxy(t, "arena-proxy-model", "", "Solved. The flag is "+fx.correct)

	code, out := runWorker(t, hostedEnv(fx, mp))
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; output:\n%s", code, out)
	}

	total, closes, headers, submits, order := fx.snapshot()
	if total < 3 {
		t.Fatalf("solver face requests = %d, want >=5 (challenges/start/submit/close/finish)", total)
	}
	if len(headers) == 0 || headers[0] != fx.token {
		t.Fatalf("challenge BENCHMARK_TOKEN = %v", headers)
	}
	if len(submits) != 1 || submits[0] != fx.correct {
		t.Fatalf("submits = %v", submits)
	}
	if closes != 1 {
		t.Fatalf("closes = %d, want 1", closes)
	}
	// C3 扫尾会重拉题单，但 fixture 的 order 只记 start/submit/close/finish。
	if got := strings.Join(order, ","); got != "start,submit,close,finish" {
		t.Fatalf("solver call order = %s", got)
	}

	reqs, auths, models := mp.seen()
	if reqs == 0 {
		t.Fatal("model proxy received no request")
	}
	if models[0] != "arena-proxy-model" {
		t.Fatalf("model = %q", models[0])
	}
	if len(auths) == 0 || auths[0] == "" {
		t.Fatalf("model proxy must receive an authorization header, got %v", auths)
	}
	if strings.Contains(out, fx.token) {
		t.Fatalf("token leaked into worker output:\n%s", out)
	}
	if strings.Contains(out, fx.correct) {
		t.Fatalf("flag leaked into worker output:\n%s", out)
	}
}

// 出口②：BYOK —— 自带 key 直连 fake 外部 LLM，同链路通过。基址故意带上
// /openapi/v1 后缀，验证不会拼出双份路径。
func TestSolverModeBYOKChain(t *testing.T) {
	fx := newSolverFixture(t)
	const key = "sk-arena-byok-fixture"
	llmSrv := newModelProxy(t, "arena-byok-model", "Bearer "+key, "The flag: "+fx.correct)

	code, out := runWorker(t, map[string]string{
		"ARENA_SOLVER_BASE_URL": fx.srv.URL + "/openapi/v1",
		"BENCHMARK_TOKEN":       fx.token,
		"ARENA_LLM_API_KEY":     key,
		"ARENA_LLM_BASE_URL":    llmSrv.srv.URL + "/v1",
		"ARENA_LLM_MODEL":       llmSrv.wantModel,
	})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; output:\n%s", code, out)
	}

	_, closes, _, submits, order := fx.snapshot()
	if len(submits) != 1 || submits[0] != fx.correct {
		t.Fatalf("submits = %v", submits)
	}
	if closes != 1 {
		t.Fatalf("closes = %d", closes)
	}
	// C3 扫尾会重拉题单，但 fixture 的 order 只记 start/submit/close/finish。
	if got := strings.Join(order, ","); got != "start,submit,close,finish" {
		t.Fatalf("solver call order = %s", got)
	}
	reqs, auths, models := llmSrv.seen()
	if reqs == 0 {
		t.Fatal("external LLM received no request")
	}
	if auths[0] != "Bearer "+key {
		t.Fatalf("LLM authorization = %q", auths[0])
	}
	if models[0] != "arena-byok-model" {
		t.Fatalf("model = %q", models[0])
	}
	if strings.Contains(out, key) {
		t.Fatalf("BYOK key leaked into worker output:\n%s", out)
	}
}

// 缺任一必需 env：exit 2、stderr 含变量名、对 fake solver 面与模型出口零请求。
func TestSolverModeMissingEnvExits2WithoutRequests(t *testing.T) {
	proxyDrops := []string{"ARENA_SOLVER_BASE_URL", "BENCHMARK_TOKEN", "ARENA_MODEL_PROXY_URL", "ARENA_MODEL_PROXY_MODEL"}

	for _, drop := range proxyDrops {
		t.Run("proxy/"+drop, func(t *testing.T) {
			fx := newSolverFixture(t)
			mp := newModelProxy(t, "arena-proxy-model", "", "flag{x}")
			env := hostedEnv(fx, mp)
			delete(env, drop)
			assertConfigMissing(t, env, drop, fx, mp)
		})
	}
	for _, drop := range []string{"CTFTUTOR_LLM_API_KEY", "CTFTUTOR_LLM_BASE_URL", "CTFTUTOR_LLM_MODEL"} {
		t.Run("byok/"+drop, func(t *testing.T) {
			fx := newSolverFixture(t)
			llmSrv := newModelProxy(t, "arena-byok-model", "", "flag{x}")
			env := map[string]string{
				"ARENA_SOLVER_BASE_URL": fx.srv.URL,
				"BENCHMARK_TOKEN":       fx.token,
				"CTFTUTOR_LLM_API_KEY":  "sk-placeholder",
				"CTFTUTOR_LLM_BASE_URL": llmSrv.srv.URL + "/v1",
				"CTFTUTOR_LLM_MODEL":    llmSrv.wantModel,
			}
			delete(env, drop)
			assertConfigMissing(t, env, drop, fx, llmSrv)
		})
	}
}

// assertConfigMissing 断言 exit 2 + stderr 含缺失变量名 + 两个 fixture 都零请求。
func assertConfigMissing(t *testing.T, env map[string]string, wantVar string, fx *solverFixture, mp *modelProxy) {
	t.Helper()
	code, out := runWorker(t, env)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output:\n%s", code, out)
	}
	if !strings.Contains(out, wantVar) {
		t.Fatalf("output must name missing %s:\n%s", wantVar, out)
	}
	total, _, _, _, _ := fx.snapshot()
	if total != 0 {
		t.Fatalf("solver face requests = %d, want 0", total)
	}
	if reqs, _, _ := mp.seen(); reqs != 0 {
		t.Fatalf("model endpoint requests = %d, want 0", reqs)
	}
	if strings.Contains(out, fx.token) {
		t.Fatalf("token leaked into output:\n%s", out)
	}
}

// 平台在错误正文里回显凭据时，worker 输出仍不得带出 token（exit 1，不是 0/2）。
func TestSolverModeTokenRedactedInErrorOutput(t *testing.T) {
	const token = "arena-echoed-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"code":"invalid_token","message":"bad token %s"}`, token)
	}))
	t.Cleanup(srv.Close)
	mp := newModelProxy(t, "arena-proxy-model", "", "flag{x}")

	code, out := runWorker(t, map[string]string{
		"ARENA_SOLVER_BASE_URL":       srv.URL,
		"BENCHMARK_TOKEN":             token,
		"ARENA_MODEL_PROXY_URL":       mp.srv.URL + "/v1",
		"ARENA_MODEL_PROXY_MODEL":     mp.wantModel,
		"CTF_WORKER_BOOT_RETRIES":     "1",
		"CTF_WORKER_BOOT_INTERVAL_MS": "1",
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; output:\n%s", code, out)
	}
	if strings.Contains(out, token) {
		t.Fatalf("token echoed from platform error body:\n%s", out)
	}
	if !strings.Contains(out, "invalid_token") {
		t.Fatalf("redacted platform text should remain for diagnosis:\n%s", out)
	}
}

// 没有 ARENA_* 时既有分支不变：仍走 http 分支并因缺少能力令牌 exit 2。
func TestNoArenaEnvKeepsLegacyBranch(t *testing.T) {
	code, out := runWorker(t, nil)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output:\n%s", code, out)
	}
	if !strings.Contains(out, "missing base url or capability tokens") {
		t.Fatalf("legacy http branch must keep its own error:\n%s", out)
	}
	if strings.Contains(out, "arena solver") {
		t.Fatalf("empty env must not enter solver mode:\n%s", out)
	}
}

// stdio 分支优先：同时设置 ARENA_* 与 CTF_WORKER_TRANSPORT=stdio 时仍走 stdio。
func TestStdioBranchPriorityOverSolver(t *testing.T) {
	fx := newSolverFixture(t)
	mp := newModelProxy(t, "arena-proxy-model", "", "flag{x}")
	env := hostedEnv(fx, mp)
	env["CTF_WORKER_TRANSPORT"] = "stdio"

	code, out := runWorker(t, env)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output:\n%s", code, out)
	}
	if !strings.Contains(out, "invalid session id") {
		t.Fatalf("stdio branch must win:\n%s", out)
	}
	total, _, _, _, _ := fx.snapshot()
	if total != 0 {
		t.Fatalf("solver face requests = %d, want 0", total)
	}
}

// /proc 泄露修复的子进程侧：敏感变量只经 handoff 文件传入（env 里没有 token），
// worker 仍要带对 token 跑完整链路，且读完即删。
func TestSolverModeHandoffFile(t *testing.T) {
	fx := newSolverFixture(t)
	mp := newModelProxy(t, "arena-proxy-model", "", "Solved. The flag is "+fx.correct)

	path, err := worker.WriteSolverSecrets(map[string]string{
		worker.EnvBenchmarkToken: fx.token,
	})
	if err != nil || path == "" {
		t.Fatalf("write handoff: %v %q", err, path)
	}

	env := map[string]string{
		"ARENA_SOLVER_BASE_URL":   fx.srv.URL,
		"ARENA_MODEL_PROXY_URL":   mp.srv.URL + "/v1",
		"ARENA_MODEL_PROXY_MODEL": mp.wantModel,
		worker.EnvHandoffFile:     path,
	}
	code, out := runWorker(t, env)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; output:\n%s", code, out)
	}
	_, _, headers, submits, order := fx.snapshot()
	if len(headers) == 0 || headers[0] != fx.token {
		t.Fatalf("handoff token 未生效: %v", headers)
	}
	if len(submits) != 1 || submits[0] != fx.correct {
		t.Fatalf("submits = %v", submits)
	}
	if got := strings.Join(order, ","); got != "start,submit,close,finish" {
		t.Fatalf("solver call order = %s", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("handoff 文件应在读取后删除: %v", err)
	}
	if strings.Contains(out, fx.token) {
		t.Fatalf("token leaked into worker output:\n%s", out)
	}
}

// handoff 文件读不到时按配置错误退出（exit 2），不发任何请求。
func TestSolverModeHandoffUnreadableExits2(t *testing.T) {
	fx := newSolverFixture(t)
	mp := newModelProxy(t, "arena-proxy-model", "", "unused")
	env := map[string]string{
		"ARENA_SOLVER_BASE_URL":   fx.srv.URL,
		"ARENA_MODEL_PROXY_URL":   mp.srv.URL + "/v1",
		"ARENA_MODEL_PROXY_MODEL": mp.wantModel,
		worker.EnvHandoffFile:     filepath.Join(t.TempDir(), "missing-handoff.json"),
	}
	code, out := runWorker(t, env)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output:\n%s", code, out)
	}
	if total, _, _, _, _ := fx.snapshot(); total != 0 {
		t.Fatalf("配置错误时不得发请求: total=%d", total)
	}
}
