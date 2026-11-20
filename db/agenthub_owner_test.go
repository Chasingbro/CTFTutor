package db

import (
	"errors"
	"testing"
)

// 连接归属、按执行位置的 label 唯一性与连接级授权（计划 2026-11-20 U4/U6 平台侧）。
// 这些用例必须跑在独立测试库上：它们会重跑整份 schema 并断言唯一索引行为。

func newWindowsConnForTest(t *testing.T, d *DB, owner *User, connectorID *int64, label, status string) int64 {
	t.Helper()
	id, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: label, AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: connectorID,
		AuthorizationStatus: status,
	})
	if err != nil {
		t.Fatalf("create windows connection: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	return id
}

func newConnectorForTest(t *testing.T, d *DB, owner *User) *AgentConnector {
	t.Helper()
	c, err := d.CreateAgentConnector(AgentConnectorUpsert{
		OwnerID: owner.ID, Label: "win-" + connectorTestSuffix(), Hostname: "WIN-OWNER",
		OS: "windows", Version: "0.1.0", DeploymentFingerprint: "fp1-owner",
		TokenSHA256: HashConnectorSecret("token-" + connectorTestSuffix()), TokenHint: "wxyz",
	})
	if err != nil {
		t.Fatalf("create connector: %v", err)
	}
	return c
}

// 1. 迁移幂等：owner_id 从 created_by 回填，authorization_status 默认 authorized；
// 重跑 schema 不改变既有行，也不丢 windows 行。
func TestAgentConnectionOwnerBackfillIsIdempotent(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	label := "owner-" + connectorTestSuffix()
	id, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: label, AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatalf("create legacy connection: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	// 模拟迁移前的存量行：owner_id 尚未写入。
	if _, err := d.Exec(`UPDATE agent_connections SET owner_id=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(schemaSQL); err != nil {
			t.Fatalf("reapply schema #%d: %v", i+1, err)
		}
	}
	c, err := d.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.OwnerID == nil || *c.OwnerID != owner.ID {
		t.Fatalf("owner_id not backfilled from created_by: %+v", c)
	}
	if c.AuthorizationStatus != ConnectionAuthAuthorized || !c.Authorized {
		t.Fatalf("server_local rows must default to authorized: %+v", c)
	}
	if c.ExecutionLocation != "server_local" {
		t.Fatalf("legacy execution_location changed: %q", c.ExecutionLocation)
	}
}

// 2. label 唯一性按执行位置拆分：两台设备可同名，server_local 仍全局唯一。
func TestAgentConnectionLabelUniquePerExecutionLocation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	c1 := newConnectorForTest(t, d, owner)
	c2 := newConnectorForTest(t, d, owner)
	shared := "shared-" + connectorTestSuffix()

	id1 := newWindowsConnForTest(t, d, owner, &c1.ID, shared, ConnectionAuthPending)
	if _, err := d.AgentConnectionByID(id1); err != nil {
		t.Fatal(err)
	}
	// 同一 label 在另一台设备上必须可以共存。
	_ = newWindowsConnForTest(t, d, owner, &c2.ID, shared, ConnectionAuthPending)
	// 同一台设备上重复 label 仍被 (connector_id,label) 唯一索引拒绝。
	if _, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: shared, AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: &c1.ID,
	}); err == nil {
		t.Fatal("duplicate label on the same connector must be rejected")
	}
	// server_local 与 windows 行同名互不占用；两条 server_local 同名仍全局唯一。
	serverID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: shared, AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatalf("server_local may reuse a windows label: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, serverID) })
	if _, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: shared, AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	}); err == nil {
		t.Fatal("server_local labels must stay globally unique")
	}
	// 存量种子（claude-cli/pi-cli）仍在，说明 ON CONFLICT(label) 的部分索引推断有效。
	for _, seed := range []string{"claude-cli", "pi-cli"} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM agent_connections
			WHERE label=$1 AND execution_location='server_local'`, seed).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("seed %q rows = %d, want 1", seed, n)
		}
	}
}

// 3. 逐 owner 可见性与连接级授权：他 owner 不可见、不可授权；重复授权幂等。
func TestAgentConnectionOwnerVisibilityAndAuthorization(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	other := connectorTestUser(t, d, RoleOwner)
	conn := newConnectorForTest(t, d, owner)

	winLabel := "vis-" + connectorTestSuffix()
	winID := newWindowsConnForTest(t, d, owner, &conn.ID, winLabel, ConnectionAuthPending)
	serverLabel := "vis-server-" + connectorTestSuffix()
	serverID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: serverLabel, AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, serverID) })

	seeWindows := func(viewerID int64) bool {
		rows, err := d.ListAgentConnections(viewerID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == winID {
				return true
			}
		}
		return false
	}
	if !seeWindows(owner.ID) {
		t.Fatal("owner cannot see own windows connection")
	}
	if seeWindows(other.ID) {
		t.Fatal("second owner sees another owner's windows connection")
	}
	// server_local 保持旧可见性：第二 owner 仍能看到。
	rows, err := d.ListAgentConnections(other.ID)
	if err != nil {
		t.Fatal(err)
	}
	var serverVisible bool
	for _, r := range rows {
		if r.ID == serverID {
			serverVisible = true
		}
	}
	if !serverVisible {
		t.Fatal("server_local visibility regressed for other owners")
	}

	if _, _, err := d.AuthorizeAgentConnection(winID, other.ID); !errors.Is(err, ErrAgentConnectionNotFound) {
		t.Fatalf("cross-owner authorize = %v, want not found", err)
	}
	// 非 Windows 连接不需要授权：调用方按 400 处理，db 只返回可见行。
	if c, _, err := d.AuthorizeAgentConnection(serverID, owner.ID); err != nil {
		t.Fatalf("server_local authorize lookup: %v", err)
	} else if c.ExecutionLocation != "server_local" {
		t.Fatalf("server_local row mutated: %+v", c)
	}

	c, changed, err := d.AuthorizeAgentConnection(winID, owner.ID)
	if err != nil || !changed {
		t.Fatalf("authorize own windows connection: changed=%v err=%v", changed, err)
	}
	if c.AuthorizationStatus != ConnectionAuthAuthorized || !c.Authorized || c.AuthorizedAt == nil {
		t.Fatalf("authorized row incomplete: %+v", c)
	}
	first := *c.AuthorizedAt
	again, changed2, err := d.AuthorizeAgentConnection(winID, owner.ID)
	if err != nil || changed2 {
		t.Fatalf("repeat authorize must be idempotent: changed=%v err=%v", changed2, err)
	}
	if again.AuthorizedAt == nil || !again.AuthorizedAt.Equal(first) {
		t.Fatalf("repeat authorize rewrote authorized_at: %v -> %v", first, again.AuthorizedAt)
	}
	if again.AuthorizedBy == nil || *again.AuthorizedBy != owner.ID {
		t.Fatalf("authorized_by not recorded: %+v", again)
	}

	// 快速添加的幂等查找只命中同一 owner 的同一发现项。
	discovery, err := d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: conn.ID, OwnerID: owner.ID, ClientKey: "claude:0123456789abcdef",
		RuntimeKind: "claude", Label: "Claude Code", Version: "2.1.326",
		IdentitySHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Argv:           `["C:\\Program Files\\Claude\\claude.exe"]`,
	})
	if err != nil {
		t.Fatalf("upsert discovery: %v", err)
	}
	// 同一发现项改用另一条连接承载，避免与上面的 winID 形成第二行而干扰断言。
	id3 := newWindowsConnForTest(t, d, owner, &conn.ID, "vis-two-"+connectorTestSuffix(), ConnectionAuthPending)
	if err := d.SetAgentConnectionBinding(id3, "windows_connector", &conn.ID, &discovery.ID, nil, "client"); err != nil {
		t.Fatal(err)
	}
	found, ok, err := d.FindWindowsAgentConnection(conn.ID, discovery.ID, owner.ID)
	if err != nil || !ok || found.ID != id3 {
		t.Fatalf("find windows connection = %+v ok=%v err=%v", found, ok, err)
	}
	if _, ok, err := d.FindWindowsAgentConnection(conn.ID, discovery.ID, other.ID); err != nil || ok {
		t.Fatalf("cross-owner find must miss: ok=%v err=%v", ok, err)
	}
}

// 4. 迁移后仍有 /api/agenthub/connectors 依赖的设备与命令队列语义（不因新增列改变）。
func TestAgentConnectorCommandQueueUnaffectedByConnectionColumns(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	conn := newConnectorForTest(t, d, owner)
	cmd, err := d.EnqueueAgentConnectorCommand(conn.ID, owner.ID, "discovery_request", `{"request_id":"r-owner"}`)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	pending, err := d.FindPendingAgentConnectorCommand(conn.ID, owner.ID, "discovery_request")
	if err != nil || pending == nil || pending.ID != cmd.ID {
		t.Fatalf("pending lookup = %+v err=%v", pending, err)
	}
	if pending, err := d.FindPendingAgentConnectorCommand(conn.ID, 0, "discovery_request"); err != nil || pending != nil {
		t.Fatalf("other owner must not see the command: %+v err=%v", pending, err)
	}
	if ok, err := d.AckAgentConnectorCommand(conn.ID, cmd.ID); err != nil || !ok {
		t.Fatalf("ack: ok=%v err=%v", ok, err)
	}
	if pending, err := d.FindPendingAgentConnectorCommand(conn.ID, owner.ID, "discovery_request"); err != nil || pending != nil {
		t.Fatalf("acked command still reported pending: %+v err=%v", pending, err)
	}
}
