package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/Chasingbro/ctftutor/probe"
)

// seedEvaluationIsolatedConn 落一条归属 owner 的隔离（container）连接与执行设备，
// 供 planner_worker 建批的闸门检查；不启动执行器。
func seedEvaluationIsolatedConn(t *testing.T, s *Server) int64 {
	t.Helper()
	var connectorID int64
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connectors(owner_id,label,status)
		VALUES (1,$1,'active') RETURNING id`, "eval-connector-"+serverUniqueSuffix()).Scan(&connectorID); err != nil {
		t.Fatalf("建执行设备失败: %v", err)
	}
	var connID int64
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,base_url,command,status,
			execution_location,connector_id,config_source,owner_id,authorization_status)
		VALUES ($1,'claude-cli','','claude -p','unverified','container',$2,'client',1,'authorized') RETURNING id`,
		"eval-iso-"+serverUniqueSuffix(), connectorID).Scan(&connID); err != nil {
		t.Fatalf("建隔离连接失败: %v", err)
	}
	t.Cleanup(func() {
		if _, err := s.m.pg.Exec(`DELETE FROM execution_environments WHERE session_id IN
			(SELECT id FROM agent_sessions WHERE connection_id=$1)`, connID); err != nil {
			t.Errorf("清理隔离环境失败: %v", err)
		}
		if _, err := s.m.pg.Exec(`DELETE FROM executor_run_starts WHERE connection_id=$1`, connID); err != nil {
			t.Errorf("清理隔离启动授权失败: %v", err)
		}
		if _, err := s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID); err != nil {
			t.Errorf("清理隔离连接失败: %v", err)
		}
		if _, err := s.m.pg.Exec(`DELETE FROM agent_connectors WHERE id=$1`, connectorID); err != nil {
			t.Errorf("清理隔离设备失败: %v", err)
		}
	})
	return connID
}

func TestEvaluationIsolatedConnCleanupRemovesEnvironment(t *testing.T) {
	s, _ := newCTFTestServer(t)
	var connID int64
	t.Run("fixture", func(t *testing.T) {
		connID = seedEvaluationIsolatedConn(t, s)
		var sessionID int64
		if err := s.m.pg.QueryRow(`INSERT INTO agent_sessions(connection_id,kind,execution_owner,lease_epoch,lease_expires_at)
			VALUES ($1,'cli','manager:test',1,now()+interval '5 minutes') RETURNING id`, connID).Scan(&sessionID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.m.pg.Exec(`INSERT INTO execution_environments
			(session_id,epoch,user_id,manager_owner,backend,vcpus,memory_bytes,disk_bytes,artifact_bytes,policy_digest)
			VALUES ($1,1,1,'manager:test','container',1,1,1,1,'sha256:test')`, sessionID); err != nil {
			t.Fatal(err)
		}
	})
	var envs, conns int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM execution_environments WHERE session_id IN
		(SELECT id FROM agent_sessions WHERE connection_id=$1)`, connID).Scan(&envs); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_connections WHERE id=$1`, connID).Scan(&conns); err != nil {
		t.Fatal(err)
	}
	if envs != 0 || conns != 0 {
		t.Fatalf("fixture cleanup leaked environments=%d connections=%d", envs, conns)
	}
}

// 建批冻结协作参数（P1-4）：strategy 缺省回退 direct_cli；planner_worker 必须显式
// 声明角色/worker 上限/预算，并复用 solveRunDispatch 的隔离连接闸门。
func TestCreateEvaluationPlanner(t *testing.T) {
	s, do := newCTFTestServer(t)
	enableConnectorHub(t, s)
	templateID := seedEvaluationTemplate(t, s, "flag{create-planner}")
	hostConnID := seedEvaluationConnection(t, s, "echo hi")
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
	workerID := seedSolveProfile(t, s, "anthropic", "worker-model", "sk-test-worker-secret")

	baseBody := func() map[string]any {
		return map[string]any{
			"title": "create", "task_ids": []int64{templateID},
			"max_concurrency": 1, "max_attempts": 1,
			"attempt_timeout_seconds": 120, "batch_seconds": 600,
		}
	}
	plannerBody := func(connID int64) map[string]any {
		b := baseBody()
		b["connection_id"] = connID
		b["strategy"] = "planner_worker"
		b["planner_profile_id"] = plannerID
		b["worker_profile_id"] = workerID
		b["worker_limit"] = 2
		b["budget"] = map[string]any{"max_requests": 5, "max_tokens": 100000, "max_output_tokens": 512}
		return b
	}

	t.Run("direct_cli 行为不变", func(t *testing.T) {
		b := baseBody()
		b["connection_id"] = hostConnID
		code, out := do("POST", "/api/ctf/evaluations", b)
		if code != 200 {
			t.Fatalf("direct_cli 建批: %d %v", code, out)
		}
		batch := mustReloadBatch(t, s, reqBatchID(t, out))
		if batch.Strategy != "direct_cli" || batch.WorkerLimit != 0 || batch.RuntimeKind != "claude" {
			t.Fatalf("direct_cli 批次参数错误: %+v", batch)
		}
	})

	t.Run("planner_worker 冻结角色与预算", func(t *testing.T) {
		enableContainerProfile(s)
		connID := seedEvaluationIsolatedConn(t, s)
		code, out := do("POST", "/api/ctf/evaluations", plannerBody(connID))
		if code != 200 {
			t.Fatalf("planner_worker 建批: %d %v", code, out)
		}
		batch := mustReloadBatch(t, s, reqBatchID(t, out))
		if batch.Strategy != "planner_worker" || batch.WorkerLimit != 2 ||
			batch.RuntimeKind != executor.KindBuiltinWorker {
			t.Fatalf("planner_worker 批次参数错误: %+v", batch)
		}
		var roles map[string]db.RoleProfileSnapshot
		if err := json.Unmarshal(batch.RoleSnapshot, &roles); err != nil {
			t.Fatalf("角色快照不可解析: %v (%s)", err, batch.RoleSnapshot)
		}
		if roles["planner"].ProfileID != plannerID || roles["planner"].Model != "planner-model" ||
			roles["worker"].ProfileID != workerID || roles["worker"].Model != "worker-model" {
			t.Fatalf("角色快照错误: %s", batch.RoleSnapshot)
		}
		if strings.Contains(string(batch.RoleSnapshot), "sk-test") {
			t.Fatalf("角色快照不得带凭据: %s", batch.RoleSnapshot)
		}
		var budget db.RunBudget
		if err := json.Unmarshal(batch.Budget, &budget); err != nil {
			t.Fatalf("预算不可解析: %v (%s)", err, batch.Budget)
		}
		if budget.MaxRequests != 5 || budget.MaxOutputTokens != 512 {
			t.Fatalf("预算未冻结: %+v", budget)
		}
	})

	t.Run("planner_worker 负向", func(t *testing.T) {
		enableContainerProfile(s)
		connID := seedEvaluationIsolatedConn(t, s)
		cases := []struct {
			name   string
			mutate func(map[string]any)
			status int
			code   string
		}{
			{"strategy 非法", func(b map[string]any) { b["strategy"] = "bogus" }, 400, "strategy_invalid"},
			{"缺 profile", func(b map[string]any) { b["planner_profile_id"] = 0 }, 400, "profile_missing"},
			{"profile 不存在", func(b map[string]any) { b["worker_profile_id"] = 999999 }, 400, "profile_unavailable"},
			{"worker_limit 为 0", func(b map[string]any) { b["worker_limit"] = 0 }, 400, "worker_limit_invalid"},
			{"worker_limit 超限", func(b map[string]any) { b["worker_limit"] = maxCollaborativeWorkerLimit + 1 }, 400, "worker_limit_invalid"},
			{"budget 全 0", func(b map[string]any) { b["budget"] = map[string]any{} }, 400, "budget_missing"},
			{"budget 为负", func(b map[string]any) { b["budget"] = map[string]any{"max_requests": -1} }, 400, "budget_invalid"},
			{"非隔离连接", func(b map[string]any) { b["connection_id"] = hostConnID }, 400, "connection_not_isolated"},
		}
		for _, c := range cases {
			body := plannerBody(connID)
			c.mutate(body)
			code, out := do("POST", "/api/ctf/evaluations", body)
			if code != c.status || out["code"] != c.code {
				t.Fatalf("%s: want %d/%s, got %d %v", c.name, c.status, c.code, code, out)
			}
		}

		// 隔离后端未登记：与派题一致 fail-closed 503，不建批次。
		prev := s.isolatedProfiles
		s.isolatedProfiles = nil
		defer func() { s.isolatedProfiles = prev }()
		code, out := do("POST", "/api/ctf/evaluations", plannerBody(connID))
		if code != 503 || out["code"] != "isolated_backend_unavailable" {
			t.Fatalf("未登记后端应 503/isolated_backend_unavailable, got %d %v", code, out)
		}
	})
}

func reqBatchID(t *testing.T, out map[string]any) int64 {
	t.Helper()
	id, ok := out["batch_id"].(float64)
	if !ok || id <= 0 {
		t.Fatalf("响应缺少 batch_id: %v", out)
	}
	return int64(id)
}

// seedEvaluationTemplate 建一道可入批的本地题：solve + 自动验证 + flag checkpoint。
func seedEvaluationTemplate(t *testing.T, s *Server, flag string) int64 {
	t.Helper()
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatal(err)
	}
	card.VerifyMode = verifyModeAuto
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, nil); err != nil {
		t.Fatal(err)
	}
	cps := []db.Checkpoint{{ID: "flag", Title: "flag", Probe: probeJSON(map[string]any{
		"id": "flag", "type": probe.TypeFlagMatch, "spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)},
	})}}
	if err := s.m.pg.ReplaceCheckpoints(taskID, cps); err != nil {
		t.Fatal(err)
	}
	return taskID
}

// seedEvaluationConnection 直接落一条 claude-cli 连接（跳过 LookPath 探活）。
func seedEvaluationConnection(t *testing.T, s *Server, command string) int64 {
	t.Helper()
	var id int64
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, base_url, command, status)
		VALUES ($1,'claude-cli','',$2,'unverified') RETURNING id`, "eval-"+serverUniqueSuffix(), command).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedBatchWithSnapshot(t *testing.T, s *Server, templateID, connID int64, requestID string) int64 {
	t.Helper()
	snap, err := s.buildEvaluationSnapshot(templateID)
	if err != nil {
		t.Fatalf("快照构建失败: %v", err)
	}
	id, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "eval", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		RequestID: requestID, Items: []db.EvaluationItemSnapshot{snap},
	})
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return id
}

// 快照冻结：模板后来改动不影响已建批次；幂等键重放返回同一批次。
func TestEvaluationSnapshotFrozenAndIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{snapshot-frozen}"
	templateID := seedEvaluationTemplate(t, s, flag)
	connID := seedEvaluationConnection(t, s, "echo hi")

	first := seedBatchWithSnapshot(t, s, templateID, connID, "req-1")
	second := seedBatchWithSnapshot(t, s, templateID, connID, "req-1")
	if first != second {
		t.Fatalf("幂等键重放应返回同一批次: %d vs %d", first, second)
	}

	itemsBefore, err := s.m.pg.ListBatchItems(first)
	if err != nil || len(itemsBefore) != 1 {
		t.Fatalf("items=%v err=%v", itemsBefore, err)
	}
	// 模板改 checkpoint 后，快照与批次题项都不应变化。
	if err := s.m.pg.ReplaceCheckpoints(templateID, []db.Checkpoint{{
		ID: "flag", Title: "changed", Probe: probeJSON(map[string]any{"id": "flag", "type": probe.TypeFlagMatch,
			"spec": map[string]any{"expected_sha256": dispatchFlagSHA("flag{other}")}}),
	}}); err != nil {
		t.Fatal(err)
	}
	itemsAfter, _ := s.m.pg.ListBatchItems(first)
	if itemsAfter[0].SnapshotSHA256 != itemsBefore[0].SnapshotSHA256 {
		t.Fatal("模板改动影响了已建批次的快照")
	}
}

// 模板已解出不能带动新尝试：新尝试必须自己提交并通过确定性探针。
func TestEvaluationAttemptDoesNotBorrowTemplateEvidence(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{attempt-isolated}"
	templateID := seedEvaluationTemplate(t, s, flag)
	connID := seedEvaluationConnection(t, s, writeCLIHelper(t, `time.Sleep(30 * time.Second)`))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")

	// 模板先自行解出：其会话/账本证据不得被新尝试继承。
	templateSess, err := s.m.pg.CreateAgentSession(connID, templateID, "cli", "template", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	templateAgent, _ := s.m.pg.AgentSessionByID(templateSess)
	task, _ := s.ahTaskForProbe(templateID)
	cps, _ := s.m.pg.ListCheckpoints(templateID)
	if !s.judgeFlagCandidate(templateAgent, task, cps, flag).Matched {
		t.Fatal("模板 fixture 应解出")
	}

	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetEvaluationBatchStatus(batchID, "pending", ""); err != nil {
		t.Fatal(err)
	}
	_ = batch
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))

	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "running" {
		t.Fatalf("题项应进入 running，got %s", items[0].Status)
	}
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if len(attempts) != 1 || attempts[0].TaskID == nil || *attempts[0].TaskID == templateID {
		t.Fatalf("新尝试必须使用独立任务: %+v", attempts)
	}
	// 新任务此时没有 flag 证据，不能因为模板解出就算通过。
	freshTask, _ := s.m.pg.GetTask(*attempts[0].TaskID)
	if freshTask.Status == "done" {
		t.Fatal("新尝试任务不得继承模板完成态")
	}
	if won, _ := s.m.pg.FinishEvaluationAttempt(attempts[0].ID, "failed", "test_cleanup"); !won {
		t.Fatal("清理尝试失败")
	}
	s.cliSup().Cancel(*attempts[0].SessionID)
}

func mustReloadBatch(t *testing.T, s *Server, id int64) db.EvaluationBatch {
	t.Helper()
	b, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 并发上限与取消：取消后不再派发新尝试，在途尝试落 canceled。
func TestEvaluationCancelStopsDispatch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateA := seedEvaluationTemplate(t, s, "flag{a}")
	templateB := seedEvaluationTemplate(t, s, "flag{b}")
	connID := seedEvaluationConnection(t, s, writeCLIHelper(t, `time.Sleep(30 * time.Second)`))
	snapA, err := s.buildEvaluationSnapshot(templateA)
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := s.buildEvaluationSnapshot(templateB)
	if err != nil {
		t.Fatal(err)
	}
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "cancel", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA, snapB},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))
	running, _ := s.m.pg.RunningAttemptsForBatch(batchID)
	if len(running) != 1 {
		t.Fatalf("并发上限 1，实际在途 %d", len(running))
	}

	s.cancelRunningAttempts(batchID)
	if err := s.m.pg.SetEvaluationBatchStatus(batchID, "canceled", "user_canceled"); err != nil {
		t.Fatal(err)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "canceled" || items[1].Status != "pending" {
		t.Fatalf("取消后题项状态 = %s/%s，第二项不应被派发", items[0].Status, items[1].Status)
	}
	// 再推进也不应产生新尝试。
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if len(attempts) != 1 {
		t.Fatalf("取消后仍派发了新尝试: %d", len(attempts))
	}
}

// 汇总口径：分母是冻结题数，已解题按题项去重，尝试数单列。
func TestEvaluationSummary(t *testing.T) {
	items := []db.EvaluationItem{{Status: "passed"}, {Status: "failed"}, {Status: "pending"}}
	attempts := []db.EvaluationAttempt{{Status: "passed"}, {Status: "failed"}, {Status: "failed"}}
	out := evaluationSummary(items, attempts)
	if out["total_items"] != 3 || out["passed_items"] != 1 || out["attempts"] != 3 {
		t.Fatalf("summary=%v", out)
	}
	raw, _ := json.Marshal(out)
	if !json.Valid(raw) {
		t.Fatal("summary 不可序列化")
	}
	_ = fmt.Sprint(raw)
}

// cliMarkerCommand 生成留下启动痕迹的假 CLI：先追加 marker 再长跑。
// 启动次数可由 marker 行数核对，用来证明「取消后零 spawn」。
func cliMarkerCommand(t *testing.T, marker string) string {
	t.Helper()
	body := "f, _ := os.OpenFile(" + strconv.Quote(filepath.ToSlash(marker)) + ", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)\n" +
		"if f != nil { _, _ = f.WriteString(\"spawn\\n\"); _ = f.Close() }\n" +
		"time.Sleep(30 * time.Second)"
	return writeCLIHelper(t, body)
}

func markerSpawns(t *testing.T, marker string) int {
	t.Helper()
	b, err := os.ReadFile(marker)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(b), "spawn")
}

// assertNoSpawns 在一个静默窗口内确认没有 CLI 启动：假 CLI 是 go run，
// 启动痕迹会滞后数百毫秒，只看调用瞬间会漏掉刚起的进程。
func assertNoSpawns(t *testing.T, marker string, window time.Duration) {
	t.Helper()
	time.Sleep(window)
	if n := markerSpawns(t, marker); n != 0 {
		t.Fatalf("不应启动 CLI，实际 %d 次", n)
	}
}

// mustClaimBatch 让测试自己成为调度者，等价于 start 接口的效果。
func mustClaimBatch(t *testing.T, s *Server, batchID int64) {
	t.Helper()
	ok, err := s.m.pg.ClaimEvaluationBatch(batchID, s.instanceID, db.DefaultEvaluationLeaseTTL)
	if err != nil || !ok {
		t.Fatalf("claim 批次失败: ok=%v err=%v", ok, err)
	}
}

// AE5：claim 之后取消提交，启动流程不得拉起进程，尝试按取消完整结算。
func TestEvaluationCancelAfterClaimSpawnsNothing(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{barrier-claim}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage == evalBarrierAfterClaim {
			_ = s.m.pg.SetEvaluationBatchStatus(bid, "canceled", "user_canceled")
		}
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	if _, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID)); err != nil {
		t.Fatal(err)
	}
	assertNoSpawns(t, marker, 2*time.Second)
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts=%v err=%v", attempts, err)
	}
	if attempts[0].SessionID == nil {
		t.Fatal("尝试应已登记会话，否则运行不可追踪")
	}
	if s.cliSup().Running(*attempts[0].SessionID) {
		t.Fatal("取消后不应有活跃进程")
	}
	final, err := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if err != nil || final.Status != "canceled" {
		t.Fatalf("尝试终态 = %s err=%v", final.Status, err)
	}
	sess, err := s.m.pg.AgentSessionByID(*attempts[0].SessionID)
	if err != nil || sess.Status != "canceled" {
		t.Fatalf("会话终态 = %s err=%v", sess.Status, err)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "canceled" {
		t.Fatalf("题项终态 = %s", items[0].Status)
	}
}

// AE5：最终检查通过但取消随后提交（spawn 边界），同样不得启动。
func TestEvaluationCancelAtSpawnBoundarySpawnsNothing(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{barrier-boundary}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage != evalBarrierBeforeSpawn {
			return
		}
		_, _ = s.m.pg.FinishEvaluationAttempt(aid, "canceled", "batch_canceled")
		_ = s.m.pg.SetEvaluationBatchStatus(bid, "canceled", "user_canceled")
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	if _, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID)); err != nil {
		t.Fatal(err)
	}
	assertNoSpawns(t, marker, 2*time.Second)
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if attempts[0].SessionID == nil || s.cliSup().Running(*attempts[0].SessionID) {
		t.Fatal("spawn 边界取消后不应有活跃进程")
	}
	final, _ := s.m.pg.EvaluationAttemptByID(attempts[0].ID)
	if final.Status == "running" {
		t.Fatal("尝试不应停在 running")
	}
}

// 挂接零行（尝试已被结算）：不启动，任务/会话/尝试/题项全部可追踪结算。
func TestEvaluationAttachFailureLeavesNoRun(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{attach-zero}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage == evalBarrierBeforeAttach {
			_, _ = s.m.pg.FinishEvaluationAttempt(aid, "error", "zombie_attempt")
		}
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	if _, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID)); err != nil {
		t.Fatal(err)
	}
	assertNoSpawns(t, marker, 2*time.Second)
	var openSessions int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions
		WHERE connection_id=$1 AND status IN ('open','awaiting_reply')`, connID).Scan(&openSessions); err != nil {
		t.Fatal(err)
	}
	if openSessions != 0 {
		t.Fatalf("仍留 %d 个活跃会话", openSessions)
	}
	// 已建任务必须结算，不能停在 queued/running 变成不可定位运行。
	var taskID int64
	if err := s.m.pg.QueryRow(`SELECT task_id FROM agent_sessions WHERE connection_id=$1
		ORDER BY id DESC LIMIT 1`, connID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		t.Fatalf("任务不可追踪: %v", err)
	}
	if task.Status == "queued" || task.Status == "running" {
		t.Fatalf("任务停在 %s", task.Status)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "error" {
		t.Fatalf("题项终态 = %s", items[0].Status)
	}
}

// 多个调度者并发领取不能越过批次并发上限。
func TestEvaluationConcurrentClaimsRespectConcurrency(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateA := seedEvaluationTemplate(t, s, "flag{conc-a}")
	templateB := seedEvaluationTemplate(t, s, "flag{conc-b}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	snapA, err := s.buildEvaluationSnapshot(templateA)
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := s.buildEvaluationSnapshot(templateB)
	if err != nil {
		t.Fatal(err)
	}
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "conc", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA, snapB},
	})
	if err != nil {
		t.Fatal(err)
	}
	mustClaimBatch(t, s, batchID)
	batch := mustReloadBatch(t, s, batchID)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.startEvaluationAttempt(batch)
		}()
	}
	wg.Wait()
	running, err := s.m.pg.RunningAttemptsForBatch(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if len(running) != 1 {
		t.Fatalf("并发上限 1，实际在途 %d", len(running))
	}
	// go run 需要编译，CLI 启动痕迹会稍后出现；等它出现再核对唯一性。
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && markerSpawns(t, marker) == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if n := markerSpawns(t, marker); n != 1 {
		t.Fatalf("启动了 %d 次 CLI，应为 1", n)
	}
	s.cancelRunningAttempts(batchID)
}

// 批次截止后不再领取新尝试。
func TestEvaluationDeadlineBlocksNewClaims(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{deadline}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	if _, err := s.m.pg.Exec(`UPDATE evaluation_batches
		SET batch_deadline_at = now() - interval '1 minute' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	mustClaimBatch(t, s, batchID)
	started, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID))
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("截止后不应再领取尝试")
	}
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if len(attempts) != 0 {
		t.Fatalf("截止后仍建了 %d 次尝试", len(attempts))
	}
	assertNoSpawns(t, marker, 2*time.Second)
}

// 取消后的终态不被迟到的进程退出覆盖。
func TestEvaluationCanceledNotOverwrittenByLateExit(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateID := seedEvaluationTemplate(t, s, "flag{late-exit}")
	marker := filepath.Join(t.TempDir(), "spawned.log")
	connID := seedEvaluationConnection(t, s, cliMarkerCommand(t, marker))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))
	running, err := s.m.pg.RunningAttemptsForBatch(batchID)
	if err != nil || len(running) != 1 {
		t.Fatalf("running=%v err=%v", running, err)
	}
	if running[0].TaskID == nil || running[0].SessionID == nil {
		t.Fatal("启动后尝试应带任务与会话")
	}
	s.cancelRunningAttempts(batchID)
	sessID := *running[0].SessionID
	taskID := *running[0].TaskID
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && s.cliSup().Running(sessID) {
		time.Sleep(100 * time.Millisecond)
	}
	// 迟到的退出回调：会话已 canceled，守卫必须拒绝改写。
	wonLate, err := s.m.pg.CloseAgentRun(sessID, s.instanceID, 1, "failed", "late_exit")
	if err != nil {
		t.Fatal(err)
	}
	if wonLate {
		t.Fatal("迟到退出不应改写已取消的会话")
	}
	final, _ := s.m.pg.EvaluationAttemptByID(running[0].ID)
	if final.Status != "canceled" {
		t.Fatalf("尝试终态被改写为 %s", final.Status)
	}
	sess, _ := s.m.pg.AgentSessionByID(sessID)
	if sess.Status != "canceled" {
		t.Fatalf("会话终态被改写为 %s", sess.Status)
	}
	if task, err := s.m.pg.GetTask(taskID); err != nil || task == nil {
		t.Fatalf("任务不可追踪: %v", err)
	}
}
