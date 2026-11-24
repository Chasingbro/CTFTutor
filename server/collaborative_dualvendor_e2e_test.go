package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// TestCollaborativeDualVendorRelay 是 AE2 双厂商独立路由验收（opt-in
// CTF_COLLAB_DUALVENDOR_E2E=1，fake provider 离线可跑）。planner profile A 与 worker
// profile B 不同厂商/模型；中继按 worker 快照 profile B 路由（run_model_calls 记 B），
// 与 planner A 独立；响应/事件无两侧原始 key。
func TestCollaborativeDualVendorRelay(t *testing.T) {
	if os.Getenv("CTF_COLLAB_DUALVENDOR_E2E") != "1" {
		t.Skip("explicit dual-vendor opt-in required (CTF_COLLAB_DUALVENDOR_E2E=1)")
	}
	// 厂商 B（worker）fake 端点。
	vendorB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-vendor-B-secret" {
			t.Errorf("worker relay must use vendor B key, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-B",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": "from-B"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer vendorB.Close()

	s, _ := newCTFTestServer(t)
	f := seedIsolatedFixture(t, s, executor.BackendContainer)
	enableContainerProfile(s)
	// 厂商 A（planner）：不同模型/端点（不实际调用，仅证明快照独立）。
	plannerID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "vendor-A-" + serverUniqueSuffix(), Format: "openai", Model: "model-A",
		APIKey: "sk-vendor-A-secret", BaseURL: "http://vendor-a.invalid", ContextWindowK: 8, MaxTokens: 512,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, plannerID) })
	workerID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "vendor-B-" + serverUniqueSuffix(), Format: "openai", Model: "model-B",
		APIKey: "sk-vendor-B-secret", BaseURL: vendorB.URL, ContextWindowK: 8, MaxTokens: 512,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, workerID) })

	code, out := connectorCall(t, s, f.OwnerToken, "POST", fmt.Sprintf("/api/tasks/%d/solve-runs", f.TaskID), solveRunBody(f, plannerID, workerID, "dualvendor"))
	if code != 200 {
		t.Fatalf("dispatch: %d %v", code, out)
	}
	sessID := dispatchSessionID(t, out)
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, f.TaskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.m.pg.Exploration(expID).AddIntent(map[string]any{"summary": "i"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.ClaimWork(db.ClaimWorkRequest{SessionID: sessID, Epoch: 1, IntentID: intentID, WorkerSlot: 0}); err != nil {
		t.Fatal(err)
	}

	platformSrv := httptest.NewServer(s.Handler())
	defer platformSrv.Close()
	modelTok, err := s.IssueWorkerCapability(WorkerCapability{Aud: AudWorkerModel, SessionID: sessID, Epoch: 1, Owner: "executor:dv", Slot: 0, Deadline: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}

	// guest 经中继调模型（worker profile B）。
	reqDTO := executor.CompletionRequestDTO{
		ProtocolVersion: executor.ModelProtocolVersion, CallID: "dv-call-1", AttemptNo: 1, MaxTokens: 64,
		Messages: []executor.ModelMessageDTO{{Role: "user", Content: []executor.ModelContentBlockDTO{{Type: "text", Text: "hi"}}}},
	}
	reqBody, _ := executor.EncodeModelFrame(reqDTO)
	httpReq, _ := http.NewRequest("POST", platformSrv.URL+fmt.Sprintf("/worker/model?intent_id=%d&generation=1", intentID), strings.NewReader(string(reqBody)))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+modelTok)
	res, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("relay status: %d", res.StatusCode)
	}
	respBody, _ := io.ReadAll(res.Body)
	// AE2：响应来自厂商 B，且无两侧原始 key 泄漏。
	if !strings.Contains(string(respBody), "from-B") {
		t.Fatalf("relay must route to vendor B: %s", respBody)
	}
	for _, leak := range []string{"sk-vendor-A-secret", "sk-vendor-B-secret"} {
		if strings.Contains(string(respBody), leak) {
			t.Fatalf("relay response leaks raw key %q", leak)
		}
	}
	// 账本记 worker profile B（与 planner A 独立）。
	var role string
	var profileID int64
	if err := s.m.pg.QueryRow(`SELECT role, profile_id FROM run_model_calls WHERE session_id=$1 AND call_id='dv-call-1'`, sessID).Scan(&role, &profileID); err != nil {
		t.Fatalf("model call must be recorded: %v", err)
	}
	if role != "worker" || profileID != workerID {
		t.Fatalf("relay must account worker profile B: role=%s profile=%d (worker=%d planner=%d)", role, profileID, workerID, plannerID)
	}
	if plannerID == workerID {
		t.Fatal("planner and worker profiles must differ")
	}
	t.Logf("dual-vendor AE2 PASS: relay routed to worker profile B (%d), planner A (%d) independent, no key leak", workerID, plannerID)
}