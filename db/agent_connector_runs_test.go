package db

import (
	"testing"
	"time"
)

// runFixture 建一台设备、一条 windows 连接与一条已取得租约的会话，
// 并登记一次性启动授权。清理顺序：启动记录/命令随设备级联删除。
type runFixture struct {
	Owner      *User
	Connector  *AgentConnector
	Connection int64
	Session    int64
	Task       int64
}

func newRunFixture(t *testing.T, d *DB) runFixture {
	t.Helper()
	owner := connectorTestUser(t, d, RoleOwner)
	c, err := d.CreateAgentConnector(AgentConnectorUpsert{
		OwnerID: owner.ID, Label: "win-run-" + connectorTestSuffix(), Hostname: "WIN-RUN",
		OS: "windows", Version: "0.1.0-u5", DeploymentFingerprint: "fp1-run",
		TokenSHA256: HashConnectorSecret("token-" + connectorTestSuffix()), TokenHint: "wxyz",
	})
	if err != nil {
		t.Fatalf("create connector: %v", err)
	}
	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "win-run-conn-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: &c.ID,
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	created, err := d.CreateTask("run test", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	taskID := created.ID
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })
	sess, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", RuntimeKind: "claude", Title: "run",
		CreatedBy: owner.ID, Owner: ConnectorExecutionOwner(c.ID), LeaseTTL: 2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("admit run: %v", err)
	}
	f := runFixture{Owner: owner, Connector: c, Connection: connID, Session: sess, Task: taskID}
	if _, err := d.CreateAgentConnectorStart(AgentConnectorStartReq{
		ConnectorID: c.ID, ConnectionID: connID, SessionID: sess, TaskID: taskID, Epoch: 1,
	}); err != nil {
		t.Fatalf("create start: %v", err)
	}
	return f
}

// 1. 启动授权只能被同一设备领取一次；停止命令去重、ack 后才算确认。
func TestConnectorRunClaimStopLifecycle(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newRunFixture(t, d)

	start, err := d.ClaimAgentConnectorStart(f.Connector.ID)
	if err != nil || start == nil {
		t.Fatalf("claim: start=%v err=%v", start, err)
	}
	if start.SessionID != f.Session || start.Epoch != 1 || start.Status != "claimed" {
		t.Fatalf("claim result = %+v", start)
	}
	if again, err := d.ClaimAgentConnectorStart(f.Connector.ID); err != nil || again != nil {
		t.Fatalf("重复领取应为空: %v %v", again, err)
	}
	if ok, err := d.MarkAgentConnectorStart(f.Session, 1, "started", ""); err != nil || !ok {
		t.Fatalf("mark started: %v %v", ok, err)
	}

	stop, created, err := d.RequestConnectorRunStop(f.Connector.ID, f.Owner.ID, f.Session, 1, "canceled", "user_canceled")
	if err != nil || !created || stop.CommandID == 0 {
		t.Fatalf("request stop: %+v created=%v err=%v", stop, created, err)
	}
	same, createdAgain, err := d.RequestConnectorRunStop(f.Connector.ID, f.Owner.ID, f.Session, 1, "canceled", "user_canceled")
	if err != nil || createdAgain || same.CommandID != stop.CommandID {
		t.Fatalf("停止命令应复用: %+v created=%v err=%v", same, createdAgain, err)
	}
	pending, err := d.PendingConnectorRunStop(f.Connector.ID, f.Session, 1)
	if err != nil || pending == nil || pending.FinalStatus != "canceled" {
		t.Fatalf("pending stop = %+v err=%v", pending, err)
	}
	if n, err := d.AckConnectorRunStop(f.Connector.ID, f.Session, 1); err != nil || n != 1 {
		t.Fatalf("ack stop: n=%d err=%v", n, err)
	}
	if pending, _ := d.PendingConnectorRunStop(f.Connector.ID, f.Session, 1); pending != nil {
		t.Fatalf("ack 之后不应再有待确认停止: %+v", pending)
	}
	won, err := d.CloseAgentRun(f.Session, ConnectorExecutionOwner(f.Connector.ID), 1, "canceled", "user_canceled")
	if err != nil || !won {
		t.Fatalf("close run: %v %v", won, err)
	}
	sess, _ := d.AgentSessionByID(f.Session)
	if sess.Status != "canceled" {
		t.Fatalf("session status = %s", sess.Status)
	}
}

// 2. 运行/启动记录按设备归属过滤：另一台设备看不到也领不走。
func TestConnectorRunOwnershipFilters(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newRunFixture(t, d)
	other := newRunFixture(t, d)

	run, err := d.ConnectorRunSession(other.Connector.ID, f.Session)
	if err != nil || run != nil {
		t.Fatalf("跨设备读运行应返回空: %+v err=%v", run, err)
	}
	if start, err := d.ClaimAgentConnectorStart(other.Connector.ID); err != nil || start == nil {
		t.Fatalf("另一台设备应领到自己的授权: %v %v", start, err)
	} else if start.SessionID != other.Session {
		t.Fatalf("领到了别人的授权: %+v", start)
	}
	if start, err := d.ClaimAgentConnectorStart(f.Connector.ID); err != nil || start == nil {
		t.Fatalf("本设备授权应仍可领取: %v %v", start, err)
	}
}

// 3. 设备心跳续租只顺延自己名下、且 owner 为自身设备身份的会话。
func TestConnectorRunLeaseRenewedByDevice(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newRunFixture(t, d)
	local := newRunFixture(t, d)

	if _, err := d.Exec(`UPDATE agent_sessions SET lease_expires_at=now()+interval '1 second' WHERE id=ANY($1::bigint[])`,
		[]int64{f.Session, local.Session}); err != nil {
		t.Fatal(err)
	}
	// local 会话不属于该设备（owner 改为平台实例），续租不应命中它。
	if _, err := d.Exec(`UPDATE agent_sessions SET execution_owner=$2 WHERE id=$1`, local.Session, "instance-A"); err != nil {
		t.Fatal(err)
	}
	n, err := d.RenewConnectorAgentLeases(f.Connector.ID, 5*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("续租行数 = %d err=%v", n, err)
	}
	var extended bool
	if err := d.QueryRow(`SELECT lease_expires_at > now()+interval '4 minutes' FROM agent_sessions WHERE id=$1`,
		f.Session).Scan(&extended); err != nil || !extended {
		t.Fatalf("设备运行租约应被顺延: %v %v", extended, err)
	}
	if err := d.QueryRow(`SELECT lease_expires_at > now()+interval '4 minutes' FROM agent_sessions WHERE id=$1`,
		local.Session).Scan(&extended); err != nil || extended {
		t.Fatalf("非本设备会话不应被顺延: %v %v", extended, err)
	}
}

// 4. Windows 连接默认不绕过权限；只有显式确认才落 true。
func TestConnectorConnectionBypassDefaultsFalse(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	c, err := d.CreateAgentConnector(AgentConnectorUpsert{
		OwnerID: owner.ID, Label: "win-bypass-" + connectorTestSuffix(), Hostname: "WIN-B",
		TokenSHA256: HashConnectorSecret("token-" + connectorTestSuffix()), TokenHint: "byps",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connectors WHERE id=$1`, c.ID) })

	plain, err := d.CreateConnectorAgentConnection(AgentConnUpsert{
		Label: "win-bypass-plain-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: &c.ID,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, plain) })
	if conn, err := d.AgentConnectionByID(plain); err != nil || conn.BypassPerms {
		t.Fatalf("Windows 连接默认不应 bypass: %+v err=%v", conn, err)
	}

	confirmed, err := d.CreateConnectorAgentConnection(AgentConnUpsert{
		Label: "win-bypass-confirmed-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: &c.ID,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, confirmed) })
	if conn, err := d.AgentConnectionByID(confirmed); err != nil || !conn.BypassPerms {
		t.Fatalf("显式确认后应为 true: %+v err=%v", conn, err)
	}
}
