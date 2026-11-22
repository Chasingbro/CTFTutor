package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"golang.org/x/crypto/bcrypt"
)

func TestQueryTokenOnlyForSSE(t *testing.T) {
	paths := []string{"/api/logs/stream", "/api/exploration/activity/stream", "/api/side-questions/7/events", "/api/tasks", "/api/update/stream", "/api/side-questions//events", "/api/side-questions/a/b/events", "/api/side-questions/a%2Fb/events", "/api/side-questions/7/events/", "/api/logs/stream/"}
	for i, path := range paths {
		for _, method := range []string{"GET", "HEAD", "POST", "PATCH", "DELETE", "PUT", "OPTIONS"} {
			t.Run(method+path, func(t *testing.T) {
				r := httptest.NewRequest(method, path+"?token=query", nil)
				want := ""
				if i < 3 && method == "GET" {
					want = "query"
				}
				if got := extractToken(r); got != want {
					t.Errorf("query token accepted=%v, want %v", got != "", want != "")
				}
				r.AddCookie(&http.Cookie{Name: "artex_token", Value: "cookie"})
				if extractToken(r) != "cookie" {
					t.Error("cookie must precede query")
				}
				r.Header.Set("Authorization", "Bearer header")
				if extractToken(r) != "header" {
					t.Error("header must precede cookie")
				}
			})
		}
	}
}

func TestAuthMeNilStore(t *testing.T) {
	for _, m := range []*Manager{nil, {}} {
		name := "nil-manager"
		if m != nil {
			name = "nil-store"
		}
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() != nil {
					t.Error("authMe panicked without store")
				}
			}()
			s := &Server{m: m, jwtKey: []byte("session-test-key-not-a-real-secret")}
			tok, err := signJWT(s.jwtKey)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("GET", "/api/auth/me", nil)
			r.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			s.authMe(w, r)
			if w.Code != 503 {
				t.Errorf("status=%d want 503", w.Code)
			}
		})
	}
}

func sessionUser(t *testing.T, s *Server, role string) (*db.User, string) {
	t.Helper()
	hash, err := bcryptHash("oldpass123")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.m.pg.CreateUser(db.User{Username: "session-" + t.Name() + "-" + serverUniqueSuffix(), DisplayName: "session", PassHash: hash, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, u.ID); err != nil {
			t.Errorf("cleanup session user: %v", err)
		}
	})
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return u, tok
}

func TestRoleFromDB(t *testing.T) {
	s, _ := newCTFTestServer(t)
	u, tok := sessionUser(t, s, db.RoleOwner)
	check := func(want int) {
		t.Helper()
		h := s.requireAuth(s.ownerOnly(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		r := httptest.NewRequest("GET", "/api/session-test", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("owner gate=%d want %d", w.Code, want)
		}
	}
	check(204)
	role := db.RoleTrainee
	if _, err := s.m.pg.UpdateUser(u.ID, db.UserPatch{Role: &role}); err != nil {
		t.Fatal(err)
	}
	check(403)
	code, out := doAs(t, s, tok, "GET", "/api/auth/me", nil)
	if code != 200 {
		t.Fatalf("me status=%d", code)
	}
	if out["user"].(map[string]any)["role"] != db.RoleTrainee {
		t.Error("me must return database role")
	}
}

func TestSelfPasswordChangeRequiresOld(t *testing.T) {
	for _, role := range []string{db.RoleTrainee, db.RoleOwner} {
		t.Run(role, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			u, tok := sessionUser(t, s, role)
			for _, tc := range []struct {
				name, old string
				want      int
			}{{"missing", "", 403}, {"wrong", "wrong", 403}, {"correct", "oldpass123", 200}} {
				t.Run(tc.name, func(t *testing.T) {
					code, _ := doAs(t, s, tok, "PATCH", fmt.Sprintf("/api/users/%d", u.ID), map[string]any{"password": "newpass456", "old_password": tc.old})
					if code != tc.want {
						t.Errorf("status=%d want %d", code, tc.want)
					}
					got, err := s.m.pg.GetUser(u.ID)
					if err != nil {
						t.Fatal(err)
					}
					want := "oldpass123"
					if tc.want == 200 {
						want = "newpass456"
					}
					if bcrypt.CompareHashAndPassword([]byte(got.PassHash), []byte(want)) != nil {
						t.Error("unexpected persisted password")
					}
				})
			}
		})
	}
}

func TestOwnerResetOtherPassword(t *testing.T) {
	s, do := newCTFTestServer(t)
	u, _ := sessionUser(t, s, db.RoleTrainee)
	code, _ := do("PATCH", fmt.Sprintf("/api/users/%d", u.ID), map[string]any{"password": "newpass456"})
	if code != 200 {
		t.Fatalf("reset status=%d", code)
	}
	got, err := s.m.pg.GetUser(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(got.PassHash), []byte("newpass456")) != nil {
		t.Error("reset not persisted")
	}
}

func TestDisabledSelfService(t *testing.T) {
	s, _ := newCTFTestServer(t)
	u, tok := sessionUser(t, s, db.RoleTrainee)
	disabled := true
	if _, err := s.m.pg.UpdateUser(u.ID, db.UserPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{{"GET", "/api/auth/me", nil}, {"POST", "/api/auth/change-password", map[string]any{"old_password": "oldpass123", "new_password": "newpass456"}}} {
		t.Run(tc.path, func(t *testing.T) {
			code, _ := doAs(t, s, tok, tc.method, tc.path, tc.body)
			if code != 401 {
				t.Errorf("disabled status=%d want 401", code)
			}
		})
	}
	got, err := s.m.pg.GetUser(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(got.PassHash), []byte("oldpass123")) != nil {
		t.Error("disabled account password changed")
	}
}

func TestLastOwnerGuard(t *testing.T) {
	s, do := newCTFTestServer(t)
	// Other tests may have left enabled owners in this exclusive test database.
	users, err := s.m.pg.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.ID != 1 && u.Role == db.RoleOwner && !u.Disabled {
			id := u.ID
			t.Cleanup(func() {
				disabled := false
				if _, err := s.m.pg.UpdateUser(id, db.UserPatch{Disabled: &disabled}); err != nil {
					t.Errorf("restore owner %d: %v", id, err)
				}
			})
			disabled := true
			if _, err := s.m.pg.UpdateUser(u.ID, db.UserPatch{Disabled: &disabled}); err != nil {
				t.Fatal(err)
			}
		}
	}
	trainee, _ := sessionUser(t, s, db.RoleTrainee)
	owner, _ := sessionUser(t, s, db.RoleOwner)
	disabled := true
	if _, err := s.m.pg.UpdateUser(owner.ID, db.UserPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   int64
		body any
		want int
	}{
		{"trainee-role", trainee.ID, map[string]any{"role": "trainee"}, 200},
		{"trainee-disable", trainee.ID, map[string]any{"disabled": true}, 200},
		{"disabled-owner", owner.ID, map[string]any{"role": "coach"}, 200},
		{"last-owner-demote", 1, map[string]any{"role": "coach"}, 409},
		{"last-owner-disable", 1, map[string]any{"disabled": true}, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := do("PATCH", fmt.Sprintf("/api/users/%d", tc.id), tc.body)
			if code != tc.want {
				t.Errorf("status=%d want %d", code, tc.want)
			}
		})
	}
	remaining, err := s.m.pg.GetUser(1)
	if err != nil {
		t.Fatal(err)
	}
	if remaining == nil || remaining.Role != db.RoleOwner || remaining.Disabled {
		t.Fatal("last enabled owner must remain unchanged")
	}
	another, _ := sessionUser(t, s, db.RoleOwner)
	code, _ := do("PATCH", fmt.Sprintf("/api/users/%d", another.ID), map[string]any{"role": "coach"})
	if code != 200 {
		t.Errorf("one of two owners demotion=%d want 200", code)
	}
}
