package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fakeCollabMCP 起一个返回九工具结果的 /mcp/worker 端点。
func fakeCollabMCP(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var result any
		switch req.Params.Name {
		case "claim_intent":
			result = Assignment{ID: 1, SessionID: 1, Epoch: 1, IntentID: 7, WorkerSlot: 0, Generation: 1, State: "running"}
		case "renew_work":
			result = Assignment{ID: 1, IntentID: 7, Generation: 1, State: "running", ControlSeq: 2}
		case "record_fact":
			result = map[string]any{"fact_id": 42}
		case "complete_intent":
			result = map[string]any{"completed": true}
		default:
			result = map[string]any{}
		}
		text, _ := json.Marshal(result)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 1,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(text)}},
				"isError": false,
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// U5：guest 协作客户端经 MCP 领取/续租/回写/完成。
func TestCollabClientClaimRenewRecordComplete(t *testing.T) {
	srv := fakeCollabMCP(t)
	c, err := NewCollabClient(srv.URL, "tok", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := c.ClaimIntent(ctx, "op-1", 0)
	if err != nil || a.IntentID != 7 || a.Generation != 1 || a.WorkerSlot != 0 {
		t.Fatalf("claim: %+v %v", a, err)
	}
	rn, err := c.RenewWork(ctx, 7, 1, 0)
	if err != nil || rn.ControlSeq != 2 {
		t.Fatalf("renew: %+v %v", rn, err)
	}
	fid, err := c.RecordFact(ctx, "op-2", 7, 1, map[string]any{"summary": "x"})
	if err != nil || fid != 42 {
		t.Fatalf("record fact: %d %v", fid, err)
	}
	ok, err := c.CompleteIntent(ctx, "op-3", 7, 1, "done", "solved")
	if err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
}