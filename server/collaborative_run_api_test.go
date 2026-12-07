package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// U7 统一派题面板的后端契约：协作派题（planner_worker）与运行态读投影。
// 独立 test 库；本文件不启动容器/VM，也不调用真实模型。

func seedSolveProfile(t *testing.T, s *Server, format, model, apiKey string) int64 {
	t.Helper()
	id, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "u7ui-" + serverUniqueSuffix(), Format: format, Model: model, APIKey: apiKey,
		ContextWindowK: 8, MaxTokens: 512,
	})
	if err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
	return id
}

func TestSeedSolveProfileUniqueNames(t *testing.T) {
	s, _ := newCTFTestServer(t)
	for range 100 {
		seedSolveProfile(t, s, "openai", "fixture-model", "sk-test-fixture")
	}
}

func enableContainerProfile(s *Server) {
	s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
		if backend != executor.BackendContainer {
			return isolatedBackendProfile{}, false
		}
		return containerProfile(), true
	}
}

func solveRunBody(f isolatedFixture, plannerID, workerID int64, requestID string) map[string]any {
	body := map[string]any{
		"connection_id":      f.ConnectionID,
		"planner_profile_id": plannerID,
		"worker_profile_id":  workerID,
		"worker_limit":       2,
		"budget":             map[string]any{"max_requests": 5, "max_tokens": 100000, "max_output_tokens": 512},
	}
	if requestID != "" {
		body["request_id"] = requestID
	}
	return body
}

func countTaskSessions(t *testing.T, s *Server, taskID int64) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE task_id=$1`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Covers AE6（数据层）与 R1/R2：panel 提交一次只建一份运行、一个环境，且运行类型
// 是 builtin_worker；重复 request_id 不再建环境。
func TestSolveRunDispatchCreatesPlannerWorkerRun(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
	workerID := seedSolveProfile(t, s, "anthropic", "worker-model", "sk-test-worker-secret")

	path := fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID)
	code, out := connectorCall(t, s, f.OwnerToken, "POST", path, solveRunBody(f, plannerID, workerID, "u7ui-req-1"))
	if code != http.StatusOK {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	if out["strategy"] != db.StrategyPlannerWorker || out["execution_location"] != executor.BackendContainer {
		t.Fatalf("dispatch 返回与策略不一致: %v", out)
	}
	if out["environment_state"] != "preparing" {
		t.Fatalf("新运行环境应从 preparing 开始: %v", out)
	}

	sess, err := s.m.pg.AgentSessionByID(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.RuntimeKind != executor.KindBuiltinWorker {
		t.Fatalf("运行时类型应为 builtin_worker，got %q", sess.RuntimeKind)
	}
	run, err := s.m.pg.CollaborativeRunBySession(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Strategy != db.StrategyPlannerWorker || run.WorkerLimit != 2 {
		t.Fatalf("协作运行行不符: %+v", run)
	}
	if run.PlannerSnapshot.Model != "planner-model" || run.WorkerSnapshot.Model != "worker-model" {
		t.Fatalf("角色快照应分别记录两套模型: planner=%+v worker=%+v", run.PlannerSnapshot, run.WorkerSnapshot)
	}
	if run.WorkerSnapshot.ConfigDigest == "" || strings.Contains(string(run.Budget), "api_key") {
		t.Fatalf("快照/预算不得带凭据: digest=%q budget=%s", run.WorkerSnapshot.ConfigDigest, run.Budget)
	}
	var budget db.RunBudget
	if err := json.Unmarshal(run.Budget, &budget); err != nil || budget.MaxRequests != 5 || budget.MaxOutputTokens != 512 {
		t.Fatalf("预算声明未落库: %s %v", run.Budget, err)
	}
	var envState, backend string
	if err := s.m.pg.QueryRow(`SELECT state, backend FROM execution_environments WHERE session_id=$1 AND epoch=1`, sessID).
		Scan(&envState, &backend); err != nil {
		t.Fatalf("环境行: %v", err)
	}
	if envState != "preparing" || backend != executor.BackendContainer {
		t.Fatalf("环境预留不符: state=%s backend=%s", envState, backend)
	}
	var starts int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM executor_run_starts WHERE session_id=$1 AND epoch=1`, sessID).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("应登记且只登记一份启动授权，got %d", starts)
	}

	// 同 request_id 重放：返回同一会话，不再建环境。
	code, again := connectorCall(t, s, f.OwnerToken, "POST", path, solveRunBody(f, plannerID, workerID, "u7ui-req-1"))
	if code != http.StatusOK {
		t.Fatalf("idempotent dispatch: %d %v", code, again)
	}
	if again["existing"] != true || dispatchSessionID(t, again) != sessID {
		t.Fatalf("同 request_id 必须命中既有运行: %v", again)
	}
	if n := countTaskSessions(t, s, f.TaskID); n != 1 {
		t.Fatalf("同 request_id 不得多建会话，got %d", n)
	}
}

// R1/KTD6：执行器领到的启动授权必须带 aud 分离的 MCP 与模型能力，且题面不含 flag/探针原文。
func TestSolveRunClaimCarriesCollabCapabilities(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
	workerID := seedSolveProfile(t, s, "openai", "worker-model", "sk-test-worker-secret")
	code, out := connectorCall(t, s, f.OwnerToken, "POST",
		fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), solveRunBody(f, plannerID, workerID, ""))
	if code != http.StatusOK {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)

	code, raw := executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/claim",
		map[string]any{"protocol_version": executor.RunProtocolVersion})
	if code != http.StatusOK {
		t.Fatalf("claim: %d %s", code, raw)
	}
	var claim executor.RunClaimResponse
	if err := json.Unmarshal(raw, &claim); err != nil {
		t.Fatalf("claim decode: %v", err)
	}
	if claim.Run == nil {
		t.Fatalf("claim 应返回启动授权: %s", raw)
	}
	if claim.Run.RuntimeKind != executor.KindBuiltinWorker || claim.Run.SessionID != sessID {
		t.Fatalf("启动授权未声明 builtin_worker: %+v", claim.Run)
	}
	if claim.Run.MCP == nil || claim.Run.Model == nil {
		t.Fatalf("协作运行必须同时下发 MCP 与模型能力: %+v", claim.Run)
	}
	if claim.Run.MCP.Token == "" || claim.Run.Model.Token == "" || claim.Run.MCP.Token == claim.Run.Model.Token {
		t.Fatal("MCP 与模型能力必须是分开的令牌")
	}
	if claim.Run.Model.EndpointID != executor.MCPEndpointWorkerModel {
		t.Fatalf("模型能力端点登记不符: %q", claim.Run.Model.EndpointID)
	}
	for _, leak := range []string{"flag{u6-isolated}", dispatchFlagSHA("flag{u6-isolated}"), "expected_sha256", "sk-test-"} {
		if strings.Contains(claim.Run.Prompt, leak) {
			t.Fatalf("派题题面不得含 %q", leak)
		}
	}
}

// R12/allowlist：运行态投影只回角色/槽位/意图/模型/序号，不含 flag、探针说明、
// 凭据与配置摘要。
func TestSolveRunStateProjectionIsAllowlisted(t *testing.T) {
	s, _ := newCTFTestServer(t)
	flag := "flag{u7ui-state-" + serverUniqueSuffix() + "}"
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
	workerID := seedSolveProfile(t, s, "openai", "worker-model", "sk-test-worker-secret")
	code, out := connectorCall(t, s, f.OwnerToken, "POST",
		fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), solveRunBody(f, plannerID, workerID, ""))
	if code != http.StatusOK {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)

	// 一次 planner 轮次 + 一次 worker 回合，检验单时间线的 role/slot/intent/model/seq。
	// worker 回合锚定真实意图节点（run_model_calls.intent_id 有 FK）。
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, f.TaskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(expID).AddIntent(map[string]any{"summary": "i"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	ledger := db.NewBudgetLedger(s.m.pg, 4096)
	if _, err := ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: db.ModelCallRef{SessionID: sessID, Epoch: 1, WorkerSlot: db.PlannerWorkerSlot, CallID: "planner-1", AttemptNo: 1},
		Role:         "planner", ProfileID: plannerID, MaxOutputTokens: 64,
	}); err != nil {
		t.Fatalf("reserve planner call: %v", err)
	}
	if _, err := ledger.Reserve(db.ReserveModelCallReq{
		ModelCallRef: db.ModelCallRef{SessionID: sessID, Epoch: 1, WorkerSlot: 0, CallID: "worker-1", AttemptNo: 1},
		Role:         "worker", IntentID: intentID, ProfileID: workerID, MaxOutputTokens: 64,
	}); err != nil {
		t.Fatalf("reserve worker call: %v", err)
	}

	code, raw := connectorCall(t, s, f.OwnerToken, "GET", fmt.Sprintf("/api/agenthub/sessions/%d/run-state", sessID), nil)
	if code != http.StatusOK {
		t.Fatalf("run-state: %d %v", code, raw)
	}
	body, _ := json.Marshal(raw)
	for _, leak := range []string{flag, "expected_sha256", "sk-test-", "config_digest", "api_key"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("运行态投影泄露 %q: %s", leak, body)
		}
	}
	runView, _ := raw["run"].(map[string]any)
	if runView["strategy"] != db.StrategyPlannerWorker || runView["worker_limit"] != float64(2) {
		t.Fatalf("run 投影不符: %v", runView)
	}
	if planner, _ := runView["planner"].(map[string]any); planner["model"] != "planner-model" {
		t.Fatalf("planner 角色投影不符: %v", runView["planner"])
	}
	if worker, _ := runView["worker"].(map[string]any); worker["model"] != "worker-model" || worker["format"] != "openai" {
		t.Fatalf("worker 角色投影不符: %v", runView["worker"])
	}
	env, _ := raw["environment"].(map[string]any)
	if env == nil || env["state"] != "preparing" {
		t.Fatalf("环境投影不符: %v", raw["environment"])
	}
	events, _ := raw["events"].([]any)
	if len(events) != 2 {
		t.Fatalf("应投影两条模型调用，got %v", raw["events"])
	}
	first, _ := events[0].(map[string]any)
	second, _ := events[1].(map[string]any)
	if first["role"] != "planner" || first["slot"] != float64(db.PlannerWorkerSlot) {
		t.Fatalf("planner 轮次投影不符: %v", first)
	}
	if second["role"] != "worker" || second["slot"] != float64(0) || second["intent_id"] != float64(intentID) ||
		second["model"] != "worker-model" {
		t.Fatalf("worker 回合投影不符: %v", second)
	}
	if seq, _ := second["seq"].(float64); seq <= 0 {
		t.Fatalf("投影必须带单调 seq: %v", second)
	}
	if assignments, _ := raw["assignments"].([]any); assignments == nil || len(assignments) != 0 {
		t.Fatalf("未领取时 assignments 应为空数组: %v", raw["assignments"])
	}

	// 列表投影：一条运行，带环境状态，供面板刷新后恢复。
	code, list := connectorCall(t, s, f.OwnerToken, "GET", fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), nil)
	if code != http.StatusOK {
		t.Fatalf("solve-runs list: %d %v", code, list)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应只有本次运行，got %v", list["items"])
	}
	item, _ := items[0].(map[string]any)
	if itemEnv, _ := item["environment"].(map[string]any); itemEnv["state"] != "preparing" {
		t.Fatalf("列表环境状态不符: %v", item["environment"])
	}
}

// 非管理者 404；显式坏配置在创建会话前拒绝（零会话零环境）。
func TestSolveRunDispatchGatesAndRejectsBadConfig(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
	workerID := seedSolveProfile(t, s, "openai", "worker-model", "sk-test-worker-secret")
	path := fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID)

	trainee := connectorTrainee(t, s)
	if code, _ := connectorCall(t, s, trainee, "POST", path, solveRunBody(f, plannerID, workerID, "")); code != http.StatusNotFound {
		t.Fatalf("非管理者应 404，got %d", code)
	}

	cases := []struct {
		name string
		body map[string]any
		code int
	}{
		{"budget missing", map[string]any{
			"connection_id": f.ConnectionID, "planner_profile_id": plannerID,
			"worker_profile_id": workerID, "worker_limit": 1,
		}, http.StatusBadRequest},
		{"profile missing", map[string]any{
			"connection_id": f.ConnectionID, "planner_profile_id": plannerID,
			"worker_profile_id": workerID, "worker_limit": 0,
		}, http.StatusBadRequest},
		{"profile unavailable", func() map[string]any {
			b := solveRunBody(f, plannerID, workerID, "")
			b["worker_profile_id"] = int64(999999)
			return b
		}(), http.StatusBadRequest},
		{"worker limit too high", func() map[string]any {
			b := solveRunBody(f, plannerID, workerID, "")
			b["worker_limit"] = maxCollaborativeWorkerLimit + 1
			return b
		}(), http.StatusBadRequest},
	}
	for _, c := range cases {
		if code, out := connectorCall(t, s, f.OwnerToken, "POST", path, c.body); code != c.code {
			t.Fatalf("%s: want %d, got %d %v", c.name, c.code, code, out)
		}
	}
	if n := countTaskSessions(t, s, f.TaskID); n != 0 {
		t.Fatalf("拒绝路径必须零会话，got %d", n)
	}
	var envs int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM execution_environments WHERE user_id=$1`, f.OwnerID).Scan(&envs); err != nil {
		t.Fatal(err)
	}
	if envs != 0 {
		t.Fatalf("拒绝路径必须零环境，got %d", envs)
	}

	// 非隔离连接（宿主 CLI）不能选协作策略。
	hostConn, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "u7ui-host-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, hostConn) })
	body := solveRunBody(f, plannerID, workerID, "")
	body["connection_id"] = hostConn
	if code, out := connectorCall(t, s, f.OwnerToken, "POST", path, body); code != http.StatusBadRequest {
		t.Fatalf("非隔离连接应 400，got %d %v", code, out)
	}
}
