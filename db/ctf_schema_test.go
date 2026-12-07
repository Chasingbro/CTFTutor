package db

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// openTestDB 打开测试库；不可达时跳过整条用例。
func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	return d
}

func uniqueSuffix() string { return fmt.Sprint(time.Now().UnixNano()) }

// TestCoachAgentAndUserSchema 验证阶段 A/C 的 schema 与种子（计划书 §4.1 / §12.2）：
// coach 角色入库、users 表可用、旧库的 CHECK 约束已被放宽。
func TestCoachAgentAndUserSchema(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	var role string
	if err := d.QueryRow(`SELECT role FROM agents WHERE key='coach'`).Scan(&role); err != nil {
		t.Fatalf("coach agent not seeded: %v", err)
	}
	if role != "coach" {
		t.Fatalf("coach role = %q, want coach", role)
	}

	// agents_role_ck 必须接受 coach（旧库由 DO $$ 块重建）。
	if _, err := d.Exec(`UPDATE agents SET role='coach' WHERE key='coach'`); err != nil {
		t.Fatalf("agents_role_ck should allow coach: %v", err)
	}

	// assets.type 必须接受附件类枚举；assets.role 默认 attack_surface。
	if _, err := d.Exec(`INSERT INTO assets(type, domain, role) VALUES
        ('attachment', 'unit-test-attachment', 'material')
        ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("assets_type_check should allow attachment: %v", err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE type='attachment' AND domain='unit-test-attachment'`)
	})

	// tasks.mode 默认 solve；渗透模式已退役，pentest 必须被 CHECK 拒绝。
	var def string
	if err := d.QueryRow(`SELECT column_default FROM information_schema.columns
        WHERE table_name='tasks' AND column_name='mode'`).Scan(&def); err != nil {
		t.Fatalf("tasks.mode missing: %v", err)
	}
	if def != "'solve'::text" {
		t.Fatalf("tasks.mode default = %q, want 'solve'", def)
	}
}

// TestTasksModeRejectsPentest 验证退役后的 mode 约束：只接受 solve/coach。
func TestTasksModeRejectsPentest(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("mode guard unit", "goal", TaskCreateOptions{})
	if err != nil {
		t.Skipf("create task unavailable: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	if _, err := d.Exec(`UPDATE tasks SET mode='pentest' WHERE id=$1`, task.ID); err == nil {
		t.Fatal("tasks_mode_check must reject pentest after retirement")
	}
	if _, err := d.Exec(`UPDATE tasks SET mode='coach' WHERE id=$1`, task.ID); err != nil {
		t.Fatalf("coach must remain allowed: %v", err)
	}
}

func TestDemolitionSchemaFreshAndLegacyUpgrade(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("CTF_PG_DSN"))
	name := strings.ToLower(testDBName(dsn))
	if dsn == "" || (!strings.Contains(name, "test") && !strings.Contains(name, "e2e")) {
		t.Skip("requires an explicit CTF_PG_DSN for a test database")
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("cannot open test database")
	}
	defer conn.Close()
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal("cannot start transaction on test database")
	}
	defer tx.Rollback()
	exec := func(query string) {
		t.Helper()
		if _, err := tx.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	schema := "ctf_demolition_" + uniqueSuffix()
	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path TO " + schema)
	exec(schemaSQL)
	var defaultMode string
	if err := tx.QueryRow(`SELECT column_default FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name='tasks' AND column_name='mode'`).Scan(&defaultMode); err != nil || defaultMode != "'solve'::text" {
		t.Fatalf("fresh schema: tasks.mode default=%q err=%v", defaultMode, err)
	}
	exec("CREATE SCHEMA " + schema + "_neighbor")
	exec("CREATE TABLE " + schema + "_neighbor.llm_profiles (thinking_type text)")
	exec(`ALTER TABLE llm_profiles DROP COLUMN thinking_type;
		INSERT INTO llm_profiles (name, format, model, reasoning_effort)
		VALUES ('legacy profile fixture','openai','fixture-model','off');
		ALTER TABLE tasks DROP CONSTRAINT tasks_mode_check;
		ALTER TABLE tasks ADD CONSTRAINT tasks_mode_check CHECK (mode IN ('pentest','solve','coach'));
		ALTER TABLE tasks ALTER COLUMN mode SET DEFAULT 'pentest';
		CREATE TABLE companies (id bigint PRIMARY KEY);
		CREATE TABLE company_scope (company_id bigint REFERENCES companies(id));
		ALTER TABLE assets ADD COLUMN company_id bigint REFERENCES companies(id);
		ALTER TABLE assets ADD COLUMN icp text;
		ALTER TABLE assets ADD COLUMN app_icp text;
		ALTER TABLE tasks ADD COLUMN company_id bigint REFERENCES companies(id);
		ALTER TABLE task_scope ADD COLUMN company_id bigint REFERENCES companies(id);
		ALTER TABLE task_scope ADD COLUMN value text;
		ALTER TABLE task_scope DROP CONSTRAINT task_scope_kind_check;
		ALTER TABLE task_scope ADD CONSTRAINT task_scope_kind_check
			CHECK (kind IN ('root_domain','subdomain','ip','cidr','icp','keyword'));
		INSERT INTO companies VALUES (1);
		INSERT INTO company_scope VALUES (1);
		INSERT INTO agents (key, name, role, builtin)
		VALUES ('pentest','retired fixture','assistant',true), ('reporter','custom fixture','assistant',false);
		INSERT INTO agent_triggers (agent_key) VALUES ('pentest'), ('reporter');
		INSERT INTO tools (key, system, agents)
		VALUES ('traffic_search',true,'["pentest"]'),
		       ('traffic_get',false,'["pentest","reporter"]');
		CREATE TABLE asset_intercept_rules (id bigint PRIMARY KEY, enabled boolean, kind text,
			pattern text, note text, builtin boolean, created_at timestamptz, updated_at timestamptz);
		CREATE TABLE task_intercept_rules (id bigint PRIMARY KEY,
			task_id bigint REFERENCES tasks(id) ON DELETE CASCADE, enabled boolean, action text,
			kind text, pattern text, note text, created_at timestamptz, updated_at timestamptz);
		ALTER TABLE task_templates ADD COLUMN intercept_rules jsonb NOT NULL DEFAULT '[]';
		CREATE TABLE finding_retests (id bigint PRIMARY KEY);
		CREATE FUNCTION stop_deleted_conversation_retest() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			DELETE FROM finding_retests WHERE id = OLD.id;
			RETURN OLD;
		END; $$;
		CREATE TRIGGER trg_conversation_retest_delete BEFORE DELETE ON conversations
		FOR EACH ROW EXECUTE FUNCTION stop_deleted_conversation_retest();
		CREATE TABLE traffic_evidence_snapshots (id bigint PRIMARY KEY);
		CREATE TABLE finding_traffic_bindings (snapshot_id bigint REFERENCES traffic_evidence_snapshots(id));
		CREATE TABLE notification_channels (LIKE review_notification_channels INCLUDING DEFAULTS INCLUDING CONSTRAINTS);
		CREATE TABLE notification_events (id bigint PRIMARY KEY);
		CREATE TABLE notification_deliveries (event_id bigint REFERENCES notification_events(id));
		INSERT INTO notification_channels (id, name, kind, enabled, config)
		VALUES (71,'synthetic review channel','email',false,'{"label":"fixture"}');
		INSERT INTO explorations (id, goal) VALUES (101,'retain history'), (102,'retain CTF');
		INSERT INTO tasks (id, exploration_id, description, goal, mode, status, queued, queue_mode, company_id)
		VALUES (101,101,'historical task','retain history','pentest','running',true,'resume',1),
		       (102,102,'CTF task','retain CTF','coach','created',false,'',1);
		INSERT INTO task_scope (task_id, kind, domain, source)
		VALUES (101,'subdomain','old.example.test','manual'), (102,'subdomain','ctf.example.test','manual');
		DROP INDEX IF EXISTS uq_task_scope_v2;
		INSERT INTO task_scope (task_id, kind, domain, source)
		VALUES (102,'subdomain','ctf.example.test','auto');
		INSERT INTO task_scope (task_id, kind, value, source)
		VALUES (102,'icp','京icp备123号','manual'), (102,'keyword','acme','manual');
		INSERT INTO asset_intercept_rules (id, enabled, kind, pattern)
		VALUES (31,true,'fuzzy_domain','.gov.cn');
		INSERT INTO task_intercept_rules (id, task_id, enabled, action, kind, pattern)
		VALUES (41,102,true,'block','fuzzy_domain','.edu');`)

	for range 2 {
		exec(schemaSQL)
		var ok bool
		err := tx.QueryRow(`SELECT
			to_regclass('companies') IS NULL AND to_regclass('company_scope') IS NULL
			AND EXISTS (SELECT 1 FROM llm_profiles WHERE name='legacy profile fixture'
				AND thinking_type='disabled' AND reasoning_effort='')
			AND NOT EXISTS (SELECT 1 FROM agents WHERE key='pentest')
			AND NOT EXISTS (SELECT 1 FROM agent_triggers WHERE agent_key='pentest')
			AND NOT EXISTS (SELECT 1 FROM tools WHERE key='traffic_search')
			AND EXISTS (SELECT 1 FROM agents WHERE key='reporter' AND NOT builtin)
			AND EXISTS (SELECT 1 FROM agent_triggers WHERE agent_key='reporter')
			AND EXISTS (SELECT 1 FROM tools WHERE key='traffic_get' AND NOT system AND agents='["reporter"]'::jsonb)
			AND to_regclass('asset_intercept_rules') IS NULL
			AND to_regclass('task_intercept_rules') IS NULL
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
				AND table_name='task_templates' AND column_name='intercept_rules')
			AND to_regclass('intercept_rules') IS NOT NULL
			AND to_regclass('intercept_pending') IS NOT NULL
			AND to_regclass('finding_retests') IS NULL
			AND to_regprocedure('stop_deleted_conversation_retest()') IS NULL
			AND NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='conversations'::regclass
				AND tgname='trg_conversation_retest_delete')
			AND to_regclass('finding_traffic_bindings') IS NULL
			AND to_regclass('traffic_evidence_snapshots') IS NULL
			AND to_regclass('notification_channels') IS NULL
			AND to_regclass('notification_events') IS NULL
			AND to_regclass('notification_deliveries') IS NULL
			AND (SELECT count(*) = 1 FROM review_notification_channels
				WHERE id=71 AND name='synthetic review channel' AND kind='email'
				AND NOT enabled AND config='{"label":"fixture"}'::jsonb)
			AND (SELECT mode='solve' AND status='failed' AND paused AND NOT queued AND queued_at IS NULL
				AND queue_mode='' AND completed_at IS NOT NULL AND execution_retired_at IS NOT NULL
				AND description='historical task' FROM tasks WHERE id=101)
			AND NOT EXISTS (SELECT 1 FROM task_scope WHERE task_id=101)
			AND NOT EXISTS (SELECT 1 FROM task_scope WHERE task_id=102 AND kind IN ('icp','keyword'))
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
				AND table_name='task_scope' AND column_name IN ('value','company_id'))
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
				AND table_name='assets' AND column_name IN ('icp','app_icp'))
			AND (SELECT mode='coach' AND status='created' AND NOT paused AND NOT queued FROM tasks WHERE id=102)
			AND (SELECT count(*) = 1 FROM task_scope WHERE task_id=102 AND domain='ctf.example.test')`).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("legacy upgrade did not preserve history/CTF scope or did not retire asset-rule tables: ok=%t err=%v", ok, err)
		}
	}
}

// TestUserCRUDAndCoachAssignment 覆盖 §12.2 的 users / coach_assignments。
func TestUserCRUDAndCoachAssignment(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	suffix := uniqueSuffix()
	coach, err := d.CreateUser(User{Username: "coach-" + suffix, DisplayName: "C", Role: RoleCoach})
	if err != nil {
		t.Fatal(err)
	}
	trainee, err := d.CreateUser(User{Username: "trainee-" + suffix, DisplayName: "T", Role: RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM users WHERE id IN ($1,$2)`, coach.ID, trainee.ID)
	})

	// 重名必须给出可读错误而不是裸约束冲突。
	if _, err := d.CreateUser(User{Username: "coach-" + suffix}); err == nil {
		t.Fatal("duplicate username should fail")
	}

	if err := d.AssignCoach(coach.ID, trainee.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.AssignCoach(coach.ID, trainee.ID); err != nil {
		t.Fatalf("assignment must be idempotent: %v", err)
	}
	if err := d.AssignCoach(coach.ID, coach.ID); err == nil {
		t.Fatal("self-assignment must be rejected")
	}
	trainees, err := d.ListCoachTrainees(coach.ID)
	if err != nil || len(trainees) != 1 || trainees[0] != trainee.ID {
		t.Fatalf("trainees = %v err=%v", trainees, err)
	}

	// 最后一个 owner 计数逻辑依赖 CountOwners。
	if n, err := d.CountOwners(); err != nil || n < 0 {
		t.Fatalf("CountOwners: n=%d err=%v", n, err)
	}

	// 局部更新只改给定字段。
	level := LevelCompetitor
	upd, err := d.UpdateUser(trainee.ID, UserPatch{Level: &level})
	if err != nil || upd == nil || upd.Level != LevelCompetitor || upd.Role != RoleTrainee {
		t.Fatalf("UpdateUser = %+v err=%v", upd, err)
	}
	if err := d.UnassignCoach(coach.ID, trainee.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := d.ListCoachTrainees(coach.ID); len(left) != 0 {
		t.Fatalf("assignment not removed: %v", left)
	}
}

// TestChallengeFilesAndCheckpoints 覆盖 §7.1 / §7.2 / §5.3 的持久化。
func TestChallengeFilesAndCheckpoints(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("ctf unit", "goal", TaskCreateOptions{})
	if err != nil {
		t.Skipf("create task unavailable: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	card := ChallengeCard{Category: "pwn", HintBudget: 5, ShortestPath: 3, FlagHash: "abc"}
	mode := "solve"
	owner := int64(1)
	if err := d.SetTaskChallengeMeta(task.ID, &card, &mode, &owner); err != nil {
		t.Fatal(err)
	}
	got, gotMode, gotOwner, err := d.TaskChallengeMeta(task.ID)
	if err != nil || gotMode != "solve" || gotOwner == nil || *gotOwner != 1 {
		t.Fatalf("meta = %+v mode=%s owner=%v err=%v", got, gotMode, gotOwner, err)
	}
	if got.HintBudget != 5 || got.Category != "pwn" || got.ShortestPath != 3 {
		t.Fatalf("card not persisted: %+v", got)
	}

	cps := []Checkpoint{
		{ID: "c1", Title: "step1", Weight: 1, Concept: "buffer-overflow"},
		{ID: "c2", Title: "step2", Weight: 2},
	}
	if err := d.ReplaceCheckpoints(task.ID, cps); err != nil {
		t.Fatal(err)
	}
	listed, err := d.ListCheckpoints(task.ID)
	if err != nil || len(listed) != 2 || listed[0].ID != "c1" {
		t.Fatalf("checkpoints = %+v err=%v", listed, err)
	}

	// 探针历史保留全量，LatestProbePass 只取最近一次。
	for _, pass := range []bool{false, true, false} {
		if _, err := d.RecordProbeResult(ProbeResult{
			TaskID: task.ID, ProbeID: "c1", Pass: pass,
		}); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := d.LatestProbePass(task.ID)
	if err != nil || latest["c1"] != false {
		t.Fatalf("latest = %v err=%v", latest, err)
	}
	hist, err := d.ListProbeResults(task.ID, "c1", 10)
	if err != nil || len(hist) != 3 {
		t.Fatalf("history length = %d err=%v", len(hist), err)
	}

	file, err := d.AddChallengeFile(ChallengeFile{
		TaskID: task.ID, Filename: "chall.bin", SHA256: "deadbeef", SizeBytes: 42,
		Role: "material", StoredPath: "1/deadbeef-chall.bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if file.Role != "material" {
		t.Fatalf("role = %s", file.Role)
	}
	// 同 (task, sha256) 幂等。
	again, err := d.AddChallengeFile(ChallengeFile{
		TaskID: task.ID, Filename: "chall.bin", SHA256: "deadbeef", SizeBytes: 42,
		Role: "material", StoredPath: "1/deadbeef-chall.bin",
	})
	if err != nil || again.ID != file.ID {
		t.Fatalf("idempotent add: %+v err=%v", again, err)
	}
	if _, err := d.AddChallengeFile(ChallengeFile{
		TaskID: task.ID, Filename: "bad", SHA256: "x", Role: "nonsense",
	}); err == nil {
		t.Fatal("invalid file role must be rejected by CHECK")
	}
}

// TestKBReviewRoundTrip 覆盖 §7.6 的知识节点与 SM-2 状态存储。
func TestKBReviewRoundTrip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	nodeID := "unit-test-node-" + uniqueSuffix()
	if err := d.UpsertKBNode(KBNode{ID: nodeID, Name: "测试节点", Category: "web"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM kb_nodes WHERE id=$1`, nodeID) })

	n, err := d.GetKBNode(nodeID)
	if err != nil || n == nil || n.Name != "测试节点" {
		t.Fatalf("GetKBNode = %+v err=%v", n, err)
	}
	if err := d.SetKBPrereq(nodeID, nodeID); err == nil {
		t.Fatal("self prerequisite must be rejected")
	}
	if total, err := d.CountKBNodes(); err != nil || total == 0 {
		t.Fatalf("CountKBNodes = %d err=%v", total, err)
	}
}

// TestPlatformAdaptersSchema 覆盖平台适配层的建表与约束（2026-11-16）。
func TestPlatformAdaptersSchema(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() }) // 先注册，最后执行：保证下面的删行 cleanup 在关连接之前跑

	if _, err := d.Exec(`INSERT INTO platform_adapters (key, label, kind, provenance, spec)
		VALUES ('tpl-test', 'tpl', 'custom', 'custom', '{"spec_version":1}'::jsonb)`); err != nil {
		t.Fatalf("插入合法行失败: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_adapters WHERE key = 'tpl-test'`) })

	if _, err := d.Exec(`INSERT INTO platform_adapters (key, label, kind, provenance, spec)
		VALUES ('tpl-bad', 'x', 'weird', 'custom', '{}'::jsonb)`); err == nil {
		t.Fatal("kind 的 CHECK 未生效")
	}
	// provenance 有 DEFAULT 'custom'：省略该列必须成功（DEFAULT 丢了会在这里红）。
	if _, err := d.Exec(`INSERT INTO platform_adapters (key, label, kind, spec)
		VALUES ('tpl-default', 'x', 'custom', '{}'::jsonb)`); err != nil {
		t.Fatalf("provenance 缺省值丢失: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_adapters WHERE key = 'tpl-default'`) })
}

// TestPlatformAccountsAcceptsNewIdentityKinds 验证 platform 非空放宽与新认证方式枚举。
func TestPlatformAccountsAcceptsNewIdentityKinds(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })

	for _, kind := range []string{"agent", "pat", "api_token", "cookie", "signed_key"} {
		if _, err := d.Exec(`INSERT INTO platform_accounts (platform, label, identity_kind, credential_ref)
			VALUES ('ctfd', 'k-' || $1, $1, 'env:NOPE')`, kind); err != nil {
			t.Fatalf("identity_kind=%s 被拒: %v", kind, err)
		}
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE platform = 'ctfd'`) })

	if _, err := d.Exec(`INSERT INTO platform_accounts (platform, label, identity_kind, credential_ref)
		VALUES ('', 'empty', 'agent', 'env:NOPE')`); err == nil {
		t.Fatal("platform 空串必须被 CHECK 拒绝")
	}
}
func TestCTFTrackTemplatesSeeded(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	if got := CTFTrackTemplateCount(); got != 6 {
		t.Fatalf("template seed count = %d, want 6", got)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM task_templates WHERE nkey LIKE 'ctf-%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 6 {
		t.Fatalf("seeded templates = %d, want >= 6", n)
	}
	// 重跑幂等。
	before := n
	if err := d.SeedCTFTemplates(); err != nil {
		t.Fatal(err)
	}
	_ = d.QueryRow(`SELECT count(*) FROM task_templates WHERE nkey LIKE 'ctf-%'`).Scan(&n)
	if n != before {
		t.Fatalf("seed not idempotent: %d -> %d", before, n)
	}
	// 用户改名不被播回：模板名保持用户改后的值。
	if _, err := d.Exec(`UPDATE task_templates SET name='我的 Web 模板' WHERE nkey='ctf-web'`); err != nil {
		t.Fatal(err)
	}
	if err := d.SeedCTFTemplates(); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := d.QueryRow(`SELECT name FROM task_templates WHERE nkey='ctf-web'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "我的 Web 模板" {
		t.Fatalf("user rename was overwritten: %q", name)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`UPDATE task_templates SET name='CTF · Web' WHERE nkey='ctf-web'`)
	})
}
