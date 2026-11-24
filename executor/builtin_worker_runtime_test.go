package executor

import (
	"context"
	"strings"
	"testing"
	"time"
)

// U6：builtin_worker 真实运行入口的离线合同。清单、门禁与装配都用纯断言验证，
// 不启动容器/VM、不连平台；真实运行属 U8 授权验收。

const builtinTestManifestVersion = "u6.1"

// builtinTestPolicy 给容器策略补上内容摘要：策略文件装载时由 ParsePolicy 计算。
func builtinTestPolicy(t *testing.T, mutate func(*Policy)) *Policy {
	t.Helper()
	p := dockerTestPolicy(t, mutate)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	return p
}

func builtinTestManifest(p *Policy) BuiltinWorkerManifest {
	return BuiltinWorkerManifest{
		Version:      builtinTestManifestVersion,
		Image:        ImagePolicy{ID: p.Images[0].ID, Digest: p.Images[0].Digest},
		WorkerBinary: builtinWorkerBinaryPath,
		Network:      p.Networks[0].Name,
		Slots:        2,
	}
}

func TestBuiltinWorkerManifestValidation(t *testing.T) {
	p := builtinTestPolicy(t, nil)
	valid := builtinTestManifest(p)
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		patch  func(*BuiltinWorkerManifest)
		wanted string
	}{
		{"missing version", func(m *BuiltinWorkerManifest) { m.Version = "" }, "版本"},
		{"missing image id", func(m *BuiltinWorkerManifest) { m.Image.ID = "" }, "镜像"},
		{"tag digest", func(m *BuiltinWorkerManifest) { m.Image.Digest = "worker:latest" }, "镜像"},
		{"relative binary", func(m *BuiltinWorkerManifest) { m.WorkerBinary = "opt/ctftutor/ctftutor-worker" }, "二进制"},
		{"foreign binary path", func(m *BuiltinWorkerManifest) { m.WorkerBinary = "/tmp/ctftutor-worker" }, "二进制"},
		{"binary with shell separator", func(m *BuiltinWorkerManifest) { m.WorkerBinary = "/opt/ctftutor/ctftutor-worker;id" }, "二进制"},
		{"unregistered network shape", func(m *BuiltinWorkerManifest) { m.Network = "run/internal" }, "网络"},
		{"zero slots", func(m *BuiltinWorkerManifest) { m.Slots = 0 }, "slots"},
		{"too many slots", func(m *BuiltinWorkerManifest) { m.Slots = workerMaxSlots + 1 }, "slots"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			tc.patch(&m)
			err := m.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wanted) {
				t.Fatalf("manifest error = %v, want %q", err, tc.wanted)
			}
		})
	}
}

func TestParseBuiltinWorkerManifestRejectsUnknownFieldsAndExtraDocuments(t *testing.T) {
	doc := []byte("version: u6.1\nimage:\n  id: worker\n  digest: " + testImageDigest + "\nworker_binary: " + builtinWorkerBinaryPath + "\nnetwork: run-internal\nslots: 2\n")
	if _, err := ParseBuiltinWorkerManifest(doc); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseBuiltinWorkerManifest(append(doc, []byte("extra: true\n")...)); err == nil {
		t.Fatal("unknown manifest field accepted")
	}
	if _, err := ParseBuiltinWorkerManifest(append(doc, []byte("---\nversion: u6.2\n")...)); err == nil {
		t.Fatal("extra manifest document accepted")
	}
}

// 清单只能引用策略已登记的镜像与网络：三门禁的第二门在装配前就拒绝漂移。
func TestBuiltinWorkerManifestMustMatchPolicyRegistration(t *testing.T) {
	p := builtinTestPolicy(t, nil)
	if err := p.CheckBuiltinManifest(BackendContainer, builtinTestManifest(p)); err != nil {
		t.Fatalf("registered manifest rejected: %v", err)
	}
	m := builtinTestManifest(p)
	m.Image.Digest = "sha256:" + strings.Repeat("b", 64)
	if err := p.CheckBuiltinManifest(BackendContainer, m); err == nil {
		t.Fatal("unregistered image digest accepted")
	}
	m = builtinTestManifest(p)
	m.Network = "other-network"
	if err := p.CheckBuiltinManifest(BackendContainer, m); err == nil {
		t.Fatal("unregistered network accepted")
	}
	if err := p.CheckBuiltinManifest(BackendLinuxVM, builtinTestManifest(p)); err == nil {
		t.Fatal("disabled backend accepted")
	}
}

// 容器与 VM 的 stdio env 必须逐项同序，避免四个固定 env 名在两处漂移。
func TestBuiltinStdioPairsMatchContainerEnv(t *testing.T) {
	want := builtinTestEnv().stdioPairs()
	got := builtinStdioPairs(7, 3, 2)
	if got != want {
		t.Fatalf("stdio pairs = %v, want %v", got, want)
	}
}

func TestBuiltinContainerRuntimeRejectsUnreadyManifest(t *testing.T) {
	p := builtinTestPolicy(t, nil)
	m := builtinTestManifest(p)
	m.Slots = 0
	if _, err := NewBuiltinContainerRuntime(p, "http://127.0.0.1:1", m); err == nil {
		t.Fatal("unready manifest accepted")
	}
	if _, err := NewBuiltinContainerRuntime(p, "http://127.0.0.1:1", builtinTestManifest(p)); err != nil {
		t.Fatal(err)
	}
}

func builtinContainerTestPayload(p *Policy) RunStartPayload {
	return RunStartPayload{
		ProtocolVersion: RunProtocolVersion,
		RunID:           "451-5",
		SessionID:       451,
		Epoch:           5,
		ConnectionID:    1,
		ConnectorID:     1,
		Backend:         BackendContainer,
		RuntimeKind:     KindBuiltinWorker,
		Image:           p.Images[0].ID,
		Network:         p.Networks[0].Name,
		Workspace:       "451-5",
		Resources: RunResources{
			VCPUs:         p.Limits.VCPUs,
			MemoryBytes:   p.Limits.MemoryBytes,
			DiskBytes:     p.Limits.DiskBytes,
			ArtifactBytes: p.Limits.ArtifactBytes,
		},
		PolicyDigest: p.Digest(),
		Deadline:     time.Now().Add(time.Minute),
		TimeoutMS:    60000,
		MCP:          &RunMCPCapability{EndpointID: MCPEndpointSession, Token: builtinTestMCP},
		Model:        &RunModelCapability{EndpointID: MCPEndpointWorkerModel, Token: builtinTestModel},
	}
}

// 装配前逐项校验：kind、后端、策略摘要、期限与本次 MCP/模型能力缺一即拒绝。
func TestBuiltinContainerRuntimeWorkerConfig(t *testing.T) {
	p := builtinTestPolicy(t, func(policy *Policy) {
		policy.Images = append(policy.Images, ImagePolicy{ID: "decoy", Digest: "sha256:" + strings.Repeat("e", 64)})
	})
	rt, err := NewBuiltinContainerRuntime(p, "http://127.0.0.1:1", builtinTestManifest(p))
	if err != nil {
		t.Fatal(err)
	}
	ready := func() error { return nil }
	cfg, resources, err := rt.workerConfig(builtinContainerTestPayload(p), ready)
	if err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}
	if cfg.RuntimeKind != WorkerRuntimeBuiltin || cfg.WorkerBinary != builtinWorkerBinaryPath || cfg.Image != p.Images[0].Digest {
		t.Fatalf("worker config = %+v", cfg)
	}
	if cfg.WorkerEnv == nil || cfg.WorkerEnv.SessionID != 451 || cfg.WorkerEnv.Epoch != 5 || cfg.WorkerEnv.Slots != 2 {
		t.Fatalf("worker env = %+v", cfg.WorkerEnv)
	}
	if cfg.WorkerEnv.MCPToken != builtinTestMCP || cfg.WorkerEnv.ModelToken != builtinTestModel || cfg.WorkerEnv.BaseURL != "http://127.0.0.1:1" {
		t.Fatal("worker env must carry this run's fixed capabilities")
	}
	if resources.VCPUs != p.Limits.VCPUs {
		t.Fatalf("resources = %+v", resources)
	}
	for _, tc := range []struct {
		name  string
		patch func(*RunStartPayload)
	}{
		{"missing readiness hook", func(*RunStartPayload) { ready = nil }},
		{"fixture kind", func(payload *RunStartPayload) { payload.RuntimeKind = WorkerRuntimeFixture }},
		{"client kind", func(payload *RunStartPayload) { payload.RuntimeKind = WorkerRuntimeClaude }},
		{"vm backend", func(payload *RunStartPayload) { payload.Backend = BackendLinuxVM }},
		{"stale policy digest", func(payload *RunStartPayload) { payload.PolicyDigest = "sha256:" + strings.Repeat("c", 64) }},
		{"past deadline", func(payload *RunStartPayload) { payload.Deadline = time.Now().Add(-time.Minute) }},
		{"missing model capability", func(payload *RunStartPayload) { payload.Model = nil }},
		{"non hex mcp capability", func(payload *RunStartPayload) { payload.MCP.Token = "not-a-capability" }},
		{"unregistered network", func(payload *RunStartPayload) { payload.Network = "other-network" }},
		{"image outside manifest", func(payload *RunStartPayload) { payload.Image = "decoy" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := builtinContainerTestPayload(p)
			hook := ready
			if tc.name == "missing readiness hook" {
				hook = nil
			}
			tc.patch(&payload)
			if _, _, err := rt.workerConfig(payload, hook); err == nil {
				t.Fatal("untrusted builtin payload accepted")
			}
		})
	}
}

// 清理证据只接受两种可证实结论；Prepare 之前的拒绝不能借用成功证据。
func TestBuiltinContainerRuntimeCleanEvidence(t *testing.T) {
	p := builtinTestPolicy(t, nil)
	rt, err := NewBuiltinContainerRuntime(p, "http://127.0.0.1:1", builtinTestManifest(p))
	if err != nil {
		t.Fatal(err)
	}
	payload := builtinContainerTestPayload(p)
	if _, err := rt.Clean(context.Background(), payload); err == nil {
		t.Fatal("cleanup without evidence accepted")
	}
	degraded := payload
	degraded.RuntimeKind = WorkerRuntimeClaude
	if _, err := rt.RunReady(context.Background(), degraded, nil, func() error { return nil }); err == nil {
		t.Fatal("wrong runtime kind accepted")
	}
	evidence, err := rt.Clean(context.Background(), payload)
	if err != nil || !strings.Contains(evidence, "container=none") || !strings.Contains(evidence, "run_id="+payload.RunID) {
		t.Fatalf("rejected run evidence = %q %v", evidence, err)
	}
	alien := payload
	alien.RunID = "999-9"
	if _, err := rt.Clean(context.Background(), alien); err == nil {
		t.Fatal("cleanup evidence leaked across run identities")
	}
}

// guest 槽位取 min(manifest.Slots, worker_limit)：worker_limit>0 时不得超运行声明。
func TestEffectiveBuiltinSlots(t *testing.T) {
	cases := []struct{ manifest, limit, want int }{
		{2, 1, 1}, {2, 0, 2}, {2, 3, 2}, {1, 1, 1}, {4, 2, 2},
	}
	for _, c := range cases {
		if got := effectiveBuiltinSlots(c.manifest, c.limit); got != c.want {
			t.Fatalf("effectiveBuiltinSlots(%d,%d)=%d want %d", c.manifest, c.limit, got, c.want)
		}
	}
}
