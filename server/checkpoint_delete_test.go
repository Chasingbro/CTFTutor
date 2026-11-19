package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 删除 checkpoint 时同步回写 checkpoint_total，并清掉该探针的历史，
// 否则同 id 重新加回会让旧的通过状态冒充新定义的最近一次结果。
func TestDeleteCheckpointHTTP(t *testing.T) {
	s, do := newCTFTestServer(t)
	taskID := seedChallenge(t, s, seedOpts{
		Mode: "solve",
		Card: db.ChallengeCard{Category: "misc"},
		Checkpoints: []db.Checkpoint{
			{ID: "c1", Title: "产物落盘", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
				"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "answer.txt"},
			})},
			{ID: "flag", Title: "提交 flag", Weight: 1, Order: 2, Probe: probeJSON(map[string]any{
				"id": "flag", "type": "flag_match", "spec": map[string]any{"expected_sha256": flagSHA256("flag{x}")},
			})},
		},
	})
	id := mustParseInt64(taskID)
	if _, err := s.m.pg.RecordProbeResult(db.ProbeResult{TaskID: id, ProbeID: "c1", Pass: true, Observed: "ok"}); err != nil {
		t.Fatal(err)
	}

	code, out := do("DELETE", "/api/tasks/"+taskID+"/checkpoints/c1", nil)
	if code != 200 {
		t.Fatalf("delete checkpoint: %d %v", code, out)
	}
	cps, err := s.m.pg.ListCheckpoints(id)
	if err != nil || len(cps) != 1 || cps[0].ID != "flag" {
		t.Fatalf("remaining checkpoints: %v %+v", err, cps)
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil || card.CheckpointTotal != 1 {
		t.Fatalf("checkpoint_total: %v %+v", err, card)
	}
	latest, err := s.m.pg.LatestProbePass(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, seen := latest["c1"]; seen {
		t.Fatalf("probe history for deleted checkpoint should be gone: %+v", latest)
	}

	code, _ = do("DELETE", "/api/tasks/"+taskID+"/checkpoints/c1", nil)
	if code != 404 {
		t.Fatalf("delete missing checkpoint should be 404, got %d", code)
	}
}
