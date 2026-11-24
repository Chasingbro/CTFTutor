package server

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

// 协作派题 planner 激活接线回归（修复计划 2026-11-24-fix-collaborative-planner-activation）。
// 既往 E2E 用手工 AddIntent 绕过自主 planner，从未覆盖「派题激活 planner」；本组测试
// 不手工种意图，验证 activateCollaborativePlanner bootstrap goal + fail-closed 拉起
// planner-only（取得规划租约、planner 真正跑模型轮），且不启宿主 worker。

// fresh 协作任务无 open goal；激活须 bootstrap goal + 取得规划租约 + planner 跑模型轮。
func TestCollaborativeActivationBootstrapsGoalAndPlanner(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	if open, _ := fx.task.Store.HasOpenGoal(); open {
		t.Fatal("precondition: fresh task must have no open goal")
	}
	var calls atomic.Int64
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	pl := agent.NewPlanner(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("规划完成，无新意图")}}, "end_turn", llm.Usage{}, nil
	}}, "test-planner", s.m.dir, tx, 10000, 1)
	pl.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return pl, nil })

	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	if err := s.activateCollaborativePlanner(taskID, card); err != nil {
		t.Fatalf("activate collaborative planner: %v", err)
	}
	if open, _ := fx.task.Store.HasOpenGoal(); !open {
		t.Fatal("activation must bootstrap an open goal")
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("planner must acquire the planning lease")
	}
	if !waitUntil(t, 5*time.Second, func() bool { return calls.Load() > 0 }) {
		t.Fatal("planner loop must run a model round after activation (not just acquire lease)")
	}
	if n := intentStateCount(t, s, fx.task.ExpID, "running"); n != 0 {
		t.Fatalf("host worker must not claim intents in planner_worker mode, got %d running", n)
	}
}

// 幂等：重复激活不双启（started 按 task 去重），仍只取得一份规划租约。
func TestCollaborativeActivationIdempotent(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	var calls atomic.Int64
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	pl := agent.NewPlanner(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{}, nil
	}}, "test-planner", s.m.dir, tx, 10000, 1)
	pl.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return pl, nil })
	taskID := mustParseInt64(fx.task.ID)
	card, _, _, _ := s.m.pg.TaskChallengeMeta(taskID)
	for i := 0; i < 3; i++ {
		if err := s.activateCollaborativePlanner(taskID, card); err != nil {
			t.Fatalf("activate #%d: %v", i, err)
		}
	}
	if !waitUntil(t, 5*time.Second, func() bool { return planningOwner(t, s, fx.sessID) != "" }) {
		t.Fatal("planner must acquire the planning lease")
	}
	if open, _ := fx.task.Store.HasOpenGoal(); !open {
		t.Fatal("goal must exist")
	}
	var goals int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='goal'`, fx.task.ExpID).Scan(&goals); err != nil {
		t.Fatal(err)
	}
	if goals != 1 {
		t.Fatalf("repeated activation must not duplicate the bootstrap goal, got %d", goals)
	}
}

// fail-closed：ref=nil 必须报错，绝不回退宿主 worker 池。
func TestRunCollaborativeFailClosed(t *testing.T) {
	s, _ := newCTFTestServer(t)
	fx := collabRunFixture(t, s, db.StrategyPlannerWorker)
	if err := s.engine.RunCollaborative(s.ctx, fx.task, nil); err == nil {
		t.Fatal("RunCollaborative must fail closed on nil ref (no host fallback)")
	}
	if s.engine.Started(fx.task.ID) {
		t.Fatal("nil-ref activation must not start any runtime")
	}
}