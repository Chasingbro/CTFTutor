package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func workerFenceTaskID(t *testing.T, d *DB, expID int64) int64 {
	t.Helper()
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	return taskID
}

// record_finding：幂等 + 代次 fencing + yields 边 + findings 行。
func TestRecordWorkerFindingIdempotentAndFenced(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := WorkerFindingRequest{
		SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, Generation: 1,
		OperationID: "finding-op-1", VulnClass: "web", Name: "登录处注入", Severity: "high",
		Summary: "登录表单存在 SQL 注入", Evidence: "' OR 1=1--",
	}
	first, err := d.RecordWorkerFinding(ctx, req)
	if err != nil {
		t.Fatalf("record finding: %v", err)
	}
	if first.FindingID == 0 || first.NodeID == 0 || first.FlagMatched {
		t.Fatalf("unexpected result: %+v", first)
	}
	second, err := d.RecordWorkerFinding(ctx, req)
	if err != nil || second.FindingID != first.FindingID || second.NodeID != first.NodeID {
		t.Fatalf("同 operation_id 同正文必须返回原结果: %+v %v", second, err)
	}
	conflict := req
	conflict.Summary = "另一条结论"
	if _, err := d.RecordWorkerFinding(ctx, conflict); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("同 operation_id 异正文必须冲突, got %v", err)
	}
	stale := req
	stale.OperationID = "finding-op-2"
	stale.Generation = 99
	if _, err := d.RecordWorkerFinding(ctx, stale); !errors.Is(err, ErrStaleAssignment) {
		t.Fatalf("旧代次必须拒绝, got %v", err)
	}
	var edges int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE src_id=$1 AND rel='yields' AND dst_id=$2`,
		intentID, first.NodeID).Scan(&edges); err != nil || edges != 1 {
		t.Fatalf("finding 必须挂到意图 (yields): %d %v", edges, err)
	}
	taskID := workerFenceTaskID(t, d, expID)
	var name string
	if err := d.QueryRow(`SELECT name FROM findings WHERE id=$1 AND task_id=$2`, first.FindingID, taskID).Scan(&name); err != nil || name != req.Name {
		t.Fatalf("findings 行必须落在本题: %q %v", name, err)
	}
	// 缺少 name/summary 拒绝。
	empty := req
	empty.OperationID = "finding-op-3"
	empty.Name, empty.Summary = "", ""
	if _, err := d.RecordWorkerFinding(ctx, empty); !errors.Is(err, ErrWorkerInputInvalid) {
		t.Fatalf("空 finding 必须拒绝, got %v", err)
	}
}

// record_assets：幂等 + 领取代次 fencing + 不写 task_scope。
func TestRecordWorkerAssetsIdempotentAndNoScope(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	taskID := workerFenceTaskID(t, d, expID)
	scopeBefore := countTaskScope(t, d, taskID)
	req := WorkerAssetsRequest{
		SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, Generation: 1,
		OperationID: "assets-op-1",
		Assets: []WorkerAssetInput{
			{Type: "ip", IP: "10.20.30.40", OpenPorts: []PortService{{Port: 80, Service: "http"}}},
			{Type: "ip", IP: "10.20.30.41"},
		},
	}
	first, err := d.RecordWorkerAssets(ctx, req)
	if err != nil {
		t.Fatalf("record assets: %v", err)
	}
	if len(first) != 2 || first[0].ID == 0 || first[1].ID == 0 {
		t.Fatalf("unexpected result: %+v", first)
	}
	second, err := d.RecordWorkerAssets(ctx, req)
	if err != nil || len(second) != 2 || second[0].ID != first[0].ID || second[1].ID != first[1].ID {
		t.Fatalf("同 operation_id 同正文必须返回原结果: %+v %v", second, err)
	}
	if got := countTaskScope(t, d, taskID); got != scopeBefore {
		t.Fatalf("record_assets 不得写 task_scope: before=%d after=%d", scopeBefore, got)
	}
	var linked int
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE id=ANY($1::bigint[]) AND task_ids @> ARRAY[$2::bigint]`,
		[]int64{first[0].ID, first[1].ID}, taskID).Scan(&linked); err != nil || linked != 2 {
		t.Fatalf("资产必须关联本题: %d %v", linked, err)
	}
	// 闸门/未知类型/旧代次拒绝。
	badType := req
	badType.OperationID = "assets-op-2"
	badType.Assets = []WorkerAssetInput{{Type: "bogus"}}
	if _, err := d.RecordWorkerAssets(ctx, badType); !errors.Is(err, ErrWorkerInputInvalid) {
		t.Fatalf("未知资产类型必须拒绝, got %v", err)
	}
	stale := req
	stale.OperationID = "assets-op-3"
	stale.Generation = 42
	if _, err := d.RecordWorkerAssets(ctx, stale); !errors.Is(err, ErrStaleAssignment) {
		t.Fatalf("旧代次必须拒绝, got %v", err)
	}
}

func countTaskScope(t *testing.T, d *DB, taskID int64) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM task_scope WHERE task_id=$1`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// get_work_context：意图锚定资产 + fact/finding 分页，默认 20、最大 100、≤256KiB。
func TestWorkContextPagePaginationAndLimits(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	es := d.Exploration(expID)
	assetID, err := d.Assets().UpsertIP(UpsertIPReq{IP: "10.77.0.9", OpenPorts: []PortService{{Port: 22, Service: "ssh"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Anchor(intentID, assetID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		if _, err := es.AddNode(KindFact, map[string]any{"summary": fmt.Sprintf("fact-%02d", i)}, 0, "confirmed", "worker", nil); err != nil {
			t.Fatal(err)
		}
	}

	page, err := d.WorkContextPage(ctx, sessID, 1, intentID, 0, 1, "", 0)
	if err != nil {
		t.Fatalf("work context: %v", err)
	}
	if got := len(page.Assets) + len(page.Facts); got != workerPageLimitDefault {
		t.Fatalf("默认页大小应为 %d 条（资产+事实合计）, got %d", workerPageLimitDefault, got)
	}
	if !page.HasMore || page.NextCursor == "" {
		t.Fatalf("还有剩余时必须给游标: %+v", page)
	}
	if len(page.Assets) != 1 || page.Assets[0].ID != assetID {
		t.Fatalf("意图锚定资产必须出现在上下文: %+v", page.Assets)
	}
	if page.Intent.ID != intentID || page.UntrustedNotice == "" || !page.Facts[0].Untrusted {
		t.Fatalf("意图与不可信标记缺失: %+v", page)
	}

	seen := map[int64]bool{}
	var last int64
	for _, f := range page.Facts {
		seen[f.NodeID] = true
		last = f.NodeID
	}
	next, err := d.WorkContextPage(ctx, sessID, 1, intentID, 0, 1, page.NextCursor, 0)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(next.Facts) == 0 {
		t.Fatalf("第二页必须继续返回 fact")
	}
	for _, f := range next.Facts {
		if seen[f.NodeID] || f.NodeID <= last {
			t.Fatalf("分页必须单调且不重复: id=%d last=%d", f.NodeID, last)
		}
	}

	// 上限夹逼：请求 1000 条也不会超过 100（这里只剩 6+1 条，验证非法值回落）。
	tiny, err := d.WorkContextPage(ctx, sessID, 1, intentID, 0, 1, "", -3)
	if err != nil || len(tiny.Assets)+len(tiny.Facts) != workerPageLimitDefault {
		t.Fatalf("非正 limit 应回落到默认值: %d %v", len(tiny.Facts), err)
	}
}

// get_work_context 单次响应不超过 256 KiB。
func TestWorkContextPageRespectsByteBudget(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	big := strings.Repeat("A", workerBodyLimitBytes)
	for i := 0; i < 6; i++ {
		if _, err := d.Exploration(expID).AddNode(KindFact, map[string]any{"summary": big}, 0, "confirmed", "worker", nil); err != nil {
			t.Fatal(err)
		}
	}
	page, err := d.WorkContextPage(ctx, sessID, 1, intentID, 0, 1, "", 100)
	if err != nil {
		t.Fatalf("work context: %v", err)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > workerPageBudgetBytes {
		t.Fatalf("响应超过 256KiB: %d bytes", len(raw))
	}
	if len(page.Facts) >= 7 || !page.HasMore {
		t.Fatalf("超预算时必须截断并给游标: facts=%d has_more=%v", len(page.Facts), page.HasMore)
	}
}

// list_assets 只返回本题 task_scope 归属内的资产；跨题意图/finding 一律拒绝。
func TestWorkerQueriesStayInsideTask(t *testing.T) {
	d, sessID, expID, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	taskID := workerFenceTaskID(t, d, expID)
	if _, err := d.Assets().AddAgentScope(taskID, "cidr", "10.9.0.0/24", "test scope", "manual"); err != nil {
		t.Fatal(err)
	}
	inScope, err := d.Assets().UpsertIP(UpsertIPReq{IP: "10.9.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	outScope, err := d.Assets().UpsertIP(UpsertIPReq{IP: "10.9.1.5"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := d.ListWorkerAssets(ctx, sessID, 1, 0, 0)
	if err != nil {
		t.Fatalf("list assets: %v", err)
	}
	found := map[int64]bool{}
	for _, a := range page.Assets {
		found[a.ID] = true
	}
	if !found[inScope] {
		t.Fatalf("范围内资产必须可见: %+v", page.Assets)
	}
	if found[outScope] {
		t.Fatalf("范围外资产不得出现（不扩 scope、不查全公司）: %+v", page.Assets)
	}

	// 跨题意图。
	other, err := d.CreateTask("other task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	otherIntent, err := d.Exploration(other.ExplorationID).AddIntent(map[string]any{"summary": "other"}, 0, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.WorkContextPage(ctx, sessID, 1, otherIntent, 0, 1, "", 0); !errors.Is(err, ErrStaleAssignment) {
		t.Fatalf("跨题意图必须拒绝, got %v", err)
	}

	// 跨题 finding。
	var otherFinding int64
	if err := d.QueryRow(`INSERT INTO findings(task_id, vulnclass, name, summary) VALUES($1,'web','x','y') RETURNING id`,
		other.ID).Scan(&otherFinding); err != nil {
		t.Fatal(err)
	}
	if _, err := d.WorkerFinding(ctx, sessID, 1, otherFinding); !errors.Is(err, ErrFindingNotFound) {
		t.Fatalf("跨题 finding 必须拒绝, got %v", err)
	}
}

// get_finding：本题摘要 + 证据引用，不含证据正文。
func TestWorkerFindingProjection(t *testing.T) {
	d, sessID, _, intentID := setupClaimFixture(t)
	if _, err := d.ClaimWork(ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, err := d.RecordWorkerFinding(ctx, WorkerFindingRequest{
		SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0, Generation: 1,
		OperationID: "detail-op-1", VulnClass: "web", Name: "RCE", Severity: "critical",
		Summary: "命令注入可执行任意命令", Evidence: "POST /run cmd=id 回显 uid=0",
	})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := d.WorkerFinding(ctx, sessID, 1, res.FindingID)
	if err != nil {
		t.Fatalf("get finding: %v", err)
	}
	if detail.Name != "RCE" || detail.Severity != "critical" || detail.NodeID != res.NodeID {
		t.Fatalf("摘要字段不符: %+v", detail)
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), "uid=0") {
		t.Fatalf("证据正文不得出现在 get_finding 投影: %s", raw)
	}
}
