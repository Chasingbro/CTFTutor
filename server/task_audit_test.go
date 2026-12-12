package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

func openTaskAuditTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn, err := db.TestDSN()
	if err != nil {
		t.Skipf("test postgres not configured: %v", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	return pg
}

func newAuditTestTask(t *testing.T, pg *db.DB, ownerID *int64) (taskID, expID int64) {
	t.Helper()
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('audit engine') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,owner_id)
		VALUES($1,'audit engine','audit',$2,$3) RETURNING id`,
		"audit-engine-"+serverUniqueSuffix(), expID, ownerID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM activity WHERE exploration_id=$1`, expID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return taskID, expID
}

var auditIDSeq atomic.Int64

func auditBase() int64 {
	return 7_000_000_000 + time.Now().UnixNano()%1_000_000_000 + auditIDSeq.Add(1000)
}

func insertAuditActivity(t *testing.T, pg *db.DB, expID, id int64, kind string, isErr bool, summary string) {
	t.Helper()
	if _, err := pg.Exec(`INSERT INTO activity(id, exploration_id, kind, is_error, summary)
		VALUES($1,$2,$3,$4,$5)`, id, expID, kind, isErr, summary); err != nil {
		t.Fatal(err)
	}
}

// newEngine 建一个不连真实模型的审计引擎；solveProfiles 可显式声明完整性。
func newEngine(pg *db.DB, window, threshold int, reviewer func(context.Context) (int64, llm.Provider, string, error), solver func(context.Context, int64) (taskAuditSolverSet, error)) *taskAuditEngine {
	return &taskAuditEngine{
		pg: pg, cooldown: 0, window: window, callThreshold: threshold,
		modelTimeout: 2 * time.Second, maxModelCalls: db.TaskAuditMaxModelCalls,
		reviewer: reviewer, solveProfiles: solver,
	}
}

func skipReviewer(context.Context) (int64, llm.Provider, string, error) {
	return 0, nil, db.TaskAuditModelStatusSkippedReviewer, nil
}

func unknownSolver(context.Context, int64) (taskAuditSolverSet, error) {
	return taskAuditSolverSet{Proven: false}, nil
}

func provenSolver(ids ...int64) func(context.Context, int64) (taskAuditSolverSet, error) {
	return func(context.Context, int64) (taskAuditSolverSet, error) {
		return taskAuditSolverSet{IDs: ids, Proven: true}, nil
	}
}

func TestTaskAuditEngineDedupAndLateCommit(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")
	insertAuditActivity(t, pg, expID, base+2, "tool_result", true, "Command timed out")

	eng := newEngine(pg, 100, 1000, skipReviewer, unknownSolver)
	ctx := context.Background()
	eng.processTask(ctx, taskID, expID)
	entries, _, err := pg.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Count != 2 {
		t.Fatalf("after first pass entries=%d count=%v, want 1/2", len(entries), entries)
	}

	eng.processTask(ctx, taskID, expID)
	entries, _, _ = pg.TaskRuntimeAudit(ctx, taskID)
	if len(entries) != 1 || entries[0].Count != 2 {
		t.Fatalf("second pass must dedup, got %d entries", len(entries))
	}

	// 迟提交：id 落在已扫窗口之内但小于已见最大值，有界回看必须补到。
	insertAuditActivity(t, pg, expID, base+1, "tool_result", true, "Command timed out")
	eng.processTask(ctx, taskID, expID)
	entries, _, _ = pg.TaskRuntimeAudit(ctx, taskID)
	if len(entries) != 1 || entries[0].Count != 3 {
		t.Fatalf("late commit must be picked up: entries=%d count=%v", len(entries), entries)
	}
}

func TestTaskAuditLateMiddleEventChangesWindowDigest(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")
	insertAuditActivity(t, pg, expID, base+2, "tool_result", true, "Command timed out")

	eng := newEngine(pg, 100, 1000, skipReviewer, unknownSolver)
	ctx := context.Background()
	eng.processTask(ctx, taskID, expID)
	entries, _, err := pg.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want one entry, got %d", len(entries))
	}
	firstDigest := entries[0].WindowDigest

	// 迟到中间事件：不改变工具失败计数，但改变窗口成员 → digest 必须变化。
	insertAuditActivity(t, pg, expID, base+1, "tool_use", false, "")
	eng.processTask(ctx, taskID, expID)
	entries, _, err = pg.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].Count != 2 {
		t.Fatalf("tool_failure count must stay 2, got %d", entries[0].Count)
	}
	if entries[0].WindowDigest == firstDigest {
		t.Fatal("late middle event must change window digest")
	}
}

func TestTaskAuditEngineMarksTruncatedCoverage(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_use", false, "")
	insertAuditActivity(t, pg, expID, base+1, "tool_use", false, "")

	eng := newEngine(pg, 1, 1000, skipReviewer, unknownSolver) // 窗口只用 1 行 → 覆盖不足
	eng.processTask(context.Background(), taskID, expID)

	entries, state, err := pg.TaskRuntimeAudit(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Coverage != db.TaskAuditCoveragePartial {
		t.Fatalf("coverage = %q, want partial", state.Coverage)
	}
	if state.WindowSize != 1 || state.WindowMinID != base+1 || state.WindowMaxID != base+1 {
		t.Fatalf("window state = %+v, want labeled single-row snapshot", state)
	}
	found := false
	for _, e := range entries {
		if e.RuleID == db.TaskAuditRuleObservationGap {
			found = true
		}
	}
	if !found {
		t.Fatal("partial coverage must persist an observation_gap entry")
	}
}

func TestTaskAuditProductionSolverGateIsUnproven(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")

	s := &Server{ctx: context.Background(), m: &Manager{pg: pg}}
	eng := newTaskAuditEngine(s)
	if set, err := eng.solveProfiles(context.Background(), taskID); err != nil || set.Proven {
		t.Fatalf("production solver gate must be unproven, got %+v err=%v", set, err)
	}

	var calls atomic.Int64
	eng.reviewer = func(context.Context) (int64, llm.Provider, string, error) {
		return 2, retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			calls.Add(1)
			return llm.Message{}, "", llm.Usage{}, nil
		}}, "", nil
	}
	eng.processTask(context.Background(), taskID, expID)
	if calls.Load() != 0 {
		t.Fatalf("unproven independence must not call provider, calls=%d", calls.Load())
	}
	entries, state, err := pg.TaskRuntimeAudit(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || state.ModelStatus != db.TaskAuditModelStatusSkippedUnknown {
		t.Fatalf("entries=%d status=%q, want rule evidence + skipped_independence_unknown", len(entries), state.ModelStatus)
	}
}

func TestTaskAuditEngineModelSelectionWhitelist(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out: secret-command --token")

	var calls atomic.Int64
	var lastReq llm.CompletionRequest
	fake := retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		lastReq = req
		id := db.TaskAuditRuleToolFailure
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`{"selected":["` + id + `"]}`)}}, "end_turn", llm.Usage{}, nil
	}}
	eng := newEngine(pg, 100, 1000,
		func(context.Context) (int64, llm.Provider, string, error) { return 2, fake, "", nil },
		provenSolver(3))

	ctx := context.Background()
	eng.processTask(ctx, taskID, expID)
	entries, state, err := pg.TaskRuntimeAudit(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if state.ModelStatus != db.TaskAuditModelStatusApplied || state.ModelCallsUsed != 1 {
		t.Fatalf("state = %+v, want applied/1", state)
	}
	if len(entries) != 1 || !entries[0].ModelSelected || entries[0].ModelRank != 1 {
		t.Fatalf("entries = %+v, want selected rank 1", entries)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", calls.Load())
	}

	body := ""
	for _, s := range lastReq.System {
		body += s
	}
	for _, m := range lastReq.Messages {
		body += m.Text()
	}
	if strings.Contains(body, "secret-command") || strings.Contains(body, "--token") {
		t.Fatalf("model input leaked raw activity: %q", body)
	}
	for _, want := range []string{`"allowed_rule_ids"`, `"evidence_id":"` + db.TaskAuditRuleToolFailure + `"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("model input missing %q: %q", want, body)
		}
	}

	// 无新候选 / 无状态变化时不再调用模型。
	eng.processTask(ctx, taskID, expID)
	if calls.Load() != 1 {
		t.Fatalf("no-change pass called model again: %d", calls.Load())
	}
}

func TestTaskAuditEngineModelFailClosed(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")

	run := func(reviewer func(context.Context) (int64, llm.Provider, string, error), solver func(context.Context, int64) (taskAuditSolverSet, error)) ([]db.TaskRuntimeAuditEntry, db.TaskRuntimeAuditState) {
		t.Helper()
		if _, err := pg.Exec(`DELETE FROM task_runtime_audit WHERE task_id=$1`, taskID); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(`UPDATE task_runtime_audit_state SET last_model_status='', last_processed_at=NULL WHERE task_id=$1`, taskID); err != nil {
			t.Fatal(err)
		}
		eng := newEngine(pg, 100, 1000, reviewer, solver)
		eng.processTask(context.Background(), taskID, expID)
		entries, state, err := pg.TaskRuntimeAudit(context.Background(), taskID)
		if err != nil {
			t.Fatal(err)
		}
		return entries, state
	}

	var sameCalls atomic.Int64
	sameFake := retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		sameCalls.Add(1)
		return llm.Message{}, "", llm.Usage{}, nil
	}}
	_, state := run(func(context.Context) (int64, llm.Provider, string, error) { return 2, sameFake, "", nil }, provenSolver(2))
	if sameCalls.Load() != 0 {
		t.Fatal("non-independent reviewer must not be called")
	}
	if state.ModelStatus != db.TaskAuditModelStatusSkippedNotIndependent {
		t.Fatalf("status = %q, want skipped_not_independent", state.ModelStatus)
	}
	if state.ModelCallsUsed != 0 {
		t.Fatalf("no budget should be consumed, used=%d", state.ModelCallsUsed)
	}

	// 解题 profile 集合完整性未证明：跳过，只保留规则证据。
	_, state = run(func(context.Context) (int64, llm.Provider, string, error) { return 2, sameFake, "", nil }, unknownSolver)
	if state.ModelStatus != db.TaskAuditModelStatusSkippedUnknown {
		t.Fatalf("status = %q, want skipped_independence_unknown", state.ModelStatus)
	}

	badFake := retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`{"selected":["tool_failure:999999"]}`)}}, "end_turn", llm.Usage{}, nil
	}}
	entries, state := run(func(context.Context) (int64, llm.Provider, string, error) { return 2, badFake, "", nil }, provenSolver(3))
	if state.ModelStatus != db.TaskAuditModelStatusFailed {
		t.Fatalf("unknown ref status = %q, want failed", state.ModelStatus)
	}
	if len(entries) != 1 || entries[0].ModelSelected {
		t.Fatalf("rule evidence must survive, entries=%+v", entries)
	}

	slowFake := retestProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		<-ctx.Done()
		return llm.Message{}, "", llm.Usage{}, ctx.Err()
	}}
	eng := newEngine(pg, 100, 1000,
		func(context.Context) (int64, llm.Provider, string, error) { return 2, slowFake, "", nil },
		provenSolver(3))
	eng.modelTimeout = 20 * time.Millisecond
	eng.processTask(context.Background(), taskID, expID)
	entries, state, err := pg.TaskRuntimeAudit(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if state.ModelStatus != db.TaskAuditModelStatusFailed {
		t.Fatalf("timeout status = %q, want failed", state.ModelStatus)
	}
	if len(entries) != 1 {
		t.Fatalf("rule evidence must survive timeout, entries=%d", len(entries))
	}
}

func TestTaskAuditEngineModelBudgetAcrossRestart(t *testing.T) {
	pg := openTaskAuditTestDB(t)
	taskID, expID := newAuditTestTask(t, pg, nil)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")

	var calls atomic.Int64
	fake := retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`{"selected":[]}`)}}, "end_turn", llm.Usage{}, nil
	}}
	reviewer := func(context.Context) (int64, llm.Provider, string, error) { return 2, fake, "", nil }
	ctx := context.Background()

	for i := 0; i < db.TaskAuditMaxModelCalls+2; i++ {
		insertAuditActivity(t, pg, expID, base+int64(i)+1, "tool_result", true, "Command timed out")
		eng := newEngine(pg, 100, 1000, reviewer, provenSolver(3)) // 模拟重启：全新引擎
		eng.processTask(ctx, taskID, expID)
	}
	if calls.Load() != db.TaskAuditMaxModelCalls {
		t.Fatalf("provider calls = %d, want cap %d", calls.Load(), db.TaskAuditMaxModelCalls)
	}
}

func TestParseTaskAuditModelSelectionStrict(t *testing.T) {
	allowed := map[string]struct{}{db.TaskAuditRuleToolFailure: {}}
	ok := []string{`{"selected":[]}`, `{"selected":["tool_failure"]}`}
	for _, raw := range ok {
		if _, err := parseTaskAuditModelSelection(raw, allowed); err != nil {
			t.Fatalf("valid %q rejected: %v", raw, err)
		}
	}
	bad := []string{
		`{"selected":null}`,
		`{"selected":"tool_failure"}`,
		`{"selected":["tool_failure"]} trailing`,
		`{"selected":["tool_failure"]}{"selected":[]}`,
		`{"selected":["unknown"]}`,
		`{"selected":["tool_failure","tool_failure"]}`,
		`{"selected":["tool_failure"],"extra":1}`,
		`{"selected":[],"selected":[]}`,
		`{"Selected":[]}`,
		`{"SELECTED":[]}`,
		`{"selected":[]`,
	}
	for _, raw := range bad {
		if _, err := parseTaskAuditModelSelection(raw, allowed); err == nil {
			t.Fatalf("invalid %q accepted", raw)
		}
	}
}

func TestTaskRuntimeAuditRouteExactOwnerOnly(t *testing.T) {
	pg := openTaskAuditTestDB(t)

	owner, err := pg.CreateUser(db.User{Username: "audit-owner-" + serverUniqueSuffix(), DisplayName: "o", PassHash: "x", Role: db.RoleTrainee})
	if err != nil {
		t.Fatal(err)
	}
	other, err := pg.CreateUser(db.User{Username: "audit-other-" + serverUniqueSuffix(), DisplayName: "x", PassHash: "x", Role: db.RoleCoach})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pg.CreateUser(db.User{Username: "audit-admin-" + serverUniqueSuffix(), DisplayName: "a", PassHash: "x", Role: db.RoleOwner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, id := range []int64{owner.ID, other.ID, admin.ID} {
			_, _ = pg.Exec(`DELETE FROM users WHERE id=$1`, id)
		}
	})

	taskID, expID := newAuditTestTask(t, pg, &owner.ID)
	base := auditBase()
	insertAuditActivity(t, pg, expID, base, "tool_result", true, "Command timed out")

	s := &Server{ctx: context.Background(), m: &Manager{pg: pg}}
	call := func(viewerID int64, role, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/tasks/"+id+"/runtime-audit", nil)
		r.SetPathValue("id", id)
		ctx := context.WithValue(r.Context(), ctxUserID, viewerID)
		ctx = context.WithValue(ctx, ctxRole, role)
		rec := httptest.NewRecorder()
		s.getTaskRuntimeAudit(rec, r.WithContext(ctx))
		return rec
	}
	idStr := fmt.Sprint(taskID)

	rec := call(owner.ID, owner.Role, idStr)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner GET = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), db.TaskAuditRuleToolFailure) {
		t.Fatal("GET must not trigger a scan")
	}

	eng := newEngine(pg, 100, 1000, skipReviewer, unknownSolver)
	eng.processTask(context.Background(), taskID, expID)
	rec = call(owner.ID, owner.Role, idStr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), db.TaskAuditRuleToolFailure) ||
		!strings.Contains(rec.Body.String(), "window_digest") {
		t.Fatalf("owner GET after tick = %d %s", rec.Code, rec.Body.String())
	}

	if rec := call(other.ID, other.Role, idStr); rec.Code != http.StatusNotFound {
		t.Fatalf("coach cross-user GET = %d, want 404", rec.Code)
	}
	if rec := call(admin.ID, admin.Role, idStr); rec.Code != http.StatusNotFound {
		t.Fatalf("admin cross-user GET = %d, want 404", rec.Code)
	}
	if rec := call(owner.ID, owner.Role, "999999999"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing task GET = %d, want 404", rec.Code)
	}

	// 换主后同一请求立即按新 owner 判定，旧的 owner 不再读到任何 state/ledger。
	if err := pg.SetTaskOwner(taskID, other.ID); err != nil {
		t.Fatal(err)
	}
	if rec := call(owner.ID, owner.Role, idStr); rec.Code != http.StatusNotFound {
		t.Fatalf("old owner GET after ownership change = %d, want 404", rec.Code)
	}
	if rec := call(other.ID, other.Role, idStr); rec.Code != http.StatusOK {
		t.Fatalf("new owner GET after ownership change = %d, want 200", rec.Code)
	}
	// 软删除后任何 owner 都读不到。
	if _, err := pg.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if rec := call(other.ID, other.Role, idStr); rec.Code != http.StatusNotFound {
		t.Fatalf("soft-deleted task GET = %d, want 404", rec.Code)
	}
}
