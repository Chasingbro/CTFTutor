package executor

import (
	"bufio"
	"context"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// U6：VM builtin 路径的离线合同。复用假 PowerShell 与本地假 SSH，不启动 VM、
// 不连平台，只断言网络 ACL、seed 与 stdio 命令形态。

func newVMBuiltinTestRuntime(t *testing.T, fake *fakePowerShell, sshFake *vmSSHFake) (*VMRuntime, *Policy) {
	t.Helper()
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	v, err := NewVMBuiltinRuntime(p, vmClientTestBase, vmClientTestNetwork(), builtinTestManifest(p))
	if err != nil {
		t.Fatal(err)
	}
	v.backend = newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(&runtimeSeedRunner{fakePowerShell: fake}))
	v.sshAddr = sshFake.address
	return v, p
}

func vmBuiltinTestPayload(p *Policy) RunStartPayload {
	payload := runtimeTestPayload(p)
	payload.RuntimeKind = KindBuiltinWorker
	payload.Model = &RunModelCapability{EndpointID: MCPEndpointWorkerModel, Token: "synthetic-model-token"}
	return payload
}

func TestVMBuiltinRuntimeRejectsManifestOutsidePolicy(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	m := builtinTestManifest(p)
	m.Image.Digest = "sha256:" + strings.Repeat("d", 64)
	if _, err := NewVMBuiltinRuntime(p, vmClientTestBase, vmClientTestNetwork(), m); err == nil {
		t.Fatal("unregistered image accepted")
	}
	m = builtinTestManifest(p)
	m.WorkerBinary = "/tmp/ctftutor-worker"
	if _, err := NewVMBuiltinRuntime(p, vmClientTestBase, vmClientTestNetwork(), m); err == nil {
		t.Fatal("untrusted worker binary accepted")
	}
}

// builtin 与 fixture 一样只保留三条 ACL：3425 model-forward 只属于 direct_cli。
func TestVMBuiltinRuntimeRunsStdioWorkerWithoutModelForward(t *testing.T) {
	fake := newFakePowerShell()
	sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	sshFake.setBuiltin(func(ch ssh.Channel) {
		hello, err := EncodeWorkerFrame(WorkerFrame{Type: WorkerFrameHello, Seq: 1, ID: 1, Payload: mustWorkerPayload(WorkerHello{
			ProtocolVersion: WorkerTransportVersion,
			Binary:          builtinTestBinary,
			WorkerVersion:   "u5",
			RuntimeKind:     KindBuiltinWorker,
			Tools:           CollabToolNames(),
			Slots:           2,
			SessionID:       451,
			Epoch:           5,
		})})
		if err != nil {
			t.Error(err)
			return
		}
		if _, err = ch.Write(hello); err != nil {
			t.Error(err)
			return
		}
		ack, err := bufio.NewReader(ch).ReadString('\n')
		if err != nil || !strings.Contains(ack, WorkerFrameHelloAck) {
			t.Errorf("hello_ack = %q %v", ack, err)
			return
		}
		stop, err := EncodeWorkerFrame(WorkerFrame{Type: WorkerFrameStopAck, Seq: 2})
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = ch.Write(stop)
		vmSSHExit(ch, 0)
	})
	var networkArgs [][]string
	vmClientTestNetworkHook(fake, &networkArgs)
	v, p := newVMBuiltinTestRuntime(t, fake, sshFake)
	var seedInputs []vmSeedInput
	v.newSeed = func(in vmSeedInput) (*vmSeedSensitive, error) {
		seedInputs = append(seedInputs, in)
		return sshFake.seed, nil
	}
	payload := vmBuiltinTestPayload(p)
	readyCalls := 0
	ready := func() error {
		readyCalls++
		return nil
	}
	result, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, ready)
	if err != nil {
		t.Fatalf("builtin VM run failed: %v", err)
	}
	if result.ExitCode != 0 || readyCalls != 1 {
		t.Fatalf("exit=%d ready=%d", result.ExitCode, readyCalls)
	}
	if sshFake.builtinRuns.Load() != 1 {
		t.Fatal("builtin worker did not run")
	}
	if len(seedInputs) != 1 || !seedInputs[0].BuiltinWorker || seedInputs[0].ClientBundleDir || seedInputs[0].FixtureSource != "" {
		t.Fatalf("builtin seed input = %+v", seedInputs)
	}
	if len(networkArgs) != 1 || hasFlag(networkArgs[0], "-ModelForwardPort") {
		t.Fatalf("builtin run opened the model forward rule: %v", networkArgs)
	}
	command := ""
	for _, seen := range sshFake.seenCommands() {
		if strings.Contains(seen, builtinTestBinary) {
			command = seen
		}
	}
	want := vmBuiltinWorkerCommand(builtinTestBinary, 451, 5, 2)
	if command != want {
		t.Fatalf("builtin command = %q, want %q", command, want)
	}
	for _, banned := range []string{"3425", "CTF_WORKER_MCP_TOKEN", "CTF_WORKER_MODEL_TOKEN", "CTF_WORKER_BASE_URL", "CTF_MODEL_ENDPOINT", vmClientTestBase} {
		if strings.Contains(command, banned) {
			t.Fatalf("builtin command exposes %q: %s", banned, command)
		}
	}
	evidence, err := v.Clean(context.Background(), payload)
	if err != nil || !strings.Contains(evidence, "vm=") {
		t.Fatalf("cleanup evidence = %q %v", evidence, err)
	}
}

// kind 或能力不齐时必须在创建 VM 之前拒绝，并让同一身份可安全关门。
func TestVMBuiltinRuntimeRejectsBeforePrepare(t *testing.T) {
	fake := newFakePowerShell()
	sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	v, p := newVMBuiltinTestRuntime(t, fake, sshFake)
	for _, tc := range []struct {
		name  string
		patch func(*RunStartPayload)
	}{
		{"client kind", func(payload *RunStartPayload) { payload.RuntimeKind = WorkerRuntimeClaude }},
		{"fixture kind", func(payload *RunStartPayload) { payload.RuntimeKind = WorkerRuntimeFixture }},
		{"missing model capability", func(payload *RunStartPayload) { payload.Model = nil }},
		{"unregistered network", func(payload *RunStartPayload) { payload.Network = "other-network" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := vmBuiltinTestPayload(p)
			tc.patch(&payload)
			if _, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { return nil }); err == nil {
				t.Fatal("untrusted builtin payload accepted")
			}
			if len(fake.callsFor(vmScriptNewRun)) != 0 {
				t.Fatal("rejected payload reached the backend")
			}
			evidence, err := v.Clean(context.Background(), payload)
			if err != nil || !strings.Contains(evidence, "vm=none") {
				t.Fatalf("rejected identity did not close: %q %v", evidence, err)
			}
		})
	}
}
