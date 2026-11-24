package executor

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// U6：guest↔executor stdio 帧编解码往返。
func TestWorkerFrameRoundTrip(t *testing.T) {
	payload, _ := json.Marshal(WorkerMCPCall{Method: "tools/call", Params: json.RawMessage(`{"name":"claim_intent"}`)})
	in := WorkerFrame{Type: WorkerFrameMCP, Seq: 1, ID: 7, Slot: 0, Payload: payload}
	enc, err := EncodeWorkerFrame(in)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	r := newWorkerFrameReader(bytes.NewReader(enc))
	out, err := r.Next()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Type != in.Type || out.Seq != in.Seq || out.ID != in.ID || out.Slot != in.Slot {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", out, in)
	}
}

// U6：帧校验拒绝非法 seq/类型/字段组合。
func TestWorkerFrameValidateRejects(t *testing.T) {
	bad := []WorkerFrame{
		{Type: WorkerFrameMCP, Seq: 0, ID: 1},                       // seq 非正
		{Type: "bogus", Seq: 1},                                     // 未知类型
		{Type: WorkerFrameModel, Seq: 1, CallID: ""},                // model 缺 call_id
		{Type: WorkerFrameMCP, Seq: 1, ID: 0},                       // mcp 缺请求 id
		{Type: WorkerFrameHello, Seq: 1, CallID: "x"},               // hello 不能带 call_id
		{Type: WorkerFrameMCP, Seq: 1, ID: 1, Slot: 99},             // slot 超限
	}
	for i, f := range bad {
		if err := f.Validate(); err == nil {
			t.Fatalf("case %d must be rejected: %+v", i, f)
		}
	}
}

// U6：控制帧（续租/停止）走优先车道，模型帧走 bulk。
func TestWorkerFrameLanePriority(t *testing.T) {
	ctrl := []string{WorkerFrameRenew, WorkerFrameStop, WorkerFrameStopAck, WorkerFrameHello, WorkerFrameError}
	for _, ty := range ctrl {
		if (WorkerFrame{Type: ty}).Lane() != WorkerLaneControl {
			t.Fatalf("%s must be control lane", ty)
		}
	}
	bulk := []string{WorkerFrameModel, WorkerFrameModelEvent, WorkerFrameMCP}
	for _, ty := range bulk {
		if (WorkerFrame{Type: ty}).Lane() != WorkerLaneBulk {
			t.Fatalf("%s must be bulk lane", ty)
		}
	}
}

// U6：超帧上限拒绝（先取消上游）。
func TestWorkerFrameOversizeRejected(t *testing.T) {
	big := strings.Repeat("x", MaxModelFrameBytes+1)
	payload, _ := json.Marshal(WorkerMCPCall{Method: "tools/call", Params: json.RawMessage(`{"name":"` + big + `"}`)})
	f := WorkerFrame{Type: WorkerFrameMCP, Seq: 1, ID: 1, Payload: payload}
	if _, err := EncodeWorkerFrame(f); err == nil {
		t.Fatal("oversize frame must be rejected")
	}
}