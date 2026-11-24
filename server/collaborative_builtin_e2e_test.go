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

// TestCollaborativeBuiltinGuestRealContainer 是真实 builtin_worker guest 容器闭环
// opt-in E2E（计划 2026-11-23 U8/KTD9，AE1–AE3/AE5 的容器侧）。默认 skip；
// CTF_COLLAB_BUILTIN_E2E=1 开启，需先构建 ctftutor-worker:u8 镜像。
//
// 链路：平台派题 planner_worker → 签发 MCP/模型能力 → builtin runtime 起真容器
// （固定 worker 二进制，stdio 模式）→ guest 经 KTD6 帧管道 claim 意图（真 /mcp/worker）
// → 调模型中继（fake provider）→ complete → 容器清理对账。guest 无 HTTP 出站。
func TestCollaborativeBuiltinGuestRealContainer(t *testing.T) {
	if os.Getenv("CTF_COLLAB_BUILTIN_E2E") != "1" {
		t.Skip("explicit builtin guest real-container opt-in required (CTF_COLLAB_BUILTIN_E2E=1)")
	}
	imageBytes, err := exec.Command("docker", "image", "inspect", "ctftutor-worker:u8", "--format", "{{.Id}}").Output()
	if err != nil {
		t.Fatalf("worker image ctftutor-worker:u8 required (docker build -f deploy/executor/docker-worker.Dockerfile -t ctftutor-worker:u8 .): %v", err)
	}
	imageDigest := strings.TrimSpace(string(imageBytes))

	// fake 模型端点（openai 格式）：worker profile 指向它，中继经此调 fake provider。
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
		Name: "builtin-worker-" + serverUniqueSuffix(), Format: "openai", Model: "worker-model",
		APIKey: "sk-test-worker", BaseURL: modelSrv.URL, ContextWindowK: 8, MaxTokens: 512,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, workerID) })

	// 派题 planner_worker 运行。
	code, out := connectorCall(t, s, f.OwnerToken, "POST",
		fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), solveRunBody(f, plannerID, workerID, "builtin-e2e"))
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)

	// 种一个 open 意图供 guest 领取。
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, f.TaskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(expID).AddIntent(map[string]any{"summary": "builtin guest intent"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	// 平台 HTTP 服务（/mcp/worker + /worker/model 可达）。
	platformSrv := httptest.NewServer(s.Handler())
	defer platformSrv.Close()

	// 签发本次运行 MCP/模型能力（aud 分离）。
	deadline := time.Now().Add(60 * time.Second)
	mcpTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudMCPWorker, SessionID: sessID, Epoch: 1, Owner: "executor:builtin", Slot: 0, Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}
	modelTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudWorkerModel, SessionID: sessID, Epoch: 1, Owner: "executor:builtin", Slot: 0, Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}

	// 策略 + builtin 清单（镜像/网络登记一致）。
	wsRoot := t.TempDir()
	policyPath := filepath.Join(t.TempDir(), "policy.json")
	policyJSON, _ := json.Marshal(map[string]any{
		"version": "builtin-v1", "backends": []string{"container"}, "workspace_root": wsRoot,
		"limits":   executor.Resources{VCPUs: 1, MemoryBytes: 256 << 20, DiskBytes: 64 << 20, ArtifactBytes: 1 << 20},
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
		WorkerBinary: "/opt/ctftutor/ctftutor-worker", Network: "builtin-internal", Slots: 1,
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
		Resources:    executor.RunResources{VCPUs: 1, MemoryBytes: 256 << 20, DiskBytes: 64 << 20, ArtifactBytes: 1 << 20},
		PolicyDigest: policy.Digest(),
		TimeoutMS:    45000, Deadline: deadline,
		MCP:   &executor.RunMCPCapability{EndpointID: executor.MCPEndpointSession, Token: mcpTok},
		Model: &executor.RunModelCapability{EndpointID: executor.MCPEndpointWorkerModel, Token: modelTok},
	}

	// 驱动真实容器 guest 闭环；guest 完成意图后 idle 等待，由 ctx 超时收尾清理。
	runCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	readyCalled := false
	result, runErr := runtime.RunReady(runCtx, payload, func(string, string) error { return nil }, func() error { readyCalled = true; return nil })
	t.Logf("builtin guest run: exit=%d err=%v ready=%v", result.ExitCode, runErr, readyCalled)

	// 清理对账：真实容器/网络 absent。
	evidence, cleanErr := runtime.Clean(context.Background(), payload)
	if cleanErr != nil {
		t.Fatalf("cleanup: %v", cleanErr)
	}
	if !strings.Contains(evidence, "container=absent") || !strings.Contains(evidence, "network=absent") {
		t.Fatalf("cleanup evidence must show absent: %q", evidence)
	}
	// guest 经 MCP 领取了意图（领取记录存在）。
	var claims int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM worker_assignments WHERE session_id=$1 AND intent_id=$2`, sessID, intentID).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if claims == 0 {
		t.Fatalf("guest must have claimed the intent via MCP (no assignment recorded)")
	}
	t.Logf("builtin guest claimed intent %d (assignments=%d), cleanup=%q", intentID, claims, evidence)
}