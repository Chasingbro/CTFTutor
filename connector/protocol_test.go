package connector

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	cases := []struct {
		msgType string
		payload any
	}{
		{MsgPairRedeem, PairRedeemRequest{ProtocolVersion: ProtocolVersion, Code: "ABCDE-FGHJK", DeploymentFingerprint: "fp1-x"}},
		{MsgPairRedeemResult, PairRedeemResponse{ProtocolVersion: ProtocolVersion, ConnectorID: 3, ConnectorToken: "secret"}},
		{MsgHeartbeat, HeartbeatRequest{ProtocolVersion: ProtocolVersion}},
		{MsgHeartbeatAck, HeartbeatResponse{ProtocolVersion: ProtocolVersion, ConnectorID: 3}},
		{MsgDiscoveryRequest, DiscoveryRequest{ProtocolVersion: ProtocolVersion, RequestID: "r1"}},
		{MsgDiscoveryResult, DiscoveryResult{ProtocolVersion: ProtocolVersion, RequestID: "r1", Clients: []DiscoveredClient{{ClientKey: "claude"}}}},
		{MsgConfigPreview, ConfigPreviewRequest{ProtocolVersion: ProtocolVersion, RuntimeKind: "pi", ConfigSource: "client"}},
		{MsgConfigPreviewResult, ConfigPreview{ProtocolVersion: ProtocolVersion, Fields: []string{"base_url"}}},
		{MsgRunStart, StartCommand{ProtocolVersion: ProtocolVersion, SessionID: 1, Epoch: 2}},
		{MsgRunOutput, OutputEvent{ProtocolVersion: ProtocolVersion, SessionID: 1, Epoch: 2, Seq: 5, Stream: "stdout", Text: "hi"}},
		{MsgRunCancel, CancelCommand{ProtocolVersion: ProtocolVersion, SessionID: 1, Epoch: 2, Reason: "user"}},
		{MsgAuditSummary, AuditSummary{ProtocolVersion: ProtocolVersion, Event: "pair", Outcome: "ok", Count: 1}},
		{MsgError, ErrorResponse{Code: "x", Error: "y"}},
	}
	for _, c := range cases {
		env, err := NewEnvelope(c.msgType, "id-1", c.payload)
		if err != nil {
			t.Fatalf("%s: new envelope: %v", c.msgType, err)
		}
		if env.Version != ProtocolVersion {
			t.Fatalf("%s: version = %d", c.msgType, env.Version)
		}
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("%s: marshal: %v", c.msgType, err)
		}
		back, err := DecodeEnvelope(raw)
		if err != nil {
			t.Fatalf("%s: decode: %v", c.msgType, err)
		}
		if back.Type != c.msgType || back.ID != "id-1" {
			t.Fatalf("%s: roundtrip mismatch: %+v", c.msgType, back)
		}
	}
}

func TestNewEnvelopeRejectsUnknownType(t *testing.T) {
	if _, err := NewEnvelope("run.shell", "", nil); !errors.Is(err, ErrUnknownMessageType) {
		t.Fatalf("expected unknown message type, got %v", err)
	}
}

func TestDecodeEnvelopeRejectsUnknownVersion(t *testing.T) {
	raw := []byte(`{"version":2,"type":"heartbeat"}`)
	_, err := DecodeEnvelope(raw)
	if !errors.Is(err, ErrUnsupportedProtocolVersion) {
		t.Fatalf("expected version rejection, got %v", err)
	}
	// 未知版本先于未知类型报错，避免把版本问题误诊成路由问题。
	raw = []byte(`{"version":9,"type":"run.shell"}`)
	if _, err := DecodeEnvelope(raw); !errors.Is(err, ErrUnsupportedProtocolVersion) {
		t.Fatalf("expected version rejection first, got %v", err)
	}
}

func TestDecodeEnvelopeRejectsUnknownTypeAndBadJSON(t *testing.T) {
	if _, err := DecodeEnvelope([]byte(`{"version":1,"type":"run.shell"}`)); !errors.Is(err, ErrUnknownMessageType) {
		t.Fatalf("expected unknown type, got %v", err)
	}
	if _, err := DecodeEnvelope([]byte(`not json`)); err == nil {
		t.Fatal("bad json must fail")
	}
}

func TestPairRedeemRequestValidate(t *testing.T) {
	base := PairRedeemRequest{ProtocolVersion: ProtocolVersion, Code: "ABCDE-FGHJK", DeploymentFingerprint: "fp1-x"}
	if err := base.Validate(); err != nil {
		t.Fatalf("base should validate: %v", err)
	}
	bad := []PairRedeemRequest{
		{ProtocolVersion: 2, Code: "x", DeploymentFingerprint: "fp"},
		{ProtocolVersion: ProtocolVersion, Code: "", DeploymentFingerprint: "fp"},
		{ProtocolVersion: ProtocolVersion, Code: "x", DeploymentFingerprint: ""},
	}
	for i, r := range bad {
		if err := r.Validate(); err == nil {
			t.Fatalf("case %d should fail", i)
		}
	}
}

func TestControlAndAckValidate(t *testing.T) {
	if err := (ControlRequest{ProtocolVersion: ProtocolVersion, WaitMS: -1}).Validate(); err == nil {
		t.Fatal("negative wait must fail")
	}
	if err := (ControlRequest{ProtocolVersion: 3}).Validate(); !errors.Is(err, ErrUnsupportedProtocolVersion) {
		t.Fatalf("version mismatch must fail: %v", err)
	}
	if err := (ControlRequest{ProtocolVersion: ProtocolVersion, WaitMS: 25000}).Validate(); err != nil {
		t.Fatalf("25s wait should validate: %v", err)
	}
	if err := (AckRequest{ProtocolVersion: ProtocolVersion}).Validate(); err == nil {
		t.Fatal("empty ack must fail")
	}
	if err := (HeartbeatRequest{ProtocolVersion: ProtocolVersion}).Validate(); err != nil {
		t.Fatalf("heartbeat should validate: %v", err)
	}
}

func TestPairRedeemResponseStringRedactsToken(t *testing.T) {
	resp := PairRedeemResponse{ConnectorID: 4, OwnerUsername: "owner", ConnectorToken: "tok-super-secret"}
	if strings.Contains(resp.String(), "tok-super-secret") {
		t.Fatalf("String leaks token: %s", resp.String())
	}
}

// AuditSummary 只允许非秘密字段：新增字段若带 token/key/flag 语义会让本测试失败。
func TestAuditSummaryHasNoSecretFields(t *testing.T) {
	raw, err := json.Marshal(AuditSummary{Event: "pair", Outcome: "ok", ConnectorID: 1, SessionID: 2, Epoch: 3, Count: 4})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"protocol_version": true, "event": true, "outcome": true,
		"connector_id": true, "session_id": true, "epoch": true, "count": true,
	}
	for k := range m {
		if !allowed[k] {
			t.Fatalf("audit summary gained unexpected field %q: %s", k, raw)
		}
		lower := strings.ToLower(k)
		for _, banned := range []string{"token", "secret", "key", "password", "flag"} {
			if strings.Contains(lower, banned) {
				t.Fatalf("audit summary field %q looks secret: %s", k, raw)
			}
		}
	}
}

func TestPairingPreviewHasNoToken(t *testing.T) {
	raw, _ := json.Marshal(PairingPreview{OwnerUsername: "owner", DeploymentFingerprint: "fp1-x"})
	if strings.Contains(string(raw), "token") {
		t.Fatalf("preview must not carry token: %s", raw)
	}
}
