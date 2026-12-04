package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

var serverSuffixSequence atomic.Uint64

func serverUniqueSuffix() string {
	return strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + strconv.FormatUint(serverSuffixSequence.Add(1), 10)
}

// seedPlatformKey 在测试 keyDir 预置主密钥：测试库可能已有账号行，
// 缺省会触发「有账号但无密钥」保护（那是生产正确行为）。
func seedPlatformKey(t *testing.T, s *Server) {
	t.Helper()
	dir := filepath.Join(s.keyDir, "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformDisabledByDefault(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("platform.enabled", "0"); err != nil {
		t.Fatal(err)
	}
	code, _ := do("GET", "/api/platform/accounts", nil)
	if code != 503 {
		t.Fatalf("platform.enabled=0 must 503, got %d", code)
	}
	code, _ = do("POST", "/api/platform/accounts", map[string]any{"label": "x", "identity_kind": "agent", "token": "t"})
	if code != 503 {
		t.Fatalf("create while disabled must 503, got %d", code)
	}
}

func TestAccountCreateEncryptsAndNeverEchoes(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "main-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok-secret-123",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "tok-secret-123") {
		t.Fatal("token echoed in response")
	}
	code, list := do("GET", "/api/platform/accounts", nil)
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	raw, _ = json.Marshal(list)
	if strings.Contains(string(raw), "tok-secret-123") || strings.Contains(string(raw), "credential_enc") {
		t.Fatalf("list must not leak token/ciphertext: %s", raw)
	}
	id := int64(out["id"].(float64))
	a, err := s.m.pg.PlatformAccountByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.CredentialEnc, "v1:") || strings.Contains(a.CredentialEnc, "tok-secret-123") {
		t.Fatalf("credential not encrypted at rest: %q", a.CredentialEnc)
	}
	box, err := s.platformBox()
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := box.Decrypt(a.CredentialEnc); err != nil || tok != "tok-secret-123" {
		t.Fatalf("decrypt roundtrip: %q %v", tok, err)
	}
}

func TestAccountProbeAgentAndPAT(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/open/v1/user/agent/me/":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"scopes": []string{"practice:read"}, "allowed_tools": []string{"submit"},
				"quotas": map[string]any{"max_environments": 1},
			}})
		case "/api/open/v1/user/profile/":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"username": "u"}})
		case "/api/open/v1/user/practice/":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"items": []any{}, "total": 0}})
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
	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", agentID), nil)
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("agent probe: %d %v", code, out)
	}

	code, out = do("POST", "/api/platform/accounts", map[string]any{
		"label": "pat-" + serverUniqueSuffix(), "identity_kind": "pat", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create pat: %d %v", code, out)
	}
	patID := int64(out["id"].(float64))
	code, out = do("POST", fmt.Sprintf("/api/platform/accounts/%d/test", patID), nil)
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("pat probe: %d %v", code, out)
	}
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM platform_runs WHERE account_id=$1`, agentID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("agent runs=%d err=%v", n, err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM platform_runs WHERE account_id=$1`, patID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("pat runs=%d err=%v", n, err)
	}
}

func TestAccountOwnerOnly(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	u, err := s.m.pg.CreateUser(db.User{Username: "trainee-" + serverUniqueSuffix(), DisplayName: "t", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signJWTFor(s.jwtKey, &db.User{ID: u.ID, Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/platform/accounts", strings.NewReader(`{"label":"x","identity_kind":"agent","token":"t"}`))
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatalf("trainee create account: %d", rec.Code)
	}
}

func fakeCTF2Preview(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/open/v1/user/practice/g1/challenges/c1/":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"id": "c1", "name": "Blockchain 题", "category": "Blockchain", "difficulty": "简单",
				"flag_completion_mode": "all", "has_container": true, "requires_running_target_for_submit": true,
				"sub_flags": []map[string]any{{"id": "sf1", "index": 1, "points": 10, "is_solved": false, "earned_points": 0}},
				"files":     []map[string]any{},
			}})
		case r.URL.Path == "/api/open/v1/user/practice/g1/challenges/":
			if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("limit") != "100" {
				t.Errorf("pagination not passed: %v", r.URL.Query())
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"items": []any{}, "page": 2, "page_size": 100, "total": 250, "total_page": 3,
			}})
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestPreviewWritesLedgerAndPendsUnknown(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	if err := s.m.pg.SetSetting("platform.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetSetting("platform.pull_enabled", "1"); err != nil {
		t.Fatal(err)
	}
	fake := fakeCTF2Preview(t)
	defer fake.Close()
	s.platformBase = fake.URL
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "pull-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	acctID := int64(out["id"].(float64))
	code, out = do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": acctID, "ground": "g1", "challenge_ids": []string{"c1"},
	})
	if code != 200 {
		t.Fatalf("preview: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%v", out)
	}
	it := items[0].(map[string]any)
	if it["status"] != "pending" {
		t.Fatalf("unknown category must pend: %v", it)
	}
	var status string
	var n int
	if err := s.m.pg.QueryRow(`SELECT alignment_status FROM platform_challenges WHERE challenge_id='c1' AND account_id=$1`, acctID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" {
		t.Fatalf("ledger status=%s", status)
	}
	// 幂等：同 payload 再 preview 不新增行
	code, _ = do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": acctID, "ground": "g1", "challenge_ids": []string{"c1"},
	})
	if code != 200 {
		t.Fatal(code)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM platform_challenges WHERE challenge_id='c1' AND account_id=$1`, acctID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("preview not idempotent: n=%d err=%v", n, err)
	}
	// override 后预览变 aligned（应用在返回与账本写入上）
	key := fmt.Sprintf("ctf2:%d:practice:g1:c1", acctID)
	code, out = do("POST", "/api/platform/pull/preview", map[string]any{
		"account_id": acctID, "ground": "g1", "challenge_ids": []string{"c1"},
		"overrides": map[string]map[string]string{key: {"category": "web"}},
	})
	if code != 200 {
		t.Fatalf("override preview: %d %v", code, out)
	}
	items, _ = out["items"].([]any)
	if items[0].(map[string]any)["status"] != "aligned" {
		t.Fatalf("override must align: %v", items[0])
	}
}

func TestChallengeListPaginationPassthrough(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.pull_enabled", "1")
	fake := fakeCTF2Preview(t)
	defer fake.Close()
	s.platformBase = fake.URL
	code, out := do("POST", "/api/platform/accounts", map[string]any{
		"label": "page-" + serverUniqueSuffix(), "identity_kind": "agent", "token": "tok",
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	acctID := int64(out["id"].(float64))
	code, out = do("GET", fmt.Sprintf("/api/platform/accounts/%d/practice/g1/challenges?page=2&limit=100", acctID), nil)
	if code != 200 || out["total"] != float64(250) || out["total_page"] != float64(3) {
		t.Fatalf("pagination passthrough: %d %v", code, out)
	}
}

func TestNormalizeToken(t *testing.T) {
	cases := map[string]string{
		"ctf2_abc":                   "ctf2_abc",
		"Bearer ctf2_abc":            "ctf2_abc",
		"CTF2_AGENT_TOKEN: ctf2_abc": "ctf2_abc",
		"  环境变量：CTF2_AGENT_TOKEN: ctf2_abc \n": "ctf2_abc",
		"\"ctf2_abc\"": "ctf2_abc",
	}
	for raw, want := range cases {
		if got := normalizeToken(raw); got != want {
			t.Errorf("%q => %q, want %q", raw, got, want)
		}
	}
}
