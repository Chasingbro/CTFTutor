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
	list, err := d.ListAgentConnections(1)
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
	t.Cleanup(func() { d.Close() })
	label := "cli-" + uniqueSuffix()
	timeout, bypass := 600000, true
	u := AgentConnUpsert{Label: label, AdapterKind: "claude-cli",
		Command: "claude -p --output-format stream-json", BypassPerms: &bypass, TimeoutMs: &timeout}
	id, err := d.CreateAgentConnection(u)
	if err != nil {
		t.Fatalf("CLI 型无凭据必须可创建: %v", err)
	}
	c, err := d.AgentConnectionByID(id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if c.Command != u.Command || !c.BypassPerms || c.TimeoutMs != timeout {
		t.Fatalf("读回不符: %+v", c)
	}
	rows, err := d.ListAgentConnections(1)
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
	// 更新未传 timeout/bypass 时保留原值（COALESCE 语义）。
	if err := d.UpdateAgentConnection(id, AgentConnUpsert{Label: label, AdapterKind: "claude-cli",
		Command: "claude -p --output-format stream-json --verbose"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if c, _ = d.AgentConnectionByID(id); c.TimeoutMs != timeout || !c.BypassPerms {
		t.Fatalf("更新丢运行策略: %+v", c)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
}

// 设计默认 true：新建 CLI 连接不传 BypassPerms 时必须落 true。
func TestAgentConnectionBypassPermsDefaultsTrue(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	id, err := d.CreateAgentConnection(AgentConnUpsert{Label: "cli-def-" + uniqueSuffix(),
		AdapterKind: "custom-cli", Command: "echo hi"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	if c, _ := d.AgentConnectionByID(id); !c.BypassPerms {
		t.Fatalf("bypass_perms 默认应为 true: %+v", c)
	}
}

// CLI 型 command 为空必须被 CHECK 拒绝（DB 层兜底，不依赖 API 校验）。
func TestAgentConnectionCLIRequiresCommand(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.CreateAgentConnection(AgentConnUpsert{Label: "cli-nocmd-" + uniqueSuffix(),
		AdapterKind: "claude-cli"}); err == nil {
		t.Fatal("CLI 型空 command 必须被 CHECK 拒绝")
	}
}

// 无凭据行（CLI/seed）不能触发 master.key 灾难分支：计数只统计真有凭据的行。
func TestAgentConnectionCountIgnoresCredentialless(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	before, err := d.AgentConnectionCount()
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.CreateAgentConnection(AgentConnUpsert{Label: "cli-cnt-" + uniqueSuffix(),
		AdapterKind: "claude-cli", Command: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
	after, _ := d.AgentConnectionCount()
	if after != before {
		t.Fatalf("无凭据 CLI 行不应计入凭据计数: before=%d after=%d", before, after)
	}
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
	// 第二次 Open = 模拟「重启即迁移」，验证 schema seed 幂等且内容一致。
	d2, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer d2.Close()
	var n int
	var cmd string
	if err := d2.QueryRow(`SELECT count(*) FROM agent_connections WHERE label='claude-cli'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("seed 行数应恒为 1, n=%d err=%v", n, err)
	}
	if err := d2.QueryRow(`SELECT command FROM agent_connections WHERE label='claude-cli'`).Scan(&cmd); err != nil {
		t.Fatal(err)
	}
	if cmd != "claude -p --output-format stream-json --verbose" {
		t.Fatalf("seed 命令与 schema 模板不一致: %q", cmd)
	}
}

// 老库升级路径：把约束还原成三值匿名 CHECK 形态后重跑 schema，
// 断言条件重建确实生效（这是唯一覆盖迁移 DO 块的用例）。
func TestAgentConnectionLegacySchemaUpgrade(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	// seed 行与此前用例残留的 CLI 行都不满足三值旧约束；先清掉，Open 会重新 seed。
	if _, err := d.Exec(`DELETE FROM agent_connections
		WHERE adapter_kind IN ('claude-cli','pi-cli','custom-cli') OR label IN ('claude-cli','pi-cli')`); err != nil {
		t.Fatal(err)
	}
	legacy := []string{
		`ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_adapter_kind_check`,
		`ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_credential_any_check`,
		`ALTER TABLE agent_connections DROP CONSTRAINT IF EXISTS agent_connections_cli_command_check`,
		`ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_adapter_kind_check
			CHECK (adapter_kind IN ('openai-chat','anthropic','http-template'))`,
		`ALTER TABLE agent_connections ADD CONSTRAINT agent_connections_check
			CHECK (credential_enc <> '' OR credential_ref <> '')`,
		`ALTER TABLE agent_sessions DROP CONSTRAINT IF EXISTS agent_sessions_kind_check`,
		`ALTER TABLE agent_sessions ADD CONSTRAINT agent_sessions_kind_check CHECK (kind IN ('chat','dispatch'))`,
	}
	for _, stmt := range legacy {
		if _, err := d.Exec(stmt); err != nil {
			t.Fatalf("模拟旧库失败: %v\n%s", err, stmt)
		}
	}
	d2, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("升级重跑 schema: %v", err)
	}
	defer d2.Close()
	var def string
	if err := d2.QueryRow(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_adapter_kind_check'`).Scan(&def); err != nil {
		t.Fatalf("adapter_kind 约束缺失: %v", err)
	}
	if !strings.Contains(def, "custom-cli") || !strings.Contains(def, "pi-cli") {
		t.Fatalf("迁移未扩到 pi-cli: %s", def)
	}
	var legacyN int
	if err := d2.QueryRow(`SELECT count(*) FROM pg_constraint
		WHERE conrelid='agent_connections'::regclass AND conname='agent_connections_check'`).Scan(&legacyN); err != nil || legacyN != 0 {
		t.Fatalf("旧匿名凭据约束应被摘除, n=%d err=%v", legacyN, err)
	}
	if err := d2.QueryRow(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='agent_sessions'::regclass AND conname='agent_sessions_kind_check'`).Scan(&def); err != nil || !strings.Contains(def, "cli") {
		t.Fatalf("agent_sessions.kind 未含 cli: %s err=%v", def, err)
	}
	// 升级后 CLI 行可写
	id, err := d2.CreateAgentConnection(AgentConnUpsert{Label: "cli-upg-" + uniqueSuffix(),
		AdapterKind: "claude-cli", Command: "echo hi"})
	if err != nil {
		t.Fatalf("升级后 CLI 行写入失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d2.Exec(`DELETE FROM agent_connections WHERE id=$1`, id) })
}

// CLI 会话 kind 与 interrupted 状态必须被 CHECK 接受（Task 10 依赖）。
func TestAgentSessionCLIKindAndInterruptedStatus(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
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

// ListActiveCLISessionIDs 只返回同任务的其它活跃 cli 会话 id。
func TestAgentSessionActiveCLIIDs(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })
	connID, err := d.CreateAgentConnection(AgentConnUpsert{Label: "cli-other-" + uniqueSuffix(),
		AdapterKind: "claude-cli", Command: "claude -p"})
	if err != nil {
		t.Fatalf("create conn: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := d.CreateTask("cli other active", "goal", nil, 0, 300)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	oldID, err := d.CreateAgentSession(connID, task.ID, "cli", "old", "", 0)
	if err != nil {
		t.Fatalf("create old session: %v", err)
	}
	newID, err := d.CreateAgentSession(connID, task.ID, "cli", "new", "", 0)
	if err != nil {
		t.Fatalf("create new session: %v", err)
	}
	if _, err := d.CreateAgentSession(connID, task.ID, "dispatch", "chat", "", 0); err != nil {
		t.Fatalf("create dispatch session: %v", err)
	}

	// 从旧会话看：新会话活跃 → 旧回调必须让位。
	ids, err := d.ListActiveCLISessionIDs(task.ID, oldID)
	if err != nil || len(ids) != 1 || ids[0] != newID {
		t.Fatalf("ids=%v err=%v, want [%d]", ids, err, newID)
	}
	// 旧会话结束后只剩 dispatch 会话（kind 不同，不计入）。
	if err := d.SetAgentSessionStatus(oldID, "done", ""); err != nil {
		t.Fatal(err)
	}
	ids, err = d.ListActiveCLISessionIDs(task.ID, newID)
	if err != nil || len(ids) != 0 {
		t.Fatalf("ids=%v err=%v, want empty", ids, err)
	}
	// awaiting_reply 仍算活跃；except=0 不排除自己。
	if err := d.SetAgentSessionStatus(newID, "awaiting_reply", ""); err != nil {
		t.Fatal(err)
	}
	ids, err = d.ListActiveCLISessionIDs(task.ID, 0)
	if err != nil || len(ids) != 1 || ids[0] != newID {
		t.Fatalf("awaiting_reply 必须计入: ids=%v err=%v", ids, err)
	}
	// 其它任务的会话不计入。
	other, err := d.CreateTask("cli other task", "goal", nil, 0, 300)
	if err != nil {
		t.Fatalf("create other task: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(other.ID) })
	otherSess, err := d.CreateAgentSession(connID, other.ID, "cli", "unrelated", "", 0)
	if err != nil {
		t.Fatalf("create unrelated session: %v", err)
	}
	ids, err = d.ListActiveCLISessionIDs(task.ID, 0)
	if err != nil || len(ids) != 1 || ids[0] != newID {
		t.Fatalf("cross-task session %d 不得计入: ids=%v err=%v", otherSess, ids, err)
	}
	// 中断的会话不再活跃。
	if err := d.SetAgentSessionStatus(newID, "interrupted", ""); err != nil {
		t.Fatal(err)
	}
	if ids, err = d.ListActiveCLISessionIDs(task.ID, 0); err != nil || len(ids) != 0 {
		t.Fatalf("interrupted 不得计入: ids=%v err=%v", ids, err)
	}
}
