package server

import (
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// U7：远程 kill 经 SetWorkControl 把领取推进 stopping；steer 写 fact + bump control_seq。
func TestRemoteWorkControlKillAndSteer(t *testing.T) {
	s, _ := newCTFTestServer(t)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "rwc-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("rwc", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "rwc-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{SessionID: sessID, Strategy: db.StrategyPlannerWorker, WorkerLimit: 2}); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(task.ExplorationID).AddIntent(map[string]any{"summary": "i"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}

	rwc := NewRemoteWorkControl(s.m.pg, s.CollabService(), sessID, 1)

	// steer：写 steer fact + control_seq 递增，领取仍 running。
	if err := rwc.Steer(intentID, "try /admin instead"); err != nil {
		t.Fatalf("steer: %v", err)
	}
	var steerCount int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE kind='fact' AND payload->>'steer'='true'`).Scan(&steerCount); err != nil || steerCount == 0 {
		t.Fatalf("steer fact must persist: %d %v", steerCount, err)
	}
	a, err := s.m.pg.ActiveAssignmentForIntent(sessID, 1, intentID)
	if err != nil || a.ControlSeq != 1 || a.State != "running" {
		t.Fatalf("steer must bump control_seq and keep running: %+v %v", a, err)
	}

	// kill：领取推进 stopping。
	if err := rwc.Kill(intentID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	var state string
	if err := s.m.pg.QueryRow(`SELECT state FROM worker_assignments WHERE session_id=$1 AND intent_id=$2`, sessID, intentID).Scan(&state); err != nil || state != "stopping" {
		t.Fatalf("kill must set stopping: %q %v", state, err)
	}

	// 无活跃领取幂等。
	if err := rwc.Kill(999999); err != nil {
		t.Fatalf("kill absent intent must be nil: %v", err)
	}
}