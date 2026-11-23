package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

func policyTestServer(t *testing.T) *Server {
	t.Helper()
	s, _ := newCTFTestServer(t)
	return s
}

func writeServerPolicy(t *testing.T) string {
	t.Helper()
	p := executor.Policy{Version: "test", Backends: []string{"container"}, WorkspaceRoot: t.TempDir(), Concurrency: 1,
		Limits:   executor.Resources{VCPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 2 << 30, ArtifactBytes: 1 << 20},
		Images:   []executor.ImagePolicy{{ID: "worker", Digest: "sha256:" + strings.Repeat("1", 64)}},
		Networks: []executor.NetworkPolicy{{Name: "internal", Mode: "internal"}}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIsolatedProductionPolicy(t *testing.T) {
	for _, kind := range []string{"valid", "absent", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			path := ""
			if kind == "valid" {
				path = writeServerPolicy(t)
			}
			if kind == "invalid" {
				path = filepath.Join(t.TempDir(), "bad.json")
				if err := os.WriteFile(path, []byte(`{"unknown":"rejected"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", path)
			s := &Server{}
			err := s.ConfigureIsolatedExecutionFromEnv()
			if kind == "invalid" && err == nil {
				t.Fatal("invalid policy must return visible error")
			}
			if kind != "invalid" && err != nil {
				t.Fatal(err)
			}
			p, ok := s.isolatedProfile("container")
			if ok != (kind == "valid") {
				t.Fatalf("container readiness=%v", ok)
			}
			if kind == "valid" {
				trusted, err := executor.LoadPolicy(path)
				if err != nil {
					t.Fatal(err)
				}
				if p.Image != "worker" || p.Network != "internal" || p.PolicyDigest != trusted.Digest() || p.Resources.VCPUs != 1 || p.Resources.MemoryBytes != 1<<30 || p.Resources.DiskBytes != 2<<30 || p.Resources.ArtifactBytes != 1<<20 {
					t.Fatal("profile not pinned to trusted policy")
				}
			}
			if _, ok := s.isolatedProfile("linux_vm"); ok {
				t.Fatal("VM must remain blocked")
			}
		})
	}
}

func TestIsolatedProductionVMPolicy(t *testing.T) {
	for _, secureBoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("secure_boot_%v", secureBoot), func(t *testing.T) {
			p := serverVMConfigPolicy(t)
			p.Disks[0].SecureBoot = &secureBoot
			path := writeServerConfigPolicy(t, p)
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", "  "+path+"  ")
			s := &Server{}
			if err := s.ConfigureIsolatedExecutionFromEnv(); err != nil {
				t.Fatal(err)
			}
			profile, ok := s.isolatedProfile(executor.BackendLinuxVM)
			if !ok {
				t.Fatal("explicit linux_vm policy must enable production VM profile")
			}
			trusted, err := executor.LoadPolicy(path)
			if err != nil {
				t.Fatal(err)
			}
			want := isolatedBackendProfile{Image: "worker", Disk: "base", Network: "internal", PolicyDigest: trusted.Digest(),
				Resources: db.ExecutionResources{VCPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 2 << 30, ArtifactBytes: 1 << 20}}
			if profile != want {
				t.Fatalf("profile=%+v, want %+v", profile, want)
			}
			for _, backend := range []string{executor.BackendContainer, "server_local", "windows_connector", "unknown"} {
				if _, ok := s.isolatedProfile(backend); ok {
					t.Fatalf("unregistered backend %q enabled", backend)
				}
			}
		})
	}
}

func serverVMConfigPolicy(t *testing.T) executor.Policy {
	t.Helper()
	secureBoot := false
	return executor.Policy{Version: "test", Backends: []string{executor.BackendLinuxVM}, WorkspaceRoot: t.TempDir(), Concurrency: 1,
		Limits:   executor.Resources{VCPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 2 << 30, ArtifactBytes: 1 << 20},
		Images:   []executor.ImagePolicy{{ID: "worker", Digest: "sha256:" + strings.Repeat("1", 64)}},
		Disks:    []executor.DiskPolicy{{ID: "base", Path: filepath.Join(t.TempDir(), "not-present.vhdx"), Digest: "sha256:" + strings.Repeat("2", 64), SecureBoot: &secureBoot}},
		Networks: []executor.NetworkPolicy{{Name: "internal", Mode: "internal"}}}
}

func writeServerConfigPolicy(t *testing.T, p executor.Policy) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIsolatedProductionPolicyFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*executor.Policy)
	}{
		{"missing_disk", func(p *executor.Policy) { p.Disks = nil }},
		{"missing_secure_boot", func(p *executor.Policy) { p.Disks[0].SecureBoot = nil }},
		{"bad_disk_digest", func(p *executor.Policy) { p.Disks[0].Digest = "sha256:placeholder" }},
		{"placeholder_disk_digest", func(p *executor.Policy) { p.Disks[0].Digest = "sha256:" + strings.Repeat("0", 64) }},
		{"placeholder_image_digest", func(p *executor.Policy) { p.Images[0].Digest = "sha256:" + strings.Repeat("0", 64) }},
		{"missing_image", func(p *executor.Policy) { p.Images = nil }},
		{"missing_network", func(p *executor.Policy) { p.Networks = nil }},
		{"multiple_images", func(p *executor.Policy) {
			p.Images = append(p.Images, executor.ImagePolicy{ID: "other", Digest: p.Images[0].Digest})
		}},
		{"multiple_networks", func(p *executor.Policy) {
			p.Networks = append(p.Networks, executor.NetworkPolicy{Name: "other", Mode: "internal"})
		}},
		{"multiple_disks", func(p *executor.Policy) {
			d := p.Disks[0]
			d.ID = "other"
			d.Path = filepath.Join(t.TempDir(), "other.vhdx")
			p.Disks = append(p.Disks, d)
		}},
		{"ambiguous_backends", func(p *executor.Policy) { p.Backends = append(p.Backends, executor.BackendContainer) }},
		{"refused_backend", func(p *executor.Policy) { p.Backends = []string{"server_local"} }},
		{"bad_resources", func(p *executor.Policy) { p.Limits.MemoryBytes = 0 }},
		{"container_disk", func(p *executor.Policy) { p.Backends = []string{executor.BackendContainer} }},
		{"container_multiple_images", func(p *executor.Policy) {
			p.Backends = []string{executor.BackendContainer}
			p.Disks = nil
			p.Images = append(p.Images, executor.ImagePolicy{ID: "other", Digest: p.Images[0].Digest})
		}},
		{"container_multiple_networks", func(p *executor.Policy) {
			p.Backends = []string{executor.BackendContainer}
			p.Disks = nil
			p.Networks = append(p.Networks, executor.NetworkPolicy{Name: "other", Mode: "internal"})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := serverVMConfigPolicy(t)
			tc.mutate(&p)
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", writeServerPolicy(t))
			s := &Server{}
			if err := s.ConfigureIsolatedExecutionFromEnv(); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.isolatedProfile(executor.BackendContainer); !ok {
				t.Fatal("stale profile fixture not enabled")
			}
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", writeServerConfigPolicy(t, p))
			if err := s.ConfigureIsolatedExecutionFromEnv(); err == nil {
				t.Error("invalid or ambiguous policy must return visible error")
			}
			if s.isolatedProfiles != nil {
				t.Fatal("failed configuration retained or partially published profiles")
			}
		})
	}
}

func TestIsolatedProductionPolicyClearsPrevious(t *testing.T) {
	for _, kind := range []string{"absent", "unreadable", "malformed", "replace_with_container"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", writeServerConfigPolicy(t, serverVMConfigPolicy(t)))
			s := &Server{}
			if err := s.ConfigureIsolatedExecutionFromEnv(); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.isolatedProfile(executor.BackendLinuxVM); !ok {
				t.Fatal("VM fixture not enabled")
			}
			path := ""
			switch kind {
			case "unreadable":
				path = filepath.Join(t.TempDir(), "missing.json")
			case "malformed":
				path = filepath.Join(t.TempDir(), "bad.json")
				if err := os.WriteFile(path, []byte(`{"unknown":"rejected"}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "replace_with_container":
				path = writeServerPolicy(t)
			}
			t.Setenv("CTF_EXECUTOR_POLICY_FILE", path)
			err := s.ConfigureIsolatedExecutionFromEnv()
			if (err != nil) != (kind == "unreadable" || kind == "malformed") {
				t.Fatalf("unexpected configuration error: %v", err)
			}
			if _, ok := s.isolatedProfile(executor.BackendLinuxVM); ok {
				t.Fatal("stale VM profile retained")
			}
			if _, ok := s.isolatedProfile(executor.BackendContainer); ok != (kind == "replace_with_container") {
				t.Fatal("unexpected container fallback")
			}
			if kind != "replace_with_container" && s.isolatedProfiles != nil {
				t.Fatal("stale profile source retained")
			}
		})
	}
}

func claimedPolicyRun(t *testing.T) (*Server, isolatedFixture, *executor.RunStartPayload) {
	t.Helper()
	t.Setenv("CTF_EXECUTOR_POLICY_FILE", writeServerPolicy(t))
	s := policyTestServer(t)
	if err := s.ConfigureIsolatedExecutionFromEnv(); err != nil {
		t.Fatal(err)
	}
	f := seedIsolatedFixture(t, s, "container")
	code, out := f.dispatch(t, s)
	if code != 200 {
		t.Fatalf("dispatch %d %v", code, out)
	}
	code, raw := executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/claim", map[string]any{"protocol_version": executor.RunProtocolVersion})
	var claim executor.RunClaimResponse
	if code != 200 || json.Unmarshal(raw, &claim) != nil || claim.Run == nil || claim.Run.MCP == nil {
		t.Fatalf("claim failed: status %d", code)
	}
	return s, f, claim.Run
}

func TestIsolatedTokenEpochBinding(t *testing.T) {
	s, _, run := claimedPolicyRun(t)
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	if code, _ := agentMCPPost(t, s, ping, "Bearer "+run.MCP.Token); code != 200 {
		t.Fatalf("no-header bound token should work: %d", code)
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET lease_epoch=lease_epoch+1 WHERE id=$1`, run.SessionID); err != nil {
		t.Fatal(err)
	}
	if code, _ := agentMCPPost(t, s, ping, "Bearer "+run.MCP.Token); code != 404 {
		t.Fatalf("old token without epoch header reused: %d", code)
	}
}

func TestIsolatedTokenSurvivesLeaseRenewal(t *testing.T) {
	s, f, run := claimedPolicyRun(t)
	initialLease := time.Now().Add(time.Minute)
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET lease_expires_at=$2 WHERE id=$1`, run.SessionID, initialLease); err != nil {
		t.Fatal(err)
	}
	sess, err := s.m.pg.ExecutorRunSession(f.ConnectorID, run.SessionID)
	if err != nil || sess == nil {
		t.Fatal("cannot load isolated run")
	}
	tok, err := s.issueIsolatedAgentToken(sess, run.Deadline)
	if err != nil {
		t.Fatal(err)
	}
	code, raw := executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/lease", map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": run.SessionID, "epoch": run.Epoch, "lease_ms": 120000})
	var lease executor.RunLeaseResponse
	if code != 200 || json.Unmarshal(raw, &lease) != nil || lease.Stop {
		t.Fatal("lease renewal failed")
	}
	renewed, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil || renewed.LeaseExpiresAt == nil || !renewed.LeaseExpiresAt.After(initialLease) {
		t.Fatal("renewal did not extend initial lease")
	}
	// Age only the token clock past the initial lease; the renewed DB lease stays live.
	const elapsed = 2 * time.Minute
	if !run.Deadline.Add(-elapsed).After(time.Now()) {
		t.Fatal("fixture hard deadline too short")
	}
	s.agentTokensMu.Lock()
	entry := s.agentTokens[tok]
	entry.expires = entry.expires.Add(-elapsed)
	s.agentTokens[tok] = entry
	s.agentTokensMu.Unlock()
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	if code, _ := agentMCPPost(t, s, ping, "Bearer "+tok); code != 200 {
		t.Fatalf("renewed lease rejected after initial lease window: %d", code)
	}
}

func TestIsolatedTokenDeadlineAndLease(t *testing.T) {
	s, _, run := claimedPolicyRun(t)
	s.agentTokensMu.Lock()
	entry := s.agentTokens[run.MCP.Token]
	s.agentTokensMu.Unlock()
	if !entry.expires.Equal(run.Deadline) {
		t.Fatal("token expiry must match run hard deadline")
	}
	sess, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.LeaseExpiresAt == nil || !entry.expires.After(*sess.LeaseExpiresAt) {
		t.Fatal("fixture must have a lease shorter than the hard deadline")
	}
	if _, err = s.m.pg.Exec(`UPDATE agent_sessions SET lease_expires_at=NOW()-INTERVAL '1 second' WHERE id=$1`, run.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.consumeAgentToken(run.MCP.Token); ok {
		t.Fatal("expired lease accepted")
	}
	if _, err = s.m.pg.Exec(`UPDATE agent_sessions SET lease_expires_at=$2 WHERE id=$1`, run.SessionID, sess.LeaseExpiresAt); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.consumeAgentToken(run.MCP.Token); !ok {
		t.Fatal("live lease rejected before token expiry")
	}
	s.agentTokensMu.Lock()
	entry.expires = time.Now().Add(-time.Second)
	s.agentTokens[run.MCP.Token] = entry
	s.agentTokensMu.Unlock()
	if _, ok := s.consumeAgentToken(run.MCP.Token); ok {
		t.Fatal("expired token accepted")
	}
}

func TestIsolatedCancelRegistersStop(t *testing.T) {
	s, f, run := claimedPolicyRun(t)
	code, _ := connectorCall(t, s, f.OwnerToken, "POST", fmt.Sprintf("/api/agenthub/sessions/%d/cancel", run.SessionID), nil)
	if code != 200 {
		t.Fatalf("cancel %d", code)
	}
	stop, err := s.m.pg.PendingExecutorRunStop(f.ConnectorID, run.SessionID, run.Epoch)
	if err != nil || stop == nil || stop.FinalStatus != "canceled" {
		t.Fatal("cancel did not register executor stop")
	}
	if _, ok := s.consumeAgentToken(run.MCP.Token); ok {
		t.Fatal("canceled token accepted")
	}
	code, raw := executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/lease", map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": run.SessionID, "epoch": run.Epoch, "lease_ms": 20000})
	var lease executor.RunLeaseResponse
	if code != 200 || json.Unmarshal(raw, &lease) != nil || !lease.Stop {
		t.Fatal("lease did not signal stop")
	}
}

func TestIsolatedFlagRegistersStop(t *testing.T) {
	s, f, run := claimedPolicyRun(t)
	sess, err := s.m.pg.AgentSessionByID(run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, bad := s.agentSubmitFlag(sess, json.RawMessage(`{"flag":"flag{u6-isolated}"}`)); bad {
		t.Fatal("flag judgment failed")
	}
	stop, err := s.m.pg.PendingExecutorRunStop(f.ConnectorID, run.SessionID, run.Epoch)
	if err != nil || stop == nil || stop.FinalStatus != "done" {
		t.Fatal("flag judgment did not register executor stop")
	}
	code, raw := executorDeviceCall(t, s, f.DeviceToken, "/api/agenthub/executor/runs/lease", map[string]any{"protocol_version": executor.RunProtocolVersion, "session_id": run.SessionID, "epoch": run.Epoch, "lease_ms": 20000})
	var lease executor.RunLeaseResponse
	if code != 200 || json.Unmarshal(raw, &lease) != nil || !lease.Stop || lease.FinalStatus != "done" {
		t.Fatal("flag judgment not visible to executor lease")
	}
}

func TestIsolatedTokenRejectsOwnerAndEnvironment(t *testing.T) {
	s, f, run := claimedPolicyRun(t)
	original := db.ExecutorExecutionOwner(f.ConnectorID)
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET execution_owner='server:other' WHERE id=$1`, run.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.consumeAgentToken(run.MCP.Token); ok {
		t.Error("owner mismatch accepted")
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET execution_owner=$2 WHERE id=$1`, run.SessionID, original); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE execution_environments SET state='stopping' WHERE session_id=$1`, run.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.consumeAgentToken(run.MCP.Token); ok {
		t.Error("cleaned/failing environment accepted")
	}
}
