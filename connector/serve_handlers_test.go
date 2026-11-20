package connector

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// serve 命令处理（计划 2026-11-20 U3）：发现命令 → 本机发现 → 上报，失败不 ack。

type fakeReporter struct {
	reqs []DiscoveryReportRequest
	resp DiscoveryReportResponse
	err  error
}

func (f *fakeReporter) report(ctx context.Context, req DiscoveryReportRequest) (*DiscoveryReportResponse, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	resp := f.resp
	resp.RequestID = req.RequestID
	return &resp, nil
}

func discoveryCommand(t *testing.T, id int64, requestID string) Command {
	t.Helper()
	payload, err := json.Marshal(DiscoveryRequest{ProtocolVersion: ProtocolVersion, RequestID: requestID})
	if err != nil {
		t.Fatal(err)
	}
	return Command{ID: id, Kind: DiscoveryCommandKind, Payload: payload}
}

func fakeInstalls() []DiscoveredInstall {
	return []DiscoveredInstall{
		{
			ClientKind: ClientKindClaude, Label: "Claude Code", Source: DiscoverSourcePath,
			Executable: `C:\Program Files\Claude\claude.exe`,
			Argv:       []string{`C:\Program Files\Claude\claude.exe`},
			Version:    "2.1.326", Identity: strings.Repeat("a", 64), State: DiscoverStateDiscovered,
		},
		{
			ClientKind: ClientKindPi, Label: "pi", Source: DiscoverSourceNPM,
			State: DiscoverStateUnsupported, Reason: "缺少 node",
		},
	}
}

func TestCommandHandlerDiscoveryReportsOnlyReadyClients(t *testing.T) {
	reporter := &fakeReporter{resp: DiscoveryReportResponse{ProtocolVersion: ProtocolVersion, Stored: 1}}
	h, err := NewCommandHandler(CommandHandlerOptions{
		Discover: func() ([]DiscoveredInstall, error) { return fakeInstalls(), nil },
		Report:   reporter.report,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(context.Background(), discoveryCommand(t, 7, "req-1")); err != nil {
		t.Fatalf("handle discovery: %v", err)
	}
	if len(reporter.reqs) != 1 {
		t.Fatalf("report calls = %d", len(reporter.reqs))
	}
	got := reporter.reqs[0]
	if got.RequestID != "req-1" || got.CommandID != 7 || got.ProtocolVersion != ProtocolVersion {
		t.Fatalf("report envelope = %+v", got)
	}
	// unsupported 的安装项不得出现在上报里：平台不能拿它去添加连接。
	if len(got.Clients) != 1 || got.Clients[0].RuntimeKind != ClientKindClaude {
		t.Fatalf("reported clients = %+v", got.Clients)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("handler produced an invalid report: %v", err)
	}
}

func TestCommandHandlerFailureMeansNoAck(t *testing.T) {
	cases := []struct {
		name     string
		cmd      Command
		discover DiscoveryRunner
		reporter *fakeReporter
		want     error
	}{
		{
			name:     "bad json payload",
			cmd:      Command{ID: 1, Kind: DiscoveryCommandKind, Payload: json.RawMessage(`{`)},
			discover: func() ([]DiscoveredInstall, error) { return nil, nil },
			reporter: &fakeReporter{},
			want:     ErrDiscoveryRejected,
		},
		{
			name:     "missing request id",
			cmd:      Command{ID: 2, Kind: DiscoveryCommandKind, Payload: json.RawMessage(`{}`)},
			discover: func() ([]DiscoveredInstall, error) { return nil, nil },
			reporter: &fakeReporter{},
			want:     ErrDiscoveryRejected,
		},
		{
			name:     "discovery failure",
			cmd:      discoveryCommand(t, 3, "req-3"),
			discover: func() ([]DiscoveredInstall, error) { return nil, errors.New("磁盘不可读") },
			reporter: &fakeReporter{},
			want:     nil,
		},
		{
			name:     "report failure",
			cmd:      discoveryCommand(t, 4, "req-4"),
			discover: func() ([]DiscoveredInstall, error) { return fakeInstalls(), nil },
			reporter: &fakeReporter{err: errors.New("平台不可达")},
			want:     nil,
		},
		{
			name:     "unhandled kind",
			cmd:      Command{ID: 5, Kind: "cancel_run"},
			discover: func() ([]DiscoveredInstall, error) { return nil, nil },
			reporter: &fakeReporter{},
			want:     ErrCommandUnsupported,
		},
	}
	for _, c := range cases {
		h, err := NewCommandHandler(CommandHandlerOptions{Discover: c.discover, Report: c.reporter.report})
		if err != nil {
			t.Fatalf("%s: build handler: %v", c.name, err)
		}
		err = h.Handle(context.Background(), c.cmd)
		if err == nil {
			t.Fatalf("%s: expected failure (caller must not ack)", c.name)
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Fatalf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestCommandHandlerNoticeIsAckedWithoutSideEffect(t *testing.T) {
	reporter := &fakeReporter{}
	h, err := NewCommandHandler(CommandHandlerOptions{
		Discover: func() ([]DiscoveredInstall, error) { return nil, errors.New("不该被调用") },
		Report:   reporter.report,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(context.Background(), Command{ID: 9, Kind: "notice", Payload: json.RawMessage(`{"text":"hi"}`)}); err != nil {
		t.Fatalf("notice: %v", err)
	}
	if len(reporter.reqs) != 0 {
		t.Fatal("notice must not trigger discovery")
	}
}

func TestNewCommandHandlerRequiresDependencies(t *testing.T) {
	if _, err := NewCommandHandler(CommandHandlerOptions{Report: (&fakeReporter{}).report}); err == nil {
		t.Fatal("missing discover runner must be rejected")
	}
	if _, err := NewCommandHandler(CommandHandlerOptions{Discover: func() ([]DiscoveredInstall, error) { return nil, nil }}); err == nil {
		t.Fatal("missing reporter must be rejected")
	}
}

func TestDiscoveryReportValidation(t *testing.T) {
	ok := DiscoveryReportRequest{
		ProtocolVersion: ProtocolVersion,
		RequestID:       "req",
		Clients: []DiscoveredClient{{
			ClientKey: "claude:0123456789abcdef", RuntimeKind: ClientKindClaude,
			Label: "Claude Code", Version: "2.1.326",
			IdentitySHA256: strings.Repeat("b", 64),
			Argv:           []string{`C:\Program Files\Claude\claude.exe`},
		}},
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("baseline report rejected: %v", err)
	}
	bad := []struct {
		name string
		mod  func(*DiscoveryReportRequest)
	}{
		{"protocol", func(r *DiscoveryReportRequest) { r.ProtocolVersion = ProtocolVersion + 1 }},
		{"missing request id", func(r *DiscoveryReportRequest) { r.RequestID = "" }},
		{"unknown runtime", func(r *DiscoveryReportRequest) { r.Clients[0].RuntimeKind = "cursor" }},
		{"client key kind mismatch", func(r *DiscoveryReportRequest) { r.Clients[0].ClientKey = "pi:0123456789abcdef" }},
		{"identity not hex", func(r *DiscoveryReportRequest) { r.Clients[0].IdentitySHA256 = strings.Repeat("z", 64) }},
		{"argv too long", func(r *DiscoveryReportRequest) {
			r.Clients[0].Argv = []string{strings.Repeat("x", MaxDiscoveredArgBytes+1)}
		}},
	}
	for _, c := range bad {
		req := ok
		clients := append([]DiscoveredClient(nil), ok.Clients...)
		req.Clients = clients
		c.mod(&req)
		if err := req.Validate(); err == nil {
			t.Fatalf("%s: expected rejection", c.name)
		}
	}
}
