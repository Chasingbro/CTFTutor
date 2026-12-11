package db

import (
	"encoding/json"
	"strings"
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

	if err := d.CloseAttempt(a1.ID); err != nil {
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
