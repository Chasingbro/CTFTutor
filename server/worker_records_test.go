package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/probe"
)

// setupWorkerCollab 建一个协作运行（可选 flag_match checkpoint），返回接入本题
// 探针裁决的服务、能力与已领取的意图。flag 为空时不定义 checkpoint。
func setupWorkerCollab(t *testing.T, flag string) (*Server, *CollabService, WorkerCapability, int64, *db.Task) {
	t.Helper()
	s, _ := newCTFTestServer(t)
	opts := seedOpts{Mode: "solve"}
	if flag != "" {
		opts.Card = db.ChallengeCard{Category: "web", FlagHash: flagSHA256(flag), FlagRegex: `flag\{[^}]+\}`}
		opts.Checkpoints = []db.Checkpoint{{
			ID: "flag", Title: "提交 flag", Weight: 1,
			Probe: probeJSON(map[string]any{"id": "flag", "type": probe.TypeFlagMatch,
				"spec": map[string]any{"expected_sha256": flagSHA256(flag)}}),
		}}
	}
	taskID := mustParseInt64(seedChallenge(t, s, opts))
	connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{
		Label: "collab-rec-" + serverUniqueSuffix(), AdapterKind: "custom-cli", Command: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID) })
	sessID, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{
		ConnID: connID, TaskID: taskID, Kind: "cli", RuntimeKind: "builtin_worker",
		Owner: "o", RequestID: "collab-rec-" + serverUniqueSuffix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.CreateCollaborativeRun(db.CollaborativeRun{SessionID: sessID, Strategy: db.StrategyPlannerWorker, WorkerLimit: 1}); err != nil {
		t.Fatal(err)
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		t.Fatalf("get task: %v", err)
	}
	intentID, err := s.m.pg.Exploration(task.ExplorationID).AddIntent(map[string]any{"summary": "探测登录处"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	svc := s.CollabService()
	cap := WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "o", Slot: 0, Deadline: time.Now().Add(time.Hour)}
	if _, err := svc.ClaimWork(cap, intentID, "claim-"+serverUniqueSuffix(), 0); err != nil {
		t.Fatalf("claim: %v", err)
	}
	return s, svc, cap, intentID, task
}

// flag 类 finding 在本题没有 flag_match checkpoint 时必须被拒绝。
func TestCollabRecordFindingRejectsFlagWithoutProbe(t *testing.T) {
	s, svc, cap, intentID, task := setupWorkerCollab(t, "")
	_, err := svc.RecordFinding(context.Background(), cap, intentID, 1, "op-flag-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "flag", Summary: "疑似 flag", Flag: "flag{no_probe}",
	})
	if !errors.Is(err, ErrFlagNotVerified) {
		t.Fatalf("无探针的 flag finding 必须拒绝, got %v", err)
	}
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1`, task.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("被拒的 flag finding 不得落库: %d %v", n, err)
	}
}

// flag 类 finding 必须服务端探针通过才接受；普通 finding 走幂等写入。
func TestCollabRecordFindingFlagUsesProbe(t *testing.T) {
	flag := "flag{collab_" + serverUniqueSuffix() + "}"
	s, svc, cap, intentID, task := setupWorkerCollab(t, flag)
	ctx := context.Background()

	wrong, err := svc.RecordFinding(ctx, cap, intentID, 1, "op-wrong-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "flag", Summary: "猜测", Flag: "flag{guess}",
	})
	if !errors.Is(err, ErrFlagNotVerified) || wrong != nil {
		t.Fatalf("错误 flag 必须拒绝, got %+v %v", wrong, err)
	}

	ok, err := svc.RecordFinding(ctx, cap, intentID, 1, "op-ok-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "flag", Severity: "critical", Summary: "登录处找到 flag", Flag: flag,
	})
	if err != nil || ok == nil || !ok.FlagMatched || ok.FindingID == 0 {
		t.Fatalf("正确 flag 必须接受: %+v %v", ok, err)
	}
	// 探针裁决是服务端事实：verified flag 已落库，且探针历史可查。
	card, _, _, err := s.m.pg.TaskChallengeMeta(task.ID)
	if err != nil || card.VerifiedFlag != flag {
		t.Fatalf("通过后必须记录 verified flag: %q %v", card.VerifiedFlag, err)
	}
	// 普通 finding 同样可写（无 flag）。
	plain, err := svc.RecordFinding(ctx, cap, intentID, 1, "op-plain-"+serverUniqueSuffix(), RecordFindingInput{
		VulnClass: "web", Name: "弱口令", Severity: "high", Summary: "admin/admin 可登录",
	})
	if err != nil || plain.FlagMatched {
		t.Fatalf("普通 finding 应直接接受: %+v %v", plain, err)
	}
	// 旧代次拒绝。
	if _, err := svc.RecordFinding(ctx, cap, intentID, 9, "op-stale-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "stale", Summary: "迟到写入",
	}); !errors.Is(err, db.ErrStaleAssignment) {
		t.Fatalf("旧代次必须拒绝, got %v", err)
	}
}

// 查询投影不得回显 expected flag、探针定义或证据正文。
func TestCollabQueryProjectionsHideProbeSecrets(t *testing.T) {
	flag := "flag{hidden_" + serverUniqueSuffix() + "}"
	s, svc, cap, intentID, task := setupWorkerCollab(t, flag)
	ctx := context.Background()
	res, err := svc.RecordFinding(ctx, cap, intentID, 1, "op-hide-"+serverUniqueSuffix(), RecordFindingInput{
		Name: "flag", Summary: "已定位 flag 位置", Flag: flag,
	})
	if err != nil {
		t.Fatalf("record flag finding: %v", err)
	}
	page, err := svc.GetWorkContext(ctx, cap, intentID, 1, "", 0)
	if err != nil {
		t.Fatalf("work context: %v", err)
	}
	detail, err := svc.GetFinding(ctx, cap, res.FindingID)
	if err != nil {
		t.Fatalf("get finding: %v", err)
	}
	for name, v := range map[string]any{"work_context": page, "finding": detail} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, secret := range []string{flag, flagSHA256(flag), "expected_sha256", `"pattern"`} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s 投影泄漏敏感字段 %q: %s", name, secret, text)
			}
		}
	}
	// 资产查询同样只在本题范围内。
	if _, err := svc.ListAssets(ctx, cap, 0, 0); err != nil {
		t.Fatalf("list assets: %v", err)
	}
	var findings int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1`, task.ID).Scan(&findings); err != nil || findings != 1 {
		t.Fatalf("只应有一条 flag finding: %d %v", findings, err)
	}
}
