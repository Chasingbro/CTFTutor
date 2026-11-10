package server

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseOneChallengeNativeFields(t *testing.T) {
	hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	raw := []byte(`{
		"id":"web-1","name":"示例","category":"Web","difficulty":"hard",
		"hint_mode":"hints-only","flag_hash":"` + hash + `",
		"checkpoints":[{"id":"c1","title":"入口","weight":1}]
	}`)
	p, err := parseOneChallenge(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p.Difficulty != "hard" || p.HintMode != "hints-only" || p.FlagHash != hash {
		t.Fatalf("native fields lost: %+v", p)
	}
}

func TestParseOneChallengeWarnsBadFlagHash(t *testing.T) {
	raw := []byte(`{"id":"x","name":"n","category":"web","flag_hash":"flag{plain"}`)
	p, err := parseOneChallenge(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p.FlagHash != "" {
		t.Fatalf("invalid hash must be dropped: %+v", p)
	}
	if len(p.Warnings) == 0 {
		t.Fatal("invalid hash must produce a warning")
	}
}

func TestCommitImportWritesChallengeFields(t *testing.T) {
	s, do := newCTFTestServer(t)
	hash := flagSHA256("flag{imported}")
	code, out := do("POST", "/api/challenges/import/commit", map[string]any{
		"mode": "coach",
		"challenges": []map[string]any{{
			"name": "imp-1", "category": "web", "description": "题面",
			"connection_info": "http://127.0.0.1:32768",
			"hint_budget":     4, "flag_hash": hash, "hint_mode": "competition",
			"checkpoints": []map[string]any{{"id": "c1", "title": "入口", "weight": 1}},
			"source":      "challenge_card",
		}},
	})
	if code != 201 {
		t.Fatalf("commit: %d %v", code, out)
	}
	created, _ := out["created"].([]any)
	if len(created) != 1 {
		t.Fatalf("created: %v", out)
	}
	// commit 响应走 JSON 解码，数字一律是 float64；不能直接断言 string。
	rawID, ok := created[0].(map[string]any)["task_id"].(float64)
	if !ok {
		t.Fatalf("task_id is not a JSON number: %v", created[0])
	}
	taskID := int64(rawID)
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(taskID) })

	task, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || !strings.HasPrefix(task.Description, "[靶机地址] http://127.0.0.1:32768") {
		t.Fatalf("target block missing: %+v", task)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || mode != "coach" || card.HintMode != "competition" || card.FlagHash != hash {
		t.Fatalf("card: %v %+v mode=%q", err, card, mode)
	}
	cps, _ := s.m.pg.ListCheckpoints(taskID)
	if len(cps) != 2 {
		t.Fatalf("expected c1 + auto flag checkpoint: %+v", cps)
	}
	if s.engine.Started(strconv.FormatInt(taskID, 10)) {
		t.Fatal("import commit must stay save-only")
	}
}
