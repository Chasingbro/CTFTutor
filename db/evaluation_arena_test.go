package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestCreateArenaBatchWindowGate 直接验证 arena 批次建批的窗口判定：剩余窗口
// 装不下一次尝试、或 attempt 未声明 expires_at 时批次落 blocked 并把原因写进
// block_reason；窗口充足落 pending；attempt 已关闭直接报错。测试库独立。
func TestCreateArenaBatchWindowGate(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	accountID := arenaTestAccount(t, d)
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('arena-batch-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatalf("建 owner: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM users WHERE id=$1`, ownerID) })

	expires := time.Now().UTC().Add(time.Hour)
	attempt, err := d.InsertAttempt(ArenaAttempt{
		AccountID: accountID, CompetitionID: "comp-gate", AttemptRef: "att-gate",
		AccessRaw: json.RawMessage(`{}`), ExpiresAt: &expires,
	})
	if err != nil {
		t.Fatalf("建 attempt: %v", err)
	}
	newBatch := func(timeout, budget int) (int64, error) {
		return d.CreateEvaluationBatch(CreateEvaluationBatchReq{
			OwnerID: ownerID, Title: "arena-window", ConnectionID: 0,
			RuntimeKind: RuntimeKindArena, MaxConcurrency: 1, MaxAttempts: 1,
			AttemptTimeoutSeconds: timeout, BatchSeconds: budget,
			ArenaAttemptID: attempt.ID,
			Items:          []EvaluationItemSnapshot{{Name: "ch-1"}},
		})
	}

	// 窗口充足：pending，且 attempt 关联落库。
	id, err := newBatch(600, 3600)
	if err != nil {
		t.Fatalf("窗口充足建批: %v", err)
	}
	batch, err := d.EvaluationBatchByID(id)
	if err != nil || batch.Status != "pending" || batch.BlockReason != "" {
		t.Fatalf("窗口充足批次 = %+v, %v", batch, err)
	}
	if batch.ArenaAttemptID == nil || *batch.ArenaAttemptID != attempt.ID {
		t.Fatalf("arena_attempt_id = %v, want %d", batch.ArenaAttemptID, attempt.ID)
	}
	if batch.ConnectionID != nil {
		t.Fatalf("arena 批次不应绑定 CLI 连接: %v", *batch.ConnectionID)
	}

	// 剩余窗口小于单次尝试时限：blocked，原因写明剩余窗口。
	if _, err := d.Exec(`UPDATE arena_attempts SET expires_at=now()+interval '30 seconds' WHERE id=$1`,
		attempt.ID); err != nil {
		t.Fatal(err)
	}
	id, err = newBatch(120, 600)
	if err != nil {
		t.Fatalf("窗口不足建批: %v", err)
	}
	batch, err = d.EvaluationBatchByID(id)
	if err != nil || batch.Status != "blocked" {
		t.Fatalf("窗口不足批次 = %+v, %v", batch, err)
	}
	if !strings.Contains(batch.BlockReason, "剩余窗口") || !strings.Contains(batch.BlockReason, "120") {
		t.Fatalf("block_reason 未写明剩余窗口: %q", batch.BlockReason)
	}

	// expires_at 缺失：窗口不可验证，同样阻断。
	if _, err := d.Exec(`UPDATE arena_attempts SET expires_at=NULL WHERE id=$1`, attempt.ID); err != nil {
		t.Fatal(err)
	}
	id, err = newBatch(120, 600)
	if err != nil {
		t.Fatalf("缺 expires_at 建批: %v", err)
	}
	batch, err = d.EvaluationBatchByID(id)
	if err != nil || batch.Status != "blocked" || !strings.Contains(batch.BlockReason, "未声明 expires_at") {
		t.Fatalf("缺 expires_at 批次 = %+v, %v", batch, err)
	}

	// attempt 关闭后不再允许建批。
	if _, err := d.CloseAttempt(attempt.ID); err != nil {
		t.Fatalf("close attempt: %v", err)
	}
	if _, err := newBatch(60, 600); err == nil {
		t.Fatal("closed attempt 仍建出批次")
	} else if !strings.Contains(err.Error(), "已关闭") {
		t.Fatalf("closed attempt 建批错误 = %v", err)
	}

	if _, err := d.Exec(`DELETE FROM evaluation_batches WHERE owner_id=$1`, ownerID); err != nil {
		t.Errorf("清理批次: %v", err)
	}
}

// TestEvaluationMetricsSurfacesArenaReport 验证 report 归一见诸既有指标口径：
// arena 段随批次返回，token 标记 unavailable（平台侧调用不进本机账本）。
func TestEvaluationMetricsSurfacesArenaReport(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('arena-metrics-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatalf("建 owner: %v", err)
	}
	batchID, err := d.CreateEvaluationBatch(CreateEvaluationBatchReq{
		OwnerID: ownerID, Title: "arena-metrics", RuntimeKind: RuntimeKindArena,
		MaxConcurrency: 1, MaxAttempts: 1, AttemptTimeoutSeconds: 60, BatchSeconds: 600,
		Items: []EvaluationItemSnapshot{{Name: "ch-1"}},
	})
	if err != nil {
		t.Fatalf("建批: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM evaluation_batches WHERE owner_id=$1`, ownerID) })

	// 未拉到 report 时 arena 段为 nil：没有成绩与成绩全 0 必须可区分。
	m, err := d.EvaluationMetrics(batchID)
	if err != nil {
		t.Fatalf("读指标: %v", err)
	}
	if m.Arena != nil {
		t.Fatalf("未拉 report 时 arena = %+v, want nil", m.Arena)
	}
	if m.RuntimeKind != RuntimeKindArena || m.TokenStatus != "unavailable" {
		t.Fatalf("指标口径 = kind=%q token=%q", m.RuntimeKind, m.TokenStatus)
	}

	report := []byte(`{"score":300,"max_score":500,"solved":1,"total":2,
		"challenges":[{"challenge_id":"ch-1","name":"web","solved":true,"points":300}]}`)
	if err := d.SetEvaluationArenaReport(batchID, report); err != nil {
		t.Fatalf("落 report: %v", err)
	}
	m, err = d.EvaluationMetrics(batchID)
	if err != nil || m.Arena == nil {
		t.Fatalf("report 未进指标: %+v, %v", m, err)
	}
	if m.Arena.Score != 300 || m.Arena.MaxScore != 500 || m.Arena.Solved != 1 || m.Arena.Total != 2 {
		t.Fatalf("arena 指标 = %+v", *m.Arena)
	}
	if len(m.Arena.Challenges) != 1 || m.Arena.Challenges[0].ChallengeID != "ch-1" || m.Arena.Challenges[0].Points != 300 {
		t.Fatalf("arena 单题指标 = %+v", m.Arena.Challenges)
	}
}
