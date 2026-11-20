package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/connector"
	"github.com/Chasingbro/ctftutor/db"
)

// Windows 快速添加 / 授权 / 发现（计划 2026-11-20 U3/U4/U6 平台侧）。
// 覆盖：不接受网页下发 command/env/路径、owner 逐资源隔离（统一 404）、
// 派题前授权闸门、发现入队与重投幂等。派题 handler 本身由 U5 独占，
// 这里只测 ConnectorDispatchGate 的判定，并在实现注释里标明 U5 接线位置。

func connectorOwnerID(t *testing.T, s *Server, token string) int64 {
	t.Helper()
	claims, ok := parseJWT(token, s.jwtKey)
	if !ok {
		t.Fatal("owner token invalid")
	}
	return claims.UID
}

// reportDiscovery 走设备端上报，返回落库后的发现项。
func reportDiscovery(t *testing.T, s *Server, connectorID int64, ownerID int64, deviceToken, runtimeKind, clientKey string) db.AgentDiscoveredClient {
	t.Helper()
	code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/discovery", map[string]any{
		"protocol_version": connector.ProtocolVersion,
		"request_id":       "req-" + serverUniqueSuffix(),
		"clients": []map[string]any{{
			"client_key":      runtimeKind + ":" + clientKey,
			"runtime_kind":    runtimeKind,
			"label":           "Claude Code",
			"version":         "2.1.326",
			"identity_sha256": strings.Repeat("a", 64),
			"argv":            []string{`C:\Program Files\Claude\claude.exe`},
		}},
	})
	if code != 200 {
		t.Fatalf("device discovery report: %d %v", code, out)
	}
	if out["stored"].(float64) != 1 {
		t.Fatalf("report stored = %v", out["stored"])
	}
	items, err := s.m.pg.ListAgentDiscoveredClients(connectorID, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ClientKey == runtimeKind+":"+clientKey {
			return it
		}
	}
	t.Fatalf("discovery row missing for %s", clientKey)
	return db.AgentDiscoveredClient{}
}

func createWindowsConn(t *testing.T, s *Server, ownerToken string, connectorID, discoveryID int64, body map[string]any) (int, map[string]any) {
	t.Helper()
	req := map[string]any{
		"connector_id":            connectorID,
		"discovered_client_id":    discoveryID,
		"label":                   "我的 Claude",
		"config_source":           "client",
		"bypass_perms":            false,
		"authorization_confirmed": true,
	}
	for k, v := range body {
		req[k] = v
	}
	return connectorCall(t, s, ownerToken, "POST", "/api/agenthub/connections/windows", req)
}

func TestWindowsConnectionQuickAddRejectsInjectedCommand(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	ownerID := connectorOwnerID(t, s, owner)
	connectorID, deviceToken, _ := pairConnector(t, s, owner)
	discovery := reportDiscovery(t, s, connectorID, ownerID, deviceToken, "claude", "0123456789abcdef")

	code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{
		// 网页不得通过这些字段影响执行：它们要么被忽略，要么整单拒绝。
		"command":      "powershell.exe -enc ZWNobyBoaQ==",
		"workdir":      `C:\Windows\System32`,
		"env_json":     `{"LD_PRELOAD":"/tmp/evil.so"}`,
		"argv":         []string{`C:\evil.exe`},
		"adapter_kind": "custom-cli",
	})
	if code != 200 {
		t.Fatalf("quick add: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	if out["authorization_status"] != db.ConnectionAuthPending || out["authorized"] != false {
		t.Fatalf("new windows connection must be pending: %v", out)
	}
	if out["execution_location"] != "windows_connector" || out["reused"] != false {
		t.Fatalf("response shape: %v", out)
	}
	row, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Command != "" || row.Workdir != "" || row.EnvJSON != "{}" {
		t.Fatalf("web-supplied command/env leaked into the row: cmd=%q workdir=%q env=%q",
			row.Command, row.Workdir, row.EnvJSON)
	}
	if row.AdapterKind != "claude-cli" || row.BypassPerms {
		t.Fatalf("adapter/bypass not derived from discovery: %+v", row)
	}
	if row.ExecutionLocation != "windows_connector" || row.ConnectorID == nil || *row.ConnectorID != connectorID ||
		row.DiscoveredClientID == nil || *row.DiscoveredClientID != discovery.ID {
		t.Fatalf("binding incomplete: %+v", row)
	}
	if row.OwnerID == nil || *row.OwnerID != ownerID {
		t.Fatalf("owner_id not bound to the caller: %+v", row)
	}

	// 幂等：同一发现项重复提交返回同一条连接。
	code, again := createWindowsConn(t, s, owner, connectorID, discovery.ID, nil)
	if code != 200 || again["reused"] != true {
		t.Fatalf("repeat add: %d %v", code, again)
	}
	if int64(again["id"].(float64)) != id {
		t.Fatalf("repeat add created a second connection: %v", again)
	}

	// bypass_perms=true 与未确认风险都拒绝（Windows 连接默认不绕过权限）。
	if code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{"bypass_perms": true}); code != 400 {
		t.Fatalf("bypass_perms=true accepted: %d %v", code, out)
	}
	if code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{"authorization_confirmed": false}); code != 400 {
		t.Fatalf("missing risk acknowledgement accepted: %d %v", code, out)
	}

	// 发现项被标 stale 后必须重新检查，不能拿过期身份添加。
	if _, err := s.m.pg.Exec(`UPDATE agent_discovered_clients SET status='stale' WHERE id=$1`, discovery.ID); err != nil {
		t.Fatal(err)
	}
	code, out = createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{"label": "另一个名字"})
	if code != http.StatusConflict {
		t.Fatalf("stale discovery accepted: %d %v", code, out)
	}
}

func TestWindowsConnectionOwnerIsolation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	ownerA := connectorOwner(t, s)
	ownerB := connectorOwner(t, s)
	ownerAID := connectorOwnerID(t, s, ownerA)
	connectorID, deviceToken, _ := pairConnector(t, s, ownerA)
	discovery := reportDiscovery(t, s, connectorID, ownerAID, deviceToken, "claude", "abcdef0123456789")

	code, out := createWindowsConn(t, s, ownerA, connectorID, discovery.ID, nil)
	if code != 200 {
		t.Fatalf("owner A quick add: %d %v", code, out)
	}
	connID := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	path := "/api/agenthub/connections/" + itoa64(connID)

	// 列表：B 看不到 A 的 Windows 连接，但 server_local 旧行仍可见。
	code, listB := connectorCall(t, s, ownerB, "GET", "/api/agenthub/connections", nil)
	if code != 200 {
		t.Fatalf("owner B list: %d %v", code, listB)
	}
	items, _ := listB["items"].([]any)
	var sawWindows, sawServerLocal bool
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if int64(item["id"].(float64)) == connID {
			sawWindows = true
		}
		if item["execution_location"] == "server_local" {
			sawServerLocal = true
		}
	}
	if sawWindows {
		t.Fatal("owner B sees owner A's windows connection")
	}
	if !sawServerLocal {
		t.Fatal("server_local visibility regressed")
	}

	// 读取/更新/测试/禁用/授权一律 404（隐藏存在性）。
	for _, c := range []struct {
		method string
		path   string
		body   any
	}{
		{"PUT", path, map[string]any{"label": "hijacked"}},
		{"POST", path + "/test", nil},
		{"POST", path + "/disable", nil},
		{"POST", path + "/authorize", nil},
	} {
		if code, out := connectorCall(t, s, ownerB, c.method, c.path, c.body); code != http.StatusNotFound {
			t.Fatalf("owner B %s %s: %d %v", c.method, c.path, code, out)
		}
	}
	// 用 A 的连接器/发现项给 B 建连接同样 404。
	if code, out := createWindowsConn(t, s, ownerB, connectorID, discovery.ID, nil); code != http.StatusNotFound {
		t.Fatalf("owner B used owner A discovery: %d %v", code, out)
	}
	if code, out := connectorCall(t, s, ownerB, "POST", "/api/agenthub/connectors/"+itoa64(connectorID)+"/discover", nil); code != http.StatusNotFound {
		t.Fatalf("owner B discovered owner A connector: %d %v", code, out)
	}
	if code, out := connectorCall(t, s, ownerB, "GET", "/api/agenthub/connectors/"+itoa64(connectorID)+"/discoveries", nil); code != http.StatusNotFound {
		t.Fatalf("owner B listed owner A discoveries: %d %v", code, out)
	}
	// A 自己仍可读。
	if code, out := connectorCall(t, s, ownerA, "GET", "/api/agenthub/connections", nil); code != 200 {
		t.Fatalf("owner A list: %d %v", code, out)
	}
	if code, out := connectorCall(t, s, ownerA, "PUT", path, map[string]any{"label": "renamed"}); code != 200 {
		t.Fatalf("owner A update: %d %v", code, out)
	}
}

func TestWindowsConnectionAuthorizationGate(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	ownerA := connectorOwner(t, s)
	ownerB := connectorOwner(t, s)
	ownerAID := connectorOwnerID(t, s, ownerA)
	ownerBID := connectorOwnerID(t, s, ownerB)
	connectorID, deviceToken, _ := pairConnector(t, s, ownerA)
	discovery := reportDiscovery(t, s, connectorID, ownerAID, deviceToken, "claude", "1111222233334444")

	code, out := createWindowsConn(t, s, ownerA, connectorID, discovery.ID, nil)
	if code != 200 {
		t.Fatalf("quick add: %d %v", code, out)
	}
	connID := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	conn, err := s.m.pg.AgentConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}

	// 未授权：派题闸门 409；他 owner 404。
	if status, code, _ := ConnectorDispatchGate(conn, ownerAID); status != http.StatusConflict || code != "authorization_required" {
		t.Fatalf("pending gate = %d %s", status, code)
	}
	if status, code, _ := ConnectorDispatchGate(conn, ownerBID); status != http.StatusNotFound || code != "connection_not_found" {
		t.Fatalf("cross-owner gate = %d %s", status, code)
	}
	// 授权：owner-only，重复确认幂等。
	authPath := "/api/agenthub/connections/" + itoa64(connID) + "/authorize"
	if code, out := connectorCall(t, s, ownerB, "POST", authPath, nil); code != http.StatusNotFound {
		t.Fatalf("cross-owner authorize: %d %v", code, out)
	}
	code, out = connectorCall(t, s, ownerA, "POST", authPath, nil)
	if code != 200 || out["authorization_status"] != db.ConnectionAuthAuthorized || out["authorized"] != true || out["changed"] != true {
		t.Fatalf("authorize: %d %v", code, out)
	}
	firstAt, _ := out["authorized_at"].(string)
	code, out = connectorCall(t, s, ownerA, "POST", authPath, nil)
	if code != 200 || out["changed"] != false || out["authorized_at"] != firstAt {
		t.Fatalf("repeat authorize not idempotent: %d %v", code, out)
	}
	conn, err = s.m.pg.AgentConnectionByID(connID)
	if err != nil {
		t.Fatal(err)
	}
	if status, code, _ := ConnectorDispatchGate(conn, ownerAID); status != 0 {
		t.Fatalf("authorized gate = %d %s", status, code)
	}
	if conn.AuthorizedBy == nil || *conn.AuthorizedBy != ownerAID {
		t.Fatalf("authorized_by not recorded: %+v", conn)
	}

	// 列表 DTO 与前端约定对齐：authorization_status + authorized 布尔。
	code, list := connectorCall(t, s, ownerA, "GET", "/api/agenthub/connections", nil)
	if code != 200 {
		t.Fatalf("owner list: %d %v", code, list)
	}
	items, _ := list["items"].([]any)
	var found bool
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if int64(item["id"].(float64)) != connID {
			continue
		}
		found = true
		if item["authorization_status"] != "authorized" || item["authorized"] != true {
			t.Fatalf("list DTO not aligned: %v", item)
		}
	}
	if !found {
		t.Fatal("own windows connection missing from list")
	}

	// server_local（容器内）连接不受闸门影响；非 Windows 不需要授权。
	serverLocal, err := s.m.pg.AgentConnectionByID(mustParseInt64(mustIDByLabel(t, s, "claude-cli")))
	if err != nil {
		t.Fatal(err)
	}
	if status, code, _ := ConnectorDispatchGate(serverLocal, ownerBID); status != 0 {
		t.Fatalf("server_local gated: %d %s", status, code)
	}
}

func mustIDByLabel(t *testing.T, s *Server, label string) string {
	t.Helper()
	var id int64
	if err := s.m.pg.QueryRow(`SELECT id FROM agent_connections WHERE label=$1 AND execution_location='server_local'`, label).Scan(&id); err != nil {
		t.Fatalf("seed connection %q: %v", label, err)
	}
	return strconv.FormatInt(id, 10)
}

func TestConnectorDiscoveryQueueAndReportIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	ownerID := connectorOwnerID(t, s, owner)
	connectorID, deviceToken, _ := pairConnector(t, s, owner)
	base := "/api/agenthub/connectors/" + itoa64(connectorID)

	// 重复点击发现：未 ack 时复用同一命令，不堆队列。
	code, first := connectorCall(t, s, owner, "POST", base+"/discover", nil)
	if code != 200 || first["queued"] != true || first["reused"] != false {
		t.Fatalf("discover: %d %v", code, first)
	}
	cmdID := int64(first["id"].(float64))
	code, again := connectorCall(t, s, owner, "POST", base+"/discover", nil)
	if code != 200 || again["reused"] != true || int64(again["id"].(float64)) != cmdID {
		t.Fatalf("repeat discover: %d %v", code, again)
	}
	payload, _ := json.Marshal(first["payload"])
	if !strings.Contains(string(payload), "request_id") {
		t.Fatalf("discover payload missing request_id: %s", payload)
	}

	// 设备领取命令。
	code, poll := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/control", map[string]any{
		"protocol_version": connector.ProtocolVersion, "after_id": 0, "wait_ms": 0,
	})
	if code != 200 {
		t.Fatalf("poll: %d %v", code, poll)
	}
	cmds, _ := poll["commands"].([]any)
	if len(cmds) != 1 || cmds[0].(map[string]any)["kind"] != connector.DiscoveryCommandKind {
		t.Fatalf("poll commands: %v", poll)
	}

	// 同一命令重投两次上报：发现项按 (connector, client_key) upsert，不产生重复行。
	for i := 0; i < 2; i++ {
		reportDiscovery(t, s, connectorID, ownerID, deviceToken, "claude", "9999888877776666")
	}
	items, err := s.m.pg.ListAgentDiscoveredClients(connectorID, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, it := range items {
		if it.ClientKey == "claude:9999888877776666" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("redelivered report created %d rows", count)
	}
	// ack 之后游标不再返回该命令；再次请求发现产生新命令。
	if code, out := connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/ack", map[string]any{
		"protocol_version": connector.ProtocolVersion, "command_ids": []int64{cmdID},
	}); code != 200 {
		t.Fatalf("ack: %d %v", code, out)
	}
	code, poll = connectorCall(t, s, deviceToken, "POST", "/api/agenthub/connector/control", map[string]any{
		"protocol_version": connector.ProtocolVersion, "after_id": cmdID, "wait_ms": 0,
	})
	if code != 200 || poll["timed_out"] != true {
		t.Fatalf("acked command redelivered: %d %v", code, poll)
	}
	code, third := connectorCall(t, s, owner, "POST", base+"/discover", nil)
	if code != 200 || third["reused"] != false || int64(third["id"].(float64)) == cmdID {
		t.Fatalf("discover after ack: %d %v", code, third)
	}

	// 设备上报的发现结果 owner 侧可读；他 owner 仍 404（已在隔离用例覆盖）。
	code, list := connectorCall(t, s, owner, "GET", base+"/discoveries", nil)
	if code != 200 {
		t.Fatalf("list discoveries: %d %v", code, list)
	}
	if got, _ := list["items"].([]any); len(got) != 1 {
		t.Fatalf("discoveries = %v", list["items"])
	}
}

func TestWindowsQuickAddValidatesConfigSource(t *testing.T) {
	s, _ := newCTFTestServer(t)
	enableConnectorHub(t, s)
	owner := connectorOwner(t, s)
	ownerID := connectorOwnerID(t, s, owner)
	connectorID, deviceToken, _ := pairConnector(t, s, owner)
	discovery := reportDiscovery(t, s, connectorID, ownerID, deviceToken, "pi", "5555666677778888")

	// 非法的 config_source / 缺失 profile / 不存在的 profile 都拒绝。
	if code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{"config_source": "env"}); code != 400 {
		t.Fatalf("bogus config_source: %d %v", code, out)
	}
	if code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{"config_source": "llm_profile"}); code != 400 {
		t.Fatalf("llm_profile without id: %d %v", code, out)
	}
	if code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{
		"config_source": "llm_profile", "llm_profile_id": 999999999,
	}); code != 400 {
		t.Fatalf("unknown profile: %d %v", code, out)
	}

	// 绑定真实 profile：pi 连接 + profile 引用一起落库；Web 仍不能覆盖 command。
	profileID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "quick-add-" + serverUniqueSuffix(), Format: "openai", Model: "gpt-test", Streaming: true,
	})
	if err != nil {
		t.Fatalf("create profile: %v", err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profileID) })
	code, out := createWindowsConn(t, s, owner, connectorID, discovery.ID, map[string]any{
		"config_source": "llm_profile", "llm_profile_id": profileID, "label": "pi on profile",
	})
	if code != 200 {
		t.Fatalf("profile-bound quick add: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	row, err := s.m.pg.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.ConfigSource != "llm_profile" || row.LLMProfileID == nil || *row.LLMProfileID != profileID {
		t.Fatalf("profile binding lost: %+v", row)
	}
	if row.AdapterKind != "pi-cli" {
		t.Fatalf("runtime not mapped to pi-cli: %q", row.AdapterKind)
	}
}
