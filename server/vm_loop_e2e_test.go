package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
	"github.com/jackc/pgx/v5/pgxpool"
)

func vmErrorClass(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, executor.ErrCleanupFailed) {
		return "cleanup_failed"
	}
	if errors.Is(err, executor.ErrBackendFailed) {
		return "backend_failed"
	}
	if errors.Is(err, executor.ErrCleanupFenced) {
		return "cleanup_fenced"
	}
	// Only fixed runtime/protocol messages may cross the diagnostic boundary.
	for _, safe := range []string{"VM SSH handshake rejected", "VM SSH readiness rejected", "VM SSH dial failed", "VM SSH worker session failed", "VM SSH worker start failed", "VM seed attachment failed", "VM network configuration failed", "MCP relay failed", "worker input limit exceeded", "platform stopped run", "VM SSH worker exit -1"} {
		if strings.Contains(err.Error(), safe) {
			return safe
		}
	}
	return fmt.Sprintf("unclassified:%T", err)
}

// vmErrorDetail adds fixed, non-sensitive markers for the common fast failures.
// It never logs raw stderr, payloads, seed material or host paths.
func vmErrorDetail(err error) string {
	if err == nil {
		return "none"
	}
	for _, marker := range []string{
		"VM target volume headroom unavailable",
		"get-vhdx-digest.ps1", "new-run-vm.ps1", "get-run-vm.ps1",
		"prepare workspace", "VM seed attachment failed",
		"VM network configuration failed", "VM SSH ",
	} {
		if strings.Contains(err.Error(), marker) {
			return marker
		}
	}
	return vmErrorClass(err)
}

func vmWaitingEvent(text string) bool {
	var event struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(text), &event) != nil || event.Type != "assistant" || event.Message.Role != "assistant" {
		return false
	}
	for _, item := range event.Message.Content {
		if item.Type == "text" && item.Text == "waiting" {
			return true
		}
	}
	return false
}

func vmCancelAndWait(stop context.CancelFunc, finished <-chan error, budget time.Duration) bool {
	stop()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-finished:
		return true
	case <-timer.C:
		return false
	}
}

func TestVMCancelAndWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	cleaned := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(cleaned)
		finished <- ctx.Err()
	}()
	if !vmCancelAndWait(cancel, finished, time.Second) {
		t.Fatal("returned without joining runtime cleanup")
	}
	select {
	case <-cleaned:
	default:
		t.Fatal("cleanup not complete before returning")
	}
	start := time.Now()
	if vmCancelAndWait(func() {}, make(chan error), 10*time.Millisecond) || time.Since(start) > time.Second {
		t.Fatal("unresponsive cleanup was not bounded")
	}
}

func TestVMWaitingEvent(t *testing.T) {
	for _, text := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"waiting"}]}}`,
		`{"type": "assistant", "message": {"role": "assistant", "content": [{"type": "text", "text": "waiting"}]}}`,
	} {
		if !vmWaitingEvent(text) {
			t.Error("fixture waiting event not recognized")
		}
	}
	for _, text := range []string{`{"text":"waiting"}`, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"not waiting"}]}}`, `invalid`} {
		if vmWaitingEvent(text) {
			t.Error("non-waiting event accepted")
		}
	}
}

func TestVMLoopRealPlatform(t *testing.T) {
	if os.Getenv("CTF_VM_LOOP_E2E") != "1" {
		t.Skip("explicit real VM platform opt-in required")
	}
	// Do not allow newCTFTestServer's unavailable-DB skip to masquerade as live acceptance.
	dsn := os.Getenv("CTF_PG_DSN")
	config, err := pgxpool.ParseConfig(dsn)
	if dsn == "" || err != nil {
		t.Fatal("BLOCKED: explicit independent test/e2e database required")
	}
	name := strings.ToLower(config.ConnConfig.Database)
	if !strings.Contains(name, "test") && !strings.Contains(name, "e2e") {
		t.Fatal("BLOCKED: refusing non-test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err == nil {
		err = pool.Ping(ctx)
		pool.Close()
	}
	cancel()
	if err != nil {
		t.Fatal("BLOCKED: independent database unreachable")
	}
	policy, err := executor.LoadPolicy(os.Getenv("CTF_VM_RUNTIME_POLICY"))
	if err != nil {
		t.Fatal("BLOCKED: dedicated VM policy unavailable")
	}
	t.Logf("policy version=%s digest=%s backends=%v limits=%+v", policy.Version, policy.Digest(), policy.Backends, policy.Limits)
	for _, scenario := range []string{"correct", "wrong", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			f := seedIsolatedFixture(t, s, executor.BackendLinuxVM)
			profile := isolatedBackendProfile{Image: policy.Images[0].ID, Disk: policy.Disks[0].ID, Network: policy.Networks[0].Name, PolicyDigest: policy.Digest(), Resources: db.ExecutionResources{VCPUs: policy.Limits.VCPUs, MemoryBytes: policy.Limits.MemoryBytes, DiskBytes: policy.Limits.DiskBytes, ArtifactBytes: policy.Limits.ArtifactBytes}}
			if err := profile.validate(executor.BackendLinuxVM); err != nil {
				t.Fatal(err)
			}
			// This is a test deployment registration, not proof of production env-based registration.
			s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
				return profile, backend == executor.BackendLinuxVM
			}
			candidate := "flag{u6-isolated}"
			if scenario == "wrong" {
				candidate = "flag{wrong-candidate}"
			}
			notes := "candidate:" + candidate
			if scenario == "cancel" {
				notes = "mode:cancel"
			}
			if _, err := s.m.pg.Exec(`UPDATE tasks SET challenge_card=jsonb_set(challenge_card,'{notes}',to_jsonb($2::text)) WHERE id=$1`, f.TaskID, notes); err != nil {
				t.Fatal(err)
			}
			if scenario != "correct" {
				var oldID int64
				if err := s.m.pg.QueryRow(`INSERT INTO agent_sessions(connection_id,task_id,kind,execution_owner,lease_epoch,lease_expires_at) VALUES($1,$2,'cli','server:old-evidence-fixture',1,now()+interval '1 minute') RETURNING id`, f.ConnectionID, f.TaskID).Scan(&oldID); err != nil {
					t.Fatal(err)
				}
				old, err := s.m.pg.AgentSessionByID(oldID)
				if err != nil {
					t.Fatal(err)
				}
				verdict, bad := s.agentSubmitFlag(old, json.RawMessage(`{"flag":"flag{u6-isolated}"}`))
				if bad || verdict != `{"verdict":"matched"}` {
					t.Fatal("old evidence setup failed")
				}
			}
			var probesBefore int
			if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1`, f.TaskID).Scan(&probesBefore); err != nil {
				t.Fatal(err)
			}
			httpServer := httptest.NewServer(s.Handler())
			defer httpServer.Close()
			runtime, err := executor.NewVMRuntime(policy, httpServer.URL, filepath.Join("..", "deploy", "executor", "fixture-worker.py"), executor.VMNetwork{HostIPv4: "192.168.253.1", GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"})
			if err != nil {
				t.Fatal(err)
			}
			runtime.OnStage = func(stage string, elapsed time.Duration, err error) {
				t.Logf("runtime stage=%s elapsed=%s error=%s detail=%s", stage, elapsed.Round(time.Millisecond), vmErrorClass(err), vmErrorDetail(err))
			}
			code, out := f.dispatch(t, s)
			if code != 200 {
				t.Fatalf("dispatch status=%d", code)
			}
			sessionID := dispatchSessionID(t, out)
			client, err := executor.NewClient(httpServer.URL, f.DeviceToken)
			if err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(t.TempDir(), "ledger.json")
			var claimed executor.RunStartPayload
			workerExit := -1
			var runtimeErr error
			waitingSeen := false
			loop, err := executor.NewLoop(executor.LoopOptions{Client: client, PolicyDigest: policy.Digest(), LedgerPath: ledger, LeaseInterval: 200 * time.Millisecond, RunReady: func(ctx context.Context, p executor.RunStartPayload, emit func(string, string) error, ready func() error) (executor.RunResult, error) {
				claimed = p
				result, runErr := runtime.RunReady(ctx, p, func(stream, text string) error {
					if err := emit(stream, text); err != nil {
						return err
					}
					if scenario == "cancel" && vmWaitingEvent(text) {
						waitingSeen = true
						t.Log("platform cancel requested after waiting event")
						sess, e := s.m.pg.AgentSessionByID(sessionID)
						if e != nil {
							return e
						}
						_, _, e = s.requestExecutorRunStop(sess, "canceled", "e2e_cancel")
						return e
					}
					return nil
				}, ready)
				workerExit = result.ExitCode
				runtimeErr = runErr
				t.Logf("runtime returned exit=%d error=%s canceled=%t deadline=%t", result.ExitCode, vmErrorClass(runErr), errors.Is(ctx.Err(), context.Canceled), errors.Is(ctx.Err(), context.DeadlineExceeded))
				return result, runErr
			}, Clean: runtime.Clean, OnRunError: func(err error) { t.Logf("OnRunError error=%s", vmErrorClass(err)) }})
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
			defer stop()
			finished := make(chan error, 1)
			go func() { finished <- loop.Serve(ctx) }()
			joined := false
			defer func() {
				if !joined && !vmCancelAndWait(stop, finished, 7*time.Minute) {
					t.Error("FAIL: runtime cleanup join exceeded bounded 7m reserve")
				}
			}()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
		waiting:
			for {
				select {
				case err := <-finished:
					joined = true
					t.Fatalf("loop ended before cleanup: %s", vmErrorClass(err))
				case <-ticker.C:
					env, e := s.m.pg.ExecutionEnvironmentForSession(sessionID, 1, f.OwnerID)
					if e == nil && env.State == "closed" {
						ok := vmCancelAndWait(stop, finished, 7*time.Minute)
						joined = true
						if !ok {
							t.Fatal("runtime cleanup join timed out after closed")
						}
						break waiting
					}
				case <-ctx.Done():
					ok := vmCancelAndWait(stop, finished, 7*time.Minute)
					joined = true
					t.Fatalf("FAIL: VM platform 10m deadline exceeded; runtime cleanup joined=%t", ok)
				}
			}
			sess, err := s.m.pg.AgentSessionByID(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			env, err := s.m.pg.ExecutionEnvironmentForSession(sessionID, claimed.Epoch, f.OwnerID)
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := runtime.Clean(context.Background(), claimed)
			if err != nil || env.State != "closed" || !strings.Contains(evidence, "vm_state=absent") || !strings.Contains(evidence, "workspace_state=removed") {
				t.Fatal("cleanup evidence incomplete")
			}
			expected := map[string]string{"correct": "done", "wrong": "failed", "cancel": "canceled"}[scenario]
			if sess.Status != expected {
				t.Fatalf("session status=%s want=%s", sess.Status, expected)
			}
			// correct is terminalized by the platform as soon as submit_flag matches;
			// the executor then cancels the worker, so exit -1 is expected. The
			// session/task/probe assertions below remain the acceptance evidence.
			if scenario == "wrong" && workerExit != 0 {
				t.Fatalf("worker exit=%d error=%s detail=%s", workerExit, vmErrorClass(runtimeErr), vmErrorDetail(runtimeErr))
			}
			if scenario == "cancel" && !waitingSeen {
				t.Fatal("cancel did not originate after running worker waiting event")
			}
			task, err := s.m.pg.GetTask(f.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if (scenario == "correct") != (task.Status == "done") {
				t.Fatalf("task status=%s", task.Status)
			}
			var probesAfter int
			if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1`, f.TaskID).Scan(&probesAfter); err != nil {
				t.Fatal(err)
			}
			if scenario == "cancel" && probesAfter != probesBefore || scenario != "cancel" && probesAfter <= probesBefore {
				t.Fatal("unexpected current-run probe activity")
			}
			if scenario != "cancel" {
				var pass bool
				if err := s.m.pg.QueryRow(`SELECT pass FROM probe_results WHERE task_id=$1 ORDER BY id DESC LIMIT 1`, f.TaskID).Scan(&pass); err != nil || pass != (scenario == "correct") {
					t.Fatal("probe verdict mismatch")
				}
			}
			turns, err := s.m.pg.ListAgentTurns(sessionID, 0, 10)
			if err != nil || len(turns) == 0 {
				t.Fatal("worker turns absent")
			}
			for _, turn := range turns {
				raw, _ := json.Marshal(turn)
				if strings.Contains(string(raw), candidate) || strings.Contains(string(raw), claimed.MCP.Token) {
					t.Fatal("worker turn leaked candidate/capability")
				}
			}
			raw, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			var records map[string]struct {
				Closed bool `json:"closed"`
			}
			if json.Unmarshal(raw, &records) != nil || len(records) != 1 {
				t.Fatal("invalid ledger")
			}
			for _, r := range records {
				if !r.Closed {
					t.Fatal("ledger not closed")
				}
			}
			code, _ = executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/events", executor.RunEventsRequest{ProtocolVersion: executor.RunProtocolVersion, SessionID: sessionID, Epoch: claimed.Epoch, Events: []executor.RunEvent{{Seq: 100, Stream: "stdout", Text: "late output"}}})
			if code != 409 {
				t.Fatalf("late event status=%d", code)
			}
			t.Logf("scenario=%s session=%s task=%s turns=%d environment=%s cleanup=absent ledger=closed", scenario, sess.Status, task.Status, len(turns), env.State)
		})
	}
}
