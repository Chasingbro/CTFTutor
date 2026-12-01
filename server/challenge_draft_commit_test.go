package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// PostgreSQL advisory 锁屏障停在任务元数据写入，避免靠请求调度或 sleep 猜交错。
func TestChallengeDraftCommitSerializesUpdate(t *testing.T) {
	for _, platform := range []bool{false, true} {
		t.Run(fmt.Sprintf("platform=%v", platform), func(t *testing.T) {
			s, do := newCTFTestServer(t)
			input := validDraftInput()
			if platform {
				key, _ := seedCommittablePlatformChallenge(t, s)
				input["platform_remote_key"] = key
			}
			code, created := do("POST", "/api/ctf/drafts", input)
			if code != 201 {
				t.Fatalf("create: %d %v", code, created)
			}
			id := created["id"].(string)
			tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
			expsBefore := draftCount(t, s, "SELECT count(*) FROM explorations")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			barrier, err := s.m.pg.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer barrier.Rollback()
			const lockKey = 928471
			if _, err := barrier.Exec(`SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
				t.Fatal(err)
			}
			_, err = s.m.pg.Exec(`CREATE FUNCTION draft_commit_barrier() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN PERFORM pg_advisory_xact_lock(928471); RETURN NEW; END $$;
				CREATE TRIGGER draft_commit_barrier BEFORE UPDATE OF challenge_card ON tasks
				FOR EACH ROW EXECUTE FUNCTION draft_commit_barrier()`)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = s.m.pg.Exec(`DROP TRIGGER draft_commit_barrier ON tasks; DROP FUNCTION draft_commit_barrier()`)
			})
			type result struct {
				code int
				out  map[string]any
			}
			committed := make(chan result, 1)
			go func() { c, out := commitDraft(do, id, 1); committed <- result{c, out} }()
			waitForDraftSQL(t, ctx, s, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=928471 AND NOT granted)`)
			updated := make(chan result, 1)
			go func() {
				newInput := validDraftInput()
				newInput["description"] = "revision two"
				c, out := do("PUT", "/api/ctf/drafts/"+id, map[string]any{"revision": 1, "input": newInput})
				updated <- result{c, out}
			}()
			// 旧实现允许 UPDATE 直接成功；修复后它必须等待草稿行锁。
			var update result
			updateDone := false
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
		waitUpdate:
			for {
				select {
				case update = <-updated:
					updateDone = true
					break waitUpdate
				case <-ticker.C:
					var blocked bool
					if err := s.m.pg.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
						WHERE datname=current_database() AND query LIKE 'UPDATE challenge_drafts%'
						AND cardinality(pg_blocking_pids(pid)) > 0)`).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					if blocked {
						break waitUpdate
					}
				case <-ctx.Done():
					t.Fatal("update neither completed nor blocked on draft")
				}
			}
			if err := barrier.Rollback(); err != nil {
				t.Fatal(err)
			}
			var commit result
			select {
			case commit = <-committed:
			case <-ctx.Done():
				t.Fatal("commit stuck")
			}
			if !updateDone {
				select {
				case update = <-updated:
				case <-ctx.Done():
					t.Fatal("update stuck")
				}
			}
			if commit.code != 200 || update.code != 409 {
				t.Fatalf("commit=%d update=%d; want commit=200 update=409", commit.code, update.code)
			}
			_, draft := do("GET", "/api/ctf/drafts/"+id, nil)
			if draft["revision"] != float64(1) || draft["task_id"] != commit.out["task_id"] {
				t.Fatalf("frozen draft mismatches committed revision: %v", draft)
			}
			var description string
			if err := s.m.pg.QueryRow(`SELECT description FROM tasks WHERE id=$1`, int64(commit.out["task_id"].(float64))).Scan(&description); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(description, "revision two") || !strings.Contains(description, "题面正文") {
				t.Fatal("task must contain the frozen revision one snapshot")
			}
			if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore+1 {
				t.Fatalf("tasks delta=%d", got-tasksBefore)
			}
			if got := draftCount(t, s, "SELECT count(*) FROM explorations"); got != expsBefore+1 {
				t.Fatalf("explorations delta=%d", got-expsBefore)
			}
		})
	}
}

func TestChallengeDraftCommitFailureRollsBack(t *testing.T) {
	for _, stage := range []struct{ name, trigger string }{
		{"checkpoint", "BEFORE INSERT ON task_checkpoints"},
		{"ledger", "BEFORE UPDATE OF local_task_id ON platform_challenges"},
		{"freeze", "BEFORE UPDATE OF committed_at ON challenge_drafts"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			s, do := newCTFTestServer(t)
			key, pcID := seedCommittablePlatformChallenge(t, s)
			input := validDraftInput()
			input["platform_remote_key"] = key
			_, created := do("POST", "/api/ctf/drafts", input)
			id := created["id"].(string)
			tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
			expsBefore := draftCount(t, s, "SELECT count(*) FROM explorations")
			cpsBefore := draftCount(t, s, "SELECT count(*) FROM task_checkpoints")
			_, err := s.m.pg.Exec(`CREATE FUNCTION draft_commit_failure() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'injected draft commit failure'; END $$;
				CREATE TRIGGER draft_commit_failure ` + stage.trigger + `
				FOR EACH ROW EXECUTE FUNCTION draft_commit_failure()`)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = s.m.pg.Exec(`DROP FUNCTION draft_commit_failure() CASCADE`) })
			code, _ := commitDraft(do, id, 1)
			if code != 500 {
				t.Fatalf("injected failure code=%d, want 500", code)
			}
			if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore {
				t.Fatalf("failure left tasks: delta=%d", got-tasksBefore)
			}
			if got := draftCount(t, s, "SELECT count(*) FROM explorations"); got != expsBefore {
				t.Fatalf("failure left explorations: delta=%d", got-expsBefore)
			}
			if got := draftCount(t, s, "SELECT count(*) FROM task_checkpoints"); got != cpsBefore {
				t.Fatalf("failure left checkpoints: delta=%d", got-cpsBefore)
			}
			pc, err := s.m.pg.PlatformChallengeByID(pcID)
			if err != nil || pc.LocalTaskID != 0 {
				t.Fatalf("failure linked ledger: task=%d err=%v", pc.LocalTaskID, err)
			}
			_, draft := do("GET", "/api/ctf/drafts/"+id, nil)
			if draft["task_id"] != nil || draft["committed_at"] != nil || draft["revision"] != float64(1) {
				t.Fatal("failure must leave draft uncommitted at revision 1")
			}
			if _, err := s.m.pg.Exec(`DROP FUNCTION draft_commit_failure() CASCADE`); err != nil {
				t.Fatal(err)
			}
			if code, _ := commitDraft(do, id, 1); code != 200 {
				t.Fatalf("retry code=%d, want 200", code)
			}
		})
	}
}

func waitForDraftSQL(t *testing.T, ctx context.Context, s *Server, query string) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		var ready bool
		if err := s.m.pg.QueryRowContext(ctx, query).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("database barrier not reached")
		case <-ticker.C:
		}
	}
}

// 完整有效的草稿输入：提交路径要求校验全绿。
func validDraftInput() map[string]any {
	return map[string]any{
		"name": "草稿建题", "description": "题面正文", "goal": "拿到 flag",
		"mode": "solve", "category": "web", "verify_mode": "manual",
	}
}

func commitDraft(do func(method, path string, body any) (int, map[string]any), draftID string, revision int64) (int, map[string]any) {
	return do("POST", "/api/ctf/drafts/"+draftID+"/commit", map[string]any{"revision": revision})
}

// 8 个相同 revision 的并发提交必须收敛到同一个任务：只落一行 tasks/explorations，
// 不建会话，草稿冻结在该 task 上。
func TestChallengeDraftCommitConcurrentSameRevision(t *testing.T) {
	s, do := newCTFTestServer(t)
	code, created := do("POST", "/api/ctf/drafts", validDraftInput())
	if code != 201 {
		t.Fatalf("create draft = %d %v", code, created)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft missing id: %v", created)
	}

	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	expsBefore := draftCount(t, s, "SELECT count(*) FROM explorations")
	sessionsBefore := draftCount(t, s, "SELECT count(*) FROM agent_sessions")

	const workers = 8
	type result struct {
		code int
		out  map[string]any
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			c, out := commitDraft(do, id, 1)
			results[i] = result{code: c, out: out}
		}(i)
	}
	close(start)
	wg.Wait()

	var wantTask int64
	fresh := 0
	for i, r := range results {
		if r.code != 200 {
			t.Fatalf("worker %d commit = %d %v", i, r.code, r.out)
		}
		tid, ok := r.out["task_id"].(float64)
		if !ok || tid <= 0 {
			t.Fatalf("worker %d missing task_id: %v", i, r.out)
		}
		if wantTask == 0 {
			wantTask = int64(tid)
		}
		if int64(tid) != wantTask {
			t.Fatalf("workers disagree on task_id: %d vs %d", int64(tid), wantTask)
		}
		if r.out["status"] != "saved" {
			t.Fatalf("worker %d status = %v", i, r.out["status"])
		}
		if replay, _ := r.out["replay"].(bool); !replay {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("exactly one worker must create the task, got %d", fresh)
	}

	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore+1 {
		t.Fatalf("tasks %d → %d, want exactly one new task", tasksBefore, got)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM explorations"); got != expsBefore+1 {
		t.Fatalf("explorations %d → %d, want exactly one new exploration", expsBefore, got)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM agent_sessions"); got != sessionsBefore {
		t.Fatalf("commit must not create agent sessions: %d → %d", sessionsBefore, got)
	}
	if got := draftCount(t, s, fmt.Sprintf("SELECT count(*) FROM task_checkpoints WHERE task_id=%d", wantTask)); got != 0 {
		t.Fatalf("draft without checkpoints must not invent any, got %d", got)
	}
	if got := draftCount(t, s, fmt.Sprintf("SELECT count(*) FROM tasks WHERE id=%d AND mode='solve'", wantTask)); got != 1 {
		t.Fatalf("task mode not written: %d", got)
	}

	_, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if tid, _ := got["task_id"].(float64); int64(tid) != wantTask {
		t.Fatalf("draft task_id = %v, want %d", got["task_id"], wantTask)
	}
	if got["committed_at"] == nil {
		t.Fatalf("draft committed_at not stamped: %v", got)
	}
}

// 过期 revision 409；已建题的草稿重复提交只重放，不新建任务。
func TestChallengeDraftCommitReplayAndStaleRevision(t *testing.T) {
	s, do := newCTFTestServer(t)
	_, created := do("POST", "/api/ctf/drafts", validDraftInput())
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create draft failed: %v", created)
	}

	code, updated := do("PUT", "/api/ctf/drafts/"+id, map[string]any{
		"revision": 1, "input": validDraftInput(),
	})
	if code != 200 {
		t.Fatalf("update draft = %d %v", code, updated)
	}

	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	code, stale := commitDraft(do, id, 1)
	if code != 409 {
		t.Fatalf("stale revision commit = %d %v, want 409", code, stale)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore {
		t.Fatalf("stale commit created a task: %d → %d", tasksBefore, got)
	}

	code, first := commitDraft(do, id, 2)
	if code != 200 {
		t.Fatalf("commit = %d %v", code, first)
	}
	taskID, _ := first["task_id"].(float64)
	if taskID <= 0 {
		t.Fatalf("commit missing task_id: %v", first)
	}
	if replay, _ := first["replay"].(bool); replay {
		t.Fatalf("first commit must not be a replay: %v", first)
	}

	tasksAfter := draftCount(t, s, "SELECT count(*) FROM tasks")
	code, again := commitDraft(do, id, 2)
	if code != 200 {
		t.Fatalf("replay commit = %d %v", code, again)
	}
	if replay, _ := again["replay"].(bool); !replay {
		t.Fatalf("second commit must be a replay: %v", again)
	}
	if got, _ := again["task_id"].(float64); got != taskID {
		t.Fatalf("replay task_id = %v, want %v", again["task_id"], taskID)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksAfter {
		t.Fatalf("replay created a task: %d → %d", tasksAfter, got)
	}
}

// 建题后任务被删：草稿不会复活，也不会再建一题。
func TestChallengeDraftCommitTaskDeletedIsTerminal(t *testing.T) {
	s, do := newCTFTestServer(t)
	_, created := do("POST", "/api/ctf/drafts", validDraftInput())
	id, _ := created["id"].(string)
	code, first := commitDraft(do, id, 1)
	if code != 200 {
		t.Fatalf("commit = %d %v", code, first)
	}
	taskID := int64(first["task_id"].(float64))

	if _, err := s.m.DeleteTask(fmt.Sprintf("%d", taskID), DeleteTaskOptions{}); err != nil {
		t.Fatal(err)
	}
	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	code, out := commitDraft(do, id, 1)
	if code != 409 {
		t.Fatalf("commit after task delete = %d %v, want 409", code, out)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore {
		t.Fatalf("commit after task delete created a task: %d → %d", tasksBefore, got)
	}
	// 外键把 task_id 置空，但 committed_at 仍在：草稿不可回退。
	_, got := do("GET", "/api/ctf/drafts/"+id, nil)
	if got["task_id"] != nil {
		t.Fatalf("draft task_id should be cleared with the task: %v", got["task_id"])
	}
	if got["committed_at"] == nil {
		t.Fatalf("draft committed_at must stay: %v", got)
	}
}

// 非法探针的 checkpoint 在提交时是 422，且不落任何任务行。
func TestChallengeDraftCommitBlockingCheckpoint(t *testing.T) {
	s, do := newCTFTestServer(t)
	input := validDraftInput()
	input["checkpoints"] = []map[string]any{
		{"id": "c1", "title": "坏探针", "weight": 1, "probe": map[string]any{
			"id": "c1", "type": "no_such_probe",
		}},
	}
	_, created := do("POST", "/api/ctf/drafts", input)
	id, _ := created["id"].(string)

	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	expsBefore := draftCount(t, s, "SELECT count(*) FROM explorations")

	code, out := commitDraft(do, id, 1)
	if code != 422 {
		t.Fatalf("blocking commit = %d %v, want 422", code, out)
	}
	if len(draftIssues(t, out, "blocking_errors")) == 0 {
		t.Fatalf("422 must carry blocking_errors: %v", out)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore {
		t.Fatalf("blocking commit created tasks: %d → %d", tasksBefore, got)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM explorations"); got != expsBefore {
		t.Fatalf("blocking commit created explorations: %d → %d", expsBefore, got)
	}
}

// 远程靶机：提交只写题面里的目标块，绝不登记 scope（授权在派发阶段判定）。
func TestChallengeDraftCommitRemoteTargetWritesNoScope(t *testing.T) {
	s, do := newCTFTestServer(t)
	input := validDraftInput()
	input["connection_info"] = "http://203.0.113.10:8080"
	_, created := do("POST", "/api/ctf/drafts", input)
	id, _ := created["id"].(string)

	scopesBefore := draftCount(t, s, "SELECT count(*) FROM task_scope")
	code, out := commitDraft(do, id, 1)
	if code != 200 {
		t.Fatalf("remote commit = %d %v", code, out)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM task_scope"); got != scopesBefore {
		t.Fatalf("commit must not register task_scope: %d → %d", scopesBefore, got)
	}
	taskID := int64(out["task_id"].(float64))
	var desc string
	if err := s.m.pg.QueryRow("SELECT description FROM tasks WHERE id=$1", taskID).Scan(&desc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(desc, targetBlockPrefix) || !strings.Contains(desc, "203.0.113.10:8080") {
		t.Fatalf("description missing target block: %q", desc)
	}
	var conn string
	if err := s.m.pg.QueryRow("SELECT COALESCE(challenge_card->>'connection_info','') FROM tasks WHERE id=$1", taskID).Scan(&conn); err != nil {
		t.Fatal(err)
	}
	if conn != "http://203.0.113.10:8080" {
		t.Fatalf("card connection_info = %q", conn)
	}
}

// seedCommittablePlatformChallenge 建一条尚未关联本地任务的平台账本行。
// seedPlatformTask 总是先建好本地任务，走不到「首次建题」分支。
func seedCommittablePlatformChallenge(t *testing.T, s *Server) (string, int64) {
	t.Helper()
	acctID, err := s.m.pg.CreatePlatformAccount("draft-"+serverUniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"c9","name":"平台草稿题","category":"Web","difficulty":"easy",` +
		`"flag_completion_mode":"all","sub_flags":[{"id":"sf1","index":1,"points":10,"is_solved":false,"earned_points":0}]}`)
	align := []byte(`{"fields":{"category":{"mapped":"web"},"difficulty":{"mapped":"easy"}}}`)
	key := "rk-" + serverUniqueSuffix()
	var pcID int64
	if err := s.m.pg.QueryRow(`INSERT INTO platform_challenges(account_id,practice_ground_id,challenge_id,remote_key,
		raw_payload,payload_sha256,alignment,suite_mode,submission_type,alignment_status)
		VALUES ($1,'g9','c9',$2,$3,'sha',$4,'all','flag','aligned') RETURNING id`,
		acctID, key, raw, align).Scan(&pcID); err != nil {
		t.Fatal(err)
	}
	return key, pcID
}

// 平台来源草稿：首次提交建题并关联账本，checkpoint 兜底为平台提交态；
// 之后同 remote_key 的草稿只复用账本任务。非 owner 不能提交平台草稿。
func TestChallengeDraftCommitPlatformLedger(t *testing.T) {
	s, do := newCTFTestServer(t)
	key, pcID := seedCommittablePlatformChallenge(t, s)

	input := validDraftInput()
	input["platform_remote_key"] = key
	_, created := do("POST", "/api/ctf/drafts", input)
	id, _ := created["id"].(string)

	code, out := commitDraft(do, id, 1)
	if code != 200 {
		t.Fatalf("platform commit = %d %v", code, out)
	}
	taskID := int64(out["task_id"].(float64))
	if replay, _ := out["replay"].(bool); replay {
		t.Fatalf("first platform commit must create the task: %v", out)
	}
	var linked int64
	if err := s.m.pg.QueryRow("SELECT COALESCE(local_task_id,0) FROM platform_challenges WHERE id=$1", pcID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != taskID {
		t.Fatalf("ledger local_task_id = %d, want %d", linked, taskID)
	}
	if got := draftCount(t, s, fmt.Sprintf(
		"SELECT count(*) FROM task_checkpoints WHERE task_id=%d AND checkpoint_id='platform'", taskID)); got != 1 {
		t.Fatalf("platform checkpoint fallback missing: %d", got)
	}
	var category string
	if err := s.m.pg.QueryRow("SELECT COALESCE(challenge_card->>'category','') FROM tasks WHERE id=$1", taskID).Scan(&category); err != nil {
		t.Fatal(err)
	}
	if category != "web" {
		t.Fatalf("platform card category = %q, want web", category)
	}

	// 同一 remote_key 的第二份草稿：账本已关联，只重放。
	_, second := do("POST", "/api/ctf/drafts", input)
	secondID, _ := second["id"].(string)
	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")
	code, out = commitDraft(do, secondID, 1)
	if code != 200 {
		t.Fatalf("second platform commit = %d %v", code, out)
	}
	if replay, _ := out["replay"].(bool); !replay {
		t.Fatalf("second platform commit must replay: %v", out)
	}
	if got, _ := out["task_id"].(float64); int64(got) != taskID {
		t.Fatalf("second platform commit task_id = %v, want %d", out["task_id"], taskID)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore {
		t.Fatalf("platform replay created a task: %d → %d", tasksBefore, got)
	}

	// 教练持平台草稿可以保存，但只能 owner 提交。
	coach, err := s.m.pg.CreateUser(db.User{
		Username: fmt.Sprintf("draft_platform_coach_%d", time.Now().UnixNano()),
		PassHash: "x", Role: db.RoleCoach,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM users WHERE id=$1`, coach.ID) })
	coachTok, err := signJWTFor(s.jwtKey, coach)
	if err != nil {
		t.Fatal(err)
	}
	code, coachDraft := draftCall(t, s, coachTok, "POST", "/api/ctf/drafts", draftBody(t, input))
	if code != 201 {
		t.Fatalf("coach create platform draft = %d %v", code, coachDraft)
	}
	coachID, _ := coachDraft["id"].(string)
	code, out = draftCall(t, s, coachTok, "POST", "/api/ctf/drafts/"+coachID+"/commit",
		draftBody(t, map[string]any{"revision": 1}))
	if code != 403 {
		t.Fatalf("coach platform commit = %d %v, want 403", code, out)
	}
}

// 两份不同草稿并发提交同一平台题：持有账本行锁，只建一个任务并冻结两份草稿。
func TestChallengeDraftCommitPlatformClaimRace(t *testing.T) {
	s, do := newCTFTestServer(t)
	key, pcID := seedCommittablePlatformChallenge(t, s)
	input := validDraftInput()
	input["platform_remote_key"] = key
	_, a := do("POST", "/api/ctf/drafts", input)
	_, b := do("POST", "/api/ctf/drafts", input)
	idA, _ := a["id"].(string)
	idB, _ := b["id"].(string)
	tasksBefore := draftCount(t, s, "SELECT count(*) FROM tasks")

	type res struct {
		code int
		id   int64
	}
	results := make(chan res, 2)
	for _, id := range []string{idA, idB} {
		go func(draftID string) {
			code, out := commitDraft(do, draftID, 1)
			var tid int64
			if v, ok := out["task_id"].(float64); ok {
				tid = int64(v)
			}
			results <- res{code, tid}
		}(id)
	}
	first, second := <-results, <-results
	if first.code != 200 || second.code != 200 {
		t.Fatalf("both commits should succeed: %+v %+v", first, second)
	}
	if first.id != second.id || first.id == 0 {
		t.Fatalf("race must converge on one task: %+v %+v", first, second)
	}
	if got := draftCount(t, s, "SELECT count(*) FROM tasks"); got != tasksBefore+1 {
		t.Fatalf("race created %d tasks, want 1", got-tasksBefore)
	}
	var linked int64
	if err := s.m.pg.QueryRow("SELECT COALESCE(local_task_id,0) FROM platform_challenges WHERE id=$1", pcID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != first.id {
		t.Fatalf("ledger task = %d, want %d", linked, first.id)
	}
	for _, id := range []string{idA, idB} {
		d, err := s.m.pg.ChallengeDraftForOwner(id, 1)
		if err != nil || d.TaskID == nil || *d.TaskID != first.id {
			t.Fatalf("draft %s not frozen on shared task: %+v err=%v", id, d.TaskID, err)
		}
	}
}
