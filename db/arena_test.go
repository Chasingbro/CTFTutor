package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// arenaTestAccount 建一个 arena 平台账号；不可达/唯一冲突都直接失败（测试库隔离）。
func arenaTestAccount(t *testing.T, d *DB) int64 {
	t.Helper()
	var id int64
	err := d.QueryRow(`INSERT INTO platform_accounts(platform, label, base_url, identity_kind, credential_ref, created_by)
VALUES ('arena', $1, 'http://127.0.0.1:1', 'pat', 'env:CTF_ARENA_TEST_PAT', NULL) RETURNING id`,
		"arena-db-test-"+uniqueSuffix()).Scan(&id)
	if err != nil {
		t.Fatalf("insert arena account: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id) })
	return id
}

// TestArenaParticipantAndAttemptIdempotency 覆盖报名缓存与 attempt 落库的幂等语义。
func TestArenaParticipantAndAttemptIdempotency(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)

	p1, err := d.UpsertParticipant(accountID, "comp-1", "part-1", "alice", "active")
	if err != nil {
		t.Fatalf("upsert participant: %v", err)
	}
	p2, err := d.UpsertParticipant(accountID, "comp-1", "part-1", "alice", "active")
	if err != nil {
		t.Fatalf("upsert participant (repeat): %v", err)
	}
	if p1.ID != p2.ID {
		t.Fatalf("participant 应幂等：first=%d second=%d", p1.ID, p2.ID)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM arena_participants WHERE account_id=$1`, accountID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("participants 行数 = %d, want 1", n)
	}
	got, err := d.GetParticipant(accountID, "comp-1")
	if err != nil || got.ParticipantID != "part-1" {
		t.Fatalf("get participant = %+v, %v", got, err)
	}

	raw := json.RawMessage(`{"types":["wireguard"],"wireguard":{"endpoint":"10.8.0.1:51820"}}`)
	a1, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-1", ParticipantID: "part-1",
		AttemptRef: "att-1", Mode: "hosted_agent", AccessRaw: raw,
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	a2, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-1", ParticipantID: "part-1",
		AttemptRef: "att-1", Mode: "hosted_agent", AccessRaw: raw,
	})
	if err != nil {
		t.Fatalf("insert attempt (repeat): %v", err)
	}
	if a1.ID != a2.ID {
		t.Fatalf("attempt 幂等键失效：first=%d second=%d", a1.ID, a2.ID)
	}
	if a1.Status != ArenaAttemptActive {
		t.Fatalf("新建 attempt status = %q", a1.Status)
	}
	list, err := d.ListAttemptsByAccount(accountID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list attempts = %d, %v", len(list), err)
	}

	// 脱敏兜底：私钥/密码键在 DB 层被拒绝，端点可以写。
	if _, err := d.Exec(`UPDATE arena_attempts SET access_raw=$2::jsonb WHERE id=$1`, a1.ID,
		`{"wireguard":{"private_key":"leak"}}`); err == nil {
		t.Fatal("access_raw 不允许存 private_key")
	}
	if _, err := d.Exec(`UPDATE arena_attempts SET access_raw=$2::jsonb WHERE id=$1`, a1.ID,
		`{"socks5":[{"password":"leak"}]}`); err == nil {
		t.Fatal("access_raw 不允许存 password")
	}

	if _, err := d.CloseAttempt(a1.ID); err != nil {
		t.Fatalf("close attempt: %v", err)
	}
	closed, err := d.GetAttempt(a1.ID)
	if err != nil || closed.Status != ArenaAttemptClosed || closed.ClosedAt == nil {
		t.Fatalf("closed attempt = %+v, %v", closed, err)
	}
	// 已关闭的 attempt 不会被重复创建重新激活。
	a3, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-1", ParticipantID: "part-1",
		AttemptRef: "att-1", AccessRaw: raw,
	})
	if err != nil || a3.Status != ArenaAttemptClosed {
		t.Fatalf("closed attempt 被重新激活: %+v, %v", a3, err)
	}
}

// TestArenaScopeRegisterAndRevoke 覆盖平台声明地址的登记/收回与 kind 分类。
func TestArenaScopeRegisterAndRevoke(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attempt, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-2", AttemptRef: "att-2",
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	task, err := d.CreateTask("arena scope", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })

	cases := []struct {
		host string
		kind string
		want string // domain 或 net
	}{
		{"198.51.100.7:8080", "ip", "198.51.100.7/32"},
		{"arena-1.example.test", "subdomain", "arena-1.example.test"},
		{"198.51.100.0/24", "cidr", "198.51.100.0/24"},
	}
	for _, c := range cases {
		ok, err := d.AddArenaScope(task.ID, attempt.ID, c.host)
		if err != nil || !ok {
			t.Fatalf("add scope %q = %v, %v", c.host, ok, err)
		}
	}
	// 同一 host 重复登记是幂等的。
	if ok, err := d.AddArenaScope(task.ID, attempt.ID, "198.51.100.7:8080"); err != nil || ok {
		t.Fatalf("重复登记应无新行：%v, %v", ok, err)
	}
	rows, err := d.ListArenaScopes(attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("arena scope rows = %d, want 3 (%+v)", len(rows), rows)
	}
	byKind := map[string]TaskScope{}
	for _, r := range rows {
		byKind[r.Kind] = r
		if r.Source != TaskScopeSourceArena {
			t.Fatalf("scope source = %q, want %q", r.Source, TaskScopeSourceArena)
		}
	}
	if byKind["ip"].Net != "198.51.100.7/32" || byKind["subdomain"].Domain != "arena-1.example.test" ||
		byKind["cidr"].Net != "198.51.100.0/24" {
		t.Fatalf("scope 分类不符: %+v", byKind)
	}
	var attemptID int64
	if err := d.QueryRow(`SELECT COALESCE(attempt_id,0) FROM task_scope WHERE task_id=$1 AND kind='ip'`, task.ID).Scan(&attemptID); err != nil {
		t.Fatal(err)
	}
	if attemptID != attempt.ID {
		t.Fatalf("scope.attempt_id = %d, want %d", attemptID, attempt.ID)
	}
	if _, err := d.AddArenaScope(task.ID, attempt.ID, "   "); err == nil {
		t.Fatal("空地址必须报错")
	}

	n, err := d.RevokeArenaScope(attempt.ID)
	if err != nil || n != 3 {
		t.Fatalf("revoke = %d, %v; want 3", n, err)
	}
	left, err := d.ListArenaScopes(attempt.ID)
	if err != nil || len(left) != 0 {
		t.Fatalf("revoke 后残留 %d 行, %v", len(left), err)
	}
	all, err := d.ListTaskScopes(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.Source == TaskScopeSourceArena {
			t.Fatalf("revoke 后仍有 arena-attempt 行: %+v", r)
		}
	}
}

// TestArenaTaskScopeSourceConstraint 验证 task_scope.source 已放宽到 arena-attempt，
// 其它未知来源仍被拒绝（硬边界不因新来源而失守）。
func TestArenaTaskScopeSourceConstraint(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	task, err := d.CreateTask("arena source check", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	if _, err := d.Exec(`INSERT INTO task_scope(task_id, kind, domain, source) VALUES ($1,'subdomain','x.example.test','arena-attempt')`, task.ID); err != nil {
		t.Fatalf("arena-attempt 来源应被接受: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO task_scope(task_id, kind, domain, source) VALUES ($1,'subdomain','y.example.test','elsewhere')`, task.ID); err == nil {
		t.Fatal("未知 source 必须被 CHECK 拒绝")
	} else if !strings.Contains(err.Error(), "task_scope_source_check") {
		t.Fatalf("拒绝理由应来自 source CHECK: %v", err)
	}
}

// newArenaTestAttempt 建一条 active attempt；competition 带唯一后缀避免撞幂等键。
func newArenaTestAttempt(t *testing.T, d *DB, accountID int64, tag string) ArenaAttempt {
	t.Helper()
	attempt, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-" + tag + "-" + uniqueSuffix(), AttemptRef: "att-" + tag,
	})
	if err != nil {
		t.Fatalf("insert attempt: %v", err)
	}
	return attempt
}

// TestArenaClosedAttemptRejectsScopeWrites 覆盖 I1 的 DB 侧约束：close 在同一锁
// 同一事务内标终态 + 删范围；终态之后登记范围必须失败，不能把授权挂回来。
func TestArenaClosedAttemptRejectsScopeWrites(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attempt := newArenaTestAttempt(t, d, accountID, "closed")
	task, err := d.CreateTask("arena closed guard", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })

	if ok, err := d.AddArenaScope(task.ID, attempt.ID, "198.51.100.11"); err != nil || !ok {
		t.Fatalf("add scope: %v, %v", ok, err)
	}
	revoked, err := d.CloseAttempt(attempt.ID)
	if err != nil || revoked != 1 {
		t.Fatalf("close attempt = %d, %v; want 1", revoked, err)
	}
	if _, err := d.CloseAttempt(attempt.ID); err != nil {
		t.Fatalf("重复 close 必须幂等: %v", err)
	}
	if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
		t.Fatalf("close 后残留 %d 行, %v", len(rows), err)
	}

	// 终态之后重复登记：明确报错，且零新增。
	if ok, err := d.AddArenaScope(task.ID, attempt.ID, "198.51.100.12"); !errors.Is(err, ErrArenaAttemptClosed) {
		t.Fatalf("closed attempt 登记应为 ErrArenaAttemptClosed：ok=%v err=%v", ok, err)
	}
	if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
		t.Fatalf("拒绝后仍残留 %d 行, %v", len(rows), err)
	}
	if got, err := d.GetAttempt(attempt.ID); err != nil || got.Status != ArenaAttemptClosed || got.ClosedAt == nil {
		t.Fatalf("attempt 终态 = %+v, %v", got, err)
	}
}

// TestArenaCloseAndScopeRegisterAreSerialized 覆盖 I1 的并发顺序：close 与在途的
// 范围登记交错时，最终必须是 closed 且零 arena scope（不允许 close 删完再被写入）。
func TestArenaCloseAndScopeRegisterAreSerialized(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)

	for i := 0; i < 8; i++ {
		attempt := newArenaTestAttempt(t, d, accountID, fmt.Sprintf("race-%d", i))
		task, err := d.CreateTask("arena race guard", "goal", nil, 0, 0)
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		taskID := task.ID
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = d.AddArenaScope(taskID, attempt.ID, "203.0.113.21")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = d.CloseAttempt(attempt.ID)
		}()
		close(start)
		wg.Wait()

		got, err := d.GetAttempt(attempt.ID)
		if err != nil || got.Status != ArenaAttemptClosed {
			t.Fatalf("round %d: attempt 终态 = %+v, %v", i, got, err)
		}
		if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
			t.Fatalf("round %d: 终态下残留 %d 行 scope, %v", i, len(rows), err)
		}
	}
}

// TestArenaScopeConflictsRejected 覆盖 I3：唯一键不含 attempt_id/source，同 key 被
// 其它来源占用时必须明确拒绝并保持不变，而不是静默 DO NOTHING 吞掉本次关联。
func TestArenaScopeConflictsRejected(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attemptA := newArenaTestAttempt(t, d, accountID, "conflict-a")
	attemptB := newArenaTestAttempt(t, d, accountID, "conflict-b")
	task, err := d.CreateTask("arena conflict", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	task2, err := d.CreateTask("arena conflict manual", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task2: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task2.ID) })

	// 两 attempt 抢同一 host：第二个被拒，第一个行原样保留。
	if ok, err := d.AddArenaScope(task.ID, attemptA.ID, "198.51.100.31"); err != nil || !ok {
		t.Fatalf("attemptA add scope: %v, %v", ok, err)
	}
	if ok, err := d.AddArenaScope(task.ID, attemptB.ID, "198.51.100.31"); !errors.Is(err, ErrArenaScopeConflict) {
		t.Fatalf("attemptB 应因冲突被拒：ok=%v err=%v", ok, err)
	}
	if rows, err := d.ListArenaScopes(attemptB.ID); err != nil || len(rows) != 0 {
		t.Fatalf("被拒的 attemptB 残留 %d 行, %v", len(rows), err)
	}
	if rows, err := d.ListArenaScopes(attemptA.ID); err != nil || len(rows) != 1 {
		t.Fatalf("attemptA 行被影响：%d 行, %v", len(rows), err)
	}

	// manual 已占同一 host：arena 绑定被拒，manual 行不动。
	if _, err := d.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
VALUES ($1,'ip','198.51.100.32/32','manual','人工登记')`, task2.ID); err != nil {
		t.Fatalf("insert manual scope: %v", err)
	}
	if ok, err := d.AddArenaScope(task2.ID, attemptB.ID, "198.51.100.32"); !errors.Is(err, ErrArenaScopeConflict) {
		t.Fatalf("manual 占用时 arena 应被拒：ok=%v err=%v", ok, err)
	}
	var source, reason string
	if err := d.QueryRow(`SELECT source, COALESCE(reason,'') FROM task_scope WHERE task_id=$1 AND kind='ip'`, task2.ID).
		Scan(&source, &reason); err != nil {
		t.Fatal(err)
	}
	if source != "manual" || reason != "人工登记" {
		t.Fatalf("manual 行被改动: source=%q reason=%q", source, reason)
	}
	// 收回 attemptA 不影响其它来源：manual 行仍在，attemptB 仍无行。
	if n, err := d.RevokeArenaScope(attemptA.ID); err != nil || n != 1 {
		t.Fatalf("revoke attemptA = %d, %v", n, err)
	}
	var manualLeft int
	if err := d.QueryRow(`SELECT count(*) FROM task_scope WHERE task_id=$1 AND source='manual'`, task2.ID).Scan(&manualLeft); err != nil {
		t.Fatal(err)
	}
	if manualLeft != 1 {
		t.Fatalf("收回 attemptA 波及 manual 行：剩 %d", manualLeft)
	}
	if rows, err := d.ListArenaScopes(attemptB.ID); err != nil || len(rows) != 0 {
		t.Fatalf("attemptB 仍不应有行：%d, %v", len(rows), err)
	}
}

// TestArenaSourceConstraintMigratesConditionally 覆盖 I4：source CHECK 只在存量定义
// 缺少 arena-attempt 时重建；旧定义升级、新定义重放、数据保留都要成立。
func TestArenaSourceConstraintMigratesConditionally(t *testing.T) {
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
	schema := "ctf_arena_check_" + uniqueSuffix()
	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path TO " + schema)
	exec(schemaSQL)

	constraintState := func() (int64, string) {
		t.Helper()
		var (
			oid int64
			def string
		)
		if err := tx.QueryRow(`SELECT c.oid, pg_get_constraintdef(c.oid)
FROM pg_constraint c
JOIN pg_class t ON t.oid = c.conrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = current_schema() AND t.relname='task_scope'
  AND c.conname='task_scope_source_check'`).Scan(&oid, &def); err != nil {
			t.Fatalf("read source CHECK: %v", err)
		}
		return oid, def
	}

	freshOID, freshDef := constraintState()
	if !strings.Contains(freshDef, "arena-attempt") {
		t.Fatalf("新库 source CHECK 缺 arena-attempt: %s", freshDef)
	}
	// 重放：定义已含 arena-attempt，不应 DROP/ADD（约束 OID 不变）。
	exec(schemaSQL)
	replayOID, _ := constraintState()
	if replayOID != freshOID {
		t.Fatalf("重放重建了约束：oid %d -> %d（应跳过）", freshOID, replayOID)
	}

	// 模拟旧库定义并预置存量数据。
	exec(`ALTER TABLE task_scope DROP CONSTRAINT task_scope_source_check`)
	exec(`ALTER TABLE task_scope ADD CONSTRAINT task_scope_source_check
CHECK (source IN ('auto','agent','manual'))`)
	exec(`INSERT INTO explorations(id, goal) VALUES (901, 'arena source check')`)
	exec(`INSERT INTO tasks(id, exploration_id, description, goal)
VALUES (901, 901, 'arena source check', 'goal')`)
	exec(`INSERT INTO task_scope(task_id, kind, domain, source)
VALUES (901, 'subdomain', 'keep.example.test', 'manual')`)

	exec(schemaSQL)
	upgradedOID, upgradedDef := constraintState()
	if !strings.Contains(upgradedDef, "arena-attempt") {
		t.Fatalf("旧定义未升级: %s", upgradedDef)
	}
	var kept int
	if err := tx.QueryRow(`SELECT count(*) FROM task_scope
WHERE task_id=901 AND domain='keep.example.test' AND source='manual'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("升级丢失存量 scope 行：%d", kept)
	}
	if _, err := tx.Exec(`INSERT INTO task_scope(task_id, kind, domain, source)
VALUES (901, 'subdomain', 'arena.example.test', 'arena-attempt')`); err != nil {
		t.Fatalf("升级后 arena-attempt 应被接受: %v", err)
	}

	// 二次重放保持稳定：不再重建，数据保留。
	exec(schemaSQL)
	againOID, _ := constraintState()
	if againOID != upgradedOID {
		t.Fatalf("升级后重放又重建约束：oid %d -> %d", upgradedOID, againOID)
	}
	var total int
	if err := tx.QueryRow(`SELECT count(*) FROM task_scope WHERE task_id=901`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("重放后 scope 行 = %d, want 2", total)
	}
}
