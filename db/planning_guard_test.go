package db

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

// U7/KTD2：规划写入事务级守卫——守卫拒绝则写节点失败，放行则成功。
func TestExplorationStorePlanningGuard(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("guard", "goal")
	if err != nil {
		t.Fatal(err)
	}
	store := d.Exploration(expID)

	store.SetPlanningGuard(func(tx *sql.Tx) error { return ErrRunStopped })
	if _, err := store.AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner"); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("guard must reject write in-tx: %v", err)
	}

	store.SetPlanningGuard(func(tx *sql.Tx) error { return nil })
	if _, err := store.AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner"); err != nil {
		t.Fatalf("passing guard must allow write: %v", err)
	}
}

// U7：启动孤儿预留扫描——会话终态或超宽限的 reserved 释放，宽限内活预留保留。
func TestRecoverOrphanReservations(t *testing.T) {
	_, l, sess := setupBudgetFixture(t, `{"max_tokens":1000000,"max_output_tokens":100}`)
	if _, err := reserveWorker(l, sess, 0, "c1", 1, 400); err != nil {
		t.Fatal(err)
	}
	// 宽限内的新鲜预留不回收。
	n, err := l.RecoverOrphanReservations(time.Hour)
	if err != nil || n != 0 {
		t.Fatalf("fresh reservation must not be recovered: %d %v", n, err)
	}
	// 置旧后超宽限回收。
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls DISABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`UPDATE run_model_calls SET updated_at=now()-interval '2 hours' WHERE session_id=$1`, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls ENABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	n, err = l.RecoverOrphanReservations(time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("stale orphan must be recovered: %d %v", n, err)
	}
}