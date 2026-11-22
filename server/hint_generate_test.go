package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestPickHintCheckpoint(t *testing.T) {
	cps := []db.Checkpoint{{ID: "c1"}, {ID: "c2"}, {ID: "c3"}}
	latest := map[string]bool{"c1": true}
	cp, err := pickHintCheckpoint(cps, latest, "")
	if err != nil || cp.ID != "c2" {
		t.Fatalf("first pending: %v %+v", err, cp)
	}
	cp, err = pickHintCheckpoint(cps, latest, "c3")
	if err != nil || cp.ID != "c3" {
		t.Fatalf("requested: %v %+v", err, cp)
	}
	if _, err := pickHintCheckpoint(cps, latest, "missing"); err == nil {
		t.Fatal("unknown checkpoint must fail")
	}
	allDone := map[string]bool{"c1": true, "c2": true, "c3": true}
	cp, err = pickHintCheckpoint(cps, allDone, "")
	if err != nil || cp.ID != "c1" {
		t.Fatalf("all passed fallback: %v %+v", err, cp)
	}
	if _, err := pickHintCheckpoint(nil, nil, ""); err == nil {
		t.Fatal("no checkpoints must fail")
	}
}

func TestCleanHintText(t *testing.T) {
	card := db.ChallengeCard{FlagRegex: `flag\{[^}]+\}`}
	got, err := cleanHintText("```\n先观察 URL 参数\n```", card)
	if err != nil || got != "先观察 URL 参数" {
		t.Fatalf("fence strip: %q %v", got, err)
	}
	if _, err := cleanHintText("答案就是 flag{abc}", card); err == nil {
		t.Fatal("flag-like output must be rejected")
	}
	if _, err := cleanHintText("   ", card); err == nil {
		t.Fatal("blank output must be rejected")
	}
	long := strings.Repeat("啊", 1300)
	got, err = cleanHintText(long, card)
	if err != nil || len([]rune(got)) != 1200 {
		t.Fatalf("length cap: %d %v", len([]rune(got)), err)
	}
}

func TestHintMentionsFlag(t *testing.T) {
	if !hintMentionsFlag("试试 flag{abc}", db.ChallengeCard{}) {
		t.Fatal("generic flag pattern must match")
	}
	if !hintMentionsFlag("答案是 CTF{x}", db.ChallengeCard{}) {
		t.Fatal("ctf pattern must match")
	}
	if !hintMentionsFlag("提交 HTB{real_flag_123}", db.ChallengeCard{VerifiedFlag: "HTB{real_flag_123}"}) {
		t.Fatal("verified flag must match")
	}
	if !hintMentionsFlag("形如 HTB{...}", db.ChallengeCard{FlagRegex: `HTB\{[^}]+\}`}) {
		t.Fatal("flag_regex must match")
	}
	if hintMentionsFlag("先看响应头", db.ChallengeCard{}) {
		t.Fatal("clean text must pass")
	}
}

// 学员就是提示请求者（与 requestHint 权限一致）：能访问任务即可请求；
// 未派发时应在调用 LLM 之前被 409 拦下，而不是按角色 403。
func TestGenerateHintRequiresDispatch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode:        "coach",
		Card:        db.ChallengeCard{Category: "web", HintBudget: 3},
		Checkpoints: []db.Checkpoint{{ID: "c1", Title: "找到入口", Weight: 1}},
	})
	code, out := doAs(t, s, traineeToken(t, s, taskID), "POST", "/api/tasks/"+taskID+"/hints/generate", map[string]any{"level": 1})
	if code != 409 {
		t.Fatalf("undispatched generate should be 409 (not 403), got %d %v", code, out)
	}
}

func TestGenerateHintRejectsNonCoach(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode:        "solve",
		Card:        db.ChallengeCard{Category: "web", HintBudget: 3, DispatchedAt: "2026-11-10T00:00:00Z"},
		Checkpoints: []db.Checkpoint{{ID: "c1", Title: "找到入口", Weight: 1}},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/hints/generate", map[string]any{"level": 1})
	if code != 409 {
		t.Fatalf("solve generate should be 409, got %d %v", code, out)
	}
}

func TestCleanHintTextRejectsFlagAtTruncationBoundary(t *testing.T) {
	// flag 跨过 1200 rune 的截断线：截断后只剩 `flag{abc`，通用正则要求闭合会漏判。
	text := strings.Repeat("啊", hintMaxRunes-5) + "flag{abc}"
	if _, err := cleanHintText(text, db.ChallengeCard{}); err == nil {
		t.Fatal("flag straddling the truncation boundary must be rejected")
	}
}

func TestCleanHintTextRejectIsRetryable(t *testing.T) {
	if _, err := cleanHintText("答案就是 flag{x}", db.ChallengeCard{}); !errors.Is(err, errHintRejected) {
		t.Fatalf("flag output must be a retryable rejection: %v", err)
	}
	if _, err := cleanHintText("   ", db.ChallengeCard{}); !errors.Is(err, errHintRejected) {
		t.Fatalf("blank output must be a retryable rejection: %v", err)
	}
}

func TestShouldRetryHint(t *testing.T) {
	if shouldRetryHint(errors.New("provider down")) {
		t.Fatal("provider failure must not retry")
	}
	if !shouldRetryHint(fmt.Errorf("wrap: %w", errHintRejected)) {
		t.Fatal("wrapped rejection should retry")
	}
}
