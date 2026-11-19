package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// seedEvaluationTemplate 建一道可入批的本地题：solve + 自动验证 + flag checkpoint。
func seedEvaluationTemplate(t *testing.T, s *Server, flag string) int64 {
	t.Helper()
	taskID := mustParseInt64(seedChallenge(t, s, seedOpts{Mode: "solve"}))
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatal(err)
	}
	card.VerifyMode = verifyModeAuto
	if err := s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, nil); err != nil {
		t.Fatal(err)
	}
	cps := []db.Checkpoint{{ID: "flag", Title: "flag", Probe: probeJSON(map[string]any{
		"id": "flag", "type": probe.TypeFlagMatch, "spec": map[string]any{"expected_sha256": dispatchFlagSHA(flag)},
	})}}
	if err := s.m.pg.ReplaceCheckpoints(taskID, cps); err != nil {
		t.Fatal(err)
	}
	return taskID
}

// seedEvaluationConnection 直接落一条 claude-cli 连接（跳过 LookPath 探活）。
func seedEvaluationConnection(t *testing.T, s *Server, command string) int64 {
	t.Helper()
	var id int64
	if err := s.m.pg.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, base_url, command, status)
		VALUES ($1,'claude-cli','',$2,'unverified') RETURNING id`, "eval-"+serverUniqueSuffix(), command).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedBatchWithSnapshot(t *testing.T, s *Server, templateID, connID int64, requestID string) int64 {
	t.Helper()
	snap, err := s.buildEvaluationSnapshot(templateID)
	if err != nil {
		t.Fatalf("快照构建失败: %v", err)
	}
	id, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "eval", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		RequestID: requestID, Items: []db.EvaluationItemSnapshot{snap},
	})
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return id
}

// 快照冻结：模板后来改动不影响已建批次；幂等键重放返回同一批次。
func TestEvaluationSnapshotFrozenAndIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{snapshot-frozen}"
	templateID := seedEvaluationTemplate(t, s, flag)
	connID := seedEvaluationConnection(t, s, "echo hi")

	first := seedBatchWithSnapshot(t, s, templateID, connID, "req-1")
	second := seedBatchWithSnapshot(t, s, templateID, connID, "req-1")
	if first != second {
		t.Fatalf("幂等键重放应返回同一批次: %d vs %d", first, second)
	}

	itemsBefore, err := s.m.pg.ListBatchItems(first)
	if err != nil || len(itemsBefore) != 1 {
		t.Fatalf("items=%v err=%v", itemsBefore, err)
	}
	// 模板改 checkpoint 后，快照与批次题项都不应变化。
	if err := s.m.pg.ReplaceCheckpoints(templateID, []db.Checkpoint{{
		ID: "flag", Title: "changed", Probe: probeJSON(map[string]any{"id": "flag", "type": probe.TypeFlagMatch,
			"spec": map[string]any{"expected_sha256": dispatchFlagSHA("flag{other}")}}),
	}}); err != nil {
		t.Fatal(err)
	}
	itemsAfter, _ := s.m.pg.ListBatchItems(first)
	if itemsAfter[0].SnapshotSHA256 != itemsBefore[0].SnapshotSHA256 {
		t.Fatal("模板改动影响了已建批次的快照")
	}
}

// 模板已解出不能带动新尝试：新尝试必须自己提交并通过确定性探针。
func TestEvaluationAttemptDoesNotBorrowTemplateEvidence(t *testing.T) {
	s, _ := newCTFTestServer(t)
	const flag = "flag{attempt-isolated}"
	templateID := seedEvaluationTemplate(t, s, flag)
	connID := seedEvaluationConnection(t, s, writeCLIHelper(t, `time.Sleep(30 * time.Second)`))
	batchID := seedBatchWithSnapshot(t, s, templateID, connID, "")

	// 模板先自行解出：其会话/账本证据不得被新尝试继承。
	templateSess, err := s.m.pg.CreateAgentSession(connID, templateID, "cli", "template", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	templateAgent, _ := s.m.pg.AgentSessionByID(templateSess)
	task, _ := s.ahTaskForProbe(templateID)
	cps, _ := s.m.pg.ListCheckpoints(templateID)
	if !s.judgeFlagCandidate(templateAgent, task, cps, flag).Matched {
		t.Fatal("模板 fixture 应解出")
	}

	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetEvaluationBatchStatus(batchID, "pending", ""); err != nil {
		t.Fatal(err)
	}
	_ = batch
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))

	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "running" {
		t.Fatalf("题项应进入 running，got %s", items[0].Status)
	}
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if len(attempts) != 1 || attempts[0].TaskID == nil || *attempts[0].TaskID == templateID {
		t.Fatalf("新尝试必须使用独立任务: %+v", attempts)
	}
	// 新任务此时没有 flag 证据，不能因为模板解出就算通过。
	freshTask, _ := s.m.pg.GetTask(*attempts[0].TaskID)
	if freshTask.Status == "done" {
		t.Fatal("新尝试任务不得继承模板完成态")
	}
	if won, _ := s.m.pg.FinishEvaluationAttempt(attempts[0].ID, "failed", "test_cleanup"); !won {
		t.Fatal("清理尝试失败")
	}
	s.cliSup().Cancel(*attempts[0].SessionID)
}

func mustReloadBatch(t *testing.T, s *Server, id int64) db.EvaluationBatch {
	t.Helper()
	b, err := s.m.pg.EvaluationBatchByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 并发上限与取消：取消后不再派发新尝试，在途尝试落 canceled。
func TestEvaluationCancelStopsDispatch(t *testing.T) {
	s, _ := newCTFTestServer(t)
	templateA := seedEvaluationTemplate(t, s, "flag{a}")
	templateB := seedEvaluationTemplate(t, s, "flag{b}")
	connID := seedEvaluationConnection(t, s, writeCLIHelper(t, `time.Sleep(30 * time.Second)`))
	snapA, err := s.buildEvaluationSnapshot(templateA)
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := s.buildEvaluationSnapshot(templateB)
	if err != nil {
		t.Fatal(err)
	}
	batchID, err := s.m.pg.CreateEvaluationBatch(db.CreateEvaluationBatchReq{
		OwnerID: 1, Title: "cancel", ConnectionID: connID, RuntimeKind: "claude",
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 120, BatchSeconds: 600,
		Items: []db.EvaluationItemSnapshot{snapA, snapB},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))
	running, _ := s.m.pg.RunningAttemptsForBatch(batchID)
	if len(running) != 1 {
		t.Fatalf("并发上限 1，实际在途 %d", len(running))
	}

	s.cancelRunningAttempts(batchID)
	if err := s.m.pg.SetEvaluationBatchStatus(batchID, "canceled", "user_canceled"); err != nil {
		t.Fatal(err)
	}
	items, _ := s.m.pg.ListBatchItems(batchID)
	if items[0].Status != "canceled" || items[1].Status != "pending" {
		t.Fatalf("取消后题项状态 = %s/%s，第二项不应被派发", items[0].Status, items[1].Status)
	}
	// 再推进也不应产生新尝试。
	s.advanceEvaluation(mustReloadBatch(t, s, batchID))
	attempts, _ := s.m.pg.ListBatchAttempts(batchID)
	if len(attempts) != 1 {
		t.Fatalf("取消后仍派发了新尝试: %d", len(attempts))
	}
}

// 汇总口径：分母是冻结题数，已解题按题项去重，尝试数单列。
func TestEvaluationSummary(t *testing.T) {
	items := []db.EvaluationItem{{Status: "passed"}, {Status: "failed"}, {Status: "pending"}}
	attempts := []db.EvaluationAttempt{{Status: "passed"}, {Status: "failed"}, {Status: "failed"}}
	out := evaluationSummary(items, attempts)
	if out["total_items"] != 3 || out["passed_items"] != 1 || out["attempts"] != 3 {
		t.Fatalf("summary=%v", out)
	}
	raw, _ := json.Marshal(out)
	if !json.Valid(raw) {
		t.Fatal("summary 不可序列化")
	}
	_ = fmt.Sprint(raw)
}
