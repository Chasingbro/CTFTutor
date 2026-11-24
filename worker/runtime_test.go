package worker

import (
	"context"
	"encoding/json"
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