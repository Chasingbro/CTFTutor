package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// TestCollaborativeDualSlotRealContainer 是 AE1 双 slot 同环境真实容器 E2E（opt-in
// CTF_COLLAB_DUALSLOT_E2E=1，需 ctftutor-worker:u8 镜像）。一个容器内 2 个 worker slot
// 各领一个意图（同意图竞争单赢家、不同意图并行），单环境、清理 absent。
func TestCollaborativeDualSlotRealContainer(t *testing.T) {
	if os.Getenv("CTF_COLLAB_DUALSLOT_E2E") != "1" {
		t.Skip("explicit dual-slot real-container opt-in required (CTF_COLLAB_DUALSLOT_E2E=1)")
	}
	imageBytes, err := exec.Command("docker", "image", "inspect", "ctftutor-worker:u8", "--format", "{{.Id}}").Output()
	if err != nil {
		t.Fatalf("worker image ctftutor-worker:u8 required: %v", err)
	}
	imageDigest := strings.TrimSpace(string(imageBytes))

	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-fake",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": "investigated"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer modelSrv.Close()

	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	plannerID := seedSolveProfile(t, s, "openai", "planner-model", "sk-test-planner")
	workerID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "dualslot-worker-" + serverUniqueSuffix(), Format: "openai", Model: "worker-model",
		APIKey: "sk-test-worker", BaseURL: modelSrv.URL, ContextWindowK: 8, MaxTokens: 512,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, workerID) })

	body := solveRunBody(f, plannerID, workerID, "dualslot-e2e")
	body["worker_limit"] = 2
	code, out := connectorCall(t, s, f.OwnerToken, "POST", fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), body)
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)

	// 两个 open 意图供两个 slot 领取。
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, f.TaskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	es := s.m.pg.Exploration(expID)
	intentA, err := es.AddIntent(map[string]any{"summary": "intent A"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intentB, err := es.AddIntent(map[string]any{"summary": "intent B"}, 4, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	platformSrv := httptest.NewServer(s.Handler())
	defer platformSrv.Close()
	deadline := time.Now().Add(60 * time.Second)
	mcpTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "executor:dualslot", Slot: 0, Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}
	modelTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudWorkerModel, SessionID: sessID, Epoch: 1, Owner: "executor:dualslot", Slot: 0, Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}

	wsRoot := t.TempDir()
	policyPath := filepath.Join(t.TempDir(), "policy.json")
	policyJSON, _ := json.Marshal(map[string]any{
		"version": "builtin-v1", "backends": []string{"container"}, "workspace_root": wsRoot,
		"limits":   executor.Resources{VCPUs: 2, MemoryBytes: 512 << 20, DiskBytes: 128 << 20, ArtifactBytes: 1 << 20},
		"images":   []map[string]string{{"id": "worker", "digest": imageDigest}},
		"networks": []map[string]string{{"name": "builtin-internal", "mode": "internal"}},
	})
	if err := os.WriteFile(policyPath, policyJSON, 0600); err != nil {
		t.Fatal(err)
	}
	policy, err := executor.LoadPolicy(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := executor.BuiltinWorkerManifest{
		Version: "builtin-v1", Image: executor.ImagePolicy{ID: "worker", Digest: imageDigest},
		WorkerBinary: "/opt/ctftutor/ctftutor-worker", Network: "builtin-internal", Slots: 2,
	}
	runtime, err := executor.NewBuiltinContainerRuntime(policy, platformSrv.URL, manifest)
	if err != nil {
		t.Fatal(err)
	}
	payload := executor.RunStartPayload{
		ProtocolVersion: executor.RunProtocolVersion,
		RunID:           fmt.Sprintf("%d-1", sessID),
		SessionID:       sessID, Epoch: 1, ConnectionID: f.ConnectionID, ConnectorID: f.ConnectorID, TaskID: f.TaskID,
		Backend: executor.BackendContainer, RuntimeKind: executor.KindBuiltinWorker,
		Image: "worker", Network: "builtin-internal", Workspace: fmt.Sprintf("run-%d-1", sessID),
		Resources:    executor.RunResources{VCPUs: 2, MemoryBytes: 512 << 20, DiskBytes: 128 << 20, ArtifactBytes: 1 << 20},
		PolicyDigest: policy.Digest(),
		TimeoutMS:    45000, Deadline: deadline,
		MCP:   &executor.RunMCPCapability{EndpointID: executor.MCPEndpointSession, Token: mcpTok},
		Model: &executor.RunModelCapability{EndpointID: executor.MCPEndpointWorkerModel, Token: modelTok},
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	result, runErr := runtime.RunReady(runCtx, payload, func(string, string) error { return nil }, func() error { return nil })
	t.Logf("dual-slot run: exit=%d err=%v", result.ExitCode, runErr)

	evidence, cleanErr := runtime.Clean(context.Background(), payload)
	if cleanErr != nil {
		t.Fatalf("cleanup: %v", cleanErr)
	}
	if !strings.Contains(evidence, "container=absent") || !strings.Contains(evidence, "network=absent") {
		t.Fatalf("cleanup evidence must show absent: %q", evidence)
	}

	// AE1：两个意图各被一个 slot 领取（单赢家），两个不同 slot。
	var countA, countB int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM worker_assignments WHERE session_id=$1 AND intent_id=$2`, sessID, intentA).Scan(&countA); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM worker_assignments WHERE session_id=$1 AND intent_id=$2`, sessID, intentB).Scan(&countB); err != nil {
		t.Fatal(err)
	}
	if countA != 1 || countB != 1 {
		t.Fatalf("each intent must have exactly one winner: A=%d B=%d", countA, countB)
	}
	var distinctSlots int
	if err := s.m.pg.QueryRow(`SELECT count(DISTINCT worker_slot) FROM worker_assignments WHERE session_id=$1`, sessID).Scan(&distinctSlots); err != nil {
		t.Fatal(err)
	}
	if distinctSlots < 2 {
		t.Fatalf("two intents must be claimed by two distinct slots, got %d", distinctSlots)
	}
	t.Logf("dual-slot AE1 PASS: intentA=%d intentB=%d distinctSlots=%d cleanup=%q", countA, countB, distinctSlots, evidence)
}