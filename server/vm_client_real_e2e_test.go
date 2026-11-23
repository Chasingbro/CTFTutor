package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// TestVMClientRealPlatform is the U12 platform gate. It needs a dedicated VM
// policy, a fixed bundle, a trusted client config path, and an explicitly
// authorized real-client run.
func TestVMClientRealPlatform(t *testing.T) {
	if os.Getenv("CTF_VM_CLIENT_E2E") != "1" {
		t.Skip("explicit VM real client opt-in required")
	}
	kind := os.Getenv("CTF_CLIENT_RUNTIME")
	if kind != "claude" && kind != "pi" {
		t.Fatal("CTF_CLIENT_RUNTIME must be claude or pi")
	}
	policyPath := os.Getenv("CTF_VM_CLIENT_POLICY")
	bundle := os.Getenv("CTF_VM_CLIENT_BUNDLE")
	configDir := os.Getenv("CTF_VM_CLIENT_CONFIG_DIR")
	if policyPath == "" || bundle == "" || configDir == "" {
		t.Fatal("policy, bundle and client config are required")
	}
	wrapper, err := filepath.Abs("../deploy/executor/client-wrapper.mjs")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := executor.LoadPolicy(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !policy.Enabled(executor.BackendLinuxVM) || len(policy.Disks) != 1 {
		t.Fatal("VM client policy must enable linux_vm with one disk")
	}
	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendLinuxVM)
	if kind == "pi" {
		if _, err := s.m.pg.Exec(`UPDATE agent_connections SET adapter_kind='pi-cli' WHERE id=$1`, f.ConnectionID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.m.pg.Exec(`UPDATE tasks SET description=$2, challenge_card=jsonb_set(challenge_card,'{notes}',to_jsonb($3::text)) WHERE id=$1`,
		f.TaskID, "Call the ctftutor get_task_brief tool, then submit_flag with the candidate it returns. Do not call other tools.", "candidate:flag{u6-isolated}"); err != nil {
		t.Fatal(err)
	}
	profile := isolatedBackendProfile{
		Image: policy.Images[0].ID, Disk: policy.Disks[0].ID, Network: policy.Networks[0].Name, PolicyDigest: policy.Digest(),
		Resources: db.ExecutionResources{VCPUs: policy.Limits.VCPUs, MemoryBytes: policy.Limits.MemoryBytes, DiskBytes: policy.Limits.DiskBytes, ArtifactBytes: policy.Limits.ArtifactBytes},
	}
	if err := profile.validate(executor.BackendLinuxVM); err != nil {
		t.Fatal(err)
	}
	s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
		return profile, backend == executor.BackendLinuxVM
	}
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch status=%d", code)
	}
	sessionID := dispatchSessionID(t, out)
	client, err := executor.NewClient(httpServer.URL, f.DeviceToken)
	if err != nil {
		t.Fatal(err)
	}
	network := executor.VMNetwork{HostIPv4: "192.168.253.1", GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}
	runtime, err := executor.NewVMClientRuntime(policy, httpServer.URL, filepath.Join("..", "deploy", "executor", "fixture-worker.py"), network, executor.VMClientRuntimeConfig{
		Kind: kind, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: "http://192.168.253.1:3425",
	})
	if err != nil {
		t.Fatal(err)
	}
	var claimed executor.RunStartPayload
	cancelRun := os.Getenv("CTF_VM_CLIENT_CANCEL") == "1"
	canceled := false
	runtime.OnStage = func(stage string, elapsed time.Duration, err error) {
		t.Logf("stage=%s elapsed=%s err=%v", stage, elapsed.Round(time.Millisecond), err)
	}
	loop, err := executor.NewLoop(executor.LoopOptions{
		Client: client, PolicyDigest: policy.Digest(), LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), LeaseInterval: 200 * time.Millisecond,
		RunReady: func(ctx context.Context, p executor.RunStartPayload, emit func(string, string) error, ready func() error) (executor.RunResult, error) {
			claimed = p
			return runtime.RunReady(ctx, p, func(stream, text string) error {
				t.Logf("client %s: %s", stream, text)
				if cancelRun && !canceled && strings.Contains(text, `"type":"ready"`) {
					canceled = true
					sess, e := s.m.pg.AgentSessionByID(sessionID)
					if e != nil {
						return e
					}
					_, _, e = s.requestExecutorRunStop(sess, "canceled", "e2e_vm_client_cancel")
					if e != nil {
						return e
					}
				}
				return emit(stream, text)
			}, ready)
		},
		Clean: runtime.Clean,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- loop.Serve(ctx) }()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-finished:
			t.Fatalf("loop ended before cleanup: %v", err)
		case <-ticker.C:
			env, e := s.m.pg.ExecutionEnvironmentForSession(sessionID, 1, f.OwnerID)
			if e == nil && env.State == "closed" {
				cancel()
				<-finished
				goto closed
			}
		case <-ctx.Done():
			t.Fatal("VM client deadline exceeded")
		}
	}
closed:
	sess, err := s.m.pg.AgentSessionByID(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.m.pg.ExecutionEnvironmentForSession(sessionID, claimed.Epoch, f.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := runtime.Clean(context.Background(), claimed)
	if err != nil || env.State != "closed" || !strings.Contains(evidence, "vm_state=absent") {
		t.Fatalf("cleanup evidence=%q err=%v state=%s", evidence, err, env.State)
	}
	wantStatus := "done"
	if cancelRun {
		wantStatus = "canceled"
	}
	if sess.Status != wantStatus {
		t.Fatalf("session status=%s want=%s", sess.Status, wantStatus)
	}
	task, err := s.m.pg.GetTask(f.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelRun && task.Status == "done" {
		t.Fatal("canceled client run must not complete the task")
	}
	if !cancelRun && task.Status != "done" {
		t.Fatalf("task status=%s", task.Status)
	}
	if !cancelRun {
		var passes int
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM probe_results WHERE task_id=$1 AND pass=true`, f.TaskID).Scan(&passes); err != nil || passes < 1 {
			t.Fatalf("probe pass=%d err=%v", passes, err)
		}
	}
	raw, _ := json.Marshal(map[string]any{"kind": kind, "session": sessionID, "status": sess.Status, "task": task.Status, "environment": env.State, "evidence": evidence})
	t.Log(string(raw))
}
