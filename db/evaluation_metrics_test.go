package db

import "testing"

// 指标口径（实现前先写死）：
//   - direct_cli 无平台中继账本：TokenStatus="unavailable"，两个 token 字段为 nil；
//   - planner_worker 有 attempts 但无 settled 行时仍为 "ledger"，tokens=0；
//   - 失败原因只统计 failed/timeout 尝试的 terminal_reason；
//   - 耗时 = 各尝试 ended_at-started_at 之和（毫秒）。
func TestEvaluationMetricsLedger(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	batchID := seedEvalBatch(t, d, "running", 1, 2)
	defer dropEvalBatch(t, d, batchID)
	if _, err := d.Exec(`UPDATE evaluation_batches SET strategy='planner_worker', status='completed' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	var connID, sessID int64
	if err := d.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command) VALUES ('metrics-'||$1,'claude-cli','claude -p') RETURNING id`,
		uniqueSuffix()).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID); err != nil {
			t.Errorf("清理连接 %d 失败: %v", connID, err)
		}
	}()
	if err := d.QueryRow(`INSERT INTO agent_sessions(connection_id,kind,status) VALUES ($1,'cli','done') RETURNING id`,
		connID).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	items, err := d.ListBatchItems(batchID)
	if err != nil || len(items) != 2 {
		t.Fatalf("题项: %v %d", err, len(items))
	}
	if _, err := d.Exec(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,session_id,status,terminal_reason,started_at,ended_at)
		VALUES ($1,$2,1,$3,'passed','',now()-interval '60 seconds',now()),
		       ($1,$4,1,$3,'failed','wrong flag',now()-interval '30 seconds',now())`,
		batchID, items[0].ID, sessID, items[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO run_model_calls(session_id,epoch,role,worker_slot,call_id,status,usage)
		VALUES ($1,1,'worker',0,'c1','settled','{"input_tokens":100,"output_tokens":20,"cache_read_tokens":8,"observation":{"latency_ms":60,"system_bytes":9,"compaction":{"count":1,"before_estimate":500,"after_estimate":200}}}'),
		       ($1,1,'worker',0,'c2','settled','{"input_tokens":20,"output_tokens":0}'),
		       ($1,1,'worker',0,'c3','reserved','{"input_tokens":900,"output_tokens":900}')`, sessID); err != nil {
		t.Fatal(err)
	}
	m, err := d.EvaluationMetrics(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if c := m.Calls; c == nil || c.Total != 3 || c.Measured != 2 || c.Samples != 1 || *c.P95 != 60 || *c.PeakInput != 100 || *c.CacheRead != 8 || *c.System != 9 || *c.Before != 500 || *c.After != 200 || *c.Compactions != 1 || c.CompactionSamples != 1 || *m.Items[0].MeasuredCalls != 2 {
		t.Fatalf("deduplicated observations: %+v", c)
	}
	if m.Strategy != "planner_worker" {
		t.Fatalf("策略快照错误: %q", m.Strategy)
	}
	if m.TokenStatus != "ledger" || m.Totals.InputTokens == nil || *m.Totals.InputTokens != 120 {
		t.Fatalf("token 聚合错误: %+v", m.Totals)
	}
	if m.Totals.OutputTokens == nil || *m.Totals.OutputTokens != 20 {
		t.Fatalf("output token 聚合错误: %+v", m.Totals)
	}
	if m.Totals.Passed != 1 || m.Totals.WallMS < 89000 || m.Totals.WallMS > 91000 {
		t.Fatalf("通过数/耗时错误: %+v", m.Totals)
	}
	if got := m.Items[1].FailureReasons["wrong flag"]; got != 1 {
		t.Fatalf("失败原因计数错误: %+v", m.Items[1].FailureReasons)
	}
	if m.Items[0].Status != "passed" || m.Items[1].Status != "failed" {
		t.Fatalf("题项状态应取尝试终态: %+v", m.Items)
	}
	if _, err := d.Exec(`UPDATE run_model_calls SET usage='{"input_tokens":0,"output_tokens":0}' WHERE session_id=$1 AND status='settled'`, sessID); err != nil {
		t.Fatal(err)
	}
	m, err = d.EvaluationMetrics(batchID)
	if err != nil || m.Calls.Measured != 2 || *m.Calls.PeakInput != 0 || m.Calls.P95 != nil {
		t.Fatalf("real zero: %+v %v", m, err)
	}
	if _, err := d.Exec(`UPDATE evaluation_batches SET strategy='direct_cli' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	m, err = d.EvaluationMetrics(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls != nil || m.TokenStatus != "unavailable" || m.Totals.InputTokens != nil || m.Totals.OutputTokens != nil {
		t.Fatalf("direct_cli 应无账本: %+v", m.Totals)
	}
	for _, it := range m.Items {
		if it.InputTokens != nil || it.OutputTokens != nil {
			t.Fatalf("direct_cli 题项 token 应为 nil: %+v", it)
		}
	}
}

// planner_worker 没有任何尝试时也必须给账本口径（0），不能退化成 "unavailable"。
func TestEvaluationMetricsEmptyLedger(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	batchID := seedEvalBatch(t, d, "pending", 1, 1)
	defer dropEvalBatch(t, d, batchID)
	if _, err := d.Exec(`UPDATE evaluation_batches SET strategy='planner_worker' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	m, err := d.EvaluationMetrics(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls == nil || m.Calls.Measured != 0 || m.Calls.PeakInput != nil || m.Strategy != "planner_worker" || m.TokenStatus != "ledger" {
		t.Fatalf("策略/账本口径错误: %+v", m)
	}
	if m.Totals.InputTokens == nil || *m.Totals.InputTokens != 0 || m.Totals.OutputTokens == nil || *m.Totals.OutputTokens != 0 {
		t.Fatalf("空账本应为 0 而非 nil: %+v", m.Totals)
	}
	if m.Totals.Items != 1 || m.Totals.Passed != 0 || m.Totals.ItemsByStatus["pending"] != 1 {
		t.Fatalf("题项汇总错误: %+v", m.Totals)
	}
	if m.Items[0].InputTokens == nil || *m.Items[0].InputTokens != 0 {
		t.Fatalf("空账本题项应为 0 而非 nil: %+v", m.Items[0])
	}
	if m.Items[0].Attempts != 0 || m.Items[0].WallMS != 0 || len(m.Items[0].FailureReasons) != 0 {
		t.Fatalf("空题项指标错误: %+v", m.Items[0])
	}
}
