package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 设备端运行接口的客户端封装：路径固定、payload 形状与错误透传。

func TestClientRunCallsPostToFixedPaths(t *testing.T) {
	var paths []string
	var lastEpoch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/agenthub/connector/runs/claim":
			_, _ = w.Write([]byte(`{"protocol_version":1,"server_time":"2026-11-20T00:00:00Z"}`))
		case "/api/agenthub/connector/runs/events":
			lastEpoch = r.Header.Get("X-CTF-Run-Epoch")
			_, _ = w.Write([]byte(`{"protocol_version":1,"accepted":1,"last_seq":3}`))
		case "/api/agenthub/connector/runs/lease":
			_, _ = w.Write([]byte(`{"protocol_version":1,"valid":false,"stop":true,"final_status":"canceled","reason":"user_canceled"}`))
		case "/api/agenthub/connector/runs/stop":
			_, _ = w.Write([]byte(`{"protocol_version":1,"ok":true,"session_status":"canceled"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(ClientOptions{BaseURL: srv.URL, Token: "device-token", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run, err := c.ClaimRun(ctx)
	if err != nil || run != nil {
		t.Fatalf("无授权时应返回空: %v %v", run, err)
	}
	evs, err := c.SendRunEvents(ctx, RunEventsRequest{SessionID: 5, Epoch: 2,
		Events: []RunEvent{{Seq: 3, Stream: StreamStdout, Text: "x"}}})
	if err != nil || evs.Accepted != 1 || evs.LastSeq != 3 {
		t.Fatalf("events: %+v %v", evs, err)
	}
	lease, err := c.CheckRunLease(ctx, RunLeaseRequest{SessionID: 5, Epoch: 2})
	if err != nil || lease.Valid || !lease.Stop || lease.FinalStatus != "canceled" {
		t.Fatalf("lease: %+v %v", lease, err)
	}
	stop, err := c.AckRunStop(ctx, RunStopRequest{SessionID: 5, Epoch: 2, FinalStatus: "canceled"})
	if err != nil || !stop.OK || stop.SessionStatus != "canceled" {
		t.Fatalf("stop: %+v %v", stop, err)
	}
	want := []string{
		"/api/agenthub/connector/runs/claim",
		"/api/agenthub/connector/runs/events",
		"/api/agenthub/connector/runs/lease",
		"/api/agenthub/connector/runs/stop",
	}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("请求路径 = %v", paths)
	}
	if lastEpoch != "" {
		t.Fatalf("客户端不该伪造 epoch 头（由平台会话令牌定身份）: %q", lastEpoch)
	}
}

func TestClientRunEventsValidateLocally(t *testing.T) {
	c, err := NewClient(ClientOptions{BaseURL: "http://127.0.0.1:1", Token: "t", AllowPlaintextLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendRunEvents(context.Background(), RunEventsRequest{SessionID: 1, Epoch: 1}); err == nil {
		t.Fatal("空事件批应被本地拒绝")
	}
	// done 的合法性由平台裁决；协议层只保证形状可传输。
	if err := (RunStopRequest{ProtocolVersion: ProtocolVersion, SessionID: 1, Epoch: 1, FinalStatus: "done"}).Validate(); err != nil {
		t.Fatalf("done 停止确认应可通过协议校验: %v", err)
	}
}
