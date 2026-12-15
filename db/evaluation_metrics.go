package db

// 评测指标聚合（benchmark harness P1-2）：批次 → 题项 → 尝试，token 只认
// run_model_calls 中 status='settled' 的 usage 行。
//
// direct_cli 不经过平台中继，没有账本可读：此时 TokenStatus="unavailable"，
// 两个 token 字段保持 nil。写成 0 会把「没有数据」误读成「零消耗」。
// planner_worker 即使一条 settled 行都没有也仍是 "ledger"，token 记 0。
// arena 批次的模型调用发生在平台侧（hosted_agent 走 model-proxy），账本同样
// 不可读，按 "unavailable" 处理并在 Arena 段单独给平台分数。

import "encoding/json"

// EvaluationMetrics 是一个批次的汇总指标。
type EvaluationMetrics struct {
	ElapsedMS   *int64                  `json:"elapsed_ms"`
	Calls       *EvaluationCalls        `json:"calls,omitempty"`
	BatchID     int64                   `json:"batch_id"`
	Strategy    string                  `json:"strategy"`
	RuntimeKind string                  `json:"runtime_kind"`
	TokenStatus string                  `json:"token_status"` // "ledger" | "unavailable"
	Items       []EvaluationItemMetrics `json:"items"`
	Totals      EvaluationMetricsTotals `json:"totals"`
	// Arena 是 arena 批次归一后的平台成绩；其余批次为 nil。
	Arena *ArenaReportMetrics `json:"arena,omitempty"`
}

// ArenaReportMetrics 是把 Arena attempt report 归一到本地指标口径后的形状
// （计划 §3.6）。平台 report 的字段名未经真实平台确认（P1 待校准）：映射集中在
// server 层 normalizeArenaAttemptReport，换字段只改那一处。
type ArenaReportMetrics struct {
	Score      float64                 `json:"score"`
	MaxScore   float64                 `json:"max_score"`
	Solved     int                     `json:"solved"`
	Total      int                     `json:"total"`
	Challenges []ArenaChallengeMetrics `json:"challenges"`
}

// ArenaChallengeMetrics 是归一后的单题成绩（challenge_id 对应题项快照的 arena 段）。
type ArenaChallengeMetrics struct {
	ChallengeID string `json:"challenge_id"`
	Name        string `json:"name"`
	Solved      bool   `json:"solved"`
	Points      int    `json:"points"`
}

// EvaluationItemMetrics 是单个题项的指标；InputTokens/OutputTokens 为 nil 表示无账本。
type EvaluationItemMetrics struct {
	MeasuredCalls  *int64         `json:"measured_calls,omitempty"`
	ItemID         int64          `json:"item_id"`
	SourceTaskID   *int64         `json:"source_task_id"`
	Name           string         `json:"name"`
	Status         string         `json:"status"`
	Attempts       int            `json:"attempts"`
	WallMS         int64          `json:"wall_ms"`
	InputTokens    *int64         `json:"input_tokens"` // direct_cli 为 nil
	OutputTokens   *int64         `json:"output_tokens"`
	FailureReasons map[string]int `json:"failure_reasons"`
}

// EvaluationMetricsTotals 是批次级汇总。
type EvaluationMetricsTotals struct {
	Items         int            `json:"items"`
	Passed        int            `json:"passed"`
	WallMS        int64          `json:"wall_ms"`
	InputTokens   *int64         `json:"input_tokens"`
	OutputTokens  *int64         `json:"output_tokens"`
	ItemsByStatus map[string]int `json:"items_by_status"`
}

// tokenPair 是账本汇总值；nil 指针语义由调用方按 TokenStatus 决定。
type tokenPair struct{ in, out, measured int64 }

// EvaluationCalls separates missing usage from measured zeros. All sample
// denominators refer to distinct ledger rows, never summed item totals.
type EvaluationCalls struct {
	Total             int64  `json:"total"`
	Measured          int64  `json:"measured"`
	Failed            int64  `json:"failed"`
	Retries           int64  `json:"retries"`
	PeakInput         *int64 `json:"peak_input"`
	CacheRead         *int64 `json:"cache_read"`
	CacheWrite        *int64 `json:"cache_write"`
	Samples           int64  `json:"samples"`
	P50               *int64 `json:"p50_ms"`
	P95               *int64 `json:"p95_ms"`
	System            *int64 `json:"system_bytes"`
	History           *int64 `json:"history_bytes"`
	Skills            *int64 `json:"skill_bytes"`
	Tools             *int64 `json:"tool_bytes"`
	Other             *int64 `json:"other_bytes"`
	CompactionSamples int64  `json:"compaction_samples"`
	Compactions       *int64 `json:"compactions"`
	Before            *int64 `json:"before_estimate"`
	After             *int64 `json:"after_estimate"`
}

const measuredUsage = "status='settled' AND usage->>'input_tokens' IS NOT NULL AND usage->>'output_tokens' IS NOT NULL"

// EvaluationMetrics 聚合一个批次的题项、耗时、失败原因与 token 用量。
// 批次不存在时返回 sql.ErrNoRows。
func (d *DB) EvaluationMetrics(batchID int64) (*EvaluationMetrics, error) {
	var (
		strategy    string
		runtimeKind string
		arenaRaw    []byte
	)
	if err := d.QueryRow(`SELECT strategy, runtime_kind, arena_report FROM evaluation_batches WHERE id=$1`, batchID).
		Scan(&strategy, &runtimeKind, &arenaRaw); err != nil {
		return nil, err
	}
	ledger := strategy != "direct_cli" && runtimeKind != RuntimeKindArena
	m := &EvaluationMetrics{BatchID: batchID, Strategy: strategy, RuntimeKind: runtimeKind,
		TokenStatus: "unavailable", Items: []EvaluationItemMetrics{},
		Totals: EvaluationMetricsTotals{ItemsByStatus: map[string]int{}}}
	if ledger {
		m.TokenStatus = "ledger"
	}
	if len(arenaRaw) > 0 {
		var arena ArenaReportMetrics
		// 空对象（非 arena 批次或尚未拉到 report）保持 nil：
		// 让「没有平台成绩」与「成绩全 0」在响应里可区分。
		if err := json.Unmarshal(arenaRaw, &arena); err == nil && (arena.Total > 0 || len(arena.Challenges) > 0) {
			m.Arena = &arena
		}
	}

	items, err := d.metricsItems(batchID)
	if err != nil {
		return nil, err
	}
	reasons, err := d.metricsFailureReasons(batchID)
	if err != nil {
		return nil, err
	}
	itemTokens := map[int64]tokenPair{}
	var batchTokens tokenPair
	if ledger {
		if itemTokens, err = d.metricsItemTokens(batchID); err != nil {
			return nil, err
		}
		if batchTokens, m.Calls, err = d.metricsBatchTokens(batchID); err != nil {
			return nil, err
		}
	}

	for _, it := range items {
		it.FailureReasons = reasons[it.ItemID]
		if it.FailureReasons == nil {
			it.FailureReasons = map[string]int{}
		}
		if ledger {
			tp := itemTokens[it.ItemID]
			it.MeasuredCalls = &tp.measured
			in, out := tp.in, tp.out
			it.InputTokens, it.OutputTokens = &in, &out
		}
		m.Items = append(m.Items, it)
		m.Totals.Items++
		m.Totals.ItemsByStatus[it.Status]++
		m.Totals.WallMS += it.WallMS
		if it.Status == "passed" {
			m.Totals.Passed++
		}
	}
	if ledger {
		in, out := batchTokens.in, batchTokens.out
		m.Totals.InputTokens, m.Totals.OutputTokens = &in, &out
	}
	return m, nil
}

// metricsItems 按 ordinal 列出题项及其尝试次数、耗时与状态。状态取最后一次尝试，
// 题项状态在尝试结算时回写，读取间隙里可能出现「题项仍 pending、尝试已结算」的
// 错配；没有尝试时才回退到题项自身状态。耗时只累加已结束的尝试（ended_at 非空），
// 运行中的尝试不计入，避免同一批次两次读取给出漂移值。
func (d *DB) metricsItems(batchID int64) ([]EvaluationItemMetrics, error) {
	rows, err := d.Query(`SELECT i.id, i.source_task_id, i.name,
			COALESCE(la.status, i.status),
			ag.attempts, ag.wall_ms
		FROM evaluation_items i
		LEFT JOIN LATERAL (
			SELECT count(*) AS attempts,
			       COALESCE(SUM(EXTRACT(EPOCH FROM (a.ended_at - a.started_at)) * 1000)
			                FILTER (WHERE a.ended_at IS NOT NULL), 0)::bigint AS wall_ms
			FROM evaluation_attempts a WHERE a.item_id = i.id
		) ag ON true
		LEFT JOIN LATERAL (
			SELECT a.status FROM evaluation_attempts a WHERE a.item_id = i.id
			ORDER BY a.attempt_no DESC, a.id DESC LIMIT 1
		) la ON true
		WHERE i.batch_id = $1 ORDER BY i.ordinal`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationItemMetrics{}
	for rows.Next() {
		var it EvaluationItemMetrics
		if err := rows.Scan(&it.ItemID, &it.SourceTaskID, &it.Name, &it.Status,
			&it.Attempts, &it.WallMS); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// metricsFailureReasons 只统计 failed/timeout 尝试的终止原因；空原因不入表，
// 否则会多出一个无法解读的 "" 桶。
func (d *DB) metricsFailureReasons(batchID int64) (map[int64]map[string]int, error) {
	rows, err := d.Query(`SELECT item_id, terminal_reason, count(*)
		FROM evaluation_attempts
		WHERE batch_id=$1 AND status IN ('failed','timeout') AND terminal_reason <> ''
		GROUP BY item_id, terminal_reason`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]int{}
	for rows.Next() {
		var (
			itemID int64
			reason string
			n      int
		)
		if err := rows.Scan(&itemID, &reason, &n); err != nil {
			return nil, err
		}
		if out[itemID] == nil {
			out[itemID] = map[string]int{}
		}
		out[itemID][reason] = n
	}
	return out, rows.Err()
}

// metricsItemTokens 按题项汇总其尝试所用会话的 settled usage。先对
// (item_id,session_id) 去重，同一会话被多次尝试复用时不会重复计费。
// run_model_calls 没有题项外键，跨题项共享的会话会在每个题项下各记一份，
// 因此题项值不可相加；批次合计走 metricsBatchTokens，按会话去重后不会重复。
func (d *DB) metricsItemTokens(batchID int64) (map[int64]tokenPair, error) {
	rows, err := d.Query(`WITH s AS (
			SELECT DISTINCT item_id, session_id FROM evaluation_attempts
			WHERE batch_id=$1 AND session_id IS NOT NULL
		)
		SELECT s.item_id, count(*) FILTER (WHERE `+measuredUsage+`),
			COALESCE(SUM((c.usage->>'input_tokens')::bigint) FILTER (WHERE c.status='settled'), 0),
			COALESCE(SUM((c.usage->>'output_tokens')::bigint) FILTER (WHERE c.status='settled'), 0)
		FROM s JOIN run_model_calls c ON c.session_id = s.session_id
		GROUP BY s.item_id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]tokenPair{}
	for rows.Next() {
		var (
			itemID int64
			tp     tokenPair
		)
		if err := rows.Scan(&itemID, &tp.measured, &tp.in, &tp.out); err != nil {
			return nil, err
		}
		out[itemID] = tp
	}
	return out, rows.Err()
}

// metricsBatchTokens 汇总批次内全部尝试会话的 settled usage（会话去重后求和），
// 因此即使同一会话挂在多个题项下，批次合计也不会重复计数。
func (d *DB) metricsBatchTokens(batchID int64) (tokenPair, *EvaluationCalls, error) {
	var tp tokenPair
	var a EvaluationCalls
	err := d.QueryRow(`WITH s AS (
   SELECT DISTINCT session_id FROM evaluation_attempts WHERE batch_id=$1 AND session_id IS NOT NULL
 ), calls AS (
   SELECT status, attempt_no, usage, (`+measuredUsage+`) AS measured,
          CASE WHEN status='settled' THEN usage->'observation' END AS obs
   FROM s JOIN run_model_calls USING(session_id)
 )
 SELECT COALESCE(sum((usage->>'input_tokens')::bigint) FILTER (WHERE status='settled'),0),
        COALESCE(sum((usage->>'output_tokens')::bigint) FILTER (WHERE status='settled'),0),
        count(*), count(*) FILTER (WHERE measured), count(*) FILTER (WHERE status='failed'),
        count(*) FILTER (WHERE attempt_no>1),
        max((usage->>'input_tokens')::bigint) FILTER (WHERE measured),
        sum((usage->>'cache_read_tokens')::bigint) FILTER (WHERE measured),
        sum((usage->>'cache_write_tokens')::bigint) FILTER (WHERE measured),
        count(obs->>'latency_ms'),
        percentile_disc(0.50) WITHIN GROUP (ORDER BY (obs->>'latency_ms')::bigint),
        percentile_disc(0.95) WITHIN GROUP (ORDER BY (obs->>'latency_ms')::bigint),
        sum((obs->>'system_bytes')::bigint), sum((obs->>'history_bytes')::bigint),
        sum((obs->>'skill_bytes')::bigint), sum((obs->>'tool_bytes')::bigint), sum((obs->>'other_bytes')::bigint),
        count(obs->'compaction'->>'count'), sum((obs->'compaction'->>'count')::bigint),
        sum((obs->'compaction'->>'before_estimate')::bigint),sum((obs->'compaction'->>'after_estimate')::bigint)
 FROM calls`, batchID).Scan(&tp.in, &tp.out, &a.Total, &a.Measured, &a.Failed, &a.Retries, &a.PeakInput,
		&a.CacheRead, &a.CacheWrite, &a.Samples, &a.P50, &a.P95, &a.System, &a.History, &a.Skills, &a.Tools, &a.Other,
		&a.CompactionSamples, &a.Compactions, &a.Before, &a.After)
	return tp, &a, err
}
