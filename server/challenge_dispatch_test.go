package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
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

func TestStartTraineeNotFound(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://127.0.0.1:8080"},
	})
	// spec §5.2：可见但非管理者的学员拿不到 403，而是与不存在同样的 404。
	code, out := doAs(t, s, traineeToken(t, s, taskID), "POST", "/api/tasks/"+taskID+"/start", map[string]any{"start_engine": false})
	if code != 404 {
		t.Fatalf("trainee start should be 404, got %d %v", code, out)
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

func TestCreateChallengeDeferStart(t *testing.T) {
	s, do := newCTFTestServer(t)
	code, out := do("POST", "/api/tasks", map[string]any{
		"name": "web-dispatch", "description": "SSRF 题面", "goal": "拿到 flag",
		"mode": "solve", "defer_start": true,
		"challenge_card": map[string]any{
			"category": "web", "difficulty": "easy",
			"connection_info": "http://127.0.0.1:32768",
		},
		"flag": "flag{dispatch_ok}",
	})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := mustParseInt64(out["id"].(string))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })

	task, ok := s.m.Task(out["id"].(string))
	if !ok {
		t.Fatal("task not registered")
	}
	if !strings.HasPrefix(task.Description, "[靶机地址] http://127.0.0.1:32768") {
		t.Fatalf("target block missing: %q", task.Description)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil || mode != "solve" {
		t.Fatalf("meta: %v mode=%q", err, mode)
	}
	if !validFlagHash(card.FlagHash) || strings.Contains(card.FlagHash, "dispatch_ok") {
		t.Fatalf("flag must be stored as hash only: %+v", card)
	}
	cps, err := s.m.pg.ListCheckpoints(id)
	if err != nil || len(cps) != 1 || cps[0].ID != "flag" {
		t.Fatalf("auto flag checkpoint: %v %+v", err, cps)
	}
}

func TestCreateRejectsBadModeBeforeWrite(t *testing.T) {
	_, do := newCTFTestServer(t)
	code, out := do("POST", "/api/tasks", map[string]any{
		"description": "x", "goal": "y", "mode": "nope",
	})
	if code != 400 {
		t.Fatalf("bad mode should be 400, got %d %v", code, out)
	}
}

func TestCreateRemoteNeedsAuthWhenStarting(t *testing.T) {
	_, do := newCTFTestServer(t)
	code, out := do("POST", "/api/tasks", map[string]any{
		"description": "x", "goal": "y", "mode": "solve", "defer_start": false,
		"challenge_card": map[string]any{
			"category": "web", "connection_info": "http://10.9.8.7:31337",
		},
	})
	if code != 400 {
		t.Fatalf("remote start without auth should be 400, got %d %v", code, out)
	}
}

// 未授权的远程靶机在 defer_start 建题时也必须零 scope 写入：
// 否则 start 端「scope 已覆盖」会直接放行，绕过 target_authorized。
func TestCreateRemoteDeferredWritesNoScope(t *testing.T) {
	s, do := newCTFTestServer(t)
	code, out := do("POST", "/api/tasks", map[string]any{
		"description": "x", "goal": "y", "mode": "solve", "defer_start": true,
		"challenge_card": map[string]any{
			"category": "web", "connection_info": "http://10.9.8.7:31337",
		},
	})
	if code != 201 {
		t.Fatalf("deferred remote create: %d %v", code, out)
	}
	id := mustParseInt64(out["id"].(string))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })
	rows, _ := s.m.Assets().ListTaskScope(id)
	if len(rows) != 0 {
		t.Fatalf("unauthorized remote must not get scope: %+v", rows)
	}
}

func TestCreateCoachHintMode(t *testing.T) {
	s, do := newCTFTestServer(t)
	code, out := do("POST", "/api/tasks", map[string]any{
		"description": "x", "goal": "y", "mode": "coach", "defer_start": true,
		"challenge_card": map[string]any{
			"category": "pwn", "hint_mode": "hints-only", "connection_info": "http://127.0.0.1:9000",
		},
	})
	if code != 201 {
		t.Fatalf("coach create: %d %v", code, out)
	}
	id := mustParseInt64(out["id"].(string))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })
	card, _, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil || card.HintMode != "hints-only" {
		t.Fatalf("hint_mode = %q err=%v", card.HintMode, err)
	}
}

func TestCreateRejectsHintModeOutsideCoach(t *testing.T) {
	_, do := newCTFTestServer(t)
	for _, hm := range []string{"teaching", "competition"} {
		code, out := do("POST", "/api/tasks", map[string]any{
			"description": "x", "goal": "y", "mode": "solve", "defer_start": true,
			"challenge_card": map[string]any{"category": "web", "hint_mode": hm},
		})
		if code != 400 {
			t.Fatalf("hint_mode=%s outside coach should be 400, got %d %v", hm, code, out)
		}
	}
}
