package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 只有 solve + auto 才注入 submit_flag；coach/手动题一律没有这个工具。
func TestShouldSubmitFlagTool(t *testing.T) {
	s, _ := newCTFTestServer(t)
	autoID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", VerifyMode: verifyModeAuto},
	})
	manualID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "web", VerifyMode: verifyModeManual},
	})
	coachID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "web", VerifyMode: verifyModeAuto},
	})
	for id, want := range map[string]bool{autoID: true, manualID: false, coachID: false} {
		task, ok := s.m.Task(id)
		if !ok {
			t.Fatalf("task %s missing", id)
		}
		if got := s.shouldSubmitFlagTool(task); got != want {
			t.Fatalf("shouldSubmitFlagTool(%s) = %v, want %v", id, got, want)
		}
	}
}

// submit_flag 先跑 flag_match（带候选值），再确定性跑其余 checkpoint；
// 结果只回 pass 列表，不回显哈希与 observed。
func TestSubmitFlagToolRunsAllCheckpoints(t *testing.T) {
	s, _ := newCTFTestServer(t)
	hash := flagSHA256("flag{auto_ok}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: hash, VerifyMode: verifyModeAuto},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "产物落盘", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "answer.txt"},
			})},
			{ID: "flag", Title: "提交 flag", Weight: 1, Order: 2, Probe: probeJSON(map[string]any{
				"id": "flag", "type": "flag_match", "spec": map[string]any{"expected_sha256": hash},
			})},
		},
	})
	if err := writeTestFile(t, s, taskID, "answer.txt", "done"); err != nil {
		t.Fatal(err)
	}
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	tool := s.submitFlagTool(task)
	if tool.Name() != "submit_flag" {
		t.Fatalf("tool name = %q", tool.Name())
	}
	res, err := tool.Call(context.Background(), json.RawMessage(`{"value":"flag{auto_ok}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("submit_flag failed: %s", res.Flatten())
	}
	text := res.Flatten()
	for _, banned := range []string{hash, "sha256", "flag{auto_ok}"} {
		if strings.Contains(text, banned) {
			t.Fatalf("tool output leaks %q: %s", banned, text)
		}
	}
	var out struct {
		Passed    []string `json:"passed"`
		Failed    []string `json:"failed"`
		Total     int      `json:"total"`
		AllPassed bool     `json:"all_passed"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("tool output is not JSON: %s", text)
	}
	if out.Total != 2 || !out.AllPassed || len(out.Passed) != 2 || len(out.Failed) != 0 {
		t.Fatalf("unexpected tool result: %+v", out)
	}

	latest, err := s.m.pg.LatestProbePass(mustParseInt64(taskID))
	if err != nil || !latest["flag"] || !latest["c1"] {
		t.Fatalf("probe results not recorded: %v %+v", err, latest)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != "flag{auto_ok}" {
		t.Fatalf("verified flag not recorded: %v %+v", err, card)
	}
}

// 人工验证走 HTTP 探针接口：候选 flag 由请求体传入，命中后落 verified_flag。
func TestManualFlagSubmitOverHTTP(t *testing.T) {
	s, do := newCTFTestServer(t)
	hash := flagSHA256("flag{manual_ok}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: hash, VerifyMode: verifyModeManual},
		Checkpoints: []db.Checkpoint{
			{ID: "flag", Title: "提交 flag", Weight: 1, Probe: probeJSON(map[string]any{
				"id": "flag", "type": "flag_match", "spec": map[string]any{"expected_sha256": hash},
			})},
		},
	})
	code, out := do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": "wrong"})
	if code != 200 {
		t.Fatalf("run probe: %d %v", code, out)
	}
	if pass, _ := out["pass"].(bool); pass {
		t.Fatalf("wrong flag must not pass: %v", out)
	}
	code, out = do("POST", "/api/tasks/"+taskID+"/probes/flag/run", map[string]any{"value": "flag{manual_ok}"})
	if code != 200 || out["pass"] != true {
		t.Fatalf("correct flag should pass: code=%d %v", code, out)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(taskID))
	if err != nil || card.VerifiedFlag != "flag{manual_ok}" {
		t.Fatalf("verified flag not recorded: %v %+v", err, card)
	}
}

// 非自动模式直接调用工具必须拒绝，避免绕过注入限制。
func TestSubmitFlagToolRejectsManualMode(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: flagSHA256("flag{x}"), VerifyMode: verifyModeManual},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	res, err := s.submitFlagTool(task).Call(context.Background(), json.RawMessage(`{"value":"flag{x}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("manual mode must reject submit_flag: %s", res.Flatten())
	}
}
