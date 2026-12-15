package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// 对齐口径：source_task_id 相同即同一题；一侧缺失时单列并标 missing；
// token 任一侧为 nil（direct_cli 无账本）则 delta 不可比。
func TestCompareMetricsAlign(t *testing.T) {
	base := &db.EvaluationMetrics{
		BatchID: 1, Strategy: "planner_worker", TokenStatus: "ledger",
		Items: []db.EvaluationItemMetrics{
			{ItemID: 1, SourceTaskID: int64Ptr(7), Name: "task-7", Status: "failed", WallMS: 1000,
				InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5)},
		},
	}
	cand := &db.EvaluationMetrics{
		BatchID: 2, Strategy: "planner_worker", TokenStatus: "ledger",
		Items: []db.EvaluationItemMetrics{
			{ItemID: 2, SourceTaskID: int64Ptr(7), Name: "task-7", Status: "passed", WallMS: 400,
				InputTokens: int64Ptr(4), OutputTokens: int64Ptr(2)},
			{ItemID: 3, SourceTaskID: int64Ptr(8), Name: "task-8", Status: "failed", WallMS: 700},
		},
	}
	rows := compareMetrics(base, cand)
	if len(rows) != 2 {
		t.Fatalf("rows=%d, want 2", len(rows))
	}
	aligned := rows[0]
	if aligned.Key != "task:7" || aligned.Base.Missing || aligned.Cand.Missing {
		t.Fatalf("task 7 应两侧对齐: %+v", aligned)
	}
	if !aligned.Delta.Passed {
		t.Fatal("failed→passed 应标记转绿")
	}
	if aligned.Delta.WallMS == nil || *aligned.Delta.WallMS != -600 {
		t.Fatalf("wall delta=%v, want -600", aligned.Delta.WallMS)
	}
	if aligned.Delta.InputTokens == nil || *aligned.Delta.InputTokens != -6 {
		t.Fatalf("input delta=%v, want -6", aligned.Delta.InputTokens)
	}

	onlyCand := rows[1]
	if onlyCand.Key != "task:8" || !onlyCand.Base.Missing || onlyCand.Cand.Missing {
		t.Fatalf("task 8 的 base 应为 missing: %+v", onlyCand)
	}
	if onlyCand.Delta.WallMS != nil || onlyCand.Delta.InputTokens != nil {
		t.Fatal("缺一侧时耗时与 token delta 不可比，应为 null")
	}
	raw, err := json.Marshal(onlyCand.Base)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"missing":true}` {
		t.Fatalf("缺失侧序列化 = %s, want {\"missing\":true}", raw)
	}
}

// direct_cli 无账本：两侧 token 均为 nil，delta 必须是 null 而不是 0。
func TestCompareMetricsTokenDeltaNil(t *testing.T) {
	base := &db.EvaluationMetrics{TokenStatus: "unavailable", Items: []db.EvaluationItemMetrics{
		{ItemID: 1, SourceTaskID: int64Ptr(1), Status: "failed"},
	}}
	cand := &db.EvaluationMetrics{TokenStatus: "unavailable", Items: []db.EvaluationItemMetrics{
		{ItemID: 2, SourceTaskID: int64Ptr(1), Status: "failed"},
	}}
	rows := compareMetrics(base, cand)
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	if rows[0].Delta.InputTokens != nil || rows[0].Delta.OutputTokens != nil {
		t.Fatal("无账本时 token delta 应为 nil")
	}
	if rows[0].Delta.Passed {
		t.Fatal("两侧都 failed 不是转绿")
	}
	if rows[0].Base.InputTokens != nil || rows[0].Cand.OutputTokens != nil {
		t.Fatal("无账本时两侧 token 应为 nil")
	}
}

// 两侧都没有 source_task_id 时按 item:<id> 命名，不同批次不会误对齐。
func TestCompareMetricsKeyWithoutSourceTask(t *testing.T) {
	base := &db.EvaluationMetrics{Items: []db.EvaluationItemMetrics{{ItemID: 11, Status: "failed"}}}
	cand := &db.EvaluationMetrics{Items: []db.EvaluationItemMetrics{{ItemID: 22, Status: "passed"}}}
	rows := compareMetrics(base, cand)
	if len(rows) != 2 {
		t.Fatalf("rows=%d, want 2", len(rows))
	}
	if rows[0].Key != "item:11" || rows[1].Key != "item:22" {
		t.Fatalf("keys=%s/%s", rows[0].Key, rows[1].Key)
	}
	if !rows[0].Cand.Missing || !rows[1].Base.Missing {
		t.Fatal("缺 source_task_id 的题项无法跨批对齐")
	}
}

// 指标 DTO 走线上 snake_case；跨 owner 与不存在统一 404。
func TestEvaluationMetricsRouteSnakeCase(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	owner, ownerTok := seedMetricsOwner(t, s)
	templateID := seedEvaluationTemplate(t, s, "flag{metrics}")
	connID := seedEvaluationConnection(t, s, "echo hi")
	batchID := seedMetricsBatch(t, s, owner.ID, connID, templateID)

	if _, err := s.m.pg.Exec(`UPDATE evaluation_batches SET started_at=now()-interval '10 seconds',ended_at=now() WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	_, otherTok := seedMetricsOwner(t, s)
	path := "/api/ctf/evaluations/" + intToStr(batchID) + "/metrics"

	rec := metricsAPICall(t, s, ownerTok, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner metrics: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"elapsed_ms":10000`) {
		t.Fatal("missing elapsed duration")
	}
	for _, key := range []string{`"batch_id"`, `"strategy"`, `"token_status"`, `"items"`, `"source_task_id"`, `"input_tokens"`, `"items_by_status"`} {
		if !strings.Contains(body, key) {
			t.Fatalf("响应缺少 %s: %s", key, body)
		}
	}
	for _, leaked := range []string{`"BatchID"`, `"TokenStatus"`, `"SourceTaskID"`, `"ItemsByStatus"`} {
		if strings.Contains(body, leaked) {
			t.Fatalf("响应泄露 Go 字段名 %s: %s", leaked, body)
		}
	}
	var dto struct {
		BatchID     int64  `json:"batch_id"`
		TokenStatus string `json:"token_status"`
		Items       []struct {
			SourceTaskID *int64 `json:"source_task_id"`
			InputTokens  *int64 `json:"input_tokens"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.BatchID != batchID || dto.TokenStatus != "unavailable" || len(dto.Items) != 1 {
		t.Fatalf("metrics dto=%+v", dto)
	}
	if dto.Items[0].SourceTaskID == nil || *dto.Items[0].SourceTaskID != templateID {
		t.Fatalf("source_task_id=%v", dto.Items[0].SourceTaskID)
	}
	if dto.Items[0].InputTokens != nil {
		t.Fatal("direct_cli 的 input_tokens 必须为 null")
	}

	if _, err := s.m.pg.Exec(`UPDATE evaluation_batches SET strategy='planner_worker' WHERE id=$1`, batchID); err != nil {
		t.Fatal(err)
	}
	empty := metricsAPICall(t, s, ownerTok, http.MethodGet, path, nil)
	var view db.EvaluationMetrics
	if err := json.Unmarshal(empty.Body.Bytes(), &view); err != nil || view.Calls == nil || view.Calls.Measured != 0 || view.Totals.InputTokens != nil || len(view.Items) != 1 || view.Items[0].InputTokens != nil {
		t.Fatalf("empty ledger must not imply measured zero: %+v %v", view, err)
	}

	if rec := metricsAPICall(t, s, otherTok, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("跨 owner 应 404，got %d", rec.Code)
	}
	missing := "/api/ctf/evaluations/" + intToStr(1<<62) + "/metrics"
	if rec := metricsAPICall(t, s, ownerTok, http.MethodGet, missing, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的批次应 404，got %d", rec.Code)
	}
}

// preflight 逐题复用快照判据：合格返回 ok，不合格带原因。
func TestPreflightEvaluationItems(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	templateID := seedEvaluationTemplate(t, s, "flag{preflight}")
	_, tok := seedMetricsOwner(t, s)
	missingID := int64(1 << 62)

	rec := metricsAPICall(t, s, tok, http.MethodPost, "/api/ctf/evaluations/preflight",
		map[string]any{"task_ids": []int64{templateID, missingID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("preflight: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Items []struct {
			TaskID int64  `json:"task_id"`
			OK     bool   `json:"ok"`
			Reason string `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 {
		t.Fatalf("items=%d", len(out.Items))
	}
	if out.Items[0].TaskID != templateID || !out.Items[0].OK || out.Items[0].Reason != "" {
		t.Fatalf("合格题: %+v", out.Items[0])
	}
	if out.Items[1].TaskID != missingID || out.Items[1].OK || out.Items[1].Reason == "" {
		t.Fatalf("不存在题应带原因: %+v", out.Items[1])
	}

	if rec := metricsAPICall(t, s, tok, http.MethodPost, "/api/ctf/evaluations/preflight",
		map[string]any{"task_ids": []int64{}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("空 task_ids 应 400，got %d", rec.Code)
	}
	many := make([]int64, 51)
	if rec := metricsAPICall(t, s, tok, http.MethodPost, "/api/ctf/evaluations/preflight",
		map[string]any{"task_ids": many}); rec.Code != http.StatusBadRequest {
		t.Fatalf("超过 50 道应 400，got %d", rec.Code)
	}
}

// compare 路由：同语料对齐、缺题单列、跨 owner 404。
func TestCompareMetricsRouteOwnerAndRows(t *testing.T) {
	s, _ := newCTFTestServer(t)
	if err := s.m.pg.SetSetting("agent_platforms.enabled", "1"); err != nil {
		t.Fatal(err)
	}
	templateA := seedEvaluationTemplate(t, s, "flag{compare-a}")
	templateB := seedEvaluationTemplate(t, s, "flag{compare-b}")
	connID := seedEvaluationConnection(t, s, "echo hi")
	owner, tok := seedMetricsOwner(t, s)
	snapA, err := s.buildEvaluationSnapshot(templateA)
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := s.buildEvaluationSnapshot(templateB)
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: owner.ID, Title: "base", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA},
	})
	if err != nil {
		t.Fatal(err)
	}
	candID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: owner.ID, Title: "cand", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA, snapB},
	})
	if err != nil {
		t.Fatal(err)
	}

	path := "/api/ctf/evaluations/compare?base=" + intToStr(baseID) + "&cand=" + intToStr(candID)
	rec := metricsAPICall(t, s, tok, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("compare: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `{"missing":true}`) {
		t.Fatalf("缺题应标 missing: %s", body)
	}
	if !strings.Contains(body, `"input_tokens":null`) {
		t.Fatalf("direct_cli 的 token delta 应为 null: %s", body)
	}
	var out struct {
		Rows []struct {
			Key  string `json:"key"`
			Base struct {
				Missing bool `json:"missing"`
			} `json:"base"`
			Cand struct {
				Missing bool `json:"missing"`
			} `json:"cand"`
			Delta struct {
				Passed      bool   `json:"passed"`
				WallMS      *int64 `json:"wall_ms"`
				InputTokens *int64 `json:"input_tokens"`
			} `json:"delta"`
		} `json:"rows"`
		Totals struct {
			Items  int `json:"items"`
			Passed int `json:"passed"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Rows) != 2 {
		t.Fatalf("rows=%d, want 2: %s", len(out.Rows), body)
	}
	if out.Rows[0].Key != taskKey(templateA) || out.Rows[0].Base.Missing || out.Rows[0].Cand.Missing {
		t.Fatalf("同题应两侧对齐: %+v", out.Rows[0])
	}
	if out.Rows[1].Key != taskKey(templateB) || !out.Rows[1].Base.Missing || out.Rows[1].Cand.Missing {
		t.Fatalf("仅 cand 有的题 base 应为 missing: %+v", out.Rows[1])
	}
	if out.Rows[1].Delta.WallMS != nil || out.Rows[1].Delta.InputTokens != nil {
		t.Fatal("缺一侧的 delta 应为 null")
	}
	if out.Totals.Items != 1 || out.Totals.Passed != 0 {
		t.Fatalf("totals=%+v", out.Totals)
	}

	// 跨 owner：cand 属于另一个 owner，统一 404。
	other, _ := seedMetricsOwner(t, s)
	otherBatch, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: other.ID, Title: "other", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA},
	})
	if err != nil {
		t.Fatal(err)
	}
	cross := "/api/ctf/evaluations/compare?base=" + intToStr(baseID) + "&cand=" + intToStr(otherBatch)
	if rec := metricsAPICall(t, s, tok, http.MethodGet, cross, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("跨 owner 应 404，got %d %s", rec.Code, rec.Body.String())
	}

	if rec := metricsAPICall(t, s, tok, http.MethodGet, "/api/ctf/evaluations/compare?base="+intToStr(baseID), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 cand 应 400，got %d", rec.Code)
	}
	if rec := metricsAPICall(t, s, tok, http.MethodGet, "/api/ctf/evaluations/compare?base=x&cand=y", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 id 应 400，got %d", rec.Code)
	}
}

func metricsAPICall(t *testing.T, s *Server, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequest(method, path, bytes.NewReader(encoded))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func taskKey(id int64) string { return "task:" + intToStr(id) }

func intToStr(n int64) string { return strconv.FormatInt(n, 10) }

// seedMetricsOwner 自建 owner 并签发 token：共享测试库里 id=1 的角色可能被
// 其他用例改动，硬编码依赖会让本组用例在串行全包下误报。
func seedMetricsOwner(t *testing.T, s *Server) (*db.User, string) {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: "metrics-owner-" + serverUniqueSuffix(), DisplayName: "metrics owner", Role: db.RoleOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return u, tok
}

// seedMetricsBatch 用模板快照按指定 owner 建批次。
func seedMetricsBatch(t *testing.T, s *Server, ownerID, connID int64, templateIDs ...int64) int64 {
	t.Helper()
	snaps := make([]db.EvaluationItemSnapshot, 0, len(templateIDs))
	for _, id := range templateIDs {
		snap, err := s.buildEvaluationSnapshot(id)
		if err != nil {
			t.Fatalf("快照构建失败: %v", err)
		}
		snaps = append(snaps, snap)
	}
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: ownerID, Title: "metrics", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: snaps,
	})
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return batchID
}
