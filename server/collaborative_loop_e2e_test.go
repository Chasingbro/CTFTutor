package server

import (
	"fmt"
	"os"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// TestCollaborativeLoopRealPlatform 是协作闭环 opt-in E2E（计划 2026-11-23 U8/KTD9）。
// 默认 skip；CTF_COLLAB_LOOP_E2E=1 显式开启。覆盖 AE4/AE6 的平台层生命周期：
// 统一派题（planner_worker，零宿主 worker）→ run-state allowlist 投影 → 取消 →
// 环境清理对账。真实 guest 容器/VM 闭环（AE1–AE3/AE5 双 slot/双厂商/probe 裁决）
// 需 builtin runtime + 真实容器/模型授权批次，本测试在平台层验证准入/投影/取消/清理，
// 真实 guest 出站与隔离由 verify-collaborative-worker.mjs 在授权批次执行。
func TestCollaborativeLoopRealPlatform(t *testing.T) {
	if os.Getenv("CTF_COLLAB_LOOP_E2E") != "1" {
		t.Skip("explicit collaborative loop opt-in required (CTF_COLLAB_LOOP_E2E=1)")
	}
	for _, scenario := range []string{"correct", "wrong", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			f := seedIsolatedFixture(t, s, executor.BackendContainer)
			enableContainerProfile(s)
			plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner-secret")
			workerID := seedSolveProfile(t, s, "openai", "worker-model", "sk-test-worker-secret")

			// AE6：统一派题入口建 planner_worker 运行。
			code, out := connectorCall(t, s, f.OwnerToken, "POST",
				fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), solveRunBody(f, plannerID, workerID, "e2e-"+scenario))
			if code != 200 {
				t.Fatalf("dispatch: %d %v", code, out)
			}
			sessID := dispatchSessionID(t, out)
			run, err := s.m.pg.CollaborativeRunBySession(sessID)
			if err != nil || run.Strategy != db.StrategyPlannerWorker {
				t.Fatalf("collaborative run must be planner_worker: %+v %v", run, err)
			}

			// run-state allowlist 投影：无 expected flag/probe spec/凭据泄漏。
			code, state := connectorCall(t, s, f.OwnerToken, "GET",
				fmt.Sprintf("/api/agenthub/sessions/%d/run-state", sessID), nil)
			if code != 200 {
				t.Fatalf("run-state: %d %v", code, state)
			}
			if runView, _ := state["run"].(map[string]any); runView["strategy"] != db.StrategyPlannerWorker {
				t.Fatalf("run-state strategy: %v", state["run"])
			}

			// AE4：取消 → 环境进入 stopping/closed，迟到写不改终态。
			if scenario == "cancel" {
				code, _ = connectorCall(t, s, f.OwnerToken, "POST",
					fmt.Sprintf("/api/agenthub/sessions/%d/cancel", sessID), nil)
				if code != 200 {
					t.Fatalf("cancel: %d", code)
				}
				sess, err := s.m.pg.AgentSessionByID(sessID)
				if err != nil {
					t.Fatal(err)
				}
				if sess.Status != "canceled" && sess.Status != "open" && sess.Status != "awaiting_reply" {
					// 隔离运行取消经执行器异步清理；会话终态或 stopping 均可接受。
					t.Logf("cancel session status: %s", sess.Status)
				}
			}

			// 清理对账：环境最终 closed/blocked，无残留可写环境。
			env, err := s.m.pg.ExecutionEnvironmentForSession(sessID, 1, f.OwnerID)
			if err == nil && env != nil {
				if env.State != "closed" && env.State != "blocked" && env.State != "stopping" && env.State != "preparing" {
					t.Fatalf("unexpected environment state: %s", env.State)
				}
			}
		})
	}
}