package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func traineeToken(t *testing.T, s *Server, taskID string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username:    "trainee-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + serverUniqueSuffix(),
		DisplayName: "trainee", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := mustParseInt64(taskID)
	card, mode, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetTaskChallengeMeta(id, &card, &mode, &u.ID); err != nil {
		t.Fatal(err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestTraineeCheckpointsHideProbe(t *testing.T) {
	s, _ := newCTFTestServer(t)
	hash := flagSHA256("flag{hidden}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: hash},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": hash}}),
		}},
	})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/checkpoints", nil)
	if code != 200 {
		t.Fatalf("checkpoints: %d %v", code, out)
	}
	cps, _ := out["checkpoints"].([]any)
	if len(cps) != 1 {
		t.Fatalf("want 1 checkpoint: %v", out)
	}
	cp := cps[0].(map[string]any)
	if _, leaked := cp["probe"]; leaked {
		t.Fatalf("trainee must not see raw probe: %v", cp)
	}
	if cp["probe_type"] != "flag_match" {
		t.Fatalf("probe_type = %v", cp["probe_type"])
	}
}

func TestTraineeScoreRedactsFlagHash(t *testing.T) {
	s, do := newCTFTestServer(t)
	// 评分要求至少一条 checkpoint（否则 409），这里补一条只为让接口回 200，
	// 断言仍然是「评分响应里的 card 不得出现 flag_hash」。
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{
			Category: "misc", FlagHash: flagSHA256("flag{score}"), ShortestPath: 1,
			VerifiedFlag: "flag{score}", FlagRegex: `flag\{[^}]+\}`, Notes: "参考解法：z3",
		},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
		}},
	})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/score", nil)
	if code != 200 {
		t.Fatalf("score: %d %v", code, out)
	}
	card, ok := out["card"].(map[string]any)
	if !ok {
		t.Fatalf("score response missing card: %v", out)
	}
	if card["category"] != "misc" {
		t.Fatalf("card should keep non-secret fields: %v", card)
	}
	for _, key := range []string{"flag_hash", "verified_flag", "flag_regex", "notes"} {
		if _, leaked := card[key]; leaked {
			t.Fatalf("trainee must not see %s: %v", key, card)
		}
	}

	// 同一份卡片的管理者视角：注释与过滤器可见，flag_hash 永不回显。
	code, out = do("GET", "/api/tasks/"+taskID+"/score", nil)
	if code != 200 {
		t.Fatalf("owner score: %d %v", code, out)
	}
	card = out["card"].(map[string]any)
	if card["notes"] != "参考解法：z3" || card["flag_regex"] != `flag\{[^}]+\}` {
		t.Fatalf("owner score must keep notes/flag_regex: %v", card)
	}
	if card["verified_flag"] != "flag{score}" {
		t.Fatalf("owner score must keep verified_flag: %v", card)
	}
	if _, leaked := card["flag_hash"]; leaked {
		t.Fatalf("owner score must not see flag_hash: %v", card)
	}
}

func TestTraineeRunProbeHidesObserved(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
		Checkpoints: []db.Checkpoint{{
			ID: "c1", Title: "t", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "c1", "type": "file_exists",
				"spec": map[string]any{"path": "no-such-file"}}),
		}},
	})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "POST", "/api/tasks/"+taskID+"/probes/c1/run", map[string]any{})
	if code != 200 {
		t.Fatalf("run probe: %d %v", code, out)
	}
	if out["observed"] != "（探针细节仅 owner / 教练可见）" {
		t.Fatalf("observed leaked to trainee: %v", out["observed"])
	}
	if errText, _ := out["error"].(string); errText != "" {
		t.Fatalf("error leaked to trainee: %q", errText)
	}
}

func TestTraineeCannotMutateFiles(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s, taskID)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("hello"))
	_ = mw.Close()
	r := httptest.NewRequest("POST", "/api/tasks/"+taskID+"/files", &buf)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatalf("trainee upload should be 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTraineeCannotAddScope(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "POST", "/api/tasks/"+taskID+"/scope", map[string]any{
		"kind": "ip", "value": "10.0.0.1", "reason": "test",
	})
	if code != 403 {
		t.Fatalf("trainee scope add should be 403, got %d %v", code, out)
	}
	code, _ = doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/scope", nil)
	if code != 200 {
		t.Fatalf("trainee scope list should stay readable, got %d", code)
	}
}

func TestOwnerCheckpointsKeepProbe(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
		Checkpoints: []db.Checkpoint{{
			ID: "c1", Title: "t", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "c1", "type": "file_exists",
				"spec": map[string]any{"path": "x"}}),
		}},
	})
	code, out := do("GET", "/api/tasks/"+taskID+"/checkpoints", nil)
	if code != 200 {
		t.Fatalf("checkpoints: %d %v", code, out)
	}
	cp := out["checkpoints"].([]any)[0].(map[string]any)
	if _, ok := cp["probe"]; !ok {
		t.Fatalf("owner must keep raw probe: %v", cp)
	}
}

// 保证 redact 后的 JSON 里不出现哈希字面量。
func TestRedactedCardJSONHasNoFlagHash(t *testing.T) {
	card := redactChallengeCard(db.ChallengeCard{
		Category: "web", FlagHash: flagSHA256("flag{x}"), VerifiedFlag: "flag{x}",
	}, false)
	b, _ := json.Marshal(card)
	if strings.Contains(string(b), "flag_hash") || strings.Contains(string(b), "verified_flag") {
		t.Fatalf("redacted card leaks secret fields: %s", b)
	}
}

func TestProbeHistoryRedactsForTrainee(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
		Checkpoints: []db.Checkpoint{{
			ID: "c1", Title: "t", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "c1", "type": "file_exists",
				"spec": map[string]any{"path": "no-such-file"}}),
		}},
	})
	if code, out := do("POST", "/api/tasks/"+taskID+"/probes/c1/run", map[string]any{}); code != 200 {
		t.Fatalf("run probe: %d %v", code, out)
	}

	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/probes", nil)
	if code != 200 {
		t.Fatalf("history: %d %v", code, out)
	}
	rows, _ := out["results"].([]any)
	if len(rows) == 0 {
		t.Fatalf("want probe history: %v", out)
	}
	row := rows[0].(map[string]any)
	if _, leaked := row["observed"]; leaked {
		t.Fatalf("trainee must not see observed: %v", row)
	}
	if _, leaked := row["error"]; leaked {
		t.Fatalf("trainee must not see error: %v", row)
	}

	code, out = do("GET", "/api/tasks/"+taskID+"/probes", nil)
	if code != 200 {
		t.Fatalf("owner history: %d %v", code, out)
	}
	row = out["results"].([]any)[0].(map[string]any)
	if _, ok := row["observed"]; !ok {
		t.Fatalf("owner must keep observed: %v", row)
	}
	if _, ok := row["error"]; !ok {
		t.Fatalf("owner must keep error: %v", row)
	}
}

func TestTraineeCannotDeleteFile(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "DELETE", "/api/tasks/"+taskID+"/files/123", nil)
	if code != 403 {
		t.Fatalf("trainee delete should be 403, got %d %v", code, out)
	}
}
