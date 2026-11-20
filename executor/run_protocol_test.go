package executor

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

// U6a 纯逻辑测试：隔离执行器运行协议的解码严格性与载荷边界。
// 这些用例不需要数据库，也不启动任何后端。

const (
	fixtureRunDigest   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fixtureRunMCPToken = "mcp-fixture-token-notreal"
)

func fixtureRunStart() RunStartPayload {
	return RunStartPayload{
		ProtocolVersion: RunProtocolVersion,
		RunID:           "12-1",
		SessionID:       12,
		Epoch:           1,
		ConnectionID:    3,
		TaskID:          7,
		ConnectorID:     4,
		Backend:         BackendContainer,
		RuntimeKind:     "claude",
		Image:           "docker-worker",
		Network:         "ctftutor-executor-internal",
		Workspace:       "run-12-1",
		Resources:       RunResources{VCPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 8 << 30, ArtifactBytes: 1 << 20},
		PolicyDigest:    fixtureRunDigest,
		Prompt:          "只给题面与工具指引",
		TimeoutMS:       60000,
		Deadline:        time.Now().Add(time.Minute).UTC(),
		MCP:             &RunMCPCapability{EndpointID: MCPEndpointSession, Token: fixtureRunMCPToken},
	}
}

func TestRunStartPayloadValidation(t *testing.T) {
	valid := fixtureRunStart()
	if err := valid.Validate(); err != nil {
		t.Fatalf("合法载荷被拒: %v", err)
	}
	vm := fixtureRunStart()
	vm.Backend = BackendLinuxVM
	vm.Disk = "linux-worker-base-2026-11"
	if err := vm.Validate(); err != nil {
		t.Fatalf("合法 VM 载荷被拒: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*RunStartPayload)
	}{
		{"protocol_version", func(p *RunStartPayload) { p.ProtocolVersion = 0 }},
		{"session_id", func(p *RunStartPayload) { p.SessionID = 0 }},
		{"epoch", func(p *RunStartPayload) { p.Epoch = 0 }},
		{"run_id_empty", func(p *RunStartPayload) { p.RunID = "" }},
		{"run_id_separator", func(p *RunStartPayload) { p.RunID = "12/1" }},
		{"backend_server_local", func(p *RunStartPayload) { p.Backend = "server_local" }},
		{"backend_windows", func(p *RunStartPayload) { p.Backend = "windows_connector" }},
		{"runtime_custom", func(p *RunStartPayload) { p.RuntimeKind = "custom" }},
		{"runtime_empty", func(p *RunStartPayload) { p.RuntimeKind = "" }},
		{"image_empty", func(p *RunStartPayload) { p.Image = "" }},
		{"image_path", func(p *RunStartPayload) { p.Image = "D:/images/worker.tar" }},
		{"network_url", func(p *RunStartPayload) { p.Network = "https://gateway" }},
		{"workspace_parent", func(p *RunStartPayload) { p.Workspace = "../escape" }},
		{"workspace_absolute_unix", func(p *RunStartPayload) { p.Workspace = "/var/run/x" }},
		{"workspace_absolute_windows", func(p *RunStartPayload) { p.Workspace = `C:\runs\x` }},
		{"workspace_backslash", func(p *RunStartPayload) { p.Workspace = `runs\x` }},
		{"resources_zero", func(p *RunStartPayload) { p.Resources = RunResources{} }},
		{"policy_digest_not_sha256", func(p *RunStartPayload) { p.PolicyDigest = "latest" }},
		{"prompt_too_large", func(p *RunStartPayload) { p.Prompt = strings.Repeat("x", MaxRunPromptBytes+1) }},
		{"deadline_zero", func(p *RunStartPayload) { p.Deadline = time.Time{} }},
		{"timeout_zero", func(p *RunStartPayload) { p.TimeoutMS = 0 }},
		{"mcp_missing", func(p *RunStartPayload) { p.MCP = nil }},
		{"mcp_endpoint_unknown", func(p *RunStartPayload) { p.MCP = &RunMCPCapability{EndpointID: "https://example.test/mcp", Token: fixtureRunMCPToken} }},
		{"mcp_token_empty", func(p *RunStartPayload) { p.MCP = &RunMCPCapability{EndpointID: MCPEndpointSession} }},
		{"vm_without_disk", func(p *RunStartPayload) { p.Backend = BackendLinuxVM }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fixtureRunStart()
			tc.mutate(&p)
			if err := p.Validate(); err == nil {
				t.Fatalf("非法载荷通过了校验: %+v", p)
			}
		})
	}
}

// 载荷只允许登记 ID 与相对名：JSON 里不能出现命令、shell、DSN、设备令牌或 URL。
func TestRunStartPayloadHasNoForbiddenFields(t *testing.T) {
	raw, err := json.Marshal(fixtureRunStart())
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	denyKeys := map[string]bool{
		"argv": true, "command": true, "cmd": true, "shell": true, "args": true,
		"dsn": true, "database_url": true, "db_dsn": true, "password": true, "secret": true,
		"connector_token": true, "device_token": true, "host_path": true, "mount": true, "path": true,
		"flag": true, "expected_flag": true, "probe": true, "answer": true, "url": true,
	}
	scheme := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	absWindows := regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	absUnix := regexp.MustCompile(`^/[A-Za-z]`)
	var walk func(v any, key string)
	walk = func(v any, key string) {
		switch val := v.(type) {
		case map[string]any:
			for k, child := range val {
				if denyKeys[strings.ToLower(k)] {
					t.Fatalf("载荷含禁用字段 %q", k)
				}
				walk(child, k)
			}
		case []any:
			for _, child := range val {
				walk(child, key)
			}
		case string:
			if key == "token" || key == "reason" || key == "prompt" {
				return
			}
			if scheme.MatchString(val) || absWindows.MatchString(val) || absUnix.MatchString(val) {
				t.Fatalf("字段 %q 含 URL/宿主路径: %q", key, val)
			}
		}
	}
	walk(decoded, "")
}

func TestDecodeRunRequestRejectsUnknownFields(t *testing.T) {
	body := `{"protocol_version":1,"argv":["claude"]}`
	var req RunClaimRequest
	err := DecodeRunRequest(strings.NewReader(body), &req)
	if !errors.Is(err, ErrRunProtocolInvalid) {
		t.Fatalf("未知字段应被拒: %v", err)
	}

	var ok RunClaimRequest
	if err := DecodeRunRequest(strings.NewReader(`{"protocol_version":1}`), &ok); err != nil {
		t.Fatalf("合法请求被拒: %v", err)
	}

	var trailing RunClaimRequest
	if err := DecodeRunRequest(strings.NewReader(`{"protocol_version":1}{"protocol_version":1}`), &trailing); !errors.Is(err, ErrRunProtocolInvalid) {
		t.Fatalf("多值请求应被拒: %v", err)
	}
}

func TestRunEventsRequestValidation(t *testing.T) {
	ok := RunEventsRequest{ProtocolVersion: RunProtocolVersion, SessionID: 1, Epoch: 1,
		Events: []RunEvent{{Seq: 1, Stream: StreamStdout, Text: "line"}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("合法事件被拒: %v", err)
	}
	for _, tc := range []struct {
		name string
		req  func() RunEventsRequest
	}{
		{"no_events", func() RunEventsRequest {
			r := ok
			r.Events = nil
			return r
		}},
		{"unknown_stream", func() RunEventsRequest {
			r := ok
			r.Events = []RunEvent{{Seq: 1, Stream: "stderr2", Text: "x"}}
			return r
		}},
		{"seq_zero", func() RunEventsRequest {
			r := ok
			r.Events = []RunEvent{{Seq: 0, Stream: StreamStdout, Text: "x"}}
			return r
		}},
		{"oversized_text", func() RunEventsRequest {
			r := ok
			r.Events = []RunEvent{{Seq: 1, Stream: StreamStdout, Text: strings.Repeat("x", MaxRunEventTextBytes+1)}}
			return r
		}},
		{"too_many", func() RunEventsRequest {
			r := ok
			r.Events = make([]RunEvent, MaxRunEventsPerBatch+1)
			return r
		}},
		{"missing_epoch", func() RunEventsRequest {
			r := ok
			r.Epoch = 0
			return r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req().Validate(); err == nil {
				t.Fatal("非法事件请求通过了校验")
			}
		})
	}
}

func TestRunLeaseAndStopValidation(t *testing.T) {
	lease := RunLeaseRequest{ProtocolVersion: RunProtocolVersion, SessionID: 2, Epoch: 1, LeaseMS: 15000, InstanceRef: "instance-7"}
	if err := lease.Validate(); err != nil {
		t.Fatalf("合法租约被拒: %v", err)
	}
	badRef := lease
	badRef.InstanceRef = "..\\escape"
	if err := badRef.Validate(); err == nil {
		t.Fatal("实例引用含路径分隔符应被拒")
	}
	negLease := lease
	negLease.LeaseMS = -1
	if err := negLease.Validate(); err == nil {
		t.Fatal("负 lease_ms 应被拒")
	}

	stop := RunStopRequest{ProtocolVersion: RunProtocolVersion, SessionID: 2, Epoch: 1, FinalStatus: RunFinalStatusCanceled}
	if err := stop.Validate(); err != nil {
		t.Fatalf("合法停止回报被拒: %v", err)
	}
	// done 允许解码，但由平台裁决；未知取值直接拒绝。
	selfDone := stop
	selfDone.FinalStatus = RunFinalStatusDone
	if err := selfDone.Validate(); err != nil {
		t.Fatalf("done 应可解码后由平台拒绝: %v", err)
	}
	weird := stop
	weird.FinalStatus = "passed"
	if !errors.Is(weird.Validate(), ErrRunStopUnsupported) {
		t.Fatalf("未知终态应被拒: %v", weird.Validate())
	}
}

func TestRunCleanupRequestValidation(t *testing.T) {
	req := RunCleanupRequest{ProtocolVersion: RunProtocolVersion, SessionID: 5, Epoch: 1,
		Report: CleanupReport{Outcome: CleanupOutcomeClosed, InstanceRef: "instance-7", EvidenceRef: "sha256:evidence"}}
	if err := req.Validate(); err != nil {
		t.Fatalf("合法清理报告被拒: %v", err)
	}
	failed := req
	failed.Report.Outcome = CleanupOutcomeFailed
	if err := failed.Validate(); err != nil {
		t.Fatalf("cleanup_failed 应被接受: %v", err)
	}
	noEvidence := req
	noEvidence.Report.EvidenceRef = " "
	if err := noEvidence.Validate(); err == nil {
		t.Fatal("缺少清理证据应被拒")
	}
	unknownOutcome := req
	unknownOutcome.Report.Outcome = "closed_maybe"
	if err := unknownOutcome.Validate(); err == nil {
		t.Fatal("未知清理结果应被拒")
	}
	badRef := req
	badRef.Report.InstanceRef = "/dev/sda"
	if err := badRef.Validate(); err == nil {
		t.Fatal("实例引用含绝对路径应被拒")
	}
	emptyRef := req
	emptyRef.Report.InstanceRef = ""
	if err := emptyRef.Validate(); err != nil {
		t.Fatalf("未创建实例时可省略 instance_ref: %v", err)
	}
}

func TestRunClaimResponseShape(t *testing.T) {
	resp := RunClaimResponse{ProtocolVersion: RunProtocolVersion, ServerTime: time.Now().UTC()}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"run":`) {
		t.Fatalf("没有可领取运行时不得输出 run: %s", raw)
	}
	if !strings.Contains(string(raw), `"protocol_version":1`) {
		t.Fatalf("协议版本缺失: %s", raw)
	}
}
