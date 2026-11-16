package db

import (
	"strings"
	"testing"
)

func TestAgentHubTablesExist(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, table := range []string{
		"agent_connections", "agent_sessions", "agent_session_turns", "agent_connection_runs",
	} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_name=$1`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing: n=%d err=%v", table, n, err)
		}
	}
}

func TestAgentConnectionCRUDRoundtrip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	label := "hub-" + uniqueSuffix()
	id, err := d.CreateAgentConnection(AgentConnUpsert{Label: label, AdapterKind: "openai-chat",
		BaseURL: "https://api.example.com/v1", Model: "m1", CredentialEnc: "v1:ciphertext", CredentialHint: "6789"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	c, err := d.AgentConnectionByID(id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if c.CredentialEnc != "v1:ciphertext" || c.CredentialHint != "6789" || c.Status != "unverified" {
		t.Fatalf("roundtrip mismatch: %+v", c)
	}
	list, err := d.ListAgentConnections()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range list {
		if r.ID == id {
			found = true
			if r.CredentialHint != "6789" {
				t.Fatalf("list hint mismatch: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("connection missing from list")
	}
	// 更新：只改 label/model，凭据保留
	if err := d.UpdateAgentConnection(id, AgentConnUpsert{Label: label + "-2", AdapterKind: "openai-chat",
		BaseURL: "https://api.example.com/v2", Model: "m2"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	c, err = d.AgentConnectionByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if c.CredentialEnc != "v1:ciphertext" || c.CredentialHint != "6789" || c.BaseURL != "https://api.example.com/v2" || c.Model != "m2" {
		t.Fatalf("update lost credential or field: %+v", c)
	}
	// 探活回写
	if err := d.SetAgentConnectionCheck(id, "ok", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ = d.AgentConnectionByID(id); c.Status != "ok" || c.LastCheckAt == nil {
		t.Fatalf("check writeback: %+v", c)
	}
	// 禁用
	if err := d.SetAgentConnectionStatus(id, "disabled"); err != nil {
		t.Fatal(err)
	}
	if c, _ = d.AgentConnectionByID(id); c.Status != "disabled" {
		t.Fatalf("disable writeback: %+v", c)
	}
	// 流水
	if err := d.InsertAgentConnectionRun(id, "test", 200, "", false, 0, 42); err != nil {
		t.Fatalf("run insert: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM agent_connection_runs WHERE connection_id=$1 AND elapsed_ms=42`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("run row: n=%d err=%v", n, err)
	}
}

func TestAgentConnectionLabelUnique(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	label := "hub-uq-" + uniqueSuffix()
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: label, AdapterKind: "openai-chat",
		BaseURL: "https://a.example.com", Model: "m", CredentialEnc: "v1:x"}); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: label, AdapterKind: "anthropic",
		BaseURL: "https://b.example.com", Model: "m", CredentialEnc: "v1:y"}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate label must fail, got %v", err)
	}
}

func TestAgentConnectionRequiresCredential(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: "hub-nocred-" + uniqueSuffix(),
		AdapterKind: "openai-chat", BaseURL: "https://a.example.com", Model: "m"}); err == nil {
		t.Fatal("connection without credential must be rejected by CHECK")
	}
}

func TestAgentSessionAndTurnsBasic(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	task, err := d.CreateTask("hub 会话测试", "goal", nil, 0, 300)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	connID, err := d.CreateAgentConnection(AgentConnUpsert{Label: "hub-sess-" + uniqueSuffix(),
		AdapterKind: "openai-chat", BaseURL: "https://a.example.com", Model: "m",
		CredentialEnc: "v1:x", CredentialHint: "abcd"})
	if err != nil {
		t.Fatalf("create conn: %v", err)
	}
	var sessID int64
	err = d.QueryRow(`INSERT INTO agent_sessions(connection_id, task_id, kind, title)
		VALUES ($1,$2,'dispatch','t') RETURNING id`, connID, task.ID).Scan(&sessID)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
	for _, role := range []string{"user", "assistant"} {
		if _, err := d.Exec(`INSERT INTO agent_session_turns(session_id, role, content) VALUES ($1,$2,'c')`, sessID, role); err != nil {
			t.Fatalf("insert turn %s: %v", role, err)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM agent_session_turns WHERE session_id=$1`, sessID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("turns: n=%d err=%v", n, err)
	}
	// 删连接级联清会话与回合
	if _, err := d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM agent_sessions WHERE id=$1`, sessID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("session must cascade-delete, n=%d", n)
	}
}

// ---------- CLI 型智能体（Task 1） ----------

func TestAgentConnectionCLIRoundtrip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	label := "cli-" + uniqueSuffix()
	u := AgentConnUpsert{Label: label, AdapterKind: "claude-cli",
		Command: "claude -p --output-format stream-json", BypassPerms: true, TimeoutMs: 600000}
	id, err := d.CreateAgentConnection(u)
	if err != nil {
		t.Fatalf("CLI 型无凭据必须可创建: %v", err)
	}
	c, err := d.AgentConnectionByID(id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if c.Command != u.Command || !c.BypassPerms || c.TimeoutMs != u.TimeoutMs {
		t.Fatalf("读回不符: %+v", c)
	}
	rows, err := d.ListAgentConnections()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.ID == id {
			found = true
			if r.Command == "" || !r.BypassPerms {
				t.Fatalf("列表 Row 应回传 command/bypass_perms: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("列表里找不到新建的 CLI 连接")
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
}

func TestAgentConnectionCredentialCheckExemptsCLI(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: "api-nocred-" + uniqueSuffix(),
		AdapterKind: "openai-chat", BaseURL: "https://x.example"}); err == nil {
		t.Fatal("API 型无凭据仍应被 CHECK 拒绝")
	}
}

func TestAgentConnectionSeedIdempotent(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(`INSERT INTO agent_connections(label, adapter_kind, base_url, command)
			VALUES ('claude-cli','claude-cli','','claude -p --output-format stream-json --verbose')
			ON CONFLICT (label) DO NOTHING`); err != nil {
			t.Fatalf("seed 幂等失败(第 %d 次): %v", i+1, err)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM agent_connections WHERE label='claude-cli'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("seed 行数应恒为 1, n=%d err=%v", n, err)
	}
}

// CLI 会话 kind 与 interrupted 状态必须被 CHECK 接受（Task 10 依赖）。
func TestAgentSessionCLIKindAndInterruptedStatus(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	label := "cli-sess-" + uniqueSuffix()
	connID, err := d.CreateAgentConnection(AgentConnUpsert{Label: label, AdapterKind: "claude-cli", Command: "claude -p"})
	if err != nil {
		t.Fatalf("create conn: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := d.CreateAgentSession(connID, 0, "cli", "t", "", 0)
	if err != nil {
		t.Fatalf("kind=cli 应被接受: %v", err)
	}
	if err := d.SetAgentSessionStatus(sessID, "interrupted", ""); err != nil {
		t.Fatalf("status=interrupted 应被接受: %v", err)
	}
}
