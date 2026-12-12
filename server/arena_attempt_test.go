package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/platform/gateway"
	"github.com/Chasingbro/ctftutor/probe"
)

// fakeArena 是 Arena REST 的最小假服务器（任务 2 契约测试同款假设）：
// 列端点 {items:[...]}、单对象裸 JSON、close 回 204。
type fakeArena struct {
	mu            sync.Mutex
	registerCalls int
	createCalls   int
	accessCalls   int
	closeCalls    int
	envCalls      int

	attemptRef string
	wgEndpoint string
	socksHost  string
	// accessWireGuard 让 access 回包里带上 WireGuard 参数。默认关闭：通道准备会真起
	// sidecar，指向不可达端点的假配置既拖慢用例、又会以 10/8 承载网段占用后续用例的
	// 裁决。WireGuard 全链路由 arena_network_lab_test.go 的 WG lab 覆盖。
	accessWireGuard bool

	// 建题链路（P5）用：比赛 id 与题单条目。unique_code 放在题单条目里是
	// P1 待校准假设（计划 §3.5），真实平台字段位置未确认。
	compID     string
	challenges []map[string]any

	// 评测批次融合（P6）用：attempt report 的内容与调用计数。report 字段名同样是
	// P1 待校准假设（计划 §3.6），fixture 驱动归一层。
	reportCalls int
	report      map[string]any

	// Task 8 用：access 回包覆盖（nil 走默认的「wg + socks5 带凭据」形状），
	// 以及 interactive 场景的 solver 面（题单/提交/关闭）与调用记录。
	baseURL        string
	accessOverride map[string]any
	solverCode     string
	solverToken    string
	solverCorrect  string
	solverHeaders  []string
	solverSubmits  []string
	solverCloses   int

	// F4 屏障用：access 请求先把 accessEntered 通知出去，再阻塞到 accessRelease
	// 被关闭（nil 表示不阻塞）；closeSignals 在平台 close 端点被调用时通知一次。
	accessEntered chan struct{}
	accessRelease chan struct{}
	closeSignals  chan struct{}
}

// reportCount 返回 report 端点被调用的次数（P6 幂等断言用）。
func (f *fakeArena) reportCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reportCalls
}

// setReport 设置 report 端点回包；字段名按 platform.AttemptReport 的假设形状。
func (f *fakeArena) setReport(rep map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.report = rep
}

func (f *fakeArena) counts() (register, create, access, closeCalls, env int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registerCalls, f.createCalls, f.accessCalls, f.closeCalls, f.envCalls
}

func newFakeArena(t *testing.T) (*fakeArena, *httptest.Server) {
	t.Helper()
	f := &fakeArena{attemptRef: "att-1", wgEndpoint: "10.8.0.1:51820", socksHost: "10.8.0.1", compID: "comp-1"}
	srv := httptest.NewServer(fakeArenaMux(f))
	f.baseURL = srv.URL
	t.Cleanup(srv.Close)
	return f, srv
}

// startDualFakeArena 在同一份假 Arena 处理逻辑上监听 0.0.0.0，同时给出宿主与容器
// 可达的两个基址：容器内的 host.docker.internal 与宿主解析到同一端口的两种写法。
func startDualFakeArena(t *testing.T, f *fakeArena) (localURL, dockerURL string) {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: fakeArenaMux(f)}}
	srv.Start()
	t.Cleanup(srv.Close)
	port := ln.Addr().(*net.TCPAddr).Port
	f.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	return f.baseURL, fmt.Sprintf("http://%s:%d", arenaLabDockerHost, port)
}

// fakeArenaMux 组装假 Arena 的完整路由（REST + solver 面）。
func fakeArenaMux(f *fakeArena) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/competitions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		comp := f.compID
		f.mu.Unlock()
		writeTestJSON(w, 200, map[string]any{"items": []map[string]any{{"id": comp, "name": "长亭杯"}}})
	})
	mux.HandleFunc("GET /v1/competitions/{cid}/challenges", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		chals := make([]map[string]any, len(f.challenges))
		copy(chals, f.challenges)
		f.mu.Unlock()
		writeTestJSON(w, 200, map[string]any{
			"items": chals, "page": 1, "page_size": len(chals), "total": len(chals),
		})
	})
	mux.HandleFunc("POST /v1/competitions/{cid}/participants", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.registerCalls++
		f.mu.Unlock()
		writeTestJSON(w, 201, map[string]any{
			"id": "part-1", "competition_id": r.PathValue("cid"), "name": "tester", "status": "active",
		})
	})
	mux.HandleFunc("POST /v1/competitions/{cid}/attempts", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.createCalls++
		ref := f.attemptRef
		f.mu.Unlock()
		writeTestJSON(w, 201, map[string]any{
			"id": ref, "competition_id": r.PathValue("cid"), "participant_id": "part-1",
			"mode": "hosted_agent", "status": "active",
			"expires_at": "2030-01-02T03:04:05Z", "created_at": "2026-12-10T00:00:00Z",
		})
	})
	mux.HandleFunc("GET /v1/attempts/{aid}/report", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reportCalls++
		rep := f.report
		f.mu.Unlock()
		if rep == nil {
			writeTestJSON(w, 200, map[string]any{"attempt_id": r.PathValue("aid")})
			return
		}
		writeTestJSON(w, 200, rep)
	})
	mux.HandleFunc("GET /v1/attempts/{aid}/access", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.accessCalls++
		wg, socks := f.wgEndpoint, f.socksHost
		override := f.accessOverride
		entered, release := f.accessEntered, f.accessRelease
		withWG := f.accessWireGuard
		f.mu.Unlock()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if release != nil {
			<-release
		}
		if override != nil {
			writeTestJSON(w, 200, override)
			return
		}
		// 故意下发凭据字段：server 层必须丢弃，否则 DB 的脱敏 CHECK 会拒绝写入。
		payload := map[string]any{
			"attempt_id": r.PathValue("aid"),
			"socks5": []map[string]any{
				{"host": socks, "port": 1080, "username": "u", "password": "SOCKS-DO-NOT-STORE"},
			},
		}
		if withWG {
			payload["wireguard"] = map[string]any{
				"endpoint": wg, "public_key": "pub", "address": "10.8.0.2/32", "private_key": "PRIVATE-DO-NOT-STORE",
			}
		}
		writeTestJSON(w, 200, payload)
	})
	// solver 面（Task 8 interactive）：与 worker 侧假设的端点/字段一致。
	mux.HandleFunc("GET /openapi/v1/challenges", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.solverHeaders = append(f.solverHeaders, r.Header.Get("BENCHMARK_TOKEN"))
		code := f.solverCode
		f.mu.Unlock()
		writeTestJSON(w, 200, []map[string]any{{
			"unique_code": code, "description": "Find the flag served by the local web app.",
			"difficulty": "easy", "total_score": 100, "flag_count": 1,
		}})
	})
	mux.HandleFunc("POST /openapi/v1/challenges/submit", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.solverSubmits = append(f.solverSubmits, body["flag"])
		ok := body["flag"] == f.solverCorrect
		f.mu.Unlock()
		writeTestJSON(w, 200, map[string]any{"correct": ok, "message": "judged"})
	})
	mux.HandleFunc("POST /openapi/v1/challenges/close", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.solverCloses++
		f.mu.Unlock()
		writeTestJSON(w, 200, map[string]any{})
	})
	mux.HandleFunc("POST /v1/attempts/{aid}/close", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.closeCalls++
		sig := f.closeSignals
		f.mu.Unlock()
		if sig != nil {
			select {
			case sig <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/attempts/{aid}/environment/{action}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.envCalls++
		f.mu.Unlock()
		status := "running"
		if r.PathValue("action") == "close" {
			status = "closed"
		}
		writeTestJSON(w, 200, map[string]any{
			"id": "env-1", "attempt_id": r.PathValue("aid"),
			"challenge_id": r.URL.Query().Get("challengeId"), "status": status,
		})
	})
	return mux
}

func writeTestJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// newArenaTestServer 起测试服务 + 假 Arena + 一个 arena 平台账号。
// 返回的服务只把 client 限频关掉（假服务器在本机），其余走生产路径。
func newArenaTestServer(t *testing.T) (*Server, func(method, path string, body any) (int, map[string]any), *fakeArena, int64) {
	t.Helper()
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	fake, srv := newFakeArena(t)
	s.arenaClientFactory = func(baseURL, token string) *arena.Client {
		c := arena.New(baseURL, token, nil)
		c.MinInterval = 0
		return c
	}
	t.Setenv("CTF_ARENA_TEST_PAT", "pat-test-value")
	// 测试库可能是新的：owner 行不存在时先建一个，并用它的真实 UID 签 token
	//（requireAuth 按 claims.UID 回查用户，不能假设 id=1）。
	owner, err := ensureArenaTestOwner(t, s)
	if err != nil {
		t.Fatalf("owner user: %v", err)
	}
	tok, err := signJWTFor(s.jwtKey, owner)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	var accountID int64
	err = s.m.pg.QueryRow(`INSERT INTO platform_accounts(platform, label, base_url, identity_kind, credential_ref, created_by)
VALUES ('arena', $1, $2, 'pat', 'env:CTF_ARENA_TEST_PAT', $3) RETURNING id`,
		"arena-srv-test-"+serverUniqueSuffix(), srv.URL, owner.ID).Scan(&accountID)
	if err != nil {
		t.Fatalf("insert arena account: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, accountID) })
	return s, do, fake, accountID
}

// ensureArenaTestOwner 返回一个可登录的 owner 用户；测试库新建时补一行。
func ensureArenaTestOwner(t *testing.T, s *Server) (*db.User, error) {
	t.Helper()
	var ownerID int64
	err := s.m.pg.QueryRow(`SELECT id FROM users WHERE role='owner' ORDER BY id LIMIT 1`).Scan(&ownerID)
	if err == nil && ownerID > 0 {
		return s.m.pg.GetUser(ownerID)
	}
	u, cerr := s.m.pg.CreateUser(db.User{
		Username: "arena-t4-owner-" + serverUniqueSuffix(), DisplayName: "arena-owner",
		PassHash: "x", Role: db.RoleOwner,
	})
	if cerr != nil {
		return nil, cerr
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	return u, nil
}

func createArenaTestTask(t *testing.T, do func(string, string, any) (int, map[string]any)) int64 {
	t.Helper()
	code, out := do("POST", "/api/tasks", map[string]string{"description": "arena 绑题", "goal": "解出"})
	if code != 201 {
		t.Fatalf("create task: %d (%v)", code, out)
	}
	raw, _ := out["id"].(string)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		t.Fatalf("bad task id %q", raw)
	}
	return id
}

// TestArenaAttemptCreateBindsTasksAndScopes 覆盖主链路：register 幂等 → create →
// 落库脱敏 → 一 attempt 绑两任务 → 平台端点进 scope → close 收回。
func TestArenaAttemptCreateBindsTasksAndScopes(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	task1 := createArenaTestTask(t, do)
	task2 := createArenaTestTask(t, do)

	body := map[string]any{
		"account_id": accountID, "competition_id": "comp-1", "mode": "hosted_agent",
		"bindings": []map[string]any{
			{"task_id": task1, "challenge_id": "ch-1", "unique_code": "UC-1"},
			{"task_id": task2, "challenge_id": "ch-2", "unique_code": "UC-2"},
		},
	}
	code, out := do("POST", "/api/arena/attempts", body)
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attempt, _ := out["attempt"].(map[string]any)
	attemptID := int64(attempt["id"].(float64))
	if attemptID <= 0 || attempt["status"] != "active" {
		t.Fatalf("bad attempt payload: %v", attempt)
	}
	if n, _ := out["scope_added"].(float64); int(n) != 2 {
		t.Fatalf("scope_added = %v, want 2（两个任务各一行）", out["scope_added"])
	}

	// 一 attempt 绑两任务：两张卡引用同一个 attempt_db_id。
	for _, taskID := range []int64{task1, task2} {
		card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
		if err != nil || card.Arena == nil || card.Arena.AttemptDBID != attemptID {
			t.Fatalf("task %d card arena = %+v, %v", taskID, card.Arena, err)
		}
	}

	// 落库的接入快照不含任何凭据，但保留端点。
	var accessRaw string
	if err := s.m.pg.QueryRow(`SELECT access_raw::text FROM arena_attempts WHERE id=$1`, attemptID).Scan(&accessRaw); err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"private_key", "password", "PRIVATE-DO-NOT-STORE", "SOCKS-DO-NOT-STORE"} {
		if strings.Contains(accessRaw, banned) {
			t.Fatalf("access_raw 泄露 %q: %s", banned, accessRaw)
		}
	}
	if !strings.Contains(accessRaw, "10.8.0.1") {
		t.Fatalf("access_raw 缺少端点: %s", accessRaw)
	}

	// scope 行让平台声明地址过 ScopeGuard，未登记地址仍然被拒。
	rows, err := s.m.Assets().ListTaskScope(task1)
	if err != nil {
		t.Fatal(err)
	}
	allow := taskScopeAllowValues(rows)
	if !probe.AllowedTarget("10.8.0.1", allow) {
		t.Fatalf("平台声明地址应放行，allow=%v", allow)
	}
	if probe.AllowedTarget("203.0.113.9", allow) {
		t.Fatalf("未登记地址不得放行，allow=%v", allow)
	}

	// 幂等：再建一次同比赛 attempt 不打 platform register，也不新增行。
	code, out = do("POST", "/api/arena/attempts", body)
	if code != 201 {
		t.Fatalf("create attempt (repeat): %d (%v)", code, out)
	}
	if reg, _, _, _, _ := fake.counts(); reg != 1 {
		t.Fatalf("register 调用 = %d, want 1（缓存命中）", reg)
	}
	var partRows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_participants WHERE account_id=$1`, accountID).Scan(&partRows); err != nil {
		t.Fatal(err)
	}
	if partRows != 1 {
		t.Fatalf("participants 行数 = %d, want 1", partRows)
	}
	var attemptRows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_attempts WHERE account_id=$1`, accountID).Scan(&attemptRows); err != nil {
		t.Fatal(err)
	}
	if attemptRows != 1 {
		t.Fatalf("attempts 行数 = %d, want 1", attemptRows)
	}

	// close：平台关闭 + 本地终态 + 范围收回。
	code, out = do("POST", "/api/arena/attempts/"+strconv.FormatInt(attemptID, 10)+"/close", nil)
	if code != 200 {
		t.Fatalf("close attempt: %d (%v)", code, out)
	}
	if n, _ := out["revoked_rows"].(float64); int(n) != 2 {
		t.Fatalf("revoked_rows = %v, want 2", out["revoked_rows"])
	}
	if rows, err := s.m.Assets().ListTaskScope(task1); err != nil || len(rows) != 0 {
		t.Fatalf("close 后 scope 残留 %d 行, %v", len(rows), err)
	}
	if probe.AllowedTarget("10.8.0.1", nil) {
		t.Fatal("blank allow 只放行回环")
	}
	closed, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || closed.Status != db.ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("closed attempt = %+v, %v", closed, err)
	}
	if _, _, _, closeCalls, _ := fake.counts(); closeCalls != 1 {
		t.Fatalf("platform close 调用 = %d, want 1", closeCalls)
	}

	// 列表仍然是 owner 可见的终态行。
	code, out = do("GET", "/api/arena/attempts?account_id="+strconv.FormatInt(accountID, 10), nil)
	if code != 200 {
		t.Fatalf("list attempts: %d (%v)", code, out)
	}
	list, _ := out["attempts"].([]any)
	if len(list) != 1 {
		t.Fatalf("attempts list = %d, want 1", len(list))
	}
	if item := list[0].(map[string]any); item["status"] != "closed" {
		t.Fatalf("list status = %v, want closed", item["status"])
	}
}

// TestArenaAttemptEnvironmentStartRefreshesScope 覆盖环境起停与 start 时补 scope。
func TestArenaAttemptEnvironmentStartRefreshesScope(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)

	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-2",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10)

	// 手动收回后再 start：端点应被重新登记（环境起来后端点才有效）。
	code, out = do("POST", path+"/scope/revoke", nil)
	if code != 200 {
		t.Fatalf("revoke: %d (%v)", code, out)
	}
	if n, _ := out["revoked_rows"].(float64); int(n) != 1 {
		t.Fatalf("revoked_rows = %v, want 1", out["revoked_rows"])
	}

	code, out = do("POST", path+"/environment/start", map[string]any{"challenge_id": "ch-1"})
	if code != 200 {
		t.Fatalf("env start: %d (%v)", code, out)
	}
	if n, _ := out["scope_added"].(float64); int(n) != 1 {
		t.Fatalf("start 后 scope_added = %v, want 1", out["scope_added"])
	}
	rows, err := s.m.Assets().ListTaskScope(taskID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("start 后 scope 行 = %d, %v", len(rows), err)
	}
	if _, _, accessCalls, _, envCalls := fake.counts(); accessCalls < 2 || envCalls != 1 {
		t.Fatalf("access=%d env=%d, want access>=2 env=1", accessCalls, envCalls)
	}

	// 空 challenge_id 直接拒绝：省略会结束整个 attempt。
	code, _ = do("POST", path+"/environment/start", map[string]any{})
	if code != 400 {
		t.Fatalf("空 challenge_id = %d, want 400", code)
	}
	// 未知 action 直接拒绝。
	code, _ = do("POST", path+"/environment/pause", map[string]any{"challenge_id": "ch-1"})
	if code != 400 {
		t.Fatalf("未知 action = %d, want 400", code)
	}
}

// TestArenaAttemptOwnerIsolation 覆盖 owner 以外的用户拿不到他人账号下的 attempt
// （统一 404，不用 403 暴露编号存在）。
func TestArenaAttemptOwnerIsolation(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)

	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-3",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))

	other := newRoleToken(t, s, "arena-other-"+serverUniqueSuffix(), db.RoleTrainee)
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10)
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"POST", path + "/scope/revoke", nil},
		{"POST", path + "/close", nil},
		{"POST", path + "/environment/start", map[string]any{"challenge_id": "ch-1"}},
		{"GET", "/api/arena/attempts?account_id=" + strconv.FormatInt(accountID, 10), nil},
	} {
		if code := doAsToken(s, other, call.method, call.path, call.body); code != 404 {
			t.Fatalf("第二用户 %s %s = %d, want 404", call.method, call.path, code)
		}
	}
	// owner 的 attempt 未被第二用户的尝试影响。
	rows, err := s.m.Assets().ListTaskScope(taskID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("owner scope 行 = %d, %v", len(rows), err)
	}
}

// newArenaTestAccountAs 建一个 arena 平台账号，created_by 指向指定用户（用于构造
// 「账号创建者但不是 owner」的越权场景）。
func newArenaTestAccountAs(t *testing.T, s *Server, baseURL string, createdBy int64) int64 {
	t.Helper()
	var id int64
	err := s.m.pg.QueryRow(`INSERT INTO platform_accounts(platform, label, base_url, identity_kind, credential_ref, created_by)
VALUES ('arena', $1, $2, 'pat', 'env:CTF_ARENA_TEST_PAT', $3) RETURNING id`,
		"arena-creator-guard-"+serverUniqueSuffix(), baseURL, createdBy).Scan(&id)
	if err != nil {
		t.Fatalf("insert arena account: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })
	return id
}

// arenaGuardSnapshot 是「越权请求不得改动」的证据集合：平台五计数、题卡 arena
// 段与任务范围行。前后逐字段全等才算零副作用。
type arenaGuardSnapshot struct {
	register, create, access, closeCalls, env int
	card                                      string
	scopes                                    string
}

func takeArenaGuardSnapshot(t *testing.T, s *Server, fake *fakeArena, taskID int64) arenaGuardSnapshot {
	t.Helper()
	reg, create, access, closeCalls, env := fake.counts()
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatalf("read task card: %v", err)
	}
	cardRaw, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	rows, err := s.m.Assets().ListTaskScope(taskID)
	if err != nil {
		t.Fatalf("list task scope: %v", err)
	}
	scopeRaw, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal scope: %v", err)
	}
	return arenaGuardSnapshot{
		register: reg, create: create, access: access, closeCalls: closeCalls, env: env,
		card: string(cardRaw), scopes: string(scopeRaw),
	}
}

func (s arenaGuardSnapshot) String() string {
	return "register=" + strconv.Itoa(s.register) + " create=" + strconv.Itoa(s.create) +
		" access=" + strconv.Itoa(s.access) + " close=" + strconv.Itoa(s.closeCalls) +
		" env=" + strconv.Itoa(s.env) + " card=" + s.card + " scopes=" + s.scopes
}

// TestArenaAttemptsAreOwnerOnlyEvenForAccountCreator 覆盖 C1：账号创建者被降级成
// trainee 后，五个入口一律 404，且零平台调用、零题卡/scope 变更——attempt 由
// owner 在 created_by=该账号创建者的平台账号下创建，五个入口都拿 creatorTok 请求，
// 逐项比较完整计数与题卡/scope 快照。
func TestArenaAttemptsAreOwnerOnlyEvenForAccountCreator(t *testing.T) {
	s, do, fake, baseAccountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	var baseURL string
	if err := s.m.pg.QueryRow(`SELECT base_url FROM platform_accounts WHERE id=$1`, baseAccountID).
		Scan(&baseURL); err != nil {
		t.Fatal(err)
	}
	creator, err := s.m.pg.CreateUser(db.User{
		Username: "arena-creator-" + serverUniqueSuffix(), DisplayName: "creator",
		PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, creator.ID) })
	creatorTok, err := signJWTFor(s.jwtKey, creator)
	if err != nil {
		t.Fatal(err)
	}
	ownAccountID := newArenaTestAccountAs(t, s, baseURL, creator.ID)

	// 账号创建者在自己创建的账号下建 attempt：404，且在预检之前就被角色守卫拦下。
	before := takeArenaGuardSnapshot(t, s, fake, taskID)
	code := doAsToken(s, creatorTok, "POST", "/api/arena/attempts", map[string]any{
		"account_id": ownAccountID, "competition_id": "comp-intruder",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-intruder"}},
	})
	if code != 404 {
		t.Fatalf("非 owner 建 attempt = %d, want 404", code)
	}
	if after := takeArenaGuardSnapshot(t, s, fake, taskID); after != before {
		t.Fatalf("非 owner 建 attempt 留下副作用：\nbefore %s\nafter  %s", before, after)
	}

	// owner 在 created_by=creator 的账号下建 attempt 并绑定任务（owner 全通）。
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": ownAccountID, "competition_id": "comp-owner-only",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	})
	if code != 201 {
		t.Fatalf("owner create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10)

	// 五个入口全部以 creatorTok 请求：列表、创建、环境、关闭、收回都必须是 404。
	before = takeArenaGuardSnapshot(t, s, fake, taskID)
	guarded := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/arena/attempts?account_id=" + strconv.FormatInt(ownAccountID, 10), nil},
		{"POST", "/api/arena/attempts", map[string]any{
			"account_id": ownAccountID, "competition_id": "comp-creator-again",
			"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-creator"}},
		}},
		{"POST", path + "/environment/start", map[string]any{"challenge_id": "ch-1"}},
		{"POST", path + "/close", nil},
		{"POST", path + "/scope/revoke", nil},
	}
	for _, call := range guarded {
		if code := doAsToken(s, creatorTok, call.method, call.path, call.body); code != 404 {
			t.Fatalf("账号创建者 %s %s = %d, want 404", call.method, call.path, code)
		}
	}
	if after := takeArenaGuardSnapshot(t, s, fake, taskID); after != before {
		t.Fatalf("账号创建者请求留下副作用：\nbefore %s\nafter  %s", before, after)
	}
	// 快照本身要能反映真实状态：owner 绑定后题卡已写入、scope 已登记一行，
	// attempt 仍为 active（越权 close 若漏过会把它改掉）。
	if got, err := s.m.pg.GetAttempt(attemptID); err != nil || got.Status != db.ArenaAttemptActive {
		t.Fatalf("attempt 状态 = %+v, %v；want active", got.Status, err)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskID); err != nil || len(rows) != 1 {
		t.Fatalf("owner scope 行 = %d, %v（应保持 1 行）", len(rows), err)
	}
}

// TestArenaAttemptCreateValidatesBindingsBeforePlatform 覆盖 C1 的绑定预检：
// 不存在/不可访问的任务在任何平台调用之前被拒，不落 attempt 行。
func TestArenaAttemptCreateValidatesBindingsBeforePlatform(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	reg0, create0, access0, _, _ := fake.counts()

	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-missing-task",
		"bindings": []map[string]any{{"task_id": 9000000001, "challenge_id": "ch-1"}},
	})
	if code != 404 {
		t.Fatalf("不存在任务 = %d, want 404 (%v)", code, out)
	}
	if reg, create, access, _, _ := fake.counts(); reg != reg0 || create != create0 || access != access0 {
		t.Fatalf("预检失败仍打了平台：register=%d->%d create=%d->%d access=%d->%d",
			reg0, reg, create0, create, access0, access)
	}
	var attemptRows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_attempts WHERE account_id=$1 AND competition_id=$2`,
		accountID, "comp-missing-task").Scan(&attemptRows); err != nil {
		t.Fatal(err)
	}
	if attemptRows != 0 {
		t.Fatalf("预检失败留下 %d 行 attempt", attemptRows)
	}

	// 空 challenge_id 同样在平台调用前拒绝。
	taskID := createArenaTestTask(t, do)
	code, _ = do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-empty-challenge",
		"bindings": []map[string]any{{"task_id": taskID}},
	})
	if code != 400 {
		t.Fatalf("空 challenge_id = %d, want 400", code)
	}
	if reg, _, _, _, _ := fake.counts(); reg != reg0 {
		t.Fatalf("空 challenge_id 仍打了平台：register=%d", reg)
	}

	// 合法 binding 在前、非法 binding 在后：整批在平台调用前被拒，前项任务零副作用。
	before := takeArenaGuardSnapshot(t, s, fake, taskID)
	code, out = do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-partial-bindings",
		"bindings": []map[string]any{
			{"task_id": taskID, "challenge_id": "ch-1"},
			{"task_id": 9000000002, "challenge_id": "ch-2"},
		},
	})
	if code != 404 {
		t.Fatalf("后项任务不存在 = %d, want 404 (%v)", code, out)
	}
	if after := takeArenaGuardSnapshot(t, s, fake, taskID); after != before {
		t.Fatalf("后项非法时前项任务被改动：\nbefore %s\nafter  %s", before, after)
	}
	var partialRows int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM arena_attempts WHERE account_id=$1 AND competition_id=$2`,
		accountID, "comp-partial-bindings").Scan(&partialRows); err != nil {
		t.Fatal(err)
	}
	if partialRows != 0 {
		t.Fatalf("整批预检失败留下 %d 行 attempt", partialRows)
	}
}

// TestArenaAttemptClosedRejectsRecreateAndEnvironmentStart 覆盖 I1 的 HTTP 侧：
// closed 行不再接受重复 create 或 environment start，且不会重建 arena scope。
func TestArenaAttemptClosedRejectsRecreateAndEnvironmentStart(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	body := map[string]any{
		"account_id": accountID, "competition_id": "comp-closed",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	}
	code, out := do("POST", "/api/arena/attempts", body)
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	path := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10)

	code, out = do("POST", path+"/close", nil)
	if code != 200 {
		t.Fatalf("close attempt: %d (%v)", code, out)
	}
	if n, _ := out["revoked_rows"].(float64); int(n) != 1 {
		t.Fatalf("revoked_rows = %v, want 1", out["revoked_rows"])
	}
	_, _, accessBefore, _, envBefore := fake.counts()

	// 终态之后重复 create：409，且不再读接入信息、不重建 scope。
	code, out = do("POST", "/api/arena/attempts", body)
	if code != 409 {
		t.Fatalf("closed 后重复 create = %d, want 409 (%v)", code, out)
	}
	if _, _, accessAfter, _, _ := fake.counts(); accessAfter != accessBefore {
		t.Fatalf("closed 后重复 create 仍读了接入信息: %d -> %d", accessBefore, accessAfter)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskID); err != nil || len(rows) != 0 {
		t.Fatalf("closed 后重复 create 重建了 %d 行 scope, %v", len(rows), err)
	}

	// 终态之后 environment start：409，零环境调用。
	code, out = do("POST", path+"/environment/start", map[string]any{"challenge_id": "ch-1"})
	if code != 409 {
		t.Fatalf("closed 后 environment start = %d, want 409 (%v)", code, out)
	}
	if _, _, _, _, envAfter := fake.counts(); envAfter != envBefore {
		t.Fatalf("closed 后 start 打到了平台: env %d -> %d", envBefore, envAfter)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskID); err != nil || len(rows) != 0 {
		t.Fatalf("closed 后 start 重建了 %d 行 scope, %v", len(rows), err)
	}
	if got, err := s.m.pg.GetAttempt(attemptID); err != nil || got.Status != db.ArenaAttemptClosed {
		t.Fatalf("attempt 状态 = %+v, %v", got, err)
	}
}

// TestArenaAttemptRebindToOtherAttemptRejected 覆盖 I2：本轮禁止跨 attempt 改绑；
// 同 attempt 重复绑定幂等。
func TestArenaAttemptRebindToOtherAttemptRejected(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	bodyA := map[string]any{
		"account_id": accountID, "competition_id": "comp-rebind-a",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-a"}},
	}
	code, out := do("POST", "/api/arena/attempts", bodyA)
	if code != 201 {
		t.Fatalf("create attempt A: %d (%v)", code, out)
	}
	attemptA := int64(out["attempt"].(map[string]any)["id"].(float64))

	// 同 attempt 重复绑定：201 幂等，题卡与 scope 都不重复。
	code, out = do("POST", "/api/arena/attempts", bodyA)
	if code != 201 {
		t.Fatalf("同 attempt 重复绑定 = %d, want 201 (%v)", code, out)
	}
	if got := int64(out["attempt"].(map[string]any)["id"].(float64)); got != attemptA {
		t.Fatalf("重复绑定换了 attempt：%d -> %d", attemptA, got)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskID); err != nil || len(rows) != 1 {
		t.Fatalf("同 attempt 重复绑定后 scope 行 = %d, %v", len(rows), err)
	}

	// 另一个 attempt 绑定同一任务：409，题卡与 A 的 scope 原样保留。
	code, out = do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-rebind-b",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-b"}},
	})
	if code != 409 {
		t.Fatalf("跨 attempt 改绑 = %d, want 409 (%v)", code, out)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Arena == nil || card.Arena.AttemptDBID != attemptA || card.Arena.ChallengeID != "ch-a" {
		t.Fatalf("改绑被拒后题卡 = %+v, %v", card.Arena, err)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskID); err != nil || len(rows) != 1 {
		t.Fatalf("改绑被拒后 A 的 scope 行 = %d, %v", len(rows), err)
	}
	var attemptB int64
	if err := s.m.pg.QueryRow(`SELECT id FROM arena_attempts WHERE account_id=$1 AND competition_id=$2`,
		accountID, "comp-rebind-b").Scan(&attemptB); err != nil {
		t.Fatalf("attempt B 未落库: %v", err)
	}
	rowsB, err := s.m.pg.ListArenaScopes(attemptB)
	if err != nil || len(rowsB) != 0 {
		t.Fatalf("被拒的 attempt B 留下 %d 行 scope, %v", len(rowsB), err)
	}
}

// TestArenaAttemptScopeConflictRejectsBinding 覆盖 I3 的 HTTP 映射：同一地址已被
// manual 来源占用时，arena 绑定返回 409，manual 行原样保留。
func TestArenaAttemptScopeConflictRejectsBinding(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskID := createArenaTestTask(t, do)
	if _, err := s.m.pg.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
VALUES ($1,'ip','10.8.0.1/32','manual','人工登记')`, taskID); err != nil {
		t.Fatalf("insert manual scope: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM task_scope WHERE task_id=$1`, taskID) })

	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-scope-conflict",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1"}},
	})
	if code != 409 {
		t.Fatalf("manual 占用时 arena 绑定 = %d, want 409 (%v)", code, out)
	}
	rows, err := s.m.Assets().ListTaskScope(taskID)
	if err != nil || len(rows) != 1 || rows[0].Source != "manual" {
		t.Fatalf("manual 行被改动或出现 arena 行: %+v, %v", rows, err)
	}
	// 题卡写入与范围登记同事务：范围冲突被拒后题卡必须保持未绑定。
	if card, _, _, err := s.m.pg.TaskChallengeMeta(taskID); err != nil || card.Arena != nil {
		t.Fatalf("范围冲突后题卡仍指向 attempt: %+v, %v", card.Arena, err)
	}
}

// TestArenaAttemptMultiBindingConflictRollsBackAllCards 覆盖 R1-1 的多任务批次：
// 后项任务的范围被 manual 占用时整批回滚，前项任务的题卡与范围都不留痕。
func TestArenaAttemptMultiBindingConflictRollsBackAllCards(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	taskFresh := createArenaTestTask(t, do)
	taskManual := createArenaTestTask(t, do)
	// 假平台声明的端点就是 10.8.0.1，manual 先占住它。
	if _, err := s.m.pg.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
VALUES ($1,'ip','10.8.0.1/32','manual','人工登记')`, taskManual); err != nil {
		t.Fatalf("insert manual scope: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM task_scope WHERE task_id=$1`, taskManual) })

	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-multi-conflict",
		"bindings": []map[string]any{
			{"task_id": taskFresh, "challenge_id": "ch-1"},
			{"task_id": taskManual, "challenge_id": "ch-2"},
		},
	})
	if code != 409 {
		t.Fatalf("多任务批次范围冲突 = %d, want 409 (%v)", code, out)
	}
	for _, taskID := range []int64{taskFresh, taskManual} {
		card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
		if err != nil || card.Arena != nil {
			t.Fatalf("批次回滚后 task %d 题卡仍指向 attempt: %+v, %v", taskID, card.Arena, err)
		}
	}
	if rows, err := s.m.Assets().ListTaskScope(taskFresh); err != nil || len(rows) != 0 {
		t.Fatalf("批次回滚后前项任务残留 %d 行 scope, %v", len(rows), err)
	}
	if rows, err := s.m.Assets().ListTaskScope(taskManual); err != nil || len(rows) != 1 || rows[0].Source != "manual" {
		t.Fatalf("manual 行被改动或出现 arena 行: %+v, %v", rows, err)
	}
}

// TestArenaOutboundRunsRecorded 覆盖 Task 5 遗留：arena 出站调用必须进
// platform_runs 流水（此前 arena 客户端不进网关，远端成败都无记录）。
func TestArenaOutboundRunsRecorded(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	_, _ = createR1ArenaAttempt(t, s, do, accountID, "comp-t10-runs")

	rows, err := s.m.pg.Query(`SELECT operation FROM platform_runs WHERE account_id=$1 AND operation LIKE 'arena_%' ORDER BY id`, accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ops []string
	for rows.Next() {
		var op string
		if err := rows.Scan(&op); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	for _, want := range []string{"arena_register_participant", "arena_create_attempt", "arena_get_attempt_access"} {
		found := false
		for _, op := range ops {
			if op == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("platform_runs 缺少 %s，实际记录: %v", want, ops)
		}
	}
}

// TestArenaDryRunFailureRecordsStatus 覆盖 re-review I2：DryRun 探测失败必须把
// 结构化错误交给网关——platform_runs 记下 http_status 且熔断计数不被清零；
// 对外契约保持 (report, nil)，调用方从 ProbeReport 判失败。
func TestArenaDryRunFailureRecordsStatus(t *testing.T) {
	s, _, _, accountID := newArenaTestServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"title":"Unauthorized","status":401,"detail":"PAT 已过期"}`))
	}))
	t.Cleanup(srv.Close)

	cli := &arenaGatewayClient{Client: arena.New(srv.URL, "pat-token", nil), s: s, accountID: accountID}
	rep, err := cli.DryRun(context.Background())
	if err != nil {
		t.Fatalf("DryRun 对外契约必须 nil error, got %v", err)
	}
	if rep.OK || len(rep.Steps) != 1 || rep.Steps[0].HTTPStatus != 401 {
		t.Fatalf("探测报告应承载 401 失败: %+v", rep)
	}

	var status int
	var code string
	if err := s.m.pg.QueryRow(`SELECT http_status, error_code FROM platform_runs
		WHERE account_id=$1 AND operation='arena_dry_run' ORDER BY id DESC LIMIT 1`,
		accountID).Scan(&status, &code); err != nil {
		t.Fatalf("读 platform_runs: %v", err)
	}
	if status != 401 {
		t.Fatalf("arena_dry_run 流水状态 = %d, want 401", status)
	}
	if strings.TrimSpace(code) == "" || strings.Contains(strings.ToUpper(code), "TRANSPORT") {
		t.Fatalf("arena_dry_run 错误码应按状态归类, got %q", code)
	}

	// 失败不得清零熔断计数：同一账号先积 2 次 5xx，失败的 DryRun 后补第 3 次，
	// 下一次调用必须撞上已开的熔断；若 DryRun 被当成功清零，第 4 次只会再记一次 503。
	fail := func() error {
		return s.platformGateway().Do(context.Background(), accountID, "op", func() error {
			return &arena.PlatformError{Status: 503, Code: "unavailable", Retryable: true}
		})
	}
	_ = fail()
	_ = fail()
	_, _ = cli.DryRun(context.Background())
	_ = fail()
	if err := fail(); !errors.Is(err, gateway.ErrCircuitOpen) {
		t.Fatalf("失败 DryRun 清零了熔断计数: %v", err)
	}
}

// TestArenaDryRunFailureVariantsRecorded 补 re-review #2 的非阻断建议：429/503/
// transport 失败都要按状态进流水且对外保持 (report, nil)；熔断打开的报告显式失败。
func TestArenaDryRunFailureVariantsRecorded(t *testing.T) {
	s, _, _, accountID := newArenaTestServer(t)

	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
	}{
		{"429", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"rate_limited","message":"slow down","retryable":true,"retry_after_ms":2000}`))
		}, 429},
		{"503", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"title":"Service Unavailable","status":503}`))
		}, 503},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			cli := &arenaGatewayClient{Client: arena.New(srv.URL, "pat-token", nil), s: s, accountID: accountID}
			rep, err := cli.DryRun(context.Background())
			if err != nil {
				t.Fatalf("DryRun 对外契约必须 nil error, got %v", err)
			}
			if rep.OK || len(rep.Steps) != 1 || rep.Steps[0].HTTPStatus != tc.wantStatus {
				t.Fatalf("探测报告应承载 %d 失败: %+v", tc.wantStatus, rep)
			}
			var status int
			if qerr := s.m.pg.QueryRow(`SELECT http_status FROM platform_runs
				WHERE account_id=$1 AND operation='arena_dry_run' ORDER BY id DESC LIMIT 1`,
				accountID).Scan(&status); qerr != nil || status != tc.wantStatus {
				t.Fatalf("arena_dry_run 流水状态 = %d (err=%v), want %d", status, qerr, tc.wantStatus)
			}
		})
	}

	t.Run("transport", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close() // 连接必失败：transport 错误也必须进流水
		cli := &arenaGatewayClient{Client: arena.New(url, "pat-token", nil), s: s, accountID: accountID}
		rep, err := cli.DryRun(context.Background())
		if err != nil {
			t.Fatalf("DryRun 对外契约必须 nil error, got %v", err)
		}
		if rep.OK {
			t.Fatalf("transport 失败的报告不应 OK: %+v", rep)
		}
		var code string
		if qerr := s.m.pg.QueryRow(`SELECT error_code FROM platform_runs
			WHERE account_id=$1 AND operation='arena_dry_run' ORDER BY id DESC LIMIT 1`,
			accountID).Scan(&code); qerr != nil {
			t.Fatalf("读 platform_runs: %v", qerr)
		}
		if code != "transport_error" {
			t.Fatalf("transport 失败错误码 = %q, want transport_error", code)
		}
	})

	t.Run("circuit-open", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			_ = s.platformGateway().Do(context.Background(), accountID, "op", func() error {
				return &arena.PlatformError{Status: 503, Code: "unavailable", Retryable: true}
			})
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Error("熔断打开时不得打远端")
		}))
		t.Cleanup(srv.Close)
		cli := &arenaGatewayClient{Client: arena.New(srv.URL, "pat-token", nil), s: s, accountID: accountID}
		rep, err := cli.DryRun(context.Background())
		if err != nil {
			t.Fatalf("DryRun 对外契约必须 nil error, got %v", err)
		}
		if rep.OK || len(rep.Steps) != 1 || rep.Steps[0].Err == "" {
			t.Fatalf("熔断打开的报告应显式失败: %+v", rep)
		}
	})
}
