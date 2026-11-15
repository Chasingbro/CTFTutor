package ctf2

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAgentMeAndErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing bearer")
		}
		switch r.URL.Path {
		case "/api/open/v1/user/agent/me/":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"scopes": []string{"practice:read"}, "allowed_tools": []string{"submit"},
				"quotas": map[string]any{"max_environments": 1},
			}})
		case "/api/open/v1/user/practice/g/challenges/c/submit/":
			w.WriteHeader(429)
			json.NewEncoder(w).Encode(map[string]any{"code": "submission_cooldown", "message": "cool down", "retryable": true, "retry_after_ms": 30000})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	me, err := c.AgentMe(context.Background())
	if err != nil || len(me.Scopes) != 1 {
		t.Fatalf("me=%+v err=%v", me, err)
	}
	_, err = c.SubmitFlag(context.Background(), "g", "c", "flag{x}", "")
	var ae *APIError
	if err == nil || !errors.As(err, &ae) || ae.Code != "submission_cooldown" || !ae.Retryable || ae.RetryAfterMs != 30000 || ae.HTTPStatus != 429 {
		t.Fatalf("error mapping wrong: %#v", err)
	}
}

func TestSubmitSendsConfirmationConstTrue(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"accepted": true, "submission_id": "s1", "attempt": 1, "is_solved": true,
		}})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	res, err := c.SubmitFlag(context.Background(), "g", "c", "flag{x}", "sub1")
	if err != nil || !res.Accepted || res.SubmissionID != "s1" {
		t.Fatalf("%+v %v", res, err)
	}
	if body["confirmation"] != true || body["flag"] != "flag{x}" || body["sub_flag_id"] != "sub1" {
		t.Fatalf("submit body wrong: %v", body)
	}
}

func TestChallengeDetailFlexFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"id": "c1", "name": "Web101",
			"category":             "Web",
			"difficulty":           map[string]any{"name": "简单"},
			"flag_completion_mode": "all",
			"has_container":        true, "requires_running_target_for_submit": true,
			"sub_flags": []map[string]any{
				{"id": "sf1", "index": 1, "points": 10, "is_solved": false, "earned_points": 0},
			},
			"files": []map[string]any{{"id": "f1", "name": "a.zip", "size": 10}},
		}})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	ch, err := c.ChallengeDetail(context.Background(), "g", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Name != "Web101" || ch.Category.String() != "Web" || ch.Difficulty.String() != "简单" {
		t.Fatalf("flex decode wrong: %+v", ch)
	}
	if len(ch.SubFlags) != 1 || ch.SubFlags[0].ID != "sf1" || !ch.HasContainer {
		t.Fatalf("detail fields wrong: %+v", ch)
	}
	if ch.EffectiveSubmissionType() != "flag" {
		t.Fatalf("missing submission_type must default to flag, got %q", ch.EffectiveSubmissionType())
	}
}

func TestPaginationPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("page") != "2" || q.Get("limit") != "100" || q.Get("unsolved_only") != "true" {
			t.Errorf("query not passed through: %v", q)
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"items": []any{}, "page": 2, "page_size": 100, "total": 250, "total_page": 3,
		}})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	pg, err := c.PracticeChallenges(context.Background(), "g", ChallengeQuery{Page: 2, Limit: 100, UnsolvedOnly: true})
	if err != nil || pg.Total != 250 || pg.TotalPage != 3 {
		t.Fatalf("%+v %v", pg, err)
	}
}

func TestNestedErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "TOKEN_EXPIRED", "hint": "ask the owner for a new Agent token"}, "success": false})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client())
	_, err := c.AgentMe(context.Background())
	var ae *APIError
	if err == nil || !errors.As(err, &ae) || ae.Code != "TOKEN_EXPIRED" {
		t.Fatalf("nested envelope not mapped: %#v", err)
	}
}

func TestPATHeader(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-CTF2-API-Key")
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", srv.Client()).AsPAT()
	if _, err := c.AgentMe(context.Background()); err != nil || gotKey != "tok" {
		t.Fatalf("PAT header: %q err=%v", gotKey, err)
	}
}

func TestEnvironmentObjectURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"environment_id": "env1", "status": "running", "access_ready": true,
			"access_urls": []any{
				map[string]any{"type": "nc", "url": "abc.tcp-ctf2.dasctf.com:9999", "nc_ssl": true},
			},
		}})
	}))
	defer srv.Close()
	env, err := New(srv.URL, "tok", srv.Client()).EnvGet(context.Background(), "g", "c")
	if err != nil || len(env.AccessURLs) != 1 || env.AccessURLs[0].URL != "abc.tcp-ctf2.dasctf.com:9999" || !env.AccessURLs[0].NCSsl {
		t.Fatalf("object urls not parsed: %+v err=%v", env, err)
	}
	if got := env.URLStrings(); len(got) != 1 || got[0] != "abc.tcp-ctf2.dasctf.com:9999" {
		t.Fatalf("URLStrings=%v", got)
	}
}
