package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// U4 账本测试：逐 attempt 预留/结算/释放、并发不越准入、死 epoch 回收。
// 只在独立测试库上跑（库名含 test）。

func setupBudgetFixture(t *testing.T, budgetJSON string) (*DB, *BudgetLedger, int64) {
	t.Helper()
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	stamp := time.Now().UnixNano()
	connID, err := d.CreateAgentConnection(AgentConnUpsert{
		Label: fmt.Sprintf("budget-%d", stamp), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	task, err := d.CreateTask("budget fixture", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := d.AdmitCLIRun(AdmitCLIRunReq{
		ConnID: connID, TaskID: task.ID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: fmt.Sprintf("budget-req-%d", stamp),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateCollaborativeRun(CollaborativeRun{
		SessionID: sessID, Strategy: StrategyPlannerWorker, WorkerLimit: 2,
		Budget: json.RawMessage(budgetJSON),
	}); err != nil {
		t.Fatal(err)
	}
	return d, NewBudgetLedger(d, 1000), sessID
}

func reserveWorker(l *BudgetLedger, sessionID int64, slot int, callID string, attempt int, ctx int64) (*RunModelCall, error) {
	return l.Reserve(ReserveModelCallReq{
		ModelCallRef:  ModelCallRef{SessionID: sessionID, Epoch: 1, WorkerSlot: slot, CallID: callID, AttemptNo: attempt},
		Role:          "worker",
		ContextTokens: ctx,
	})
}

func reservedTotal(t *testing.T, d *DB, sessionID int64) int64 {
	t.Helper()
	var sum int64
	if err := d.QueryRow(`SELECT COALESCE(SUM(reserved_tokens),0) FROM run_model_calls
		WHERE session_id=$1 AND status='reserved'`, sessionID).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// 预留→结算→释放：幂等重放不重复消费，余额不足拒绝，释放留脱敏审计。
func TestBudgetLedgerReserveSettleRelease(t *testing.T) {
	d, l, sess := setupBudgetFixture(t, `{"max_requests":4,"max_tokens":1000,"max_output_tokens":100}`)

	r1, err := reserveWorker(l, sess, 0, "c1", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Status != ModelCallReserved || r1.ReservedTokens != 400 {
		t.Fatalf("预留应为 300+100=400，得到 %+v", r1)
	}
	// 同一 attempt 重放：返回既有行，不重复消费。
	again, err := reserveWorker(l, sess, 0, "c1", 1, 300)
	if err != nil || again.ID != r1.ID {
		t.Fatalf("重复 attempt 必须幂等返回原行: %v %v", again, err)
	}
	if got := reservedTotal(t, d, sess); got != 400 {
		t.Fatalf("幂等重放不得重复占用，reserved 合计 %d", got)
	}

	// 换 attempt_no 是新尝试，正常占用。
	r1b, err := reserveWorker(l, sess, 0, "c1", 2, 300)
	if err != nil || r1b.ID == r1.ID {
		t.Fatalf("attempt 2 应是新行: %v %v", r1b, err)
	}
	if _, err := l.Release(r1b.Ref(), "重试前取消"); err != nil {
		t.Fatal(err)
	}

	settled, err := l.Settle(r1.Ref(), ModelCallUsage{InputTokens: 100, OutputTokens: 50}, "end_turn")
	if err != nil || settled.Status != ModelCallSettled || settled.Usage.OutputTokens != 50 {
		t.Fatalf("结算失败: %+v %v", settled, err)
	}
	// 重复结算幂等：首次 usage 保留，不再二次计数。
	dup, err := l.Settle(r1.Ref(), ModelCallUsage{InputTokens: 999, OutputTokens: 999}, "")
	if err != nil || dup.Usage.InputTokens != 100 {
		t.Fatalf("重复结算不得改写 usage: %+v %v", dup, err)
	}
	// 已结算的尝试不再被释放。
	if row, err := l.Release(r1.Ref(), "过期释放"); err != nil || row.Status != ModelCallSettled {
		t.Fatalf("已结算尝试必须保持 settled: %+v %v", row, err)
	}

	// 余额：已用 150，再预留 500+100 仍可；释放后 150 计入下一轮。
	r2, err := reserveWorker(l, sess, 0, "c2", 1, 500)
	if err != nil {
		t.Fatal(err)
	}
	released, err := l.Release(r2.Ref(), "Authorization: Bearer TODAYONLY1234\n上游超时")
	if err != nil {
		t.Fatal(err)
	}
	if released.Status != ModelCallUnsettledReleased || released.Usage.TotalTokens() != 0 {
		t.Fatalf("释放态不符: %+v", released)
	}
	if !strings.Contains(released.ErrorRedacted, "[redacted]") || strings.Contains(released.ErrorRedacted, "TODAYONLY1234") ||
		strings.Contains(released.ErrorRedacted, "\n") {
		t.Fatalf("错误未脱敏: %q", released.ErrorRedacted)
	}

	// 150 + 600 = 750 可预留；再来 600 会越过 1000。
	if _, err := reserveWorker(l, sess, 0, "c3", 1, 500); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveWorker(l, sess, 0, "c4", 1, 500); !errors.Is(err, ErrModelBudgetExhausted) {
		t.Fatalf("越界预留必须拒绝，得到 %v", err)
	}
	if _, err := l.Settle(ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "nope", AttemptNo: 1},
		ModelCallUsage{InputTokens: 1}, ""); !errors.Is(err, ErrModelCallNotFound) {
		t.Fatalf("未知 attempt 结算必须报 not found，得到 %v", err)
	}
}

// AE2 预算：两 slot 抢最后一份预算，只有一个通过且合计不越过准入。
func TestBudgetLedgerTwoSlotsRaceLastBudget(t *testing.T) {
	d, l, sess := setupBudgetFixture(t, `{"max_requests":10,"max_tokens":900,"max_output_tokens":100}`)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	rows := make([]*RunModelCall, 2)
	for slot := 0; slot < 2; slot++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			rows[slot], errs[slot] = reserveWorker(l, sess, slot, fmt.Sprintf("c-%d", slot), 1, 400)
		}(slot)
	}
	wg.Wait()
	wins := 0
	for slot := 0; slot < 2; slot++ {
		if errs[slot] == nil {
			wins++
			if rows[slot].ReservedTokens != 500 {
				t.Fatalf("slot %d 预留应为 500: %+v", slot, rows[slot])
			}
			continue
		}
		if !errors.Is(errs[slot], ErrModelBudgetExhausted) {
			t.Fatalf("slot %d 非预期错误: %v", slot, errs[slot])
		}
	}
	if wins != 1 {
		t.Fatalf("最后一份预算只允许一个赢家，得到 %d", wins)
	}
	if got := reservedTotal(t, d, sess); got > 900 {
		t.Fatalf("预留合计 %d 越过准入 900", got)
	}
}

// 在途断流无 usage 保留预留；终态无 usage 释放后可再预留。
func TestBudgetLedgerInFlightKeepsReservation(t *testing.T) {
	_, l, sess := setupBudgetFixture(t, `{"max_tokens":500,"max_output_tokens":100}`)

	r1, err := reserveWorker(l, sess, 0, "c1", 1, 400)
	if err != nil {
		t.Fatal(err)
	}
	// 断流：不结算也不释放，预留继续占用额度。
	if _, err := reserveWorker(l, sess, 1, "c2", 1, 400); !errors.Is(err, ErrModelBudgetExhausted) {
		t.Fatalf("在途预留必须继续占用，得到 %v", err)
	}
	if r1.Status != ModelCallReserved {
		t.Fatalf("在途尝试不得被改写: %+v", r1)
	}
	if _, err := l.Release(r1.Ref(), "却信上游超时"); err != nil {
		t.Fatal(err)
	}
	// 释放后额度回到同一预算；planner 调用走同一本账（slot=-1）。
	planner, err := l.Reserve(ReserveModelCallReq{
		ModelCallRef:  ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: PlannerWorkerSlot, CallID: "p1", AttemptNo: 1},
		Role:          "planner",
		ContextTokens: 400,
	})
	if err != nil {
		t.Fatalf("释放后 planner 预留应通过: %v", err)
	}
	if planner.ReservedTokens != 500 || planner.Role != "planner" {
		t.Fatalf("planner 预留不符: %+v", planner)
	}
}

// 请求数上限包含已结算调用：结算不归还请求配额。
func TestBudgetLedgerRequestCountIncludesSettled(t *testing.T) {
	_, l, sess := setupBudgetFixture(t, `{"max_requests":1,"max_output_tokens":100}`)
	r1, err := reserveWorker(l, sess, 0, "c1", 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Settle(r1.Ref(), ModelCallUsage{InputTokens: 10, OutputTokens: 10}, "end_turn"); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveWorker(l, sess, 0, "c2", 1, 50); !errors.Is(err, ErrModelBudgetExhausted) {
		t.Fatalf("请求数用尽必须拒绝，得到 %v", err)
	}
}

// 死 epoch 孤儿预留启动回收；活 epoch 的在途预留不受影响。
func TestBudgetLedgerDeadEpochRecovery(t *testing.T) {
	d, l, sess := setupBudgetFixture(t, `{"max_tokens":300,"max_output_tokens":100}`)
	if _, err := reserveWorker(l, sess, 0, "c1", 1, 200); err != nil {
		t.Fatal(err)
	}
	if n, err := l.RecoverDeadEpoch(sess, 1); err != nil || n != 0 {
		t.Fatalf("活 epoch 不得回收: %d %v", n, err)
	}
	if _, err := reserveWorker(l, sess, 1, "c2", 1, 200); !errors.Is(err, ErrModelBudgetExhausted) {
		t.Fatalf("活 epoch 预留应仍在占用，得到 %v", err)
	}

	if ok, err := d.CloseAgentRun(sess, "o", 1, "canceled", "test"); err != nil || !ok {
		t.Fatalf("关闭运行: %v %v", ok, err)
	}
	n, err := l.RecoverDeadEpoch(sess, 1)
	if err != nil || n != 1 {
		t.Fatalf("死 epoch 应释放 1 条，得到 %d %v", n, err)
	}
	if n, err := l.RecoverDeadEpoch(sess, 1); err != nil || n != 0 {
		t.Fatalf("重复回收应为 0，得到 %d %v", n, err)
	}
	var status, redacted string
	if err := d.QueryRow(`SELECT status, error_redacted FROM run_model_calls WHERE session_id=$1 AND call_id='c1'`,
		sess).Scan(&status, &redacted); err != nil {
		t.Fatal(err)
	}
	if status != ModelCallUnsettledReleased || redacted != "dead_epoch_recovered" {
		t.Fatalf("回收审计不符: %s %q", status, redacted)
	}
}

// 参数与运行状态校验：坏 call_id/slot/角色、缺估算、已停止运行、旧 epoch 都拒绝。
func TestBudgetLedgerRejectsInvalidReserve(t *testing.T) {
	d, l, sess := setupBudgetFixture(t, `{"max_output_tokens":100}`)
	cases := []struct {
		name string
		req  ReserveModelCallReq
		want error
	}{
		{"call_id", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "bad id", AttemptNo: 1},
			Role:         "worker", ContextTokens: 10}, ErrModelBudgetInvalid},
		{"attempt", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "c1"},
			Role:         "worker", ContextTokens: 10}, ErrModelBudgetInvalid},
		{"role", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "c1", AttemptNo: 1},
			Role:         "coach", ContextTokens: 10}, ErrModelBudgetInvalid},
		{"planner_slot", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "c1", AttemptNo: 1},
			Role:         "planner", ContextTokens: 10}, ErrModelBudgetInvalid},
		{"worker_slot", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: -1, CallID: "c1", AttemptNo: 1},
			Role:         "worker", ContextTokens: 10}, ErrModelBudgetInvalid},
		{"stale_epoch", ReserveModelCallReq{
			ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 9, WorkerSlot: 0, CallID: "c1", AttemptNo: 1},
			Role:         "worker", ContextTokens: 10}, ErrStaleAssignment},
	}
	for _, tc := range cases {
		if _, err := l.Reserve(tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("%s 应返回 %v，得到 %v", tc.name, tc.want, err)
		}
	}
	// 账本无上下文上界且请求不给估算 → 拒绝（不按零用量预留）。
	noContext := NewBudgetLedger(d, 0)
	if _, err := noContext.Reserve(ReserveModelCallReq{
		ModelCallRef: ModelCallRef{SessionID: sess, Epoch: 1, WorkerSlot: 0, CallID: "c1", AttemptNo: 1},
		Role:         "worker",
	}); !errors.Is(err, ErrModelBudgetInvalid) {
		t.Fatalf("缺上下文上界必须拒绝，得到 %v", err)
	}
	// 预算未声明每请求 max output 且请求未给出 → 拒绝，不落行。
	_, noOut, sess2 := setupBudgetFixture(t, `{}`)
	if _, err := reserveWorker(noOut, sess2, 0, "c1", 1, 10); !errors.Is(err, ErrModelBudgetInvalid) {
		t.Fatalf("缺 max output 必须拒绝，得到 %v", err)
	}
	var nilLedger *BudgetLedger
	if _, err := nilLedger.Reserve(ReserveModelCallReq{}); !errors.Is(err, ErrModelBudgetInvalid) {
		t.Fatalf("空账本必须拒绝，得到 %v", err)
	}
	if ok, err := d.CloseAgentRun(sess, "o", 1, "canceled", "test"); err != nil || !ok {
		t.Fatalf("关闭运行: %v %v", ok, err)
	}
	if _, err := reserveWorker(l, sess, 0, "c9", 1, 10); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("已停止运行必须拒绝新调用，得到 %v", err)
	}
}

// 重启不丢账：新连接/新账本看到的消费合计一致。
func TestBudgetLedgerSurvivesRestart(t *testing.T) {
	d, l, sess := setupBudgetFixture(t, `{"max_tokens":600,"max_output_tokens":100}`)
	r1, err := reserveWorker(l, sess, 0, "c1", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Settle(r1.Ref(), ModelCallUsage{InputTokens: 300, OutputTokens: 100}, "end_turn"); err != nil {
		t.Fatal(err)
	}
	// 可信 usage 400 已记账（超出预留时按实际用量计），只剩 200。
	restarted := NewBudgetLedger(d, 1000)
	if _, err := reserveWorker(restarted, sess, 1, "c2", 1, 200); !errors.Is(err, ErrModelBudgetExhausted) {
		t.Fatalf("重启后必须按既有账拒绝越界预留，得到 %v", err)
	}
	if _, err := reserveWorker(restarted, sess, 1, "c3", 1, 100); err != nil {
		t.Fatalf("剩余 200 应允许 100+100 预留: %v", err)
	}
}

// 账本只留脱敏诊断：凭据值、头名形状、换行与超长都不得原样落库。
func TestRedactModelError(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		banned []string
	}{
		{"bearer", "Authorization: Bearer TODAYONLY1234 upstream timeout", []string{"TODAYONLY1234"}},
		{"api_key", "api_key=PLAINKEY1234 refused", []string{"PLAINKEY1234"}},
		{"multiline", "upstream 500\nat line 2", []string{"\n"}},
	}
	for _, tc := range cases {
		got := redactModelError(tc.in)
		if !strings.Contains(got, "[redacted]") && tc.name != "multiline" {
			t.Fatalf("%s 未脱敏: %q", tc.name, got)
		}
		for _, ban := range tc.banned {
			if strings.Contains(got, ban) {
				t.Fatalf("%s 残留敏感片段 %q: %q", tc.name, ban, got)
			}
		}
	}
	long := redactModelError(strings.Repeat("错", maxModelErrorBytes))
	if len(long) > maxModelErrorBytes || !utf8.ValidString(long) {
		t.Fatalf("截断必须落在 rune 边界且不超上限: %d", len(long))
	}
}

// Critical 3：断流预留经有界宽限后才释放，不立即释放（防预算超发）。
func TestReleaseStaleReservedGrace(t *testing.T) {
	_, l, sess := setupBudgetFixture(t, `{"max_tokens":1000000,"max_output_tokens":100}`)
	if _, err := reserveWorker(l, sess, 0, "c1", 1, 400); err != nil {
		t.Fatal(err)
	}
	// 宽限内的新预留不释放。
	n, err := l.ReleaseStaleReserved(sess, time.Hour)
	if err != nil || n != 0 {
		t.Fatalf("recent reserved must not release: %d %v", n, err)
	}
	// 置旧后超过宽限才释放（禁用自动 updated_at 触发器模拟陈旧预留）。
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls DISABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`UPDATE run_model_calls SET updated_at=now()-interval '2 hours' WHERE session_id=$1`, sess); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Exec(`ALTER TABLE run_model_calls ENABLE TRIGGER trg_run_model_calls_upd`); err != nil {
		t.Fatal(err)
	}
	n, err = l.ReleaseStaleReserved(sess, time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("stale reserved must release after grace: %d %v", n, err)
	}
	var status string
	if err := l.db.QueryRow(`SELECT status FROM run_model_calls WHERE session_id=$1 AND call_id='c1'`, sess).Scan(&status); err != nil || status != ModelCallUnsettledReleased {
		t.Fatalf("released status: %q %v", status, err)
	}
}
