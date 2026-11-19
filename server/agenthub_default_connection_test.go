package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestAgentHubDefaultConnectionPersistenceAndValidation(t *testing.T) {
	s, do := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	create := func(label string) int64 {
		t.Helper()
		code, out := do("POST", "/api/agenthub/connections", map[string]any{
			"label": label, "adapter_kind": "custom-cli", "command": "go version",
		})
		if code != http.StatusOK {
			t.Fatalf("create connection: %d %v", code, out)
		}
		return int64(out["id"].(float64))
	}
	first := create("default-one-" + serverUniqueSuffix())
	second := create("default-two-" + serverUniqueSuffix())

	code, out := do("GET", "/api/agenthub/default-connection", nil)
	if code != http.StatusOK || out["connection_id"] != nil {
		t.Fatalf("initial default: %d %v", code, out)
	}
	code, out = do("PUT", "/api/agenthub/default-connection", map[string]any{"connection_id": first})
	if code != http.StatusOK || int64(out["connection_id"].(float64)) != first {
		t.Fatalf("set default: %d %v", code, out)
	}
	code, out = do("GET", "/api/agenthub/default-connection", nil)
	if code != http.StatusOK || int64(out["connection_id"].(float64)) != first {
		t.Fatalf("persisted default: %d %v", code, out)
	}
	if err := s.m.pg.SetAgentConnectionStatus(first, "disabled"); err != nil {
		t.Fatal(err)
	}
	code, out = do("GET", "/api/agenthub/default-connection", nil)
	if code != http.StatusOK || out["connection_id"] != nil {
		t.Fatalf("disabled default should read null: %d %v", code, out)
	}
	for _, tc := range []struct {
		name string
		id   any
		want int
	}{{"negative", -1, http.StatusBadRequest}, {"missing", 999999999, http.StatusNotFound}, {"disabled", first, http.StatusConflict}} {
		t.Run(tc.name, func(t *testing.T) {
			got, body := do("PUT", "/api/agenthub/default-connection", map[string]any{"connection_id": tc.id})
			if got != tc.want {
				t.Fatalf("PUT returned %d, want %d: %v", got, tc.want, body)
			}
		})
	}
	code, out = do("PUT", "/api/agenthub/default-connection", map[string]any{"connection_id": second})
	if code != http.StatusOK {
		t.Fatalf("replace default: %d %v", code, out)
	}
	code, out = do("PUT", "/api/agenthub/default-connection", map[string]any{"connection_id": nil})
	if code != http.StatusOK || out["connection_id"] != nil {
		t.Fatalf("clear default: %d %v", code, out)
	}
	code, out = do("GET", "/api/agenthub/default-connection", nil)
	if code != http.StatusOK || out["connection_id"] != nil {
		t.Fatalf("cleared default: %d %v", code, out)
	}
	code, out = do("PUT", "/api/agenthub/default-connection", map[string]any{"connection_id": 0})
	if code != http.StatusOK || out["connection_id"] != nil {
		t.Fatalf("zero should clear default: %d %v", code, out)
	}
}

func TestAgentHubDefaultConnectionIsOwnerScoped(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	// 自建 owner：其他用例可能改动共享库中 id=1 的角色，硬编码依赖会让本用例在串行全包下误报。
	owner, err := s.m.pg.CreateUser(db.User{
		Username: "default-owner-" + serverUniqueSuffix(), DisplayName: "default owner", Role: db.RoleOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerToken, err := signJWTFor(s.jwtKey, owner)
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.m.pg.CreateUser(db.User{Username: "default-scope-" + serverUniqueSuffix(), DisplayName: "default scope", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	userToken, err := signJWTFor(s.jwtKey, user)
	if err != nil {
		t.Fatal(err)
	}
	request := func(token string, method string, body any) int {
		t.Helper()
		var req *http.Request
		if body == nil {
			req = httptest.NewRequest(method, "/api/agenthub/default-connection", nil)
		} else {
			encoded, _ := json.Marshal(body)
			req = httptest.NewRequest(method, "/api/agenthub/default-connection", bytes.NewReader(encoded))
		}
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if got := request(ownerToken, http.MethodGet, nil); got != http.StatusOK {
		t.Fatalf("owner GET: %d", got)
	}
	if got := request(userToken, http.MethodGet, nil); got != http.StatusForbidden {
		t.Fatalf("non-owner GET: %d", got)
	}
	if got := request(userToken, http.MethodPut, map[string]any{"connection_id": nil}); got != http.StatusForbidden {
		t.Fatalf("non-owner PUT: %d", got)
	}
	if err := s.m.pg.SetSetting(fmt.Sprintf("agenthub.default_connection.%d", user.ID), "12"); err != nil {
		t.Fatal(err)
	}
}
