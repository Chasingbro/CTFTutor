package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func TestProxyScopeWithoutAuthorizationAllowsOnlyLoopback(t *testing.T) {
	s := &Server{}
	for host, want := range map[string]bool{"127.0.0.1": true, "localhost": true, "192.0.2.1": false} {
		if got := s.hostAllowedForCTF(host); got != want {
			t.Errorf("hostAllowedForCTF(%q) = %t, want %t", host, got, want)
		}
	}
}

func TestShouldRunProbeTool(t *testing.T) {
	s, _ := newCTFTestServer(t)
	solveID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "web"}})
	coachID := seedChallenge(t, s, seedOpts{Mode: "coach", Card: db.ChallengeCard{Category: "web"}})
	for id, want := range map[string]bool{solveID: true, coachID: true} {
		task, ok := s.m.Task(id)
		if !ok {
			t.Fatalf("task %s missing", id)
		}
		if got := s.shouldRunProbeTool(task); got != want {
			t.Fatalf("shouldRunProbeTool(%s) = %v, want %v", id, got, want)
		}
	}
}

func TestRunProbeToolRunsCheckpoint(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc"},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "产物落盘", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "answer.txt"},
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
	tool := s.runProbeTool(task)
	if tool.Name() != "run_probe" {
		t.Fatalf("tool name = %q", tool.Name())
	}
	res, err := tool.Call(context.Background(), json.RawMessage(`{"probe_id":"c1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("run_probe failed: %s", res.Flatten())
	}
	var out struct {
		ProbeID  string `json:"probe_id"`
		Pass     bool   `json:"pass"`
		Observed string `json:"observed"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("tool output is not JSON: %s", res.Flatten())
	}
	if out.ProbeID != "c1" || !out.Pass {
		t.Fatalf("unexpected tool result: %+v", out)
	}
	latest, err := s.m.pg.LatestProbePass(mustParseInt64(taskID))
	if err != nil || !latest["c1"] {
		t.Fatalf("probe results not recorded: %v %+v", err, latest)
	}
}

func TestRunProbeToolRejectsUnknownCheckpoint(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{Mode: "solve", Card: db.ChallengeCard{Category: "misc"}})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	res, err := s.runProbeTool(task).Call(context.Background(), json.RawMessage(`{"probe_id":"nope"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "checkpoint 不存在") {
		t.Fatalf("unknown checkpoint must be rejected: %s", res.Flatten())
	}
}

func TestRunProbeToolHidesObservedInCoachMode(t *testing.T) {
	s, _ := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "coach",
		Card: db.ChallengeCard{Category: "misc"},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "产物落盘", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "missing.txt"},
			})},
		},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	res, err := s.runProbeTool(task).Call(context.Background(), json.RawMessage(`{"probe_id":"c1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("run_probe failed: %s", res.Flatten())
	}
	var out struct {
		Pass     bool   `json:"pass"`
		Observed string `json:"observed"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("tool output is not JSON: %s", res.Flatten())
	}
	if out.Pass || out.Observed != "（指导模式不回显探针细节）" || out.Error != "" {
		t.Fatalf("coach mode leaked probe detail: %+v", out)
	}
}

func TestRunProbeToolRejectsMissingTask(t *testing.T) {
	s := &Server{}
	res, err := s.runProbeTool(nil).Call(context.Background(), json.RawMessage(`{"probe_id":"c1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "run_probe 不可用") {
		t.Fatalf("non-CTF task must be rejected: %s", res.Flatten())
	}
}

func TestRunProbeToolFlagDoesNotLeakHash(t *testing.T) {
	s, _ := newCTFTestServer(t)
	hash := flagSHA256("flag{probe_ok}")
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc", FlagHash: hash},
		Checkpoints: []db.Checkpoint{
			{ID: "flag", Title: "提交 flag", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
				"id": "flag", "type": "flag_match", "spec": map[string]any{"expected_sha256": hash},
			})},
		},
	})
	task, ok := s.m.Task(taskID)
	if !ok {
		t.Fatal("task missing")
	}
	res, err := s.runProbeTool(task).Call(context.Background(), json.RawMessage(`{"probe_id":"flag","value":"flag{probe_ok}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("run_probe failed: %s", res.Flatten())
	}
	text := res.Flatten()
	for _, banned := range []string{hash, "flag{probe_ok}"} {
		if strings.Contains(text, banned) {
			t.Fatalf("tool output leaks %q: %s", banned, text)
		}
	}
}
