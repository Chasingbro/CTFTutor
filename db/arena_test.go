package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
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

// arenaTaskCard 读回任务题卡的 arena 段（nil 表示尚未绑定 attempt）。
func arenaTaskCard(t *testing.T, d *DB, taskID int64) *ArenaAttemptRef {
	t.Helper()
	card, _, _, err := d.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatalf("read task card: %v", err)
	}
	return card.Arena
}

// waitRowLockWaiters 等到至少 want 个会话在当前库里等待行锁再返回。
// SELECT ... FOR UPDATE 抢不到行时，等待方在 pg_locks 里表现为未授予的
// transactionid 锁，所以按数据库范围统计（测试库串行使用，不会有旁路会话）。
// 这是基于数据库状态的屏障，不用固定 sleep 猜测交错时机。
func waitRowLockWaiters(t *testing.T, d *DB, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		// transactionid 等锁在 pg_locks 里没有 database 列，只能经会话的 datname 过滤。
		err := d.QueryRow(`SELECT count(*) FROM pg_locks l
JOIN pg_stat_activity a ON a.pid = l.pid
WHERE NOT l.granted AND l.locktype IN ('transactionid','tuple')
  AND a.datname = current_database()`).Scan(&n)
		if err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %d 个会话阻塞在行锁上超时（实际 %d）", want, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestArenaCloseAndScopeRegisterAreSerialized 覆盖 I1 的顺序与受控并发交错：
// close 与范围登记在 attempt 行锁上串行化，任何顺序的终态都必须是 closed + 零
// arena scope；登记方只能得到成功或 ErrArenaAttemptClosed，错误不允许被吞掉。
func TestArenaCloseAndScopeRegisterAreSerialized(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	newTask := func() int64 {
		task, err := d.CreateTask("arena race guard", "goal", nil, 0, 0)
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
		return task.ID
	}
	assertClosedNoScope := func(tag string, attemptID int64) {
		t.Helper()
		got, err := d.GetAttempt(attemptID)
		if err != nil || got.Status != ArenaAttemptClosed || got.ClosedAt == nil {
			t.Fatalf("%s: attempt 终态 = %+v, %v", tag, got, err)
		}
		if rows, err := d.ListArenaScopes(attemptID); err != nil || len(rows) != 0 {
			t.Fatalf("%s: 终态下残留 %d 行 scope, %v", tag, len(rows), err)
		}
	}

	// 顺序一：close 先提交，登记必须被明确拒绝。
	attemptA := newArenaTestAttempt(t, d, accountID, "race-close-first")
	taskA := newTask()
	if _, err := d.CloseAttempt(attemptA.ID); err != nil {
		t.Fatalf("close first: %v", err)
	}
	added, err := d.AddArenaScope(taskA, attemptA.ID, "203.0.113.21")
	if !errors.Is(err, ErrArenaAttemptClosed) || added {
		t.Fatalf("close 之后的登记应返回 ErrArenaAttemptClosed：added=%v err=%v", added, err)
	}
	assertClosedNoScope("close-first", attemptA.ID)

	// 顺序二：登记先提交，close 必须把它收回。
	attemptB := newArenaTestAttempt(t, d, accountID, "race-register-first")
	taskB := newTask()
	if added, err := d.AddArenaScope(taskB, attemptB.ID, "203.0.113.22"); err != nil || !added {
		t.Fatalf("register first: added=%v err=%v", added, err)
	}
	if revoked, err := d.CloseAttempt(attemptB.ID); err != nil || revoked != 1 {
		t.Fatalf("close after register = %d, %v; want 1", revoked, err)
	}
	assertClosedNoScope("register-first", attemptB.ID)

	// 受控并发：测试事务先持 attempt 行锁，两个调用都进入行锁等待后才放行，
	// 保证两者确实在同一 attempt 上交错而不是靠调度碰巧串行。
	attemptC := newArenaTestAttempt(t, d, accountID, "race-concurrent")
	taskC := newTask()
	hold, err := d.Begin()
	if err != nil {
		t.Fatalf("begin hold: %v", err)
	}
	defer func() { _ = hold.Rollback() }()
	if _, err := hold.Exec(`SELECT id FROM arena_attempts WHERE id=$1 FOR UPDATE`, attemptC.ID); err != nil {
		t.Fatalf("hold attempt lock: %v", err)
	}
	type registerResult struct {
		added int
		err   error
	}
	registerDone := make(chan registerResult, 1)
	closeDone := make(chan error, 1)
	go func() {
		a, e := d.AddArenaScopes([]int64{taskC}, attemptC.ID, []string{"203.0.113.23"})
		registerDone <- registerResult{added: a, err: e}
	}()
	waitRowLockWaiters(t, d, 1)
	go func() {
		_, e := d.CloseAttempt(attemptC.ID)
		closeDone <- e
	}()
	waitRowLockWaiters(t, d, 2)
	if err := hold.Rollback(); err != nil {
		t.Fatalf("release hold: %v", err)
	}
	reg := <-registerDone
	if cerr := <-closeDone; cerr != nil {
		t.Fatalf("并发 close 失败: %v", cerr)
	}
	switch {
	case reg.err == nil:
		if reg.added != 1 {
			t.Fatalf("并发登记成功但 added=%d, want 1", reg.added)
		}
	case errors.Is(reg.err, ErrArenaAttemptClosed):
		if reg.added != 0 {
			t.Fatalf("被拒的并发登记 added=%d, want 0", reg.added)
		}
	default:
		t.Fatalf("并发登记只允许成功或 ErrArenaAttemptClosed，得到 %v", reg.err)
	}
	assertClosedNoScope("concurrent", attemptC.ID)
}

// TestArenaApplyBindingsRollsBackWholeBatch 覆盖 R1-1：题卡写入与范围登记同事务，
// 任一任务失败（改绑禁止 / 范围冲突）时整批回滚，不留题卡、不留部分范围。
func TestArenaApplyBindingsRollsBackWholeBatch(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attemptA := newArenaTestAttempt(t, d, accountID, "apply-a")
	attemptOther := newArenaTestAttempt(t, d, accountID, "apply-other")
	newTask := func(name string) int64 {
		task, err := d.CreateTask(name, "goal", nil, 0, 0)
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
		return task.ID
	}
	taskFresh := newTask("arena apply fresh")
	taskRebound := newTask("arena apply rebound")
	taskManual := newTask("arena apply manual")

	// 前置：另一个 attempt 已绑 taskRebound。
	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attemptOther.ID,
		Bindings:  []ArenaBinding{{TaskID: taskRebound, ChallengeID: "ch-other"}},
		Hosts:     []string{"203.0.113.31"},
	}); err != nil {
		t.Fatalf("bind other attempt: %v", err)
	}

	// 批次里后项改绑被拒：前项的题卡和范围都必须回滚。
	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attemptA.ID,
		Bindings: []ArenaBinding{
			{TaskID: taskFresh, ChallengeID: "ch-a"},
			{TaskID: taskRebound, ChallengeID: "ch-a"},
		},
		Hosts: []string{"203.0.113.32"},
	}); !errors.Is(err, ErrArenaTaskRebindForbidden) {
		t.Fatalf("跨 attempt 改绑应返回 ErrArenaTaskRebindForbidden：%v", err)
	}
	if card := arenaTaskCard(t, d, taskFresh); card != nil {
		t.Fatalf("批次回滚后前项题卡仍被写入: %+v", card)
	}
	if rows, err := d.ListArenaScopes(attemptA.ID); err != nil || len(rows) != 0 {
		t.Fatalf("批次回滚后残留 %d 行 scope, %v", len(rows), err)
	}
	if card := arenaTaskCard(t, d, taskRebound); card == nil || card.AttemptDBID != attemptOther.ID {
		t.Fatalf("已有绑定被改动: %+v", card)
	}

	// 批次里后项撞 manual 范围：题卡同样整批回滚，manual 行保持原样。
	if _, err := d.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
VALUES ($1,'ip','203.0.113.33/32','manual','人工登记')`, taskManual); err != nil {
		t.Fatalf("insert manual scope: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_scope WHERE task_id=$1`, taskManual) })
	if _, err := d.ApplyArenaBindings(ArenaBindingPlan{
		AttemptID: attemptA.ID,
		Bindings: []ArenaBinding{
			{TaskID: taskFresh, ChallengeID: "ch-a"},
			{TaskID: taskManual, ChallengeID: "ch-a"},
		},
		Hosts: []string{"203.0.113.33"},
	}); !errors.Is(err, ErrArenaScopeConflict) {
		t.Fatalf("manual 占用应返回 ErrArenaScopeConflict：%v", err)
	}
	if card := arenaTaskCard(t, d, taskFresh); card != nil {
		t.Fatalf("范围冲突后前项题卡仍被写入: %+v", card)
	}
	if card := arenaTaskCard(t, d, taskManual); card != nil {
		t.Fatalf("范围冲突后冲突任务题卡仍被写入: %+v", card)
	}
	if rows, err := d.ListArenaScopes(attemptA.ID); err != nil || len(rows) != 0 {
		t.Fatalf("范围冲突后残留 %d 行 scope, %v", len(rows), err)
	}
	var source, reason string
	if err := d.QueryRow(`SELECT source, COALESCE(reason,'') FROM task_scope WHERE task_id=$1 AND kind='ip'`, taskManual).
		Scan(&source, &reason); err != nil {
		t.Fatal(err)
	}
	if source != "manual" || reason != "人工登记" {
		t.Fatalf("manual 行被改动: source=%q reason=%q", source, reason)
	}
}

// TestArenaConcurrentFirstBindingIsSerialized 覆盖 R1-2：两个不同 attempt 对同一
// 未绑定任务并发首次绑定，任务行锁把它们串行化——只有一个成功，另一个拿到
// ErrArenaTaskRebindForbidden，题卡只指向成功方且失败方零范围。
func TestArenaConcurrentFirstBindingIsSerialized(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attemptA := newArenaTestAttempt(t, d, accountID, "conc-a")
	attemptB := newArenaTestAttempt(t, d, accountID, "conc-b")
	task, err := d.CreateTask("arena concurrent bind", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })

	type bindResult struct {
		attemptID int64
		added     int
		err       error
	}
	hold, err := d.Begin()
	if err != nil {
		t.Fatalf("begin hold: %v", err)
	}
	defer func() { _ = hold.Rollback() }()
	if _, err := hold.Exec(`SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, task.ID); err != nil {
		t.Fatalf("hold task lock: %v", err)
	}
	run := func(attemptID int64, challenge, host string) <-chan bindResult {
		out := make(chan bindResult, 1)
		go func() {
			added, err := d.ApplyArenaBindings(ArenaBindingPlan{
				AttemptID: attemptID,
				Bindings:  []ArenaBinding{{TaskID: task.ID, ChallengeID: challenge}},
				Hosts:     []string{host},
			})
			out <- bindResult{attemptID: attemptID, added: added, err: err}
		}()
		return out
	}
	resA := run(attemptA.ID, "ch-a", "203.0.113.41")
	waitRowLockWaiters(t, d, 1)
	resB := run(attemptB.ID, "ch-b", "203.0.113.42")
	waitRowLockWaiters(t, d, 2)
	if err := hold.Rollback(); err != nil {
		t.Fatalf("release hold: %v", err)
	}
	a, b := <-resA, <-resB

	var winner, loser bindResult
	switch {
	case a.err == nil && errors.Is(b.err, ErrArenaTaskRebindForbidden):
		winner, loser = a, b
	case b.err == nil && errors.Is(a.err, ErrArenaTaskRebindForbidden):
		winner, loser = b, a
	default:
		t.Fatalf("并发首次绑定必须「一方成功、一方改绑禁止」：A=%+v B=%+v", a, b)
	}
	if winner.added != 1 {
		t.Fatalf("成功方 added=%d, want 1", winner.added)
	}
	if loser.added != 0 {
		t.Fatalf("失败方 added=%d, want 0", loser.added)
	}
	card := arenaTaskCard(t, d, task.ID)
	if card == nil || card.AttemptDBID != winner.attemptID {
		t.Fatalf("题卡应只指向成功方 #%d: %+v", winner.attemptID, card)
	}
	winnerScopes, err := d.ListArenaScopes(winner.attemptID)
	if err != nil || len(winnerScopes) != 1 {
		t.Fatalf("成功方 scope 行 = %d, %v；want 1", len(winnerScopes), err)
	}
	loserScopes, err := d.ListArenaScopes(loser.attemptID)
	if err != nil || len(loserScopes) != 0 {
		t.Fatalf("失败方残留 %d 行 scope, %v", len(loserScopes), err)
	}
	if bound, err := d.TasksBoundToArenaAttempt(loser.attemptID); err != nil || len(bound) != 0 {
		t.Fatalf("失败方仍被题卡引用: %v, %v", bound, err)
	}
}

// TestArenaBindingLockAllowsScopeForeignKey 覆盖 R2-1：题卡保护锁用
// FOR NO KEY UPDATE，不再与并发写 task_scope 时父行外键校验申请的 KEY SHARE 冲突。
// 受控交错：A=ApplyArenaBindings 停在任务行锁内的 Validate 钩子上（此时已持锁、
// 尚未登记范围）；B 用与 db/task_scope.go 相同的语句向同 task 插入同一 scope key，
// 必须能在 A 仍持锁时提交，而不是被父行锁挡住。B 提交后 A 继续登记同一 key，应得到
// ErrArenaScopeConflict 并整批回滚：题卡零新增、零 arena 范围、manual 行原样。
func TestArenaBindingLockAllowsScopeForeignKey(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	attempt := newArenaTestAttempt(t, d, accountID, "fk-lock")
	task, err := d.CreateTask("arena fk lock", "goal", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM task_scope WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
	})

	const host = "203.0.113.61"
	type bindResult struct {
		added int
		err   error
	}
	locked := make(chan struct{})
	release := make(chan struct{})
	bindDone := make(chan bindResult, 1)
	go func() {
		added, err := d.ApplyArenaBindings(ArenaBindingPlan{
			AttemptID: attempt.ID,
			Bindings:  []ArenaBinding{{TaskID: task.ID, ChallengeID: "ch-fk-lock"}},
			Hosts:     []string{host},
			Validate: func(int64) error {
				close(locked)
				<-release
				return nil
			},
		})
		bindDone <- bindResult{added: added, err: err}
	}()
	<-locked // A 已持题卡保护锁，且还未登记范围

	bDone := make(chan error, 1)
	go func() {
		// 与 db/task_scope.go 的手工 writer 同一条语句：插入行后外键校验要拿父行 KEY SHARE。
		_, err := d.Exec(`INSERT INTO task_scope(task_id, kind, net, source, reason)
VALUES ($1,'ip',$2::cidr,'manual','人工登记') ON CONFLICT DO NOTHING`, task.ID, host+"/32")
		bDone <- err
	}()
	bErr := func() error {
		select {
		case err := <-bDone:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("timeout: manual 范围写入被题卡保护锁阻塞")
		}
	}()
	if bErr != nil {
		// 放开 A 让用例收敛：旧 FOR UPDATE 下两侧会互相等待，再由数据库选一个中止。
		close(release)
		select {
		case <-bindDone:
		case <-time.After(15 * time.Second):
		}
		t.Fatalf("%v（应不阻塞：外键 KEY SHARE 与 FOR NO KEY UPDATE 兼容）", bErr)
	}

	close(release)
	res := <-bindDone
	if !errors.Is(res.err, ErrArenaScopeConflict) {
		t.Fatalf("同 key 已被 manual 占用时应返回 ErrArenaScopeConflict：added=%d err=%v", res.added, res.err)
	}
	if res.added != 0 {
		t.Fatalf("冲突时 added=%d, want 0", res.added)
	}
	if card := arenaTaskCard(t, d, task.ID); card != nil {
		t.Fatalf("冲突回滚后题卡仍被写入: %+v", card)
	}
	if rows, err := d.ListArenaScopes(attempt.ID); err != nil || len(rows) != 0 {
		t.Fatalf("冲突回滚后残留 %d 行 arena scope, %v", len(rows), err)
	}
	var (
		n      int
		source string
		reason string
		netTxt string
	)
	if err := d.QueryRow(`SELECT count(*), min(source), min(COALESCE(reason,'')), min(net::text) FROM task_scope WHERE task_id=$1`, task.ID).
		Scan(&n, &source, &reason, &netTxt); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("task_scope 行数 = %d, want 1（仅 manual）", n)
	}
	if source != "manual" || reason != "人工登记" || netTxt != host+"/32" {
		t.Fatalf("manual 行被改动: source=%q reason=%q net=%q", source, reason, netTxt)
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
