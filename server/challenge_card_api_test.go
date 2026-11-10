package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestChallengeCardUpdateMerges(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", HintBudget: 3, ConnectionInfo: "http://127.0.0.1:8080"},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"notes": "只改备注"},
	})
	if code != 200 {
		t.Fatalf("merge update: %d %v", code, out)
	}
	card, _ := out["challenge_card"].(map[string]any)
	if card["category"] != "web" || card["hint_budget"] != float64(3) || card["notes"] != "只改备注" {
		t.Fatalf("merge lost fields: %v", card)
	}
}

func TestChallengeCardConnectionImmutable(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{
			Category: "web", HintBudget: 5, ConnectionInfo: "http://127.0.0.1:8080",
		},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"connection_info": "http://127.0.0.1:9090"},
	})
	if code != 409 {
		t.Fatalf("connection change should be 409, got %d %v", code, out)
	}
	// 回传相同地址不算修改，应成功。
	code, out = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"connection_info": "http://127.0.0.1:8080", "notes": "ok"},
	})
	if code != 200 {
		t.Fatalf("same connection should pass, got %d %v", code, out)
	}
}

func TestChallengeCardFlagStoredAsHash(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"flag": "flag{merged_ok}",
	})
	if code != 200 {
		t.Fatalf("set flag: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "merged_ok") {
		t.Fatalf("plaintext flag echoed: %s", raw)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || mode != "solve" || !validFlagHash(card.FlagHash) {
		t.Fatalf("flag hash: %v %+v mode=%q", err, card, mode)
	}
	cps, _ := s.m.pg.ListCheckpoints(mustParseInt64(taskID))
	if len(cps) != 1 || cps[0].ID != "flag" {
		t.Fatalf("auto flag checkpoint missing: %+v", cps)
	}
}

func TestChallengeCardTraineeForbidden(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s)
	code, out := doAs(t, s, tok, "POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"notes": "x"},
	})
	if code != 403 {
		t.Fatalf("trainee update should be 403, got %d %v", code, out)
	}
}

func TestAggregateHidesFlagForTrainee(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "pwn", HintBudget: 4, FlagHash: flagSHA256("flag{agg}")},
	})
	code, out := doAs(t, s, traineeToken(t, s), "GET", "/api/tasks/"+taskID+"/challenge-card", nil)
	if code != 200 {
		t.Fatalf("aggregate: %d %v", code, out)
	}
	if out["can_manage"] != false {
		t.Fatalf("trainee can_manage should be false: %v", out)
	}
	ch, _ := out["challenge"].(map[string]any)
	if _, leaked := ch["flag_hash"]; leaked {
		t.Fatalf("aggregate leaks flag_hash: %v", ch)
	}
	if out["has_flag"] != true {
		t.Fatalf("has_flag should still be true: %v", out)
	}
}
