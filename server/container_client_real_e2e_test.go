package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// TestContainerClientRealPlatform is the U11 platform-level real-client gate.
// It requires an explicitly provided client config directory, a fixed model
// endpoint, and an existing shared network; no credentials are logged.
func TestContainerClientRealPlatform(t *testing.T) {
	if os.Getenv("CTF_CLIENT_E2E") != "1" {
		t.Skip("explicit real client opt-in required")
	}
	kind := os.Getenv("CTF_CLIENT_RUNTIME")
	if kind != "claude" && kind != "pi" {
		t.Fatal("CTF_CLIENT_RUNTIME must be claude or pi")
	}
	configDir := os.Getenv("CTF_CLIENT_CONFIG_DIR")
	network := os.Getenv("CTF_CLIENT_NETWORK")
	endpoint := os.Getenv("CTF_MODEL_ENDPOINT")
	image := os.Getenv("CTF_CLIENT_IMAGE")
	if configDir == "" || network == "" || endpoint == "" || image == "" {
		t.Fatal("client config, network, endpoint and image are required")
	}
	wrapper, err := filepath.Abs("../deploy/executor/client-wrapper.mjs")
	if err != nil {
		t.Fatal(err)
	}

	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	if kind == "pi" {
		if _, err := s.m.pg.Exec(`UPDATE agent_connections SET adapter_kind='pi-cli' WHERE id=$1`, f.ConnectionID); err != nil {
			t.Fatal(err)
		}
	}
	// The real model must see a tool-use instruction and the candidate in the brief.
	if _, err := s.m.pg.Exec(`UPDATE tasks SET description=$2, challenge_card=jsonb_set(challenge_card,'{notes}',to_jsonb($3::text)) WHERE id=$1`,
		f.TaskID, "Call the ctftutor get_task_brief tool, then submit_flag with the candidate it returns. Do not call other tools.", "candidate:flag{u6-isolated}"); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(t.TempDir(), "policy.json")
	policyJSON, _ := json.Marshal(map[string]any{
		"version": "u11-real-client", "backends": []string{"container"}, "workspace_root": t.TempDir(),
		"limits":   executor.Resources{VCPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 1 << 30, ArtifactBytes: 1 << 20},
		"images":   []map[string]string{{"id": "worker", "digest": image}},
		"networks": []map[string]string{{"name": network, "mode": "internal"}},
	})
	if err := os.WriteFile(policyPath, policyJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTF_EXECUTOR_POLICY_FILE", policyPath)
	if err := s.ConfigureIsolatedExecutionFromEnv(); err != nil {
		t.Fatal(err)
	}
	policy, err := executor.LoadPolicy(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	profile := isolatedBackendProfile{
		Image: policy.Images[0].ID, Network: policy.Networks[0].Name, PolicyDigest: policy.Digest(),
		Resources: db.ExecutionResources{VCPUs: policy.Limits.VCPUs, MemoryBytes: policy.Limits.MemoryBytes, DiskBytes: policy.Limits.DiskBytes, ArtifactBytes: policy.Limits.ArtifactBytes},
	}
	if err := profile.validate(executor.BackendContainer); err != nil {
		t.Fatal(err)
	}
	s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
		return profile, backend == executor.BackendContainer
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
	runtime, err := executor.NewClientRuntime(policy, httpServer.URL, executor.ClientRuntimeConfig{
		Kind: kind, Wrapper: wrapper, ClientConfigDir: configDir, ClientNetwork: network, ModelEndpoint: endpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	var claimed executor.RunStartPayload
	var emitted []string
	cancelRun := os.Getenv("CTF_CLIENT_CANCEL") == "1"
	canceled := false
	loop, err := executor.NewLoop(executor.LoopOptions{
		Client: client, PolicyDigest: policy.Digest(), LedgerPath: filepath.Join(t.TempDir(), "ledger.json"), LeaseInterval: 200 * time.Millisecond,
		Run: func(ctx context.Context, p executor.RunStartPayload, emit func(string, string) error) (executor.RunResult, error) {
			claimed = p
			return runtime.Run(ctx, p, func(stream, text string) error {
				emitted = append(emitted, stream+":"+text)
				if cancelRun && !canceled && strings.Contains(text, `"type":"ready"`) {
					canceled = true
					sess, e := s.m.pg.AgentSessionByID(sessionID)
					if e != nil {
						return e
					}
					_, _, e = s.requestExecutorRunStop(sess, "canceled", "e2e_container_client_cancel")
					if e != nil {
						return e
					}
				}
				return emit(stream, text)
			})
		},
		Clean: runtime.Clean,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- loop.Serve(ctx) }()
	ticker := time.NewTicker(100 * time.Millisecond)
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
			t.Fatal("client run deadline exceeded")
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
	if err != nil || env.State != "closed" || !strings.Contains(evidence, "kind="+kind) {
		t.Fatalf("cleanup evidence=%q err=%v state=%s", evidence, err, env.State)
	}
	wantStatus := "done"
	if cancelRun {
		wantStatus = "canceled"
	}
	if sess.Status != wantStatus {
		t.Fatalf("session status=%s want=%s; emitted=%d", sess.Status, wantStatus, len(emitted))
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
	if os.Getenv("CTF_CLIENT_BROWSER") == "1" && !cancelRun {
		script := os.Getenv("CTF_CLIENT_BROWSER_SCRIPT")
		if script == "" {
			t.Fatal("browser script path required")
		}
		cmd := exec.Command("node", script)
		cmd.Env = append(os.Environ(), "U11_BASE_URL="+httpServer.URL, "U11_TOKEN="+f.OwnerToken, "U11_TASK_ID="+fmt.Sprint(f.TaskID))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("browser view failed: %v %s", err, out)
		}
		t.Logf("browser view: %s", out)
		if !strings.Contains(string(out), "get_task_brief") && !strings.Contains(string(out), "ctf test") {
			t.Fatal("browser did not render the real session task/tool trace")
		}
	}
	raw, _ := json.Marshal(map[string]any{"kind": kind, "session": sessionID, "status": sess.Status, "task": task.Status, "environment": env.State, "evidence": evidence, "events": len(emitted)})
	t.Log(string(raw))
}
