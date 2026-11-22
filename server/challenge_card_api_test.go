package server

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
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
	want := flagSHA256("flag{merged_ok}")
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || mode != "solve" || card.FlagHash != want {
		t.Fatalf("flag hash: %v %+v mode=%q", err, card, mode)
	}
	cps, _ := s.m.pg.ListCheckpoints(mustParseInt64(taskID))
	if len(cps) != 1 || cps[0].ID != "flag" {
		t.Fatalf("auto flag checkpoint missing: %+v", cps)
	}
	p, perr := probe.Parse(cps[0].Probe)
	if perr != nil || p.Spec["expected_sha256"] != want {
		t.Fatalf("flag checkpoint spec: %v %+v", perr, p.Spec)
	}
}

func TestChallengeCardTraineeForbidden(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"notes": "x"},
	})
	if code != 403 {
		t.Fatalf("trainee update should be 403, got %d %v", code, out)
	}
}

func TestAggregateHidesFlagForTrainee(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{
			Category: "pwn", HintBudget: 4, FlagHash: flagSHA256("flag{agg}"),
			VerifiedFlag: "flag{agg}", FlagRegex: `flag\{[^}]+\}`,
			Notes: "参考解法：sqlmap",
		},
	})
	tok := traineeToken(t, s, taskID)
	code, out := doAs(t, s, tok, "GET", "/api/tasks/"+taskID+"/challenge-card", nil)
	if code != 200 {
		t.Fatalf("aggregate: %d %v", code, out)
	}
	if out["can_manage"] != false {
		t.Fatalf("trainee can_manage should be false: %v", out)
	}
	ch, ok := out["challenge"].(map[string]any)
	if !ok {
		t.Fatalf("missing challenge object: %v", out)
	}
	for _, key := range []string{"flag_hash", "verified_flag", "flag_regex", "notes"} {
		if _, leaked := ch[key]; leaked {
			t.Fatalf("aggregate leaks %s to trainee: %v", key, ch)
		}
	}
	if out["has_flag"] != true {
		t.Fatalf("has_flag should still be true: %v", out)
	}

	// spec §5.3：管理者仍能看到解法备注与过滤器，但 flag_hash 对谁都不回显。
	code, out = do("GET", "/api/tasks/"+taskID+"/challenge-card", nil)
	if code != 200 {
		t.Fatalf("owner aggregate: %d %v", code, out)
	}
	ownerCard, _ := out["challenge"].(map[string]any)
	if ownerCard["notes"] != "参考解法：sqlmap" || ownerCard["flag_regex"] != `flag\{[^}]+\}` {
		t.Fatalf("owner must keep notes/flag_regex: %v", ownerCard)
	}
	if ownerCard["verified_flag"] != "flag{agg}" {
		t.Fatalf("owner must keep verified_flag: %v", ownerCard)
	}
	if _, leaked := ownerCard["flag_hash"]; leaked {
		t.Fatalf("owner must not see flag_hash: %v", ownerCard)
	}
}

func TestChallengeCardReflagRewritesProbe(t *testing.T) {
	s, do := newCTFTestServer(t)
	first := flagSHA256("flag{first}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: first},
		Checkpoints: []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": "flag_match",
				"spec": map[string]any{"expected_sha256": first}}),
		}},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{"flag": "flag{second}"})
	if code != 200 {
		t.Fatalf("reflag: %d %v", code, out)
	}
	want := flagSHA256("flag{second}")
	cps, err := s.m.pg.ListCheckpoints(mustParseInt64(taskID))
	if err != nil || len(cps) != 1 {
		t.Fatalf("checkpoints: %v %+v", err, cps)
	}
	p, err := probe.Parse(cps[0].Probe)
	if err != nil || p.Spec["expected_sha256"] != want {
		t.Fatalf("expected_sha256 not rewritten: %v %+v", err, p.Spec)
	}
}

func TestChallengeCardSameFlagKeepsVerifiedFlag(t *testing.T) {
	s, do := newCTFTestServer(t)
	hash := flagSHA256("flag{keep}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", FlagHash: hash, VerifiedFlag: "flag{keep}"},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{"flag": "flag{keep}"})
	if code != 200 {
		t.Fatalf("same flag: %d %v", code, out)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != "flag{keep}" {
		t.Fatalf("verified_flag wiped on no-op: %v %+v", err, card)
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{"flag": "flag{other}"})
	if code != 200 {
		t.Fatalf("new flag: %d %v", code, out)
	}
	card, _, _, err = s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != "" {
		t.Fatalf("verified_flag should clear on real change: %v %+v", err, card)
	}
}

// 整卡写回不得抹掉并发派发写入的 dispatched_at：锁内串行化后，
// 无论 start 与卡片编辑谁先执行，最终都必须留下派发状态。
func TestConcurrentDispatchAndCardEditKeepsDispatched(t *testing.T) {
	s, do := newCTFTestServer(t)
	for i := 0; i < 6; i++ {
		taskID := seedChallenge(t, s, seedOpts{
			Mode: "coach",
			Card: db.ChallengeCard{Category: "web", ConnectionInfo: "http://127.0.0.1:8080"},
		})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			// 并发下返回码不作断言，最终以 DB 里的派发状态为准。
			do("POST", "/api/tasks/"+taskID+"/start", map[string]any{"start_engine": false})
		}()
		go func() {
			defer wg.Done()
			do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
				"challenge_card": map[string]any{"notes": "concurrent"},
			})
		}()
		wg.Wait()

		code, out := do("GET", "/api/tasks/"+taskID+"/challenge-card", nil)
		if code != 200 {
			t.Fatalf("iter %d aggregate: %d %v", i, code, out)
		}
		ch, _ := out["challenge"].(map[string]any)
		if ts, _ := ch["dispatched_at"].(string); ts == "" {
			t.Fatalf("iter %d lost dispatched_at after concurrent card edit: %v", i, ch)
		}
	}
}

func TestChallengeCardPentestRejectsFlag(t *testing.T) {
	s, do := newCTFTestServer(t)
	task, err := s.m.CreateTask("pentest", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(mustParseInt64(task.ID)) })
	_ = s.m.pg.SetTaskChallengeMeta(mustParseInt64(task.ID), nil, strPtr("pentest"), int64Ptr(1))
	code, out := do("POST", "/api/tasks/"+task.ID+"/challenge-card", map[string]any{"flag": "flag{x}"})
	if code != 400 {
		t.Fatalf("pentest flag should be 400, got %d %v", code, out)
	}
	if card, _, _, _ := s.m.pg.TaskChallengeMeta(mustParseInt64(task.ID)); card.FlagHash != "" {
		t.Fatalf("pentest flag must not be written: %+v", card)
	}
}
