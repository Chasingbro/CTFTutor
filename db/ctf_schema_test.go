package db

import (
	"fmt"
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

	// tasks.mode 默认 pentest：存量任务绝不能被误判为 CTF 题。
	var def string
	if err := d.QueryRow(`SELECT column_default FROM information_schema.columns
        WHERE table_name='tasks' AND column_name='mode'`).Scan(&def); err != nil {
		t.Fatalf("tasks.mode missing: %v", err)
	}
	if def != "'pentest'::text" {
		t.Fatalf("tasks.mode default = %q, want 'pentest'", def)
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
