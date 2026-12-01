package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/platform/spec"
)

// ---------- 测试夹具 ----------

func tokenAuthSpec() map[string]any {
	return map[string]any{
		"mode": "token-prefix", "header": "Authorization", "prefix": "Token",
		"credential_fields": []any{
			map[string]any{"name": "api_token", "label": "API Token", "secret": true},
		},
	}
}

func cookieAuthSpec() map[string]any {
	return map[string]any{
		"mode": "cookie-csrf",
		"credential_fields": []any{
			map[string]any{"name": "cookie", "label": "Cookie", "secret": true},
			map[string]any{"name": "csrf_token", "label": "CSRF", "secret": true},
		},
	}
}

func signedAuthSpec() map[string]any {
	return map[string]any{
		"mode": "signed-query",
		"credential_fields": []any{
			map[string]any{"name": "key", "label": "Key", "secret": false},
			map[string]any{"name": "secret", "label": "Secret", "secret": true},
		},
		"sign": map[string]any{
			"algo":   "sha256",
			"expr":   "{path}{key}{timestamp}{secret}",
			"params": map[string]any{"key": "key", "timestamp": "ts", "sign": "sign"},
		},
	}
}

// newSpecTestAdapter 以 ctfd 预设为底，替换认证方式后落库；返回 adapter key。
func newSpecTestAdapter(t *testing.T, s *Server, auth map[string]any, mutate func(caps, root map[string]any)) string {
	t.Helper()
	presets, err := spec.PresetFiles()
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(presets["ctfd"], &root); err != nil {
		t.Fatal(err)
	}
	key := "t" + serverUniqueSuffix()
	root["key"] = key
	root["label"] = "test-" + key
	root["base_url"] = ""
	if auth != nil {
		root["auth"] = auth
	}
	caps, _ := root["capabilities"].(map[string]any)
	if mutate != nil {
		mutate(caps, root)
	}
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.m.pg.CreatePlatformAdapter(key, "test-"+key, "custom", "custom", raw, 0)
	if err != nil {
		t.Fatalf("创建测试适配器失败: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_adapters WHERE id=$1`, id) })
	return key
}

func newSpecTestAccount(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any),
	adapterKey, kind, baseURL string, creds map[string]string) int64 {
	t.Helper()
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "t-" + serverUniqueSuffix(), "adapter_key": adapterKey,
		"identity_kind": kind, "base_url": baseURL, "credentials": creds,
	})
	if code != 200 {
		t.Fatalf("创建账号失败: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })
	return id
}

func accountStatus(t *testing.T, s *Server, id int64) (string, string) {
	t.Helper()
	a, err := s.m.pg.PlatformAccountByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return a.Status, a.LastErrorCode
}

// doWithDeadline 用短超时上下文发请求，验证探活不会把超时当成功。
func doWithDeadline(t *testing.T, s *Server, d time.Duration, method, path string) (int, map[string]any) {
	t.Helper()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	r := httptest.NewRequest(method, path, nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func newReadOnlyServer(t *testing.T, status int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status != 200 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"success":false,"message":"denied"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    []map[string]any{{"id": "1", "name": "demo", "category": "web", "value": 100}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ---------- ctf2 ----------

func TestPlatformAccountTestCTF2ReadOnlyEndpoints(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")

	var mu sync.Mutex
	var paths []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/open/v1/user/agent/me/":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"scopes": []string{"practice:read"}, "allowed_tools": []string{"submit"},
			}})
		case "/api/open/v1/user/profile/":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"username": "u"}})
		case "/api/open/v1/user/practice/":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"items": []any{}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer fake.Close()
	s.platformBase = fake.URL

	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "agent-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create agent: %d %v", code, out)
	}
	agentID := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, agentID) })
	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", agentID), nil)
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("agent test: %d %v", code, out)
	}
	if _, ok := out["summary"].(string); !ok || out["summary"] == "" {
		t.Fatalf("agent test 缺少 summary: %v", out)
	}

	code, out = do("POST", "/api/platform/accounts", map[string]any{
		"label": "pat-" + serverUniqueSuffix(), "identity_kind": "pat", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create pat: %d %v", code, out)
	}
	patID := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, patID) })
	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", patID), nil)
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("pat test: %d %v", code, out)
	}

	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	want := map[string]bool{
		"GET /api/open/v1/user/agent/me/": true,
		"GET /api/open/v1/user/profile/":  true,
		"GET /api/open/v1/user/practice/": true,
	}
	if len(gotPaths) != len(want) {
		t.Fatalf("探活打了非只读/多余端点: %v", gotPaths)
	}
	for _, p := range gotPaths {
		if !want[p] {
			t.Fatalf("未预期的探活端点: %s", p)
		}
	}
}

func TestPlatformAccountTestCTF2RejectsUnsupportedIdentity(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hits atomic.Int32
	fake := newReadOnlyServer(t, 200, &hits)
	s.platformBase = fake.URL

	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "badkind-" + serverUniqueSuffix(), "identity_kind": "cookie",
		"credentials": map[string]string{"api_token": "tok"},
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })

	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	if code != 422 {
		t.Fatalf("ctf2 不支持的身份类型必须 422，got %d %v", code, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("非法身份类型不得发起请求: hits=%d", hits.Load())
	}
	status, errCode := accountStatus(t, s, id)
	if status != "unverified" || errCode != "" {
		t.Fatalf("拒绝路径不得伪造成功: status=%s code=%s", status, errCode)
	}
}

func TestPlatformAccountTestMissingAccount(t *testing.T) {
	s, do := newCTFTestServer(t)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	code, _ := do("POST", "/api/platform/accounts/999999999/test", nil)
	if code != 404 {
		t.Fatalf("missing account = %d, want 404", code)
	}
}

func TestPlatformAccountTestDisabledStaysDisabled(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hits atomic.Int32
	srv := newReadOnlyServer(t, 200, &hits)
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "tok"})

	if code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/disable", id), nil); code != 200 {
		t.Fatalf("disable: %d %v", code, out)
	}
	code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	if code != 409 {
		t.Fatalf("disabled test = %d, want 409 (%v)", code, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("disabled 账号不得出站: hits=%d", hits.Load())
	}
	status, _ := accountStatus(t, s, id)
	if status != "disabled" {
		t.Fatalf("disabled 状态被改写: %s", status)
	}
}

// ---------- spec 适配器 ----------

func TestPlatformAccountTestSpecAdapters(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	cases := []struct {
		name  string
		kind  string
		auth  map[string]any
		creds map[string]string
	}{
		{"api_token", "api_token", tokenAuthSpec(), map[string]string{"api_token": "tok-token"}},
		{"cookie", "cookie", cookieAuthSpec(), map[string]string{"cookie": "sid=1", "csrf_token": "csrf"}},
		{"signed_key", "signed_key", signedAuthSpec(), map[string]string{"key": "k1", "secret": "s3cr3t-value"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			seedPlatformKey(t, s)
			_ = s.m.pg.SetSetting("platform.enabled", "1")
			var hits atomic.Int32
			srv := newReadOnlyServer(t, 200, &hits)
			key := newSpecTestAdapter(t, s, c.auth, nil)
			id := newSpecTestAccount(t, s, do, key, c.kind, srv.URL, c.creds)

			code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
			if code != 200 || out["status"] != "ok" {
				t.Fatalf("%s 200 应答应 ok: %d %v", c.name, code, out)
			}
			if hits.Load() == 0 {
				t.Fatalf("%s 未发出只读请求", c.name)
			}
			status, errCode := accountStatus(t, s, id)
			if status != "ok" || errCode != "" {
				t.Fatalf("%s 持久化 = %s/%s", c.name, status, errCode)
			}
		})
	}
}

func TestPlatformAccountTestSpecUnauthorized(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	cases := []struct {
		name  string
		kind  string
		auth  map[string]any
		creds map[string]string
	}{
		{"api_token", "api_token", tokenAuthSpec(), map[string]string{"api_token": "tok"}},
		{"cookie", "cookie", cookieAuthSpec(), map[string]string{"cookie": "sid=1", "csrf_token": "csrf"}},
		{"signed_key", "signed_key", signedAuthSpec(), map[string]string{"key": "k1", "secret": "SECRET_MARKER_VALUE"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			seedPlatformKey(t, s)
			_ = s.m.pg.SetSetting("platform.enabled", "1")
			var hits atomic.Int32
			srv := newReadOnlyServer(t, 401, &hits)
			key := newSpecTestAdapter(t, s, c.auth, nil)
			id := newSpecTestAccount(t, s, do, key, c.kind, srv.URL, c.creds)

			code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
			if code != 200 || out["status"] != "error" || out["error_code"] != "http_401" {
				t.Fatalf("401 必须归一为 http_401: %d %v", code, out)
			}
			status, errCode := accountStatus(t, s, id)
			if status != "error" || errCode != "http_401" {
				t.Fatalf("持久化 = %s/%s", status, errCode)
			}

			// 响应、last_error_code、platform_runs 都不得带凭据或原始 query。
			raw, _ := json.Marshal(out)
			for _, cred := range c.creds {
				if cred != "" && strings.Contains(string(raw), cred) {
					t.Fatalf("响应泄漏凭据 %q: %s", cred, raw)
				}
			}
			for _, needle := range []string{"secret=", "sign=", "ts=", srv.URL} {
				if strings.Contains(string(raw), needle) {
					t.Fatalf("响应泄漏 %q: %s", needle, raw)
				}
			}
			rows, err := s.m.pg.Query(`SELECT operation||'|'||error_code FROM platform_runs WHERE account_id=$1`, id)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var row string
				if err := rows.Scan(&row); err != nil {
					t.Fatal(err)
				}
				for _, needle := range []string{"?", "sign=", "secret="} {
					if strings.Contains(row, needle) {
						t.Fatalf("platform_runs 泄漏 %q: %s", needle, row)
					}
				}
			}
		})
	}
}

func TestPlatformAccountTestSpecMappingError(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HTTP 200 但 ok_path 判定为否：属于响应映射失败，不是认证失败。
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "data": []any{}})
	}))
	defer srv.Close()
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "tok"})

	code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	if code != 200 || out["status"] != "error" || out["error_code"] != "mapping_error" {
		t.Fatalf("映射失败必须脱敏归一: %d %v", code, out)
	}
	if s, e := accountStatus(t, s, id); s != "error" || e != "mapping_error" {
		t.Fatalf("持久化 = %s/%s", s, e)
	}
}

func TestPlatformAccountTestSpecTimeout(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": []any{}})
	}))
	defer slow.Close()
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", slow.URL, map[string]string{"api_token": "tok"})

	code, out := doWithDeadline(t, s, 120*time.Millisecond, "POST", fmt.Sprintf("/api/platform/accounts/%d/test", id))
	if code != 200 || out["status"] != "error" || out["error_code"] != "transport_error" {
		t.Fatalf("超时必须脱敏失败: %d %v", code, out)
	}
	if s, e := accountStatus(t, s, id); s != "error" || e != "transport_error" {
		t.Fatalf("持久化 = %s/%s", s, e)
	}
}

func TestPlatformAccountTestUnverifiableNeverOK(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	cases := []struct {
		name   string
		mutate func(caps, root map[string]any)
	}{
		{"no_read_only_capability", func(caps, root map[string]any) {
			caps["list_collections"] = nil
			caps["list_challenges"] = nil
			root["pagination"] = map[string]any{"mode": "none"}
		}},
		{"write_method_declared", func(caps, root map[string]any) {
			lc, _ := caps["list_challenges"].(map[string]any)
			lc["method"] = "POST"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			seedPlatformKey(t, s)
			_ = s.m.pg.SetSetting("platform.enabled", "1")
			var hits atomic.Int32
			srv := newReadOnlyServer(t, 200, &hits)
			key := newSpecTestAdapter(t, s, tokenAuthSpec(), c.mutate)
			id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "tok"})

			code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
			if code != 200 {
				t.Fatalf("unverifiable 应 200: %d %v", code, out)
			}
			if out["status"] != "error" || out["error_code"] != "unverifiable" || out["unverifiable"] != true {
				t.Fatalf("不可验证必须明确标记: %v", out)
			}
			if out["summary"] != "该平台暂无只读验证能力，无法验证" {
				t.Fatalf("summary = %v", out["summary"])
			}
			if hits.Load() != 0 {
				t.Fatalf("不可验证时不得发请求: hits=%d", hits.Load())
			}
			status, errCode := accountStatus(t, s, id)
			if status != "error" || errCode != "unverifiable" {
				t.Fatalf("持久化 = %s/%s", status, errCode)
			}
			a, _ := s.m.pg.PlatformAccountByID(id)
			ad, err := s.m.pg.PlatformAdapterByID(a.AdapterID)
			if err != nil {
				t.Fatal(err)
			}
			if ad.Status != "unverified" || ad.LastErrorCode != "" {
				t.Fatalf("账号探活不得改写适配器状态: %s/%s", ad.Status, ad.LastErrorCode)
			}
		})
	}
}

// AE4：A 失败只更新 A，B 的状态与目标都不受影响。
func TestPlatformAccountTestFailureIsolatedToAccount(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hitsA, hitsB atomic.Int32
	srvA := newReadOnlyServer(t, 401, &hitsA)
	srvB := newReadOnlyServer(t, 200, &hitsB)
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	idA := newSpecTestAccount(t, s, do, key, "api_token", srvA.URL, map[string]string{"api_token": "tokA"})
	idB := newSpecTestAccount(t, s, do, key, "api_token", srvB.URL, map[string]string{"api_token": "tokB"})
	if err := s.m.pg.SetPlatformAccountCheck(idB, "ok", nil, nil, "{}", ""); err != nil {
		t.Fatal(err)
	}
	beforeB := hitsB.Load()

	code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", idA), nil)
	if code != 200 || out["status"] != "error" || out["error_code"] != "http_401" {
		t.Fatalf("A 探活: %d %v", code, out)
	}
	if sA, eA := accountStatus(t, s, idA); sA != "error" || eA != "http_401" {
		t.Fatalf("A = %s/%s", sA, eA)
	}
	if sB, eB := accountStatus(t, s, idB); sB != "ok" || eB != "" {
		t.Fatalf("B 被 A 的失败污染: %s/%s", sB, eB)
	}
	if hitsB.Load() != beforeB {
		t.Fatalf("B 的目标被访问: before=%d after=%d", beforeB, hitsB.Load())
	}
}

// AE5：绑定 VPN 但未运行 → fail-closed，绝不对目标直连。
func TestPlatformAccountTestVPNNotRunningFailsClosed(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hits atomic.Int32
	srv := newReadOnlyServer(t, 200, &hits)
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "tok"})
	connID, err := s.m.pg.CreateVPNConnection(id, "wireguard", "lab", "", []string{"10.99.0.0/24"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM vpn_connections WHERE id=$1`, connID) })

	code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	if code != 200 || out["status"] != "error" || out["error_code"] != "vpn_not_running" {
		t.Fatalf("VPN 未运行必须 fail-closed: %d %v", code, out)
	}
	if hits.Load() != 0 {
		t.Fatalf("VPN 未运行时不得直连目标: hits=%d", hits.Load())
	}
	if st, ec := accountStatus(t, s, id); st != "error" || ec != "vpn_not_running" {
		t.Fatalf("持久化 = %s/%s", st, ec)
	}
}

func TestPlatformAccountTestRejectsTemporaryBaseURL(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hitsSaved, hitsAttacker atomic.Int32
	saved := newReadOnlyServer(t, 200, &hitsSaved)
	attacker := newReadOnlyServer(t, 200, &hitsAttacker)
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", saved.URL, map[string]string{"api_token": "tok"})

	code, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), map[string]any{
		"base_url": attacker.URL,
	})
	if code != 422 {
		t.Fatalf("临时 base_url 必须 422，got %d %v", code, out)
	}
	if hitsAttacker.Load() != 0 || hitsSaved.Load() != 0 {
		t.Fatalf("拒绝前不得发请求: saved=%d attacker=%d", hitsSaved.Load(), hitsAttacker.Load())
	}
	if st, _ := accountStatus(t, s, id); st != "unverified" {
		t.Fatalf("拒绝请求不得改状态: %s", st)
	}
}

// 探活响应与落库只暴露归一码，不出现凭据/URL 查询串。
// token 不得绕过 spec：多字段适配器用 token 必须 422，且失败不改旧凭据/状态（issue 2）。
func TestPlatformAccountUpdateTokenRejectedOnMultifieldAdapter(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	key := newSpecTestAdapter(t, s, signedAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "signed_key", "http://127.0.0.1:1", map[string]string{"key": "k", "secret": "s"})
	if _, err := s.m.pg.Exec(`UPDATE platform_accounts SET status='error', last_error_code='http_401' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, encBefore, refBefore, _, _ := accountRow(t, s, id)

	code, out := do("PUT", fmt.Sprintf("/api/platform/accounts/%d", id), map[string]any{"token": "bypass-token"})
	if code != 422 {
		t.Fatalf("token on multi-field adapter must 422, got %d %v", code, out)
	}
	_, encAfter, refAfter, status, errCode := accountRow(t, s, id)
	if encAfter != encBefore || refAfter != refBefore {
		t.Fatalf("rejected token update must keep credentials: enc %q→%q ref %q→%q", encBefore, encAfter, refBefore, refAfter)
	}
	if status != "error" || errCode != "http_401" {
		t.Fatalf("rejected token update must keep status: %s/%s", status, errCode)
	}

	// 创建路径同样不能拿 token 绕过 spec。
	code, out = do("POST", "/api/platform/accounts", map[string]any{
		"label": "token-multi-" + serverUniqueSuffix(), "adapter_key": key,
		"identity_kind": "signed_key", "token": "bypass-token",
	})
	if code != 422 {
		t.Fatalf("create with token on multi-field adapter must 422, got %d %v", code, out)
	}
}

// 单字段适配器的 token 按字段名落库（如 nssctf-arena 的 agent_token），不硬编码 api_token。
func TestPlatformAccountCreateTokenMapsSingleField(t *testing.T) {
	s, do := newCTFTestServer(t)
	setPlatformEnabled(t, s)
	seedPlatformKey(t, s)
	id := createAccount(t, do, map[string]any{
		"adapter_key": "nssctf-arena", "identity_kind": "api_token", "token": "agent-tok",
	})
	cleanupAccount(t, s, id)
	a, err := s.m.pg.PlatformAccountByID(id)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := s.credsForAccount(a)
	if err != nil {
		t.Fatal(err)
	}
	if len(creds) != 1 || creds["agent_token"] != "agent-tok" {
		t.Fatalf("token must map to the single credential field: %v", creds)
	}
}

// 远端 code 可被恶意构造：响应、last_error_code、platform_runs.error_code 都只能是
// 白名单码，绝不出现原始 secret/查询串（issue 3）。
func TestPlatformAccountTestCTF2ErrorCodeAllowlist(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	const secret = "CTF2_LEAK_SECRET_zz9"
	rawCode := secret + "?token=" + secret
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": rawCode})
	}))
	defer fake.Close()
	s.platformBase = fake.URL

	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "leak-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })

	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	if code != 200 || out["status"] != "error" {
		t.Fatalf("test: %d %v", code, out)
	}
	respRaw, _ := json.Marshal(out)
	for _, needle := range []string{secret, "token=", "?"} {
		if strings.Contains(string(respRaw), needle) {
			t.Fatalf("response leaks %q: %s", needle, respRaw)
		}
	}

	var lastCode string
	if err := s.m.pg.QueryRow(`SELECT last_error_code FROM platform_accounts WHERE id=$1`, id).Scan(&lastCode); err != nil {
		t.Fatal(err)
	}
	if lastCode != "http_401" {
		t.Fatalf("last_error_code = %q, want http_401", lastCode)
	}

	rows, err := s.m.pg.Query(`SELECT error_code FROM platform_runs WHERE account_id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var ec string
		if err := rows.Scan(&ec); err != nil {
			t.Fatal(err)
		}
		n++
		for _, needle := range []string{secret, "token=", "?"} {
			if strings.Contains(ec, needle) {
				t.Fatalf("platform_runs.error_code leaks %q: %q", needle, ec)
			}
		}
		if ec != "http_401" {
			t.Fatalf("platform_runs.error_code = %q, want http_401", ec)
		}
	}
	if n == 0 {
		t.Fatal("no platform_runs recorded")
	}
}

// in-flight 探活与并发 disable 竞争时，探活不得把账号重新启用（issue 5）。
func TestPlatformAccountCheckCannotReviveConcurrentlyDisabled(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")

	arrived := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(arrived) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": []any{}})
	}))
	defer srv.Close()
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "tok"})

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	}()
	<-arrived
	// 探活已发出请求、尚未写回结果时禁用账号。
	if err := s.m.pg.SetPlatformAccountStatus(id, "disabled"); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	status, errCode := accountStatus(t, s, id)
	if status != "disabled" {
		t.Fatalf("in-flight check revived disabled account: %s (err=%s)", status, errCode)
	}
}

// 探活响应与落库只暴露归一码，不出现凭据/URL 查询串。
func TestPlatformAccountTestResponseAndRunsAreRedacted(t *testing.T) {
	t.Setenv("CTF_PLATFORM_ALLOW_LOCAL_BASE", "1")
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	var hits atomic.Int32
	srv := newReadOnlyServer(t, 401, &hits)
	key := newSpecTestAdapter(t, s, tokenAuthSpec(), nil)
	id := newSpecTestAccount(t, s, do, key, "api_token", srv.URL, map[string]string{"api_token": "TOKEN_MARKER_9f3"})

	_, out := do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", id), nil)
	raw, _ := json.Marshal(out)
	for _, needle := range []string{"TOKEN_MARKER_9f3", srv.URL, "?"} {
		if strings.Contains(string(raw), needle) {
			t.Fatalf("响应泄漏 %q: %s", needle, raw)
		}
	}
	status, errCode := accountStatus(t, s, id)
	if status != "error" || errCode != "http_401" {
		t.Fatalf("持久化 = %s/%s", status, errCode)
	}
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM platform_runs WHERE account_id=$1 AND (operation LIKE '%TOKEN_MARKER%' OR error_code LIKE '%TOKEN_MARKER%' OR operation LIKE '%?%' OR error_code LIKE '%?%')`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("platform_runs 含疑似明文: %d", n)
	}
}
