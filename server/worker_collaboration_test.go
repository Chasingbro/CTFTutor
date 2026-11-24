package server

import (
	"errors"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// U2 服务级测试：CollabService 从能力推导身份，claim→validate→complete 流。
func TestCollabServiceClaimValidateComplete(t *testing.T) {
	s, _ := newCTFTestServer(t)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "collab-svc-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("collab svc", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "collab-svc-" + serverUniqueSuffix(),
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

	svc := NewCollabService(s.m.pg)
	cap := WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "o", Slot: 0, Deadline: time.Now().Add(time.Hour)}

	a, err := svc.ClaimWork(cap, intentID, "svc-op-1", 0)
	if err != nil || a.Generation != 1 || a.WorkerSlot != 0 {
		t.Fatalf("claim via capability: %+v %v", a, err)
	}
	if _, err := svc.ValidateWork(cap, intentID, 1); err != nil {
		t.Fatalf("validate: %v", err)
	}
	ok, err := svc.CompleteIntent(cap, intentID, 1, "done", "", "")
	if err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	var st string
	if err := s.m.pg.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1`, intentID).Scan(&st); err != nil || st != "done" {
		t.Fatalf("intent must be done: %q %v", st, err)
	}
	// 完成后旧代次校验失效。
	if _, err := svc.ValidateWork(cap, intentID, 1); err == nil {
		t.Fatal("validate after complete must fail")
	}
}

// U2 服务级测试：RecordFact 幂等 + 代次 fencing。
func TestCollabServiceRecordFactIdempotentAndFenced(t *testing.T) {
	s, _ := newCTFTestServer(t)
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "collab-fact-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := s.m.pg.CreateTask("collab fact", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "collab-fact-" + serverUniqueSuffix(),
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
	svc := NewCollabService(s.m.pg)
	cap := WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "o", Slot: 0, Deadline: time.Now().Add(time.Hour)}
	if _, err := svc.ClaimWork(cap, intentID, "claim-op", 0); err != nil {
		t.Fatal(err)
	}

	fact := map[string]any{"summary": "found endpoint", "detail": "/admin"}
	id1, err := svc.RecordFact(cap, intentID, 1, "fact-op-1", fact)
	if err != nil {
		t.Fatalf("record fact: %v", err)
	}
	id2, err := svc.RecordFact(cap, intentID, 1, "fact-op-1", fact)
	if err != nil || id2 != id1 {
		t.Fatalf("idempotent record must return same fact id: %d %d %v", id1, id2, err)
	}
	// 异正文同 operation_id 冲突。
	if _, err := svc.RecordFact(cap, intentID, 1, "fact-op-1", map[string]any{"summary": "different"}); !errors.Is(err, db.ErrOperationConflict) {
		t.Fatalf("different body same op must conflict, got %v", err)
	}
	// 旧代次（gen 99）拒绝。
	if _, err := svc.RecordFact(cap, intentID, 99, "fact-op-2", fact); !errors.Is(err, db.ErrStaleAssignment) {
		t.Fatalf("stale generation must be rejected, got %v", err)
	}
	// fact 节点挂到意图（yields 边）。
	var edges int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_edges WHERE src_id=$1 AND rel='yields' AND dst_id=$2`, intentID, id1).Scan(&edges); err != nil || edges != 1 {
		t.Fatalf("fact must link to intent via yields: %d %v", edges, err)
	}
}