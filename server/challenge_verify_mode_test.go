package server

import (
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

func TestValidTaskModeRejectsRetiredMode(t *testing.T) {
	for _, mode := range []string{"solve", "coach"} {
		if !validTaskMode(mode) {
			t.Errorf("valid task mode %q was rejected", mode)
		}
	}
	for _, mode := range []string{"pentest", "", "unknown"} {
		if validTaskMode(mode) {
			t.Errorf("unsupported task mode %q was accepted", mode)
		}
	}
}

// 验证方式只有 manual / auto 两种取值；auto 仅 solve 模式允许，
// 其余模式一律退回 manual（显式传 auto 报错）。
func TestNormalizeVerifyMode(t *testing.T) {
	cases := []struct {
		mode    string
		in      string
		want    string
		wantErr bool
	}{
		{"solve", "", verifyModeManual, false},
		{"solve", "manual", verifyModeManual, false},
		{"solve", "auto", verifyModeAuto, false},
		{"coach", "", verifyModeManual, false},
		{"coach", "manual", verifyModeManual, false},
		{"coach", "auto", "", true},
		{"pentest", "auto", "", true},
		{"solve", "bogus", "", true},
	}
	for _, c := range cases {
		got, err := normalizeVerifyMode(c.mode, c.in)
		if c.wantErr {
			if err == nil {
				t.Fatalf("normalizeVerifyMode(%q, %q) should fail", c.mode, c.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("normalizeVerifyMode(%q, %q): %v", c.mode, c.in, err)
		}
		if got != c.want {
			t.Fatalf("normalizeVerifyMode(%q, %q) = %q, want %q", c.mode, c.in, got, c.want)
		}
	}
}

// 建题未填 verify_mode 时接口应回调成 manual，旧题目不需要迁移。
func TestChallengeCardAggregateDefaultsVerifyMode(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
	})
	code, out := do("GET", "/api/tasks/"+taskID+"/challenge-card", nil)
	if code != 200 {
		t.Fatalf("aggregate: %d %v", code, out)
	}
	ch, _ := out["challenge"].(map[string]any)
	if ch["verify_mode"] != verifyModeManual {
		t.Fatalf("verify_mode should default to manual: %v", ch)
	}
}

// 派发前可切换验证方式；派发后冻结，且重发相同值不算修改。
func TestChallengeCardVerifyModeSetAndFreeze(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web"},
	})
	id := mustParseInt64(taskID)

	code, out := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"verify_mode": "auto"},
	})
	if code != 200 {
		t.Fatalf("set auto: %d %v", code, out)
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil || mode != "solve" || card.VerifyMode != verifyModeAuto {
		t.Fatalf("verify_mode not persisted: %v %+v mode=%q", err, card, mode)
	}

	// coach 模式开自动验证必须显式拒绝，不能静默保存。
	code, _ = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"mode":           "coach",
		"challenge_card": map[string]any{"verify_mode": "auto"},
	})
	if code != 400 {
		t.Fatalf("auto in coach should be 400, got %d", code)
	}

	code, out = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"verify_mode": "manual"},
	})
	if code != 200 {
		t.Fatalf("back to manual: %d %v", code, out)
	}

	card, _, _, _ = s.m.pg.TaskChallengeMeta(id)
	card.DispatchedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.m.pg.SetTaskChallengeMeta(id, &card, nil, nil); err != nil {
		t.Fatal(err)
	}
	code, _ = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"verify_mode": "auto"},
	})
	if code != 409 {
		t.Fatalf("switch verify_mode after dispatch should be 409, got %d", code)
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{
		"challenge_card": map[string]any{"verify_mode": "manual", "notes": "still editable"},
	})
	if code != 200 {
		t.Fatalf("same verify_mode after dispatch should pass: %d %v", code, out)
	}
}

// 建题时可以直接声明自动验证；coach 题传 auto 必须 400。
func TestCreateChallengeVerifyMode(t *testing.T) {
	s, do := newCTFTestServer(t)
	body := map[string]any{
		"description": "verify mode create",
		"goal":        "goal",
		"mode":        "solve",
		"defer_start": true,
		"challenge_card": map[string]any{
			"category":    "web",
			"verify_mode": "auto",
		},
	}
	code, out := do("POST", "/api/tasks", body)
	if code != 201 {
		t.Fatalf("create auto challenge: %d %v", code, out)
	}
	id := mustParseInt64(out["id"].(string))
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(id) })
	card, mode, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil || mode != "solve" || card.VerifyMode != verifyModeAuto {
		t.Fatalf("created verify_mode: %v %+v mode=%q", err, card, mode)
	}

	body["mode"] = "coach"
	body["challenge_card"].(map[string]any)["verify_mode"] = "auto"
	code, out = do("POST", "/api/tasks", body)
	if code != 400 {
		t.Fatalf("coach auto should be 400, got %d %v", code, out)
	}
}
