package db

import (
	"encoding/json"
	"testing"
	"time"
)

// U1 合同测试：协作运行扩展行 CRUD 与规划租约 CAS（KTD2）。
func TestCollaborativeRunAndPlanningLease(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "collab-" + time.Now().Format("150405.000"), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := d.CreateTask("collab run", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "claude", Owner: "o", RequestID: "collab-req",
	})
	if err != nil {
		t.Fatal(err)
	}

	snap := RoleProfileSnapshot{ProfileID: 5, ConfigDigest: "sha256:abc", Format: "openai", Model: "m"}
	cr := CollaborativeRun{
		SessionID: sessID, Strategy: StrategyPlannerWorker,
		PlannerProfileID: 5, PlannerSnapshot: snap, WorkerProfileID: 6, WorkerSnapshot: snap,
		WorkerLimit: 2, Budget: json.RawMessage(`{"max_requests":10}`),
	}
	if err := d.CreateCollaborativeRun(cr); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := d.CollaborativeRunBySession(sessID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Strategy != StrategyPlannerWorker || got.WorkerLimit != 2 || got.WorkerSnapshot.ConfigDigest != "sha256:abc" {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}

	// 规划租约：首次取得 → 他人抢占失败 → 本人续租成功 → 他人续租失败。
	ok, err := d.AcquirePlanningLease(sessID, "ownerA", 1, 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire A: %v %v", ok, err)
	}
	ok, _ = d.AcquirePlanningLease(sessID, "ownerB", 2, 30*time.Second)
	if ok {
		t.Fatal("active lease must block second owner")
	}
	ok, _ = d.RenewPlanningLease(sessID, "ownerA", 1, 30*time.Second)
	if !ok {
		t.Fatal("owner A renew must succeed")
	}
	ok, _ = d.RenewPlanningLease(sessID, "ownerB", 2, 30*time.Second)
	if ok {
		t.Fatal("wrong owner renew must fail")
	}

	// 过期后可被新 owner 取得。
	if _, err := d.Exec(`UPDATE collaborative_runs SET planning_expiry=now()-interval '1 second' WHERE session_id=$1`, sessID); err != nil {
		t.Fatal(err)
	}
	ok, _ = d.AcquirePlanningLease(sessID, "ownerB", 2, 30*time.Second)
	if !ok {
		t.Fatal("expired lease must allow re-acquire")
	}
}