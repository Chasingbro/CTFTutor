package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// connectorTestSuffix 在时间戳后追加进程内序号：Windows 的时钟粒度会让连续
// 两次 connectorTestSuffix() 取到同一个值，导致摘要/配对码撞唯一约束。
var connectorTestSeq atomic.Int64

func connectorTestSuffix() string {
	return fmt.Sprintf("%s-%d", uniqueSuffix(), connectorTestSeq.Add(1))
}

func connectorTestUser(t *testing.T, d *DB, role string) *User {
	t.Helper()
	u, err := d.CreateUser(User{Username: "conn-" + role + "-" + connectorTestSuffix(), DisplayName: "connector test", Role: role})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, u.ID) })
	return u
}

// connectorFixture 建一台设备、一条绑定它的连接与一个会话，并在清理时先删连接
// （会话、启动记录、发现项随外键级联）。
type connectorFixture struct {
	Owner      *User
	Connector  *AgentConnector
	Connection int64
	Session    int64
}

func newConnectorFixture(t *testing.T, d *DB, location string) connectorFixture {
	t.Helper()
	owner := connectorTestUser(t, d, RoleOwner)
	c, err := d.CreateAgentConnector(AgentConnectorUpsert{
		OwnerID: owner.ID, Label: "win-" + connectorTestSuffix(), Hostname: "WIN-TEST",
		OS: "windows", Version: "0.1.0", DeploymentFingerprint: "fp1-test",
		TokenSHA256: HashConnectorSecret("token-" + connectorTestSuffix()), TokenHint: "abcd",
	})
	if err != nil {
		t.Fatalf("create connector: %v", err)
	}
	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "win-conn-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: location, ConnectorID: &c.ID,
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
	})
	sess, err := d.CreateAgentSession(connID, 0, "cli", "connector run", "", owner.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return connectorFixture{Owner: owner, Connector: c, Connection: connID, Session: sess}
}

// 1. 旧连接保持 server_local，历史会话照读；新列默认值不改变既有语义。
func TestAgentConnectorLegacyConnectionStaysServerLocal(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	label := "legacy-cli-" + connectorTestSuffix()
	id, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: label, AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatalf("create legacy connection: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })

	c, err := d.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.ExecutionLocation != "server_local" || c.ConfigSource != "client" || c.ConnectorID != nil ||
		c.DiscoveredClientID != nil || c.LLMProfileID != nil {
		t.Fatalf("legacy defaults changed: %+v", c)
	}
	if _, err := d.CreateAgentSession(id, 0, "cli", "legacy run", "", owner.ID); err != nil {
		t.Fatalf("create session on legacy connection: %v", err)
	}
	rows, err := d.ListAgentSessionsByConnection(id)
	if err != nil || len(rows) == 0 {
		t.Fatalf("legacy session history unreadable: %d %v", len(rows), err)
	}
	list, err := d.ListAgentConnections(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.ID == id && (r.ExecutionLocation != "server_local" || r.ConfigSource != "client") {
			t.Fatalf("list defaults changed: %+v", r)
		}
	}
}

// 2. 重复迁移不丢数据：整份 schema 再执行两次，设备/绑定/命令仍在。
func TestAgentConnectorSchemaReapplyKeepsData(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	cmd, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "discovery_request", `{"request_id":"r1"}`)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(schemaSQL); err != nil {
			t.Fatalf("reapply schema #%d: %v", i+1, err)
		}
	}
	c, err := d.AgentConnectorByID(f.Connector.ID)
	if err != nil || c == nil {
		t.Fatalf("connector lost after migration: %v", err)
	}
	if c.Status != "active" || c.TokenHint != "abcd" || c.DeploymentFingerprint != "fp1-test" {
		t.Fatalf("connector mutated by migration: %+v", c)
	}
	conn, err := d.AgentConnectionByID(f.Connection)
	if err != nil {
		t.Fatal(err)
	}
	if conn.ExecutionLocation != "windows_connector" || conn.ConnectorID == nil || *conn.ConnectorID != f.Connector.ID {
		t.Fatalf("connection binding lost: %+v", conn)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM agent_connector_commands WHERE connector_id=$1 AND status='pending'`,
		f.Connector.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("command lost or duplicated: n=%d err=%v", count, err)
	}
	if cmd.Kind != "discovery_request" {
		t.Fatalf("command kind = %q", cmd.Kind)
	}
}

// 3. 不存在的 profile/connector 引用被拒绝；未绑定的连接不能登记启动。
func TestAgentConnectorRejectsInvalidReferences(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	bogus := int64(999999999)
	_, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "win-bad-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector", ConnectorID: &bogus,
	})
	if err == nil {
		t.Fatal("connection with unknown connector must fail")
	}
	_, err = d.CreateAgentConnection(AgentConnUpsert{
		Label: "win-badprof-" + connectorTestSuffix(), AdapterKind: "openai-chat",
		BaseURL: "https://example.com", CredentialEnc: "v1:x", CreatedBy: owner.ID,
		ConfigSource: "llm_profile", LLMProfileID: &bogus,
	})
	if err == nil {
		t.Fatal("connection with unknown llm profile must fail")
	}
	// windows_connector 但没有 connector_id 也被约束拒绝。
	_, err = d.CreateAgentConnection(AgentConnUpsert{
		Label: "win-noconn-" + connectorTestSuffix(), AdapterKind: "claude-cli", CreatedBy: owner.ID,
		ExecutionLocation: "windows_connector",
	})
	if err == nil {
		t.Fatal("windows_connector without connector_id must fail")
	}
	// 发现项不能写进不属于自己的设备。
	f := newConnectorFixture(t, d, "windows_connector")
	other := connectorTestUser(t, d, RoleOwner)
	if _, err := d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: other.ID, ClientKey: "claude",
	}); !errors.Is(err, ErrConnectorNotFound) {
		t.Fatalf("cross-owner discovery upsert must be rejected, got %v", err)
	}
	// 未绑定该连接器的连接不能登记启动。
	legacyConn, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: "legacy-plain-" + connectorTestSuffix(), AdapterKind: "claude-cli", Command: "claude -p", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, legacyConn) })
	if _, err := d.CreateAgentConnectorStart(AgentConnectorStartReq{
		ConnectorID: f.Connector.ID, ConnectionID: legacyConn, SessionID: f.Session, Epoch: 1,
	}); !errors.Is(err, ErrConnectorNotBound) {
		t.Fatalf("start on unbound connection must fail, got %v", err)
	}
}

// 4. 摘要与设备 token 不进 JSON DTO；hint 只暴露末 4 位。
func TestAgentConnectorSecretsNotSerialized(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	secret := "device-token-" + connectorTestSuffix()
	digest := HashConnectorSecret(secret)
	if len(digest) != 64 || strings.Contains(digest, secret) {
		t.Fatalf("digest shape unexpected: %q", digest)
	}
	if SecretHint(secret) != secret[len(secret)-4:] {
		t.Fatalf("hint = %q", SecretHint(secret))
	}
	c, err := d.CreateAgentConnector(AgentConnectorUpsert{
		OwnerID: owner.ID, Label: "win-" + connectorTestSuffix(), Hostname: "H",
		TokenSHA256: digest, TokenHint: SecretHint(secret),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), digest) || strings.Contains(string(raw), secret) ||
		strings.Contains(string(raw), "token_sha256") {
		t.Fatalf("connector DTO leaks token digest: %s", raw)
	}
	if !strings.Contains(string(raw), "token_hint") {
		t.Fatalf("connector DTO should expose hint: %s", raw)
	}
	code := "ABCDE-FGHJK"
	p, err := d.CreateAgentPairingRequest(owner.ID, HashConnectorSecret(code), "fp1-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	praw, _ := json.Marshal(p)
	if strings.Contains(string(praw), "code_sha256") || strings.Contains(string(praw), strings.ToLower(code)) {
		t.Fatalf("pairing DTO leaks code digest: %s", praw)
	}
	// 平台错误/列表也不得回显 token 摘要。
	list, err := d.ListAgentConnectorsByOwner(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	lraw, _ := json.Marshal(list)
	if strings.Contains(string(lraw), digest) {
		t.Fatalf("connector list leaks digest: %s", lraw)
	}
}

// 5. 第二 owner 读不到别人的设备/发现项/启动记录/配对请求。
func TestAgentConnectorCrossOwnerIsolation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	other := connectorTestUser(t, d, RoleOwner)

	if _, err := d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: f.Owner.ID, ClientKey: "claude", RuntimeKind: "claude",
		Label: "Claude Code", Version: "2.1.326",
	}); err != nil {
		t.Fatalf("owner upsert discovery: %v", err)
	}
	if _, err := d.CreateAgentConnectorStart(AgentConnectorStartReq{
		ConnectorID: f.Connector.ID, ConnectionID: f.Connection, SessionID: f.Session, Epoch: 1,
	}); err != nil {
		t.Fatalf("owner start: %v", err)
	}
	if _, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "discovery_request", "{}"); err != nil {
		t.Fatalf("owner enqueue: %v", err)
	}
	ownerACode := "OWNER-A-" + connectorTestSuffix()
	if _, err := d.CreateAgentPairingRequest(f.Owner.ID, HashConnectorSecret(ownerACode), "fp1-test", time.Minute); err != nil {
		t.Fatal(err)
	}

	conns, err := d.ListAgentConnectorsByOwner(other.ID)
	if err != nil || len(conns) != 0 {
		t.Fatalf("other owner sees connectors: %d %v", len(conns), err)
	}
	if got, err := d.RevokeAgentConnector(f.Connector.ID, other.ID); err != nil || got {
		t.Fatalf("other owner revoked foreign connector: %v %v", got, err)
	}
	if _, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, other.ID, "discovery_request", "{}"); !errors.Is(err, ErrConnectorNotFound) {
		t.Fatalf("other owner enqueued on foreign connector: %v", err)
	}
	if got, err := d.ListAgentDiscoveredClients(f.Connector.ID, other.ID); err != nil || len(got) != 0 {
		t.Fatalf("other owner sees discovery: %d %v", len(got), err)
	}
	if got, err := d.ListAgentConnectorStarts(f.Connector.ID, other.ID); err != nil || len(got) != 0 {
		t.Fatalf("other owner sees starts: %d %v", len(got), err)
	}
	// 设备仍可用（配对码本身不是 owner 资源），但归属写在配对请求上。
	if pv, err := d.AgentPairingPreviewByCode(HashConnectorSecret(ownerACode)); err != nil || pv == nil || pv.OwnerID != f.Owner.ID {
		t.Fatalf("preview lost owner: %+v %v", pv, err)
	}
	if got, err := d.RevokeAgentConnector(f.Connector.ID, f.Owner.ID); err != nil || !got {
		t.Fatalf("owner revoke failed: %v %v", got, err)
	}
	if _, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "discovery_request", "{}"); !errors.Is(err, ErrConnectorNotFound) {
		t.Fatalf("revoked connector still accepts commands: %v", err)
	}
}

// 6. 配对码单次兑换、指纹不匹配不消耗、过期/已撤销都拒绝。
func TestAgentPairingRedemptionRules(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	owner := connectorTestUser(t, d, RoleOwner)
	code := "PAIR-" + connectorTestSuffix()
	p, err := d.CreateAgentPairingRequest(owner.ID, HashConnectorSecret(code), "fp1-deploy", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pv, err := d.AgentPairingPreviewByCode(HashConnectorSecret(code))
	if err != nil || pv == nil || pv.OwnerID != owner.ID || pv.DeploymentFingerprint != "fp1-deploy" {
		t.Fatalf("preview mismatch: %+v %v", pv, err)
	}
	if _, err := d.RedeemAgentPairingRequest(PairingRedeemInput{
		CodeSHA256: HashConnectorSecret(code), DeploymentFingerprint: "fp1-other",
		TokenSHA256: HashConnectorSecret("tok-wrong-" + connectorTestSuffix()), TokenHint: "rong",
	}); !errors.Is(err, ErrPairingFingerprint) {
		t.Fatalf("wrong fingerprint must fail, got %v", err)
	}
	// 指纹失败不消耗配对码。
	conn, err := d.RedeemAgentPairingRequest(PairingRedeemInput{
		CodeSHA256: HashConnectorSecret(code), DeploymentFingerprint: "fp1-deploy",
		Hostname: "WIN-A", TokenSHA256: HashConnectorSecret("tok-ok-" + connectorTestSuffix()), TokenHint: "k-ok",
	})
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if conn.OwnerID != owner.ID || conn.Hostname != "WIN-A" {
		t.Fatalf("redeemed connector mismatch: %+v", conn)
	}
	if _, err := d.RedeemAgentPairingRequest(PairingRedeemInput{
		CodeSHA256: HashConnectorSecret(code), DeploymentFingerprint: "fp1-deploy",
		TokenSHA256: HashConnectorSecret("tok-2-" + connectorTestSuffix()),
	}); !errors.Is(err, ErrPairingConsumed) {
		t.Fatalf("second redeem must be consumed, got %v", err)
	}
	if pv, err := d.AgentPairingPreviewByCode(HashConnectorSecret(code)); err != nil || pv != nil {
		t.Fatalf("redeemed pairing must not preview: %+v %v", pv, err)
	}
	if p.Status != "pending" {
		t.Fatalf("unexpected initial status %q", p.Status)
	}

	// 过期：直接写一行已过期请求。
	expired := "EXPIRE-" + connectorTestSuffix()
	if _, err := d.Exec(`INSERT INTO agent_pairing_requests(owner_id,code_sha256,deployment_fingerprint,expires_at)
		VALUES ($1,$2,'fp1-deploy',now()-interval '1 minute')`, owner.ID, HashConnectorSecret(expired)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RedeemAgentPairingRequest(PairingRedeemInput{
		CodeSHA256: HashConnectorSecret(expired), DeploymentFingerprint: "fp1-deploy",
		TokenSHA256: HashConnectorSecret("tok-exp-" + connectorTestSuffix()),
	}); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("expired pairing must be invalid, got %v", err)
	}
	revoked := "REVOKED-" + connectorTestSuffix()
	if _, err := d.Exec(`INSERT INTO agent_pairing_requests(owner_id,code_sha256,deployment_fingerprint,status,expires_at)
		VALUES ($1,$2,'fp1-deploy','revoked',now()+interval '5 minutes')`, owner.ID, HashConnectorSecret(revoked)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RedeemAgentPairingRequest(PairingRedeemInput{
		CodeSHA256: HashConnectorSecret(revoked), DeploymentFingerprint: "fp1-deploy",
		TokenSHA256: HashConnectorSecret("tok-rev-" + connectorTestSuffix()),
	}); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("revoked pairing must be invalid, got %v", err)
	}
}

// 7. 控制命令以 last-acked 游标重复领取，ack 后才消失。
func TestAgentConnectorCommandRedelivery(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	first, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "discovery_request", `{"request_id":"r1"}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "notice", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.ListAgentConnectorCommands(f.Connector.ID, 0, 50)
	if err != nil || len(got) != 2 {
		t.Fatalf("list: %d %v", len(got), err)
	}
	if err := d.MarkAgentConnectorCommandsDelivered([]int64{first.ID, second.ID}); err != nil {
		t.Fatalf("mark delivered: %v", err)
	}
	// 投递后未 ack，断线重连仍能领到（不丢已登记状态）。
	if again, err := d.ListAgentConnectorCommands(f.Connector.ID, 0, 50); err != nil || len(again) != 2 {
		t.Fatalf("delivered commands lost: %d %v", len(again), err)
	}
	if ok, err := d.AckAgentConnectorCommand(f.Connector.ID, first.ID); err != nil || !ok {
		t.Fatalf("ack: %v %v", ok, err)
	}
	if got, err := d.ListAgentConnectorCommands(f.Connector.ID, 0, 50); err != nil || len(got) != 1 || got[0].ID != second.ID {
		t.Fatalf("ack did not advance: %+v %v", got, err)
	}
	if got, err := d.ListAgentConnectorCommands(f.Connector.ID, second.ID, 50); err != nil || len(got) != 0 {
		t.Fatalf("cursor not honored: %+v %v", got, err)
	}
	if _, err := d.EnqueueAgentConnectorCommand(f.Connector.ID, f.Owner.ID, "shell", "{}"); err == nil {
		t.Fatal("unknown command kind must be rejected")
	}
}

// 8. 启动记录按 (session, epoch) 幂等；同 epoch 重放不产生第二行。
func TestAgentConnectorStartIdempotent(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	req := AgentConnectorStartReq{ConnectorID: f.Connector.ID, ConnectionID: f.Connection, SessionID: f.Session, Epoch: 7}
	first, err := d.CreateAgentConnectorStart(req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := d.CreateAgentConnectorStart(req)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != again.ID || again.Epoch != 7 || again.OwnerID != f.Owner.ID {
		t.Fatalf("start not idempotent: %+v vs %+v", first, again)
	}
	req.Epoch = 8
	next, err := d.CreateAgentConnectorStart(req)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == first.ID {
		t.Fatal("new epoch must create a new start row")
	}
	list, err := d.ListAgentConnectorStarts(f.Connector.ID, f.Owner.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("starts list: %d %v", len(list), err)
	}
}

// 9. 配置来源与 profile 引用必须一致；切回 client 会清掉 profile 引用。
func TestAgentConnectionBindingConsistency(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	prof, err := d.SaveProfile(&LLMProfile{Name: "conn-prof-" + connectorTestSuffix(), Format: "openai", Model: "m", APIKey: "sk-test-1234"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, prof) })
	if err := d.SetAgentConnectionBinding(f.Connection, "windows_connector", &f.Connector.ID, nil, &prof, "llm_profile"); err != nil {
		t.Fatal(err)
	}
	c, err := d.AgentConnectionByID(f.Connection)
	if err != nil {
		t.Fatal(err)
	}
	if c.ConfigSource != "llm_profile" || c.LLMProfileID == nil || *c.LLMProfileID != prof {
		t.Fatalf("profile binding not saved: %+v", c)
	}
	if err := d.SetAgentConnectionBinding(f.Connection, "windows_connector", &f.Connector.ID, nil, &prof, "client"); err != nil {
		t.Fatal(err)
	}
	c, err = d.AgentConnectionByID(f.Connection)
	if err != nil {
		t.Fatal(err)
	}
	if c.ConfigSource != "client" || c.LLMProfileID != nil {
		t.Fatalf("client binding must clear profile: %+v", c)
	}
}

// 6. 发现项 state/reason 往返：空 state 落为 discovered，重投覆盖状态与原因。
func TestAgentDiscoveredClientStateAndReasonRoundTrip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	key := "claude:" + strings.Repeat("e", 16)

	row, err := d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: f.Owner.ID, ClientKey: key, RuntimeKind: "claude",
		Label: "Claude Code", Version: "2.1.326", IdentitySHA256: strings.Repeat("e", 64),
	})
	if err != nil {
		t.Fatalf("upsert legacy-shaped discovery: %v", err)
	}
	if row.State != "discovered" || row.Reason != "" {
		t.Fatalf("default state/reason = %q/%q", row.State, row.Reason)
	}

	row, err = d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: f.Owner.ID, ClientKey: key, RuntimeKind: "claude",
		Label: "Claude Code", Version: "2.1.326", IdentitySHA256: strings.Repeat("e", 64),
		State: "unsupported", Reason: "只发现 .cmd/.bat/.ps1 包装器",
	})
	if err != nil {
		t.Fatalf("upsert unsupported discovery: %v", err)
	}
	if row.State != "unsupported" || !strings.Contains(row.Reason, "cmd") {
		t.Fatalf("state/reason = %q/%q", row.State, row.Reason)
	}

	items, err := d.ListAgentDiscoveredClients(f.Connector.ID, f.Owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != "unsupported" {
		t.Fatalf("listed discoveries = %+v", items)
	}

	// 重新发现成功后状态回到 discovered，reason 一并清空（不残留过期原因）。
	row, err = d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: f.Owner.ID, ClientKey: key, RuntimeKind: "claude",
		Label: "Claude Code", Version: "2.1.326", IdentitySHA256: strings.Repeat("e", 64),
		State: "discovered",
	})
	if err != nil {
		t.Fatalf("upsert recovered discovery: %v", err)
	}
	if row.State != "discovered" || row.Reason != "" {
		t.Fatalf("recovered state/reason = %q/%q", row.State, row.Reason)
	}

	// state 白名单由数据库约束兜底：未知状态不能落库。
	if _, err := d.UpsertAgentDiscoveredClient(AgentDiscoveredClientUpsert{
		ConnectorID: f.Connector.ID, OwnerID: f.Owner.ID, ClientKey: key, RuntimeKind: "claude",
		State: "pending",
	}); err == nil {
		t.Fatal("unknown discovery state must be rejected by the schema")
	}
}

// 7. 旧 schema 写入的发现项（不带 state/reason）迁移后仍按 discovered/空原因可读。
func TestAgentDiscoveredClientLegacyRowDefaults(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	f := newConnectorFixture(t, d, "windows_connector")
	key := "pi:" + strings.Repeat("f", 16)
	if _, err := d.Exec(`INSERT INTO agent_discovered_clients(
			connector_id,owner_id,client_key,runtime_kind,label,version,identity_sha256,argv)
		VALUES ($1,$2,$3,'pi','pi','1.5.2',$4,'[]'::jsonb)`,
		f.Connector.ID, f.Owner.ID, key, strings.Repeat("f", 64)); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	legacy, err := d.ListAgentDiscoveredClients(f.Connector.ID, f.Owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 1 || legacy[0].State != "discovered" || legacy[0].Reason != "" {
		t.Fatalf("legacy row state/reason = %+v", legacy)
	}
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(schemaSQL); err != nil {
			t.Fatalf("reapply schema #%d: %v", i+1, err)
		}
	}
	after, err := d.ListAgentDiscoveredClients(f.Connector.ID, f.Owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].State != "discovered" || after[0].Reason != "" || after[0].ClientKey != key {
		t.Fatalf("legacy row changed by migration: %+v", after)
	}
}
