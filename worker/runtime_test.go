package worker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/executor"
)

// U5：supervisor slot 经 fake MCP+中继跑 claim→LLM 循环→complete→再 claim。
func TestSupervisorSlotClaimRunComplete(t *testing.T) {
	var claims, completes int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/mcp/worker"):
			var req struct {
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var result any
			switch req.Params.Name {
			case "claim_intent":
				if atomic.AddInt32(&claims, 1) == 1 {
					result = Assignment{ID: 1, SessionID: 1, Epoch: 1, IntentID: 7, WorkerSlot: 0, Generation: 1, State: "running"}
				} else {
					result = map[string]any{"wait": true}
				}
			case "complete_intent":
				atomic.AddInt32(&completes, 1)
				result = map[string]any{"completed": true}
			default:
				result = map[string]any{}
			}
			text, _ := json.Marshal(result)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}, "isError": false}})
		case strings.HasPrefix(r.URL.Path, "/worker/model"):
			out := executor.CompleteResponseDTO{
				ProtocolVersion: executor.ModelProtocolVersion, CallID: "c1",
				Message:      executor.ModelMessageDTO{Role: "assistant", Content: []executor.ModelContentBlockDTO{{Type: "text", Text: "investigated"}}},
				FinishReason: "stop", Usage: executor.ModelUsageDTO{InputTokens: 10, OutputTokens: 5},
			}
			frame, _ := executor.EncodeModelFrame(out)
			_, _ = w.Write(frame)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sup, err := NewSupervisor(SupervisorConfig{
		BaseURL: srv.URL, MCPToken: "m", ModelToken: "mo", SessionID: 1, Epoch: 1,
		Slots: 1, IdleWait: 10 * time.Millisecond, SystemPrompt: []string{"worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = sup.RunSlot(ctx, 0)
	if atomic.LoadInt32(&claims) == 0 {
		t.Fatal("slot must claim intent")
	}
	if atomic.LoadInt32(&completes) == 0 {
		t.Fatal("slot must complete the intent after the LLM loop")
	}
}

// 验证 runOneIntent 拉取 GetWorkContext 注入 mandate、执行期周期 RenewWork 续租、
// 并在自然完成后回写 RecordFact 与 CompleteIntent(done)。
func TestSupervisorRunOneIntentContextRenewAndFact(t *testing.T) {
	var claims, contexts, renews, facts, completes int32
	var seenPrompt atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/mcp/worker"):
			var req struct {
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var result any
			switch req.Params.Name {
			case "claim_intent":
				if atomic.AddInt32(&claims, 1) == 1 {
					result = Assignment{ID: 1, SessionID: 1, Epoch: 1, IntentID: 9, WorkerSlot: 0, Generation: 1, State: "running"}
				} else {
					result = map[string]any{"wait": true}
				}
			case "get_work_context":
				atomic.AddInt32(&contexts, 1)
				result = map[string]any{"intent": map[string]any{"id": 9, "summary": "explain 2+2=4"}}
			case "renew_work":
				atomic.AddInt32(&renews, 1)
				result = Assignment{ID: 1, SessionID: 1, Epoch: 1, IntentID: 9, WorkerSlot: 0, Generation: 1, State: "running"}
			case "record_fact":
				atomic.AddInt32(&facts, 1)
				result = map[string]any{"fact_id": 42}
			case "complete_intent":
				atomic.AddInt32(&completes, 1)
				result = map[string]any{"completed": true}
			default:
				result = map[string]any{}
			}
			text, _ := json.Marshal(result)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}, "isError": false}})
		case strings.HasPrefix(r.URL.Path, "/worker/model"):
			rawBody, _ := io.ReadAll(r.Body)
			seenPrompt.Store(string(rawBody))
			// 模拟模型耗时，让续租心跳至少触发一次，并返回标准中继 SSE 流帧。
			time.Sleep(60 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			writeEv := func(ev executor.StreamEventDTO) {
				frame, _ := executor.EncodeModelFrame(ev)
				_, _ = w.Write([]byte("data: " + string(frame) + "\n\n"))
			}
			writeEv(executor.StreamEventDTO{ProtocolVersion: executor.ModelProtocolVersion, CallID: "c2", Seq: 1, Type: executor.ModelEventTextDelta, Text: "2+2=4 verified"})
			writeEv(executor.StreamEventDTO{ProtocolVersion: executor.ModelProtocolVersion, CallID: "c2", Seq: 2, Type: executor.ModelEventMessageDelta, StopReason: "stop", Usage: &executor.ModelUsageDTO{InputTokens: 15, OutputTokens: 8}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sup, err := NewSupervisor(SupervisorConfig{
		BaseURL: srv.URL, MCPToken: "m", ModelToken: "mo", SessionID: 1, Epoch: 1,
		Slots: 1, IdleWait: 10 * time.Millisecond, RenewInterval: 20 * time.Millisecond, SystemPrompt: []string{"worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_ = sup.RunSlot(ctx, 0)

	if atomic.LoadInt32(&contexts) == 0 {
		t.Fatal("worker must fetch get_work_context before running LLM loop")
	}
	prompt, _ := seenPrompt.Load().(string)
	if !strings.Contains(prompt, "explain 2+2=4") {
		t.Fatalf("mandate must include work context summary, got %q", prompt)
	}
	if atomic.LoadInt32(&renews) == 0 {
		t.Fatal("worker must renew lease during long LLM execution")
	}
	if atomic.LoadInt32(&facts) == 0 {
		t.Fatal("worker must record_fact on natural done completion")
	}
	if atomic.LoadInt32(&completes) == 0 {
		t.Fatal("worker must call complete_intent")
	}
}