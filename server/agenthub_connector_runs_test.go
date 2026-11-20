package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// U5 平台侧：Windows 运行的取消/停止/终态/租约与固定评测拒绝。
//
// 设备端路由在 testRunMux 里单独注册：requireAuth 的精确豁免表由 server.go
// 主控接线，测试直接走 handler 组合，不伪造 JWT 当设备令牌。

// connectorRunFakeKey 是替身 profile 密钥：只用于断言它不落库、不进日志字段。
const connectorRunFakeKey = "sk-u5-fake-secret-notreal"

type connectorRunFixture struct {
	OwnerToken   string
	OwnerID      int64
	DeviceToken  string
	ConnectorID  int64
	ConnectionID int64
	TaskID       int64
	Flag         string
}

func seedConnectorRunFixture(t *testing.T, s *Server, flag string, timeoutMS int) connectorRunFixture {
	t.Helper()
	enableConnectorHub(t, s)
	ownerToken := connectorOwner(t, s)
	connectorID, deviceToken, _ := pairConnector(t, s, ownerToken)
	profile := &db.LLMProfile{
		Name: "u5-profile-" + serverUniqueSuffix(), Format: "anthropic",
		Model: "claude-u5-test", APIKey: connectorRunFakeKey, Streaming: true,
	}
	profileID, err := s.m.pg.SaveProfile(profile)
	if err != nil {
		t.Fatalf("create profile: %v", err)
	}
	var ownerID int64
	if err := s.m.pg.QueryRow(`SELECT owner_id FROM agent_connectors WHERE id=$1`, connectorID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	dc, err := s.m.pg.UpsertAgentDiscoveredClient(db.AgentDiscoveredClientUpsert{
		ConnectorID: connectorID, OwnerID: ownerID, ClientKey: "claude-native-" + serverUniqueSuffix(),
		RuntimeKind: "claude", Label: "Claude Code", Version: "2.1.326", IdentitySHA256: "sha256:fake",
		Argv: `["C:\\Tools\\Fake Claude\\claude.exe","-p"]`,
	})
	if err != nil {
		t.Fatalf("discovered client: %v", err)
	}
	var connID int64
	// owner_id 必须落在派题人身上：ConnectorDispatchGate 对 windows_connector 行只按
	// 连接归属放行（NULL 归属一律 404）。授权状态默认 authorized 由列默认值给出，
	// 未授权的回归在 agenthub_connector_wire_test.go 单独覆盖。
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, base_url, command, status,
			execution_location, connector_id, discovered_client_id, config_source, llm_profile_id, timeout_ms, owner_id)
		VALUES ($1,'claude-cli','','claude -p','unverified','windows_connector',$2,$3,'llm_profile',$4,$5,$6) RETURNING id`,
		"u5-conn-"+serverUniqueSuffix(), connectorID, dc.ID, profileID, timeoutMS, ownerID).Scan(&connID); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profileID)
	})
	taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
	return connectorRunFixture{
		OwnerToken: ownerToken, OwnerID: ownerID, DeviceToken: deviceToken, ConnectorID: connectorID,
		ConnectionID: connID, TaskID: taskID, Flag: flag,
	}
}

func (f connectorRunFixture) dispatch(t *testing.T, s *Server) (int, map[string]any) {
	t.Helper()
	return connectorCall(t, s, f.OwnerToken, "POST", "/api/agenthub/dispatch", map[string]any{
		"connection_id": f.ConnectionID, "task_id": f.TaskID,
	})
}

func (f connectorRunFixture) cancel(t *testing.T, s *Server, sessionID int64) (int, map[string]any) {
	t.Helper()
	return connectorCall(t, s, f.OwnerToken, "POST",
		fmt.Sprintf("/api/agenthub/sessions/%d/cancel", sessionID), nil)
}

func dispatchSessionID(t *testing.T, out map[string]any) int64 {
	t.Helper()
	id, ok := out["session_id"].(float64)
	if !ok || id <= 0 {
		t.Fatalf("dispatch 未返回 session_id: %v", out)
	}
	return int64(id)
}

// testRunMux 只注册 U5 的设备端路由。
func testRunMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	s.registerAgentConnectorRunRoutes(mux)
	return mux
}

func runDeviceCall(t *testing.T, s *Server, token, path string, body any) (int, []byte) {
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
	testRunMux(s).ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (f connectorRunFixture) claim(t *testing.T, s *Server) (*connector.RunStartPayload, map[string]any) {
	t.Helper()
	code, raw := runDeviceCall(t, s, f.DeviceToken, "/api/agenthub/connector/runs/claim",
		map[string]any{"protocol_version": connector.ProtocolVersion})
	if code != 200 {
		t.Fatalf("claim: %d %s", code, raw)
	}
	var resp connector.RunClaimResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("claim decode: %v", err)
	}
	var generic map[string]any
	_ = json.Unmarshal(raw, &generic)
	return resp.Run, generic
}

func (f connectorRunFixture) sendEvents(t *testing.T, s *Server, sessionID int64, epoch int64, events []map[string]any) (int, map[string]any) {
	t.Helper()
	code, raw := runDeviceCall(t, s, f.DeviceToken, "/api/agenthub/connector/runs/events", map[string]any{
		"protocol_version": connector.ProtocolVersion,
		"session_id":       sessionID, "epoch": epoch, "events": events,
	})
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return code, out
}

func (f connectorRunFixture) lease(t *testing.T, s *Server, sessionID, epoch int64) (int, map[string]any) {
	t.Helper()
	code, raw := runDeviceCall(t, s, f.DeviceToken, "/api/agenthub/connector/runs/lease", map[string]any{
		"protocol_version": connector.ProtocolVersion, "session_id": sessionID, "epoch": epoch, "lease_ms": 30000,
	})
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return code, out
}

func (f connectorRunFixture) ackStop(t *testing.T, s *Server, sessionID, epoch int64, finalStatus, reason string) (int, map[string]any) {
	t.Helper()
	code, raw := runDeviceCall(t, s, f.DeviceToken, "/api/agenthub/connector/runs/stop", map[string]any{
		"protocol_version": connector.ProtocolVersion, "session_id": sessionID, "epoch": epoch,
		"final_status": finalStatus, "reason": reason,
	})
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return code, out
}

func pendingStop(t *testing.T, s *Server, connectorID, sessionID int64) *db.ConnectorRunStop {
	t.Helper()
	stop, err := s.m.pg.PendingConnectorRunStop(connectorID, sessionID, 1)
	if err != nil {
		t.Fatalf("pending stop: %v", err)
	}
	return stop
}

// 1. 取消早于领取：不再生成启动载荷，授权收敛为 canceled，没有进程可停。
func TestConnectorRunCancelBeforeClaimStartsNothing(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-pre-claim}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	code, out = f.cancel(t, s, sessID)
	if code != 200 || out["stop_pending"] != true || out["session_status"] != "stopping" {
		t.Fatalf("取消应先返回停止待确认: %d %v", code, out)
	}
	if sess, _ := s.m.pg.AgentSessionByID(sessID); sess.Status != "open" {
		t.Fatalf("ack 之前不得落终态: %s", sess.Status)
	}
	run, resp := f.claim(t, s)
	if run != nil {
		t.Fatalf("取消后不得再生成启动载荷: %v", resp["run"])
	}
	sess, _ := s.m.pg.AgentSessionByID(sessID)
	if sess.Status != "canceled" || sess.TerminalReason != "user_canceled" {
		t.Fatalf("会话终态 = %s/%s", sess.Status, sess.TerminalReason)
	}
	if stop := pendingStop(t, s, f.ConnectorID, sessID); stop != nil {
		t.Fatalf("授权收敛后不应残留待确认停止: %+v", stop)
	}
}

// 2. 领取后取消：停止待确认 → 设备 ack → 落 canceled；终态后输出与重复 seq 被拒。
func TestConnectorRunCancelWaitsForAckAndLandsTerminal(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-cancel-ack}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	run, _ := f.claim(t, s)
	if run == nil || run.SessionID != sessID || run.Epoch != 1 {
		t.Fatalf("claim 载荷不完整: %+v", run)
	}
	if strings.Contains(run.Prompt, f.Flag) {
		t.Fatal("派题 prompt 不得包含 expected flag")
	}
	if len(run.Argv) == 0 || run.MCP == nil || run.MCP.Token == "" || run.RunConfig == nil {
		t.Fatalf("启动载荷缺少 argv/中继/配置: %+v", run)
	}
	if len(run.RunConfig.Files) == 0 || run.RunConfig.Fingerprint == "" {
		t.Fatalf("profile 来源必须带配置快照: %+v", run.RunConfig)
	}
	code, evs := f.sendEvents(t, s, sessID, 1, []map[string]any{
		{"seq": 1, "stream": "stdout", "text": `{"type":"assistant","message":{"content":[{"type":"text","text":"第一段分析"}]}}`},
		{"seq": 2, "stream": "stderr", "text": "诊断行"},
	})
	if code != 200 || evs["accepted"].(float64) != 2 {
		t.Fatalf("事件接收: %d %v", code, evs)
	}
	// 重复 seq 不得重复落库。
	code, evs = f.sendEvents(t, s, sessID, 1, []map[string]any{
		{"seq": 1, "stream": "stdout", "text": `{"type":"assistant","message":{"content":[{"type":"text","text":"第一段分析"}]}}`},
	})
	if code != 200 || evs["accepted"].(float64) != 0 {
		t.Fatalf("重复 seq 应被拒: %d %v", code, evs)
	}
	turns, err := s.m.pg.ListAgentTurns(sessID, 0, 50)
	if err != nil || len(turns) != 1 || turns[0].Content != "第一段分析" {
		t.Fatalf("回合落库 = %+v err=%v", turns, err)
	}

	code, out = f.cancel(t, s, sessID)
	if code != 200 || out["stop_pending"] != true {
		t.Fatalf("取消应返回停止待确认: %d %v", code, out)
	}
	if sess, _ := s.m.pg.AgentSessionByID(sessID); sess.Status != "open" {
		t.Fatalf("ack 之前不得落终态: %s", sess.Status)
	}
	if stop := pendingStop(t, s, f.ConnectorID, sessID); stop == nil || stop.FinalStatus != "canceled" {
		t.Fatalf("应有 canceled 停止命令: %+v", stop)
	}
	// 租约校验应直接告诉连接器停止。
	code, lease := f.lease(t, s, sessID, 1)
	if code != 200 || lease["valid"] != false || lease["stop"] != true || lease["final_status"] != "canceled" {
		t.Fatalf("租约应返回停止: %d %v", code, lease)
	}
	code, ack := f.ackStop(t, s, sessID, 1, "canceled", "user_canceled")
	if code != 200 || ack["session_status"] != "canceled" {
		t.Fatalf("ack 应落 canceled: %d %v", code, ack)
	}
	// 终态之后的迟到输出一律拒绝。
	code, evs = f.sendEvents(t, s, sessID, 1, []map[string]any{
		{"seq": 3, "stream": "stdout", "text": `{"type":"assistant","message":{"content":[{"type":"text","text":"迟到输出"}]}}`},
	})
	if code != http.StatusConflict || evs["code"] != "run_closed" {
		t.Fatalf("终态后输出应被拒: %d %v", code, evs)
	}
}

// 3. flag 命中后下发 done 停止命令；设备不能自报 done；ack 后任务可结算。
func TestConnectorRunFlagMatchStopsWithDoneFinalStatus(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-done}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	run, _ := f.claim(t, s)
	if run == nil || run.MCP == nil {
		t.Fatal("claim 未返回中继令牌")
	}
	// 设备自报 done 必须被拒（flag 只能由平台探针裁决）。
	code, ack := f.ackStop(t, s, sessID, 1, "done", "self_reported")
	if code != http.StatusConflict || ack["code"] != "final_status_rejected" {
		t.Fatalf("连接器自报 done 应被拒: %d %v", code, ack)
	}
	// 走平台 MCP：submit_flag 命中 → 下发 done 停止命令。
	code, mcp := mcpAgentCall(t, s, run.MCP.Token, 1, "tools/call", map[string]any{
		"name": "submit_flag", "arguments": map[string]any{"flag": f.Flag},
	})
	if code != 200 {
		t.Fatalf("mcp submit_flag: %d %v", code, mcp)
	}
	stop := pendingStop(t, s, f.ConnectorID, sessID)
	if stop == nil || stop.FinalStatus != "done" {
		t.Fatalf("应下发 done 停止命令: %+v", stop)
	}
	code, ack = f.ackStop(t, s, sessID, 1, "", "")
	if code != 200 || ack["session_status"] != "done" {
		t.Fatalf("ack 应落 done: %d %v", code, ack)
	}
	// 旧 epoch 的令牌在收尾后不能再调工具。
	code, _ = mcpAgentCall(t, s, run.MCP.Token, 1, "tools/call", map[string]any{
		"name": "list_scope", "arguments": map[string]any{},
	})
	if code == 200 {
		t.Fatal("终态后会话令牌必须失效")
	}
}

// mcpAgentCall 走 /mcp 端点；epoch>0 时带 X-CTF-Run-Epoch（连接器中继会带上）。
func mcpAgentCall(t *testing.T, s *Server, token string, epoch int64, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if epoch > 0 {
		req.Header.Set("X-CTF-Run-Epoch", fmt.Sprint(epoch))
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// 4. 墙钟截止：平台下发 timeout 停止命令，ack 后落 failed/timeout。
func TestConnectorRunTimeoutIssuesStop(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-timeout}", 150)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	if run, _ := f.claim(t, s); run == nil {
		t.Fatal("claim 未返回运行")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if stop := pendingStop(t, s, f.ConnectorID, sessID); stop != nil {
			if stop.FinalStatus != "failed" || stop.Reason != "timeout" {
				t.Fatalf("超时停止命令 = %+v", stop)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("墙钟截止后应下发停止命令")
		}
		time.Sleep(50 * time.Millisecond)
	}
	code, ack := f.ackStop(t, s, sessID, 1, "failed", "timeout")
	if code != 200 || ack["session_status"] != "failed" {
		t.Fatalf("ack 应落 failed: %d %v", code, ack)
	}
	if sess, _ := s.m.pg.AgentSessionByID(sessID); sess.TerminalReason != "timeout" {
		t.Fatalf("terminal_reason = %s", sess.TerminalReason)
	}
}

// 5. 旧 epoch 与跨会话归属被拒。
func TestConnectorRunRejectsStaleEpoch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-epoch}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	if run, _ := f.claim(t, s); run == nil {
		t.Fatal("claim 未返回运行")
	}
	code, evs := f.sendEvents(t, s, sessID, 2, []map[string]any{
		{"seq": 1, "stream": "stdout", "text": "x"},
	})
	if code != http.StatusConflict || evs["code"] != "epoch_mismatch" {
		t.Fatalf("旧 epoch 输出应被拒: %d %v", code, evs)
	}
	code, lease := f.lease(t, s, sessID, 9)
	if code != http.StatusConflict || lease["code"] != "epoch_mismatch" {
		t.Fatalf("旧 epoch 租约应被拒: %d %v", code, lease)
	}
	// 另一台设备的令牌看不到这次运行。
	otherToken, otherID := otherConnectorDevice(t, s, f.OwnerToken)
	code, raw := runDeviceCall(t, s, otherToken, "/api/agenthub/connector/runs/events", map[string]any{
		"protocol_version": connector.ProtocolVersion, "session_id": sessID, "epoch": 1,
		"events": []map[string]any{{"seq": 9, "stream": "stdout", "text": "跨设备"}},
	})
	if code != 404 || otherID == f.ConnectorID {
		t.Fatalf("跨设备写入应 404: %d %s", code, raw)
	}
}

func otherConnectorDevice(t *testing.T, s *Server, ownerToken string) (string, int64) {
	t.Helper()
	id, token, _ := pairConnector(t, s, ownerToken)
	return token, id
}

// 6. 长于租约 TTL 的运行靠设备心跳续租；租约校验本身也是心跳。
func TestConnectorRunLeaseRenewedBeyondTTL(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-lease}", 0)
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	if run, _ := f.claim(t, s); run == nil {
		t.Fatal("claim 未返回运行")
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET lease_expires_at=now()+interval '1 second' WHERE id=$1`, sessID); err != nil {
		t.Fatal(err)
	}
	code, lease := f.lease(t, s, sessID, 1)
	if code != 200 || lease["valid"] != true || lease["stop"] != false {
		t.Fatalf("租约校验应有效: %d %v", code, lease)
	}
	var extended bool
	if err := s.m.pg.QueryRow(`SELECT lease_expires_at > now()+interval '4 minutes' FROM agent_sessions WHERE id=$1`,
		sessID).Scan(&extended); err != nil || !extended {
		t.Fatalf("设备心跳应把租约推后: %v %v", extended, err)
	}
}

// 7. Windows 连接的 bypass 默认关闭，需连接级开关 + 部署级显式确认。
func TestConnectorRunDefaultsNoBypass(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-bypass}", 0)
	// 每次都用新题：同一任务的活跃租约会让下一次派题被判 busy。
	claimBypass := func() bool {
		taskID := mustParseInt64(seedDispatchChallenge(t, s, "flag{u5-bypass-"+serverUniqueSuffix()+"}"))
		code, out := connectorCall(t, s, f.OwnerToken, "POST", "/api/agenthub/dispatch", map[string]any{
			"connection_id": f.ConnectionID, "task_id": taskID,
		})
		if code != 200 {
			t.Fatalf("dispatch: %d %v", code, out)
		}
		run, _ := f.claim(t, s)
		if run == nil {
			t.Fatal("claim 未返回运行")
		}
		return run.BypassPerms
	}
	if claimBypass() {
		t.Fatal("Windows 连接默认不得绕过权限")
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_connections SET bypass_perms=true WHERE id=$1`, f.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if claimBypass() {
		t.Fatal("缺少部署级显式确认时仍不得绕过权限")
	}
	if err := s.m.pg.SetSetting("agent_platforms.connector_allow_bypass", "1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.SetSetting("agent_platforms.connector_allow_bypass", "0") })
	if !claimBypass() {
		t.Fatal("连接与部署两处都显式确认后才允许 bypass")
	}
	// 替身密钥不得出现在会话行/回合/审计里。
	var leaked int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_sessions WHERE title LIKE '%'||$1||'%' OR terminal_reason LIKE '%'||$1||'%'`,
		connectorRunFakeKey).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("会话行泄露密钥: %d %v", leaked, err)
	}
}

// 8. 固定评测三处拒绝 Windows 连接。
func TestEvaluationRejectsWindowsConnectorConnection(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-eval}", 0)
	templateID := seedEvaluationTemplate(t, s, "flag{u5-eval-template}")

	// 处一：创建批次。
	code, out := connectorCall(t, s, f.OwnerToken, "POST", "/api/ctf/evaluations", map[string]any{
		"title": "u5-eval", "connection_id": f.ConnectionID, "task_ids": []int64{templateID},
		"max_concurrency": 1, "max_attempts": 1, "attempt_timeout_seconds": 60, "batch_seconds": 600,
	})
	if code != 400 {
		t.Fatalf("创建批次应拒绝 Windows 连接: %d %v", code, out)
	}

	// 处二：claim 阶段（批次建好后连接被改成 Windows 执行）。
	localConn := seedEvaluationConnection(t, s, "echo hi")
	batchID := seedBatchWithSnapshot(t, s, templateID, localConn, "u5-"+serverUniqueSuffix())
	mustClaimBatch(t, s, batchID)
	if _, err := s.m.pg.Exec(`UPDATE agent_connections SET execution_location='windows_connector', connector_id=$2 WHERE id=$1`,
		localConn, f.ConnectorID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID)); err != nil {
		t.Fatal(err)
	}
	assertAttemptReason(t, s, batchID, "windows_connector_unsupported")
	if batch := mustReloadBatch(t, s, batchID); batch.Status != "blocked" {
		t.Fatalf("批次应被 blocked: %s", batch.Status)
	}
}

// 处三：claim 之后、spawn 之前连接被改成 Windows 执行，也不得启动进程。
func TestEvaluationRejectsWindowsConnectorAtSpawn(t *testing.T) {
	s, _ := newCTFTestServer(t)
	f := seedConnectorRunFixture(t, s, "flag{u5-eval-spawn}", 0)
	templateID := seedEvaluationTemplate(t, s, "flag{u5-eval-spawn-template}")
	localConn := seedEvaluationConnection(t, s, "echo hi")
	batchID := seedBatchWithSnapshot(t, s, templateID, localConn, "u5s-"+serverUniqueSuffix())
	mustClaimBatch(t, s, batchID)

	evalAttemptBarrier = func(stage string, bid, aid int64) {
		if stage != evalBarrierBeforeSpawn {
			return
		}
		_, _ = s.m.pg.Exec(`UPDATE agent_connections SET execution_location='windows_connector', connector_id=$2 WHERE id=$1`,
			localConn, f.ConnectorID)
	}
	t.Cleanup(func() { evalAttemptBarrier = nil })

	if _, err := s.startEvaluationAttempt(mustReloadBatch(t, s, batchID)); err != nil {
		t.Fatal(err)
	}
	assertAttemptReason(t, s, batchID, "windows_connector_unsupported")
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) != 1 || attempts[0].SessionID == nil {
		t.Fatalf("尝试应可追踪: %+v err=%v", attempts, err)
	}
	if s.cliSup().Running(*attempts[0].SessionID) {
		t.Fatal("拒绝的尝试不得留下进程")
	}
}

func assertAttemptReason(t *testing.T, s *Server, batchID int64, reason string) {
	t.Helper()
	attempts, err := s.m.pg.ListBatchAttempts(batchID)
	if err != nil || len(attempts) == 0 {
		t.Fatalf("attempts: %+v err=%v", attempts, err)
	}
	if attempts[0].Reason != reason {
		t.Fatalf("尝试原因 = %q，期望 %q", attempts[0].Reason, reason)
	}
	if attempts[0].Status != "error" {
		t.Fatalf("尝试状态 = %s", attempts[0].Status)
	}
}
