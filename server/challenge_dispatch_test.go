package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestStartCoachDispatchOnly(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", HintBudget: 3, ConnectionInfo: "http://127.0.0.1:8080"},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/start", map[string]any{"start_engine": false})
	if code != 200 {
		t.Fatalf("coach dispatch: %d %v", code, out)
	}
	if out["started"] != false || out["dispatched"] != true {
		t.Fatalf("unexpected response: %v", out)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || mode != "coach" {
		t.Fatalf("meta: %v mode=%q", err, mode)
	}
	if card.DispatchedAt == "" || card.DispatchedBy != 1 {
		t.Fatalf("dispatch fields not written: %+v", card)
	}
	if s.engine.Started(taskID) {
		t.Fatal("coach dispatch without engine must not start the engine")
	}
}

func TestStartRemoteRequiresAuthorization(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://10.1.2.3:31337"},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/start", map[string]any{"start_engine": false})
	if code != 409 {
		t.Fatalf("remote without auth should be 409, got %d %v", code, out)
	}
	rows, _ := s.m.Assets().ListTaskScope(mustParseInt64(taskID))
	if len(rows) != 0 {
		t.Fatalf("scope must not be written without auth: %+v", rows)
	}
}

func TestStartRemoteRegistersScope(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://10.1.2.3:31337"},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/start", map[string]any{
		"start_engine": false, "target_authorized": true,
	})
	if code != 200 {
		t.Fatalf("authorized dispatch: %d %v", code, out)
	}
	rows, _ := s.m.Assets().ListTaskScope(mustParseInt64(taskID))
	if len(rows) != 1 || rows[0].Kind != "ip" {
		t.Fatalf("scope row = %+v", rows)
	}
}

func TestStartRejectsNonChallengeTask(t *testing.T) {
	s, do := newCTFTestServer(t)
	task, err := s.m.CreateTask("pentest", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(mustParseInt64(task.ID)) })
	_ = s.m.pg.SetTaskChallengeMeta(mustParseInt64(task.ID), nil, strPtr("pentest"), int64Ptr(1))
	code, out := do("POST", "/api/tasks/"+task.ID+"/start", map[string]any{"start_engine": false})
	if code != 409 {
		t.Fatalf("pentest start should be 409, got %d %v", code, out)
	}
}

func strPtr(s string) *string { return &s }
func int64Ptr(n int64) *int64 { return &n }

// doAs 供本文件与后续 challenge_redact_test.go 复用（同一包内只定义一次）。
func doAs(t *testing.T, s *Server, tok, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(string(payload)))
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}
