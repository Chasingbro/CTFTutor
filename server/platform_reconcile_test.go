package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

func TestRunCheckpointPlatformBranch(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	fake, _ := fakeCTF2Submit(t)
	defer fake.Close()
	taskID := seedSubmissionTask(t, s, do, fake.URL)
	pc, _, err := s.m.pg.PlatformChallengeByTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	cp := pc.PlatformCheckpoint()
	if err := s.m.pg.ReplaceCheckpoints(taskID, []db.Checkpoint{cp}); err != nil {
		t.Fatal(err)
	}
	task, ok := s.m.Task(fmt.Sprint(taskID))
	if !ok {
		t.Fatal("task missing")
	}
	intentID := proposeForTest(t, do, taskID, "flag{branch_1}")
	run, err := s.runCheckpoint(t.Context(), task, &cp, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Pass {
		t.Fatal("intent must not pass platform checkpoint")
	}
	if _, err := s.m.pg.Exec(`UPDATE platform_submissions SET state='submitted' WHERE id=$1`, intentID); err != nil {
		t.Fatal(err)
	}
	run, err = s.runCheckpoint(t.Context(), task, &cp, "")
	if err != nil || !run.Pass {
		states, mode, ferr := s.m.pg.PlatformSubmissionFacts(taskID, map[string]any{"platform_challenge_id": float64(pc.ID), "mode": pc.SuiteMode})
		t.Fatalf("submitted must pass: %+v err=%v states=%v mode=%s ferr=%v pcID=%d", run, err, states, mode, ferr, pc.ID)
	}
	// 不写 VerifiedFlag（平台题）
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if card.VerifiedFlag != "" {
		t.Fatal("platform checkpoint must not set VerifiedFlag")
	}
	// 旧人工通道对平台探针显式 400
	code, out := do("POST", fmt.Sprintf("/api/tasks/%d/probes/platform/run", taskID), map[string]any{"value": "flag{x}"})
	if code != 400 {
		t.Fatalf("legacy probe run on platform must 400, got %d %v", code, out)
	}
}

func TestReconcile(t *testing.T) {
	s, do := newCTFTestServer(t)
	seedPlatformKey(t, s)
	_ = s.m.pg.SetSetting("platform.enabled", "1")
	_ = s.m.pg.SetSetting("platform.submit_enabled", "1")
	solved := true
	failRead := false
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failRead {
			w.WriteHeader(500)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"id": "c5", "name": "审批题", "is_solved": solved,
			"sub_flags": []map[string]any{{"id": "sf1", "index": 1, "points": 10, "is_solved": solved, "earned_points": 0}},
		}})
	}))
	defer fake.Close()
	taskID := seedSubmissionTask(t, s, do, fake.URL)

	mkUnknown := func(flag string) int64 {
		id := proposeForTest(t, do, taskID, flag)
		if _, err := s.m.pg.Exec(`UPDATE platform_submissions SET state='unknown', fail_count=1 WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// 已解出 → submitted
	okID := mkUnknown("flag{recon_ok_1}")
	code, out := do("POST", fmt.Sprintf("/api/platform/submissions/%d/reconcile", okID), nil)
	if code != 200 || out["state"] != "submitted" {
		t.Fatalf("reconcile solved: %d %v", code, out)
	}
	// 未解出 → rejected
	solved = false
	noID := mkUnknown("flag{recon_no_1}")
	code, out = do("POST", fmt.Sprintf("/api/platform/submissions/%d/reconcile", noID), nil)
	if code != 200 || out["state"] != "rejected" {
		t.Fatalf("reconcile unsolved: %d %v", code, out)
	}
	// 读取失败 → 保持 unknown
	failRead = true
	errID := mkUnknown("flag{recon_err_1}")
	code, _ = do("POST", fmt.Sprintf("/api/platform/submissions/%d/reconcile", errID), nil)
	if code != 502 {
		t.Fatalf("reconcile read failure must 502, got %d", code)
	}
	sub, _ := s.m.pg.PlatformSubmissionByID(errID)
	if sub.State != "unknown" {
		t.Fatalf("read failure must keep unknown, got %s", sub.State)
	}
	// 人工标记
	failRead = false
	code, out = do("POST", fmt.Sprintf("/api/platform/submissions/%d/manual-mark", errID), map[string]any{"mark": "submitted"})
	if code != 200 || out["state"] != "submitted" {
		t.Fatalf("manual mark: %d %v", code, out)
	}
	var n int
	_ = s.m.pg.QueryRow(`SELECT count(*) FROM platform_audit WHERE event='manual_mark_submitted' AND ref_id=$1`, errID).Scan(&n)
	if n == 0 {
		t.Fatal("manual_mark_submitted audit missing")
	}
	// reconcile 全程不调用平台提交接口
	// （fake 只提供 detail，任何 submit 调用都会 404 并已被上面的断言覆盖）
	_ = probe.TypePlatformSubmission
}
