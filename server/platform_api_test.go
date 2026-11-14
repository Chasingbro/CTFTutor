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
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func serverUniqueSuffix() string { return strconv.FormatInt(time.Now().UnixNano(), 10) }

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
