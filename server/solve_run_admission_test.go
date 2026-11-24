package server

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// U1 合同测试：显式坏配置在创建会话前拒绝（零 spawn）。这些路径不触 DB。
func TestAdmitSolveRunBlocksBadConfigBeforeSpawn(t *testing.T) {
	s := &Server{}
	snap := db.RoleProfileSnapshot{ProfileID: 1, ConfigDigest: "sha256:abc", Format: "openai", Model: "m"}
	cases := []AdmitSolveRunRequest{
		{Strategy: "bogus"},
		{Strategy: executor.StrategyPlannerWorker}, // 缺 worker 快照
		{Strategy: executor.StrategyPlannerWorker, WorkerProfile: snap, WorkerLimit: 1}, // 缺预算
		{Strategy: executor.StrategyPlannerWorker, WorkerProfile: snap, WorkerLimit: 0, Budget: json.RawMessage(`{"max_requests":1}`), RuntimeKind: executor.KindBuiltinWorker}, // worker 上限非法
		{Strategy: executor.StrategyPlannerWorker, WorkerProfile: snap, WorkerLimit: 1, Budget: json.RawMessage(`{"max_requests":1}`), RuntimeKind: "claude"}, // 协作策略须 builtin_worker
	}
	for i, req := range cases {
		if _, err := s.AdmitSolveRun(req); !errors.Is(err, ErrSolveAdmissionBlocked) {
			t.Fatalf("case %d must block before spawn, got %v", i, err)
		}
	}
}

// U1 合同测试（AE6 数据层）：同 request_id 幂等只建一份；同题不同请求互斥。
func TestAdmitSolveRunIdempotentAndTaskBusy(t *testing.T) {
	s, _ := newCTFTestServer(t)
	task, err := s.m.CreateTask("solve admission", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "admit-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	req := AdmitSolveRunRequest{
		ConnID: connID, TaskID: mustParseInt64(task.ID), Kind: "cli", RuntimeKind: "claude",
		Title: "admit", Owner: "owner-admit", RequestID: "req-idem-1", Strategy: executor.StrategyDirectCLI,
	}
	r1, err := s.AdmitSolveRun(req)
	if err != nil {
		t.Fatalf("first admit: %v", err)
	}
	if r1.Existing {
		t.Fatal("first admit must not be existing")
	}
	cr, err := s.m.pg.CollaborativeRunBySession(r1.SessionID)
	if err != nil || cr.Strategy != executor.StrategyDirectCLI {
		t.Fatalf("collaborative run row: %+v %v", cr, err)
	}

	// 同 request_id 再来：返回同一会话，标记 Existing，不新建。
	r2, err := s.AdmitSolveRun(req)
	if err != nil {
		t.Fatalf("idempotent admit: %v", err)
	}
	if r2.SessionID != r1.SessionID || !r2.Existing {
		t.Fatalf("idempotent must return same session: r1=%d r2=%d existing=%v", r1.SessionID, r2.SessionID, r2.Existing)
	}

	// 同题不同 request_id：活跃运行互斥。
	req2 := req
	req2.RequestID = "req-idem-2"
	if _, err := s.AdmitSolveRun(req2); !errors.Is(err, db.ErrTaskBusy) {
		t.Fatalf("second distinct request must be task-busy, got %v", err)
	}
}

// U1 合同测试（AE6）：同 request_id 并发只建一份运行，任务行锁串行化。
func TestAdmitSolveRunConcurrentSameRequestID(t *testing.T) {
	s, _ := newCTFTestServer(t)
	task, err := s.m.CreateTask("solve concurrent", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "admit-conc-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	taskID := mustParseInt64(task.ID)

	const n = 8
	ids := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := s.AdmitSolveRun(AdmitSolveRunRequest{
				ConnID: connID, TaskID: taskID, Kind: "cli", RuntimeKind: "claude",
				Title: "conc", Owner: "owner-conc", RequestID: "req-conc-1", Strategy: executor.StrategyDirectCLI,
			})
			ids[i], errs[i] = r.SessionID, err
		}(i)
	}
	wg.Wait()
	var first int64
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if first == 0 {
			first = ids[i]
		}
		if ids[i] != first {
			t.Fatalf("concurrent same request_id created multiple sessions: %v", ids)
		}
	}
	var count int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE task_id=$1`, taskID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 session, got %d", count)
	}
}