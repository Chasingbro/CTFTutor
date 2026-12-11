package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/arena"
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
}

func (f *fakeArena) counts() (register, create, access, closeCalls, env int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registerCalls, f.createCalls, f.accessCalls, f.closeCalls, f.envCalls
}

func newFakeArena(t *testing.T) (*fakeArena, *httptest.Server) {
	t.Helper()
	f := &fakeArena{attemptRef: "att-1", wgEndpoint: "10.8.0.1:51820", socksHost: "10.8.0.1"}
	mux := http.NewServeMux()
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
	mux.HandleFunc("GET /v1/attempts/{aid}/access", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.accessCalls++
		wg, socks := f.wgEndpoint, f.socksHost
		f.mu.Unlock()
		// 故意下发凭据字段：server 层必须丢弃，否则 DB 的脱敏 CHECK 会拒绝写入。
		writeTestJSON(w, 200, map[string]any{
			"attempt_id": r.PathValue("aid"),
			"wireguard": map[string]any{
				"endpoint": wg, "public_key": "pub", "address": "10.8.0.2/32", "private_key": "PRIVATE-DO-NOT-STORE",
			},
			"socks5": []map[string]any{
				{"host": socks, "port": 1080, "username": "u", "password": "SOCKS-DO-NOT-STORE"},
			},
		})
	})
	mux.HandleFunc("POST /v1/attempts/{aid}/close", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.closeCalls++
		f.mu.Unlock()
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
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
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
