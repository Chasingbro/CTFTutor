package db

import (
	"encoding/json"
	"errors"
	"testing"
)

// draftFixture 造两个互不相关的用户：越权读取必须一律表现为「不存在」。
func draftFixture(t *testing.T, d *DB) (int64, int64) {
	t.Helper()
	suffix := uniqueSuffix()
	a, err := d.CreateUser(User{Username: "draft-a-" + suffix, DisplayName: "A"})
	if err != nil {
		t.Fatalf("create user A: %v", err)
	}
	b, err := d.CreateUser(User{Username: "draft-b-" + suffix, DisplayName: "B"})
	if err != nil {
		t.Fatalf("create user B: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id IN ($1,$2)`, a.ID, b.ID) })
	return a.ID, b.ID
}

func TestChallengeDraftCreateAndOwnerIsolation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, ownerB := draftFixture(t, d)

	created, err := d.CreateChallengeDraft(ownerA, json.RawMessage(`{"title":"web1","category":"web"}`))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(created.ID) != 32 {
		t.Fatalf("draft id 应为 32 位 hex，got %q", created.ID)
	}
	if created.OwnerID != ownerA || created.Revision != 1 {
		t.Fatalf("owner/revision = %d/%d", created.OwnerID, created.Revision)
	}
	var echoed map[string]string
	if err := json.Unmarshal(created.Input, &echoed); err != nil {
		t.Fatalf("input 不是合法 JSON: %s", created.Input)
	}
	if echoed["title"] != "web1" || echoed["category"] != "web" {
		t.Fatalf("input 未回显: %s", created.Input)
	}
	if created.TaskID != nil || created.ConnectionID != nil {
		t.Fatalf("新草稿不应有 task/connection: %+v", created)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("时间戳未落库: %+v", created)
	}

	// 空输入按 '{}' 落库，而不是 NULL。
	empty, err := d.CreateChallengeDraft(ownerA, nil)
	if err != nil {
		t.Fatalf("create empty: %v", err)
	}
	if string(empty.Input) != "{}" {
		t.Fatalf("empty input = %q, want {}", empty.Input)
	}
	if empty.ID == created.ID {
		t.Fatal("draft id 必须随机唯一")
	}

	got, err := d.ChallengeDraftForOwner(created.ID, ownerA)
	if err != nil || got.ID != created.ID || got.OwnerID != ownerA {
		t.Fatalf("read own draft: %+v err=%v", got, err)
	}

	// 他人草稿一律 ErrDraftNotFound，不暴露存在性。
	if _, err := d.ChallengeDraftForOwner(created.ID, ownerB); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("跨用户读取 err=%v, want ErrDraftNotFound", err)
	}
	if _, err := d.ChallengeDraftForOwner("no-such-draft", ownerA); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("不存在的草稿 err=%v, want ErrDraftNotFound", err)
	}
}

func TestChallengeDraftUpdateRevision(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, ownerB := draftFixture(t, d)

	created, err := d.CreateChallengeDraft(ownerA, json.RawMessage(`{"title":"v1"}`))
	if err != nil {
		t.Fatal(err)
	}
	connID, err := d.CreateAgentConnection(AgentConnUpsert{Label: "draft-conn-" + uniqueSuffix(),
		AdapterKind: "claude-cli", Command: "claude -p"})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })

	v2, err := d.UpdateChallengeDraft(created.ID, ownerA, 1, json.RawMessage(`{"title":"v2"}`), &connID)
	if err != nil {
		t.Fatalf("update rev1: %v", err)
	}
	if v2.Revision != 2 {
		t.Fatalf("revision = %d, want 2", v2.Revision)
	}
	if v2.ConnectionID == nil || *v2.ConnectionID != connID {
		t.Fatalf("connection 未写入: %+v", v2.ConnectionID)
	}
	if string(v2.Input) == `{"title":"v1"}` {
		t.Fatalf("input 未更新: %s", v2.Input)
	}

	// 旧版本号重放：拒绝，且不覆盖已落库的内容。
	if _, err := d.UpdateChallengeDraft(created.ID, ownerA, 1, json.RawMessage(`{"title":"stale"}`), nil); !errors.Is(err, ErrDraftRevisionConflict) {
		t.Fatalf("旧版本 err=%v, want ErrDraftRevisionConflict", err)
	}
	if cur, err := d.ChallengeDraftForOwner(created.ID, ownerA); err != nil || string(cur.Input) == `{"title":"stale"}` {
		t.Fatalf("冲突写覆盖了内容: %s err=%v", cur.Input, err)
	}

	// 他人用正确版本号写：仍是「不存在」。
	if _, err := d.UpdateChallengeDraft(created.ID, ownerB, 2, json.RawMessage(`{}`), nil); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("跨用户更新 err=%v, want ErrDraftNotFound", err)
	}
}

func TestChallengeDraftMessagesOwnerIsolation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, ownerB := draftFixture(t, d)

	created, err := d.CreateChallengeDraft(ownerA, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.AddChallengeDraftMessage(created.ID, ownerA, "user", "题目是 web 题"); err != nil {
		t.Fatalf("add user message: %v", err)
	}
	if _, err := d.AddChallengeDraftMessage(created.ID, ownerA, "assistant", "收到，请补充附件"); err != nil {
		t.Fatalf("add assistant message: %v", err)
	}
	msgs, err := d.ListChallengeDraftMessages(created.ID, ownerA)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("messages = %d err=%v", len(msgs), err)
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[0].DraftID != created.ID {
		t.Fatalf("顺序或字段错误: %+v", msgs)
	}
	if msgs[0].ID >= msgs[1].ID {
		t.Fatalf("id 必须递增: %d -> %d", msgs[0].ID, msgs[1].ID)
	}

	if _, err := d.AddChallengeDraftMessage(created.ID, ownerA, "system", "越界角色"); err == nil {
		t.Fatal("非法角色必须被拒绝")
	}
	if _, err := d.AddChallengeDraftMessage(created.ID, ownerB, "user", "插别人的草稿"); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("跨用户写消息 err=%v, want ErrDraftNotFound", err)
	}
	if _, err := d.ListChallengeDraftMessages(created.ID, ownerB); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("跨用户读消息 err=%v, want ErrDraftNotFound", err)
	}
	if _, err := d.ListChallengeDraftMessages("no-such-draft", ownerA); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("不存在草稿读消息 err=%v, want ErrDraftNotFound", err)
	}
}

func TestChallengeDraftCommittedLocksUpdate(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, ownerB := draftFixture(t, d)

	task, err := d.CreateTaskWithOptions("draft commit unit", "goal", TaskCreateOptions{})
	if err != nil {
		t.Skipf("create task unavailable: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	created, err := d.CreateChallengeDraft(ownerA, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetChallengeDraftTask(created.ID, ownerB, task.ID); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("跨用户建题绑定 err=%v, want ErrDraftNotFound", err)
	}
	if err := d.SetChallengeDraftTask(created.ID, ownerA, task.ID); err != nil {
		t.Fatalf("bind task: %v", err)
	}
	bound, err := d.ChallengeDraftForOwner(created.ID, ownerA)
	if err != nil || bound.TaskID == nil || *bound.TaskID != task.ID {
		t.Fatalf("task_id 未落库: %+v err=%v", bound, err)
	}

	if _, err := d.UpdateChallengeDraft(created.ID, ownerA, bound.Revision, json.RawMessage(`{"title":"改不动"}`), nil); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("已建题再更新 err=%v, want ErrDraftCommitted", err)
	}
	if bound.CommittedAt == nil {
		t.Fatal("建题后 committed_at 必须落库")
	}
	if err := d.SetChallengeDraftTask(created.ID, ownerA, task.ID+1); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("重复绑定 err=%v, want ErrDraftCommitted", err)
	}

	// 删除任务会把 task_id 置空（FK SET NULL），但提交本身不可逆：committed_at
	// 仍在，草稿不得因此复活。
	if err := d.DeleteTask(task.ID); err != nil {
		t.Fatalf("delete task: %v", err)
	}
	orphan, err := d.ChallengeDraftForOwner(created.ID, ownerA)
	if err != nil {
		t.Fatal(err)
	}
	if orphan.TaskID != nil {
		t.Fatalf("任务删除后 task_id 应被置空: %v", *orphan.TaskID)
	}
	if _, err := d.UpdateChallengeDraft(created.ID, ownerA, orphan.Revision, json.RawMessage(`{"title":"复活"}`), nil); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("任务删除后更新 err=%v, want ErrDraftCommitted", err)
	}
}

func TestChallengeDraftDeleteCascadesMessages(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, _ := draftFixture(t, d)

	created, err := d.CreateChallengeDraft(ownerA, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddChallengeDraftMessage(created.ID, ownerA, "user", "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM challenge_drafts WHERE id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM challenge_draft_messages WHERE draft_id=$1`, created.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("消息未随草稿级联删除: %d", n)
	}
}

func TestChallengeDraftTaskTransactionRollback(t *testing.T) {
	for _, failure := range []string{"checkpoint", "revision"} {
		t.Run(failure, func(t *testing.T) {
			d := openTestDB(t)
			defer d.Close()
			owner, _ := draftFixture(t, d)
			draft, err := d.CreateChallengeDraft(owner, nil)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := d.LockChallengeDraft(tx, draft.ID, owner); err != nil {
				t.Fatal(err)
			}
			task, err := d.CreateTaskTx(tx, "rollback draft", "goal", TaskCreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			revision := draft.Revision
			cps := []Checkpoint{{ID: "c1", Title: "checkpoint"}}
			if failure == "checkpoint" {
				cps = append(cps, cps[0])
			} else {
				revision++
			}
			err = d.CompleteChallengeDraftTaskTx(tx, draft.ID, owner, revision, task.ID, ChallengeCard{}, "solve", cps)
			if err == nil {
				t.Fatal("injected failure must reject the transaction")
			}
			if failure == "revision" && !errors.Is(err, ErrDraftRevisionConflict) {
				t.Fatalf("freeze error=%v, want revision conflict", err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			for _, check := range []struct {
				query string
				id    int64
			}{
				{"SELECT count(*) FROM tasks WHERE id=$1", task.ID},
				{"SELECT count(*) FROM explorations WHERE id=$1", task.ExplorationID},
				{"SELECT count(*) FROM task_checkpoints WHERE task_id=$1", task.ID},
			} {
				var count int
				if err := d.QueryRow(check.query, check.id).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("rollback left %d rows: %s", count, check.query)
				}
			}
			cur, err := d.ChallengeDraftForOwner(draft.ID, owner)
			if err != nil || cur.CommittedAt != nil || cur.TaskID != nil || cur.Revision != 1 {
				t.Fatalf("rollback changed draft: task=%v committed=%v revision=%d err=%v", cur.TaskID, cur.CommittedAt != nil, cur.Revision, err)
			}
		})
	}
}

func TestChallengeDraftSchemaIdempotent(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { d.Close() })
	// 第二次 Open 等价于「重启即迁移」：新增段必须可重复执行。
	d2, err := Open(dsn)
	if err != nil {
		t.Fatalf("second open failed (schema not idempotent): %v", err)
	}
	t.Cleanup(func() { d2.Close() })

	for _, table := range []string{"challenge_drafts", "challenge_draft_messages"} {
		var n int
		if err := d2.QueryRow(`SELECT count(*) FROM information_schema.tables
			WHERE table_schema='public' AND table_name=$1`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("表 %s 缺失: n=%d err=%v", table, n, err)
		}
	}
	// revision 的 CHECK 与 updated_at 触发器都必须在第二次迁移后仍然生效。
	owner, _ := draftFixture(t, d2)
	if _, err := d2.Exec(`INSERT INTO challenge_drafts(id, owner_id, revision) VALUES ($1, $2, 0)`,
		"bad-rev-"+uniqueSuffix(), owner); err == nil {
		t.Fatal("revision >= 1 的 CHECK 未生效")
	}
	good, err := d2.CreateChallengeDraft(owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d2.Exec(`UPDATE challenge_drafts SET input=$2 WHERE id=$1`, good.ID, json.RawMessage(`{"k":1}`)); err != nil {
		t.Fatal(err)
	}
	var touched bool
	if err := d2.QueryRow(`SELECT updated_at > created_at FROM challenge_drafts WHERE id=$1`, good.ID).Scan(&touched); err != nil {
		t.Fatal(err)
	}
	if !touched {
		t.Fatal("updated_at 触发器未生效")
	}
}
