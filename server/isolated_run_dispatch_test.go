package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// U6a 平台侧：隔离执行位置（container/linux_vm）只登记会话、环境与启动授权，
// 进程由受信执行器创建。这里验证「未登记一律拒绝、绝不回退宿主」与
// 「清理证据前不得 closed」。

type isolatedFixture struct {
	OwnerToken   string
	OwnerID      int64
	DeviceToken  string
	ConnectorID  int64
	ConnectionID int64
	TaskID       int64
}

func seedIsolatedFixture(t *testing.T, s *Server, location string) isolatedFixture {
	t.Helper()
	enableConnectorHub(t, s)
	ownerToken := connectorOwner(t, s)
	connectorID, deviceToken, _ := pairConnector(t, s, ownerToken)
	var ownerID int64
	if err := s.m.pg.QueryRow(`SELECT owner_id FROM agent_connectors WHERE id=$1`, connectorID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	var connID int64
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, base_url, command, status,
			execution_location, connector_id, config_source, owner_id)
		VALUES ($1,'claude-cli','','claude -p','unverified',$2,$3,'client',$4) RETURNING id`,
		"u6-conn-"+serverUniqueSuffix(), location, connectorID, ownerID).Scan(&connID); err != nil {
		t.Fatalf("create isolated connection: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM execution_environments WHERE session_id IN
			(SELECT id FROM agent_sessions WHERE connection_id=$1)`, connID)
		_, _ = s.m.pg.Exec(`DELETE FROM executor_run_starts WHERE connection_id=$1`, connID)
		_, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
	})
	taskID := mustParseInt64(seedDispatchChallenge(t, s, "flag{u6-isolated}"))
	// 环境账本按 task.owner_id 做归属校验；把题归到本次配对的 owner 名下。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET owner_id=$1 WHERE id=$2`, ownerID, taskID); err != nil {
		t.Fatalf("reassign task owner: %v", err)
	}
	return isolatedFixture{
		OwnerToken: ownerToken, OwnerID: ownerID, DeviceToken: deviceToken,
		ConnectorID: connectorID, ConnectionID: connID, TaskID: taskID,
	}
}

func (f isolatedFixture) dispatch(t *testing.T, s *Server) (int, map[string]any) {
	t.Helper()
	return connectorCall(t, s, f.OwnerToken, "POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": f.ConnectionID, "task_id": f.TaskID,
	})
}

func containerProfile() isolatedBackendProfile {
	return isolatedBackendProfile{
		Image:        "worker-image",
		Network:      "ctftutor-executor-internal",
		PolicyDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Resources:    db.ExecutionResources{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 8 << 30, ArtifactBytes: 1 << 20},
	}
}

func isolatedRunMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	s.registerExecutorRunRoutes(mux)
	return mux
}

func executorDeviceCall(t *testing.T, s *Server, token, path string, body any) (int, []byte) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	isolatedRunMux(s).ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestIsolatedDispatchRejectsUnregisteredBackend(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, "container")
	// 未登记 profile：必须 503，且零会话、零环境行。
	s.isolatedProfiles = nil
	code, out := f.dispatch(t, s)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("未登记后端应 503，got %d %v", code, out)
	}
	var sessions, envs int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE task_id=$1`, f.TaskID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM execution_environments WHERE user_id=$1`, f.OwnerID).Scan(&envs); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || envs != 0 {
		t.Fatalf("拒绝时必须零副作用，sessions=%d envs=%d", sessions, envs)
	}
}

func TestIsolatedDispatchRejectsUnknownLocation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, "container")
	s.isolatedProfiles = func(string) (isolatedBackendProfile, bool) { return isolatedBackendProfile{}, false }
	code, out := f.dispatch(t, s)
	if code == http.StatusOK {
		t.Fatalf("未就绪后端不得放行: %v", out)
	}
}

func TestIsolatedDispatchCreatesEnvironmentAndCleanupRequiresEvidence(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, "container")
	s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
		if backend != "container" {
			return isolatedBackendProfile{}, false
		}
		return containerProfile(), true
	}

	code, out := f.dispatch(t, s)
	if code != http.StatusOK {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessionID := dispatchSessionID(t, out)
	envID, ok := out["environment_id"].(float64)
	if !ok || envID <= 0 {
		t.Fatalf("dispatch 未返回 environment_id: %v", out)
	}
	var state string
	var managerOwner string
	if err := s.m.pg.QueryRow(`SELECT state, manager_owner FROM execution_environments WHERE id=$1`, int64(envID)).Scan(&state, &managerOwner); err != nil {
		t.Fatal(err)
	}
	if state != "preparing" {
		t.Fatalf("初始环境状态应为 preparing，got %s", state)
	}
	if managerOwner != db.ExecutorExecutionOwner(f.ConnectorID) {
		t.Fatalf("环境 owner 未绑定执行器: %q", managerOwner)
	}

	// 另一台执行器领不到本次授权。
	if otherToken, _ := otherConnectorDevice(t, s, f.OwnerToken); otherToken != "" {
		code, raw := executorDeviceCall(t, s, otherToken, "/api/agenthub/executor/runs/claim",
			map[string]any{"protocol_version": executor.RunProtocolVersion})
		if code == http.StatusOK {
			var resp executor.RunClaimResponse
			if err := json.Unmarshal(raw, &resp); err == nil && resp.Run != nil {
				t.Fatalf("其他执行器不得领取本运行: %+v", resp.Run)
			}
		}
	}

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
	if claim.Run.Backend != "container" || claim.Run.SessionID != sessionID {
		t.Fatalf("启动授权与登记不一致: %+v", claim.Run)
	}

	// 清理只能在停止确认之后：先由平台登记取消，再由执行器确认停止。
	if code, out := connectorCall(t, s, f.OwnerToken, "POST",
		fmt.Sprintf("/api/agenthub/sessions/%d/cancel", sessionID), nil); code != http.StatusOK {
		t.Fatalf("cancel: %d %v", code, out)
	}
	code, raw = executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/stop",
		map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": sessionID,
			"epoch": 1, "final_status": "canceled", "reason": "test_cancel"})
	if code != http.StatusOK {
		t.Fatalf("stop ack: %d %s", code, raw)
	}

	// 无证据的清理必须被拒，环境不得变成 closed。
	code, raw = executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/cleanup",		map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": sessionID, "epoch": 1,
			"report": map[string]any{"outcome": "closed", "evidence_ref": ""}})
	if code == http.StatusOK {
		t.Fatalf("缺证据的清理不得成功: %s", raw)
	}
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments WHERE id=$1`, int64(envID)).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state == "closed" {
		t.Fatal("缺证据时环境不得 closed")
	}

	// 带证据的清理成功并可重复。
	cleanup := map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": sessionID, "epoch": 1,
		"report": map[string]any{"outcome": "closed", "instance_ref": "ctftutor-exec-x-abc123", "evidence_ref": "container=x state=removed"}}
	for i := 0; i < 2; i++ {
		code, raw = executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/cleanup", cleanup)
		if code != http.StatusOK {
			t.Fatalf("cleanup #%d: %d %s", i+1, code, raw)
		}
	}
	if err := s.m.pg.QueryRow(`SELECT state FROM execution_environments WHERE id=$1`, int64(envID)).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "closed" {
		t.Fatalf("带证据清理后环境应 closed，got %s", state)
	}
}

func TestIsolatedDispatchHidesForeignOwner(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, "container")
	s.isolatedProfiles = func(string) (isolatedBackendProfile, bool) { return containerProfile(), true }
	other := connectorOwner(t, s)
	code, _ := connectorCall(t, s, other, "POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": f.ConnectionID, "task_id": f.TaskID,
	})
	if code != http.StatusNotFound {
		t.Fatalf("他人连接应 404，got %d", code)
	}
	if _, err := s.m.pg.ExecutionEnvironmentForSession(1, 1, f.OwnerID); err != nil && err != sql.ErrNoRows {
		t.Fatalf("环境查询不应返回其他错误: %v", err)
	}
}

func TestExecutorRunDevicePathsAreJWTAuthExempt(t *testing.T) {
	for _, p := range ExecutorRunDevicePaths() {
		if _, ok := connectorDevicePaths[p]; !ok {
			t.Fatalf("设备端路径 %s 未并入 requireAuth 豁免表", p)
		}
	}
	if len(ExecutorRunDevicePaths()) == 0 {
		t.Fatal("设备端路径清单不能为空")
	}
}
