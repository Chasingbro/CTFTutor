package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/executor"
)

func TestContainerLoopRealPlatform(t *testing.T) {
	if os.Getenv("CTF_CONTAINER_LOOP_E2E") != "1" {
		t.Skip("explicit real Docker opt-in required")
	}
	imageBytes, err := exec.Command("docker", "image", "inspect", "node:22-bookworm", "--format", "{{.Id}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	image := strings.TrimSpace(string(imageBytes))
	script, err := filepath.Abs("../deploy/executor/fixture-worker.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"correct", "wrong", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			f := seedIsolatedFixture(t, s, "container")
			candidate := "flag{u6-isolated}"
			if scenario == "wrong" {
				candidate = "flag{wrong-candidate}"
			}
			notes := "candidate:" + candidate
			if scenario == "cancel" {
				notes = "mode:cancel"
			}
			if _, err = s.m.pg.Exec(`UPDATE tasks SET challenge_card=jsonb_set(challenge_card,'{notes}',to_jsonb($2::text)) WHERE id=$1`, f.TaskID, notes); err != nil {
				t.Fatal(err)
			}
			policyPath := filepath.Join(t.TempDir(), "policy.json")
			policyJSON, _ := json.Marshal(map[string]any{"version": "fixture-v1", "backends": []string{"container"}, "workspace_root": t.TempDir(), "limits": executor.Resources{VCPUs: 1, MemoryBytes: 128 << 20, DiskBytes: 16 << 20, ArtifactBytes: 1 << 20}, "images": []map[string]string{{"id": "worker", "digest": image}}, "networks": []map[string]string{{"name": "fixture-internal", "mode": "internal"}}})
			if err = os.WriteFile(policyPath, policyJSON, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", policyPath)
			if err = s.ConfigureIsolatedExecutionFromEnv(); err != nil {
				t.Fatal(err)
			}
			policy, err := executor.LoadPolicy(policyPath)
			if err != nil {
				t.Fatal(err)
			}
			httpServer := httptest.NewServer(s.Handler())
			defer httpServer.Close()
			if scenario != "correct" {
				// 同一任务保留旧会话的正确证据，本次错误/取消仍不得借它结算。
				var oldSessionID int64
				if err := s.m.pg.QueryRow(`INSERT INTO agent_sessions(connection_id,task_id,kind,execution_owner,lease_epoch,lease_expires_at)
					VALUES($1,$2,'cli','server:old-evidence-fixture',1,now()+interval '1 minute') RETURNING id`, f.ConnectionID, f.TaskID).Scan(&oldSessionID); err != nil {
					t.Fatal(err)
				}
				old, err := s.m.pg.AgentSessionByID(oldSessionID)
				if err != nil {
					t.Fatal(err)
				}
				result, bad := s.agentSubmitFlag(old, json.RawMessage(`{"flag":"flag{u6-isolated}"}`))
				if bad || result != `{"verdict":"matched"}` {
					t.Fatal("old session evidence fixture did not match")
				}
			}
			code, out := f.dispatch(t, s)
			if code != 200 {
				t.Fatalf("dispatch %d %v", code, out)
			}
			sessionID := dispatchSessionID(t, out)
			client, err := executor.NewClient(httpServer.URL, f.DeviceToken)
			if err != nil {
				t.Fatal(err)
			}
			var p executor.RunStartPayload
			workerExit := -1
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			runtime, err := executor.NewFixtureRuntime(policy, httpServer.URL, script)
			if err != nil {
				t.Fatal(err)
			}
			loop, err := executor.NewLoop(executor.LoopOptions{Client: client, PolicyDigest: policy.Digest(), LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), LeaseInterval: 200 * time.Millisecond,
				Run: func(ctx context.Context, claimed executor.RunStartPayload, emit func(string, string) error) (executor.RunResult, error) {
					p = claimed
					result, runErr := runtime.Run(ctx, p, func(stream, text string) error {
						if err := emit(stream, text); err != nil {
							return err
						}
						if scenario == "cancel" && strings.Contains(text, `"text":"waiting"`) {
							sess, _ := s.m.pg.AgentSessionByID(sessionID)
							_, _, stopErr := s.requestExecutorRunStop(sess, "canceled", "e2e_cancel")
							return stopErr
						}
						return nil
					})
					workerExit = result.ExitCode
					return result, runErr
				}, Clean: runtime.Clean})
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- loop.Serve(ctx) }()
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
		waiting:
			for {
				select {
				case err := <-finished:
					t.Fatalf("loop ended before cleanup: %v", err)
				case <-ticker.C:
					env, e := s.m.pg.ExecutionEnvironmentForSession(sessionID, 1, f.OwnerID)
					if e == nil && env.State == "closed" {
						cancel()
						<-finished
						break waiting
					}
				case <-ctx.Done():
					t.Fatal("cleanup deadline exceeded")
				}
			}

			sess, err := s.m.pg.AgentSessionByID(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			env, err := s.m.pg.ExecutionEnvironmentForSession(sessionID, p.Epoch, f.OwnerID)
			if err != nil {
				t.Fatal(err)
			}
			evidence, cleanErr := runtime.Clean(context.Background(), p)
			if cleanErr != nil {
				t.Fatal(cleanErr)
			}
			if env.State != "closed" || !strings.Contains(evidence, "container=absent network=absent") {
				t.Fatalf("not cleaned state=%s evidence=%s", env.State, evidence)
			}
			if (scenario == "correct") != (sess.Status == "done") {
				t.Fatalf("scenario %s status %s", scenario, sess.Status)
			}
			if scenario != "cancel" && workerExit != 0 {
				t.Fatalf("worker did not exit normally: %d", workerExit)
			}
			if scenario == "wrong" && sess.Status != "failed" {
				t.Fatalf("wrong candidate must fail: %s", sess.Status)
			}
			if scenario == "cancel" && sess.Status != "canceled" {
				t.Fatalf("cancel status %s", sess.Status)
			}
			task, err := s.m.pg.GetTask(f.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if (scenario == "correct") != (task.Status == "done") {
				t.Errorf("scenario %s task status %s", scenario, task.Status)
			}
			turns, err := s.m.pg.ListAgentTurns(sessionID, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(turns) == 0 {
				t.Error("real worker output must persist at least one turn before terminal status")
			}
			for _, turn := range turns {
				raw, _ := json.Marshal(turn)
				if strings.Contains(string(raw), candidate) || strings.Contains(string(raw), p.MCP.Token) {
					t.Error("worker turn leaked candidate or MCP token")
				}
			}
			code, _ = executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/events", executor.RunEventsRequest{
				ProtocolVersion: executor.RunProtocolVersion, SessionID: sessionID, Epoch: p.Epoch,
				Events: []executor.RunEvent{{Seq: 100, Stream: "stdout", Text: "late output"}},
			})
			if code != 409 {
				t.Errorf("terminal events must remain rejected: %d", code)
			}
			t.Logf("task_status=%s turns=%d worker_exit=%d", task.Status, len(turns), workerExit)
			payload, _ := json.Marshal(map[string]any{"scenario": scenario, "session": sessionID, "status": sess.Status, "environment": env.State, "evidence": evidence})
			t.Log(string(payload))
		})
	}
}
