package server

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/Chasingbro/ctftutor/db"
)

// 评测指标读接口（benchmark harness P1-3）：preflight 供语料脚本筛选题，
// metrics 供报告与详情页取数，compare 供两组批次逐题对账。
// 三者都 owner 限定：跨 owner 与不存在一律 404，不区分「无权」与「没有」。

// preflightItem 是单题的预检结论；reason 为空表示合格。
type preflightItem struct {
	TaskID int64  `json:"task_id"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
}

// POST /api/ctf/evaluations/preflight — 逐题复用建批快照判据。
func (s *Server) preflightEvaluation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	var req struct {
		TaskIDs []int64 `json:"task_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "请求体无效")
		return
	}
	if len(req.TaskIDs) == 0 || len(req.TaskIDs) > 50 {
		writeErr(w, 400, "task_ids 数量须为 1–50")
		return
	}
	items := make([]preflightItem, 0, len(req.TaskIDs))
	for _, id := range req.TaskIDs {
		_, err := s.buildEvaluationSnapshot(id)
		item := preflightItem{TaskID: id, OK: err == nil}
		if err != nil {
			item.Reason = err.Error()
		}
		items = append(items, item)
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// GET /api/ctf/evaluations/{id}/metrics — 批次指标 DTO（snake_case，见 db.EvaluationMetrics）。
func (s *Server) evaluationMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "批次 id 无效")
		return
	}
	m, ok := s.ownedEvaluationMetrics(w, r, id)
	if !ok {
		return
	}
	writeJSON(w, 200, m)
}

// ownedEvaluationMetrics 取本 owner 可见批次的指标：批次缺失或归属他人一律 404，
// 指标读取失败按 500 回（批次在但聚合出错是服务端问题，不是越权）。
func (s *Server) ownedEvaluationMetrics(w http.ResponseWriter, r *http.Request, id int64) (*db.EvaluationMetrics, bool) {
	batch, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		writeErr(w, 404, "批次不存在")
		return nil, false
	}
	v, _ := viewerFrom(r)
	if batch.OwnerID != nil && *batch.OwnerID != v.ID {
		writeErr(w, 404, "批次不存在")
		return nil, false
	}
	m, err := s.m.pg.EvaluationMetrics(id)
	if err != nil {
		writeErr(w, 500, "读取指标失败: "+err.Error())
		return nil, false
	}
	if batch.StartedAt != nil && batch.EndedAt != nil && !batch.EndedAt.Before(*batch.StartedAt) {
		elapsed := batch.EndedAt.Sub(*batch.StartedAt).Milliseconds()
		m.ElapsedMS = &elapsed
	}
	// Retain the DB legacy zero counters, but never compare absence as a real zero.
	if m.Calls != nil && m.Calls.Measured == 0 {
		m.Totals.InputTokens, m.Totals.OutputTokens = nil, nil
	}
	for i := range m.Items {
		it := &m.Items[i]
		if it.MeasuredCalls != nil && *it.MeasuredCalls == 0 {
			it.InputTokens, it.OutputTokens = nil, nil
		}
	}
	return m, true
}

// GET /api/ctf/evaluations/compare?base=&cand= — 两组批次逐题 delta 与汇总 delta。
func (s *Server) compareEvaluations(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentHub(w) || !s.requireOwner(w, r) {
		return
	}
	baseID, errBase := strconv.ParseInt(r.URL.Query().Get("base"), 10, 64)
	candID, errCand := strconv.ParseInt(r.URL.Query().Get("cand"), 10, 64)
	if errBase != nil || errCand != nil || baseID <= 0 || candID <= 0 {
		writeErr(w, 400, "base 与 cand 必须是批次 id")
		return
	}
	base, ok := s.ownedEvaluationMetrics(w, r, baseID)
	if !ok {
		return
	}
	cand, ok := s.ownedEvaluationMetrics(w, r, candID)
	if !ok {
		return
	}
	writeJSON(w, 200, map[string]any{
		"base": compareBatchOf(base), "cand": compareBatchOf(cand),
		"rows": compareMetrics(base, cand), "totals": compareTotalsOf(base, cand),
	})
}

// compareBatch 是单侧的批次级口径；token_status 说明 token 是否可比。
// runtime_kind / arena 让 arena 批次（平台侧成绩）与 TSecBench 批次在同一响应里
// 并列对比：arena 为 nil 表示这一侧没有平台 report（计划 §3.6）。
type compareBatch struct {
	BatchID      int64                  `json:"batch_id"`
	Strategy     string                 `json:"strategy"`
	RuntimeKind  string                 `json:"runtime_kind"`
	TokenStatus  string                 `json:"token_status"`
	Items        int                    `json:"items"`
	Passed       int                    `json:"passed"`
	WallMS       int64                  `json:"wall_ms"`
	InputTokens  *int64                 `json:"input_tokens"`
	OutputTokens *int64                 `json:"output_tokens"`
	Arena        *db.ArenaReportMetrics `json:"arena,omitempty"`
}

// compareTotals 是汇总 delta；token 任一侧无账本时为 null（不可比，不写 0）。
type compareTotals struct {
	Items        int    `json:"items"`
	Passed       int    `json:"passed"`
	WallMS       int64  `json:"wall_ms"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
}

// compareSide 是逐题单侧快照；missing 侧只序列化 {"missing":true}。
type compareSide struct {
	Missing        bool           `json:"missing"`
	ItemID         int64          `json:"item_id"`
	Status         string         `json:"status"`
	Attempts       int            `json:"attempts"`
	WallMS         int64          `json:"wall_ms"`
	InputTokens    *int64         `json:"input_tokens"`
	OutputTokens   *int64         `json:"output_tokens"`
	FailureReasons map[string]int `json:"failure_reasons"`
}

// MarshalJSON 让缺失侧保持最小形状：调用方只需判 missing，不必忽略一串零值。
func (c compareSide) MarshalJSON() ([]byte, error) {
	if c.Missing {
		return []byte(`{"missing":true}`), nil
	}
	type plain compareSide
	return json.Marshal(plain(c))
}

// compareDelta 是逐题变化量。passed 只在 base 未通过、cand 通过时为 true（转绿）；
// 转红与两侧同态都靠两侧 status 判断，不在这里编码。
// 缺一侧时 wall_ms 与 token delta 为 null；token 任一侧无账本（direct_cli）同样为 null。
type compareDelta struct {
	Passed       bool   `json:"passed"`
	WallMS       *int64 `json:"wall_ms"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
}

// compareRow 是逐题对账的一行：先按 base 顺序，再追加仅 cand 有的题。
type compareRow struct {
	Key          string       `json:"key"`
	SourceTaskID *int64       `json:"source_task_id"`
	Name         string       `json:"name"`
	Base         compareSide  `json:"base"`
	Cand         compareSide  `json:"cand"`
	Delta        compareDelta `json:"delta"`
}

// compareMetrics 按 source_task_id 对齐两侧题项（都为空时按 item:<id>，跨批次
// 不会误配），输出逐题 delta。纯函数，不读库、不做归属判定。
func compareMetrics(base, cand *db.EvaluationMetrics) []compareRow {
	rows := make([]compareRow, 0, len(base.Items)+len(cand.Items))
	index := make(map[string]int, len(base.Items))
	for _, it := range base.Items {
		key := compareItemKey(it)
		index[key] = len(rows)
		rows = append(rows, compareRow{
			Key: key, SourceTaskID: it.SourceTaskID, Name: it.Name,
			Base: compareSideOf(it), Cand: compareSide{Missing: true},
		})
	}
	for _, it := range cand.Items {
		key := compareItemKey(it)
		if i, ok := index[key]; ok {
			rows[i].Cand = compareSideOf(it)
			if rows[i].Name == "" {
				rows[i].Name = it.Name
			}
			continue
		}
		rows = append(rows, compareRow{
			Key: key, SourceTaskID: it.SourceTaskID, Name: it.Name,
			Base: compareSide{Missing: true}, Cand: compareSideOf(it),
		})
	}
	for i := range rows {
		rows[i].Delta = compareDeltaOf(rows[i].Base, rows[i].Cand)
	}
	return rows
}

func compareItemKey(it db.EvaluationItemMetrics) string {
	if it.SourceTaskID != nil {
		return "task:" + strconv.FormatInt(*it.SourceTaskID, 10)
	}
	return "item:" + strconv.FormatInt(it.ItemID, 10)
}

func compareSideOf(it db.EvaluationItemMetrics) compareSide {
	return compareSide{
		ItemID: it.ItemID, Status: it.Status, Attempts: it.Attempts, WallMS: it.WallMS,
		InputTokens: it.InputTokens, OutputTokens: it.OutputTokens, FailureReasons: it.FailureReasons,
	}
}

func compareDeltaOf(base, cand compareSide) compareDelta {
	var d compareDelta
	basePassed := !base.Missing && base.Status == "passed"
	candPassed := !cand.Missing && cand.Status == "passed"
	d.Passed = candPassed && !basePassed
	if base.Missing || cand.Missing {
		return d
	}
	wall := cand.WallMS - base.WallMS
	d.WallMS = &wall
	if base.InputTokens != nil && cand.InputTokens != nil {
		in := *cand.InputTokens - *base.InputTokens
		d.InputTokens = &in
	}
	if base.OutputTokens != nil && cand.OutputTokens != nil {
		out := *cand.OutputTokens - *base.OutputTokens
		d.OutputTokens = &out
	}
	return d
}

func compareBatchOf(m *db.EvaluationMetrics) compareBatch {
	return compareBatch{
		BatchID: m.BatchID, Strategy: m.Strategy, RuntimeKind: m.RuntimeKind, TokenStatus: m.TokenStatus,
		Items: m.Totals.Items, Passed: m.Totals.Passed, WallMS: m.Totals.WallMS,
		InputTokens: m.Totals.InputTokens, OutputTokens: m.Totals.OutputTokens, Arena: m.Arena,
	}
}

func compareTotalsOf(base, cand *db.EvaluationMetrics) compareTotals {
	t := compareTotals{
		Items:  cand.Totals.Items - base.Totals.Items,
		Passed: cand.Totals.Passed - base.Totals.Passed,
		WallMS: cand.Totals.WallMS - base.Totals.WallMS,
	}
	if base.Totals.InputTokens != nil && cand.Totals.InputTokens != nil {
		in := *cand.Totals.InputTokens - *base.Totals.InputTokens
		t.InputTokens = &in
	}
	if base.Totals.OutputTokens != nil && cand.Totals.OutputTokens != nil {
		out := *cand.Totals.OutputTokens - *base.Totals.OutputTokens
		t.OutputTokens = &out
	}
	return t
}
