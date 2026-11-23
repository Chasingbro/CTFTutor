package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVMRuntimeRealSmoke(t *testing.T) {
	if os.Getenv("CTF_VM_RUNTIME_SMOKE") != "1" {
		t.Skip("explicit real VM runtime opt-in required")
	}
	p, err := LoadPolicy(os.Getenv("CTF_VM_RUNTIME_POLICY"))
	if err != nil {
		t.Fatal("dedicated smoke policy unavailable")
	}
	v, err := NewVMRuntime(p, "http://127.0.0.1:1", filepath.Join("..", "deploy", "executor", "fixture-worker.py"), VMNetwork{HostIPv4: "192.168.253.1", GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := p.resolveSpec(Request{RunID: "990010-1", Backend: BackendLinuxVM, Image: p.Images[0].ID, Disk: p.Disks[0].ID, Network: p.Networks[0].Name, Workspace: "990010-1", Resources: p.Limits})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := newVMSeed(vmSeedInput{RunID: spec.RunID, GuestIPv4Prefix: "192.168.253.2/29", InterfaceMAC: "02:15:5d:fa:00:02", FixtureSource: v.source})
	if err != nil {
		t.Fatal(err)
	}
	defer seed.destroy()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	ref, err := v.backend.Prepare(ctx, spec)
	if ref != "" {
		defer func() {
			c, done := context.WithTimeout(context.Background(), 2*time.Minute)
			defer done()
			evidence, e := v.backend.Destroy(c, ref)
			if e != nil {
				t.Errorf("cleanup: %v", e)
			} else {
				t.Log(evidence)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = v.backend.attachSeed(ctx, ref, seed); err != nil {
		t.Fatal(err)
	}
	if err = v.backend.configureNetwork(ctx, ref, spec.Network, v.network); err != nil {
		t.Fatal(err)
	}
	if err = v.backend.Start(ctx, ref); err != nil {
		t.Fatal(err)
	}
	bootCtx, bootCancel := context.WithTimeout(ctx, 2*time.Minute)
	defer bootCancel()
	for {
		result, e := runVMSSHWorkerContexts(bootCtx, ctx, "192.168.253.2:22", spec.RunID, seed, WorkerInput{Prompt: "mode:correct"}, func(string, string) error { return nil }, func(_ context.Context, _ string, params json.RawMessage) (json.RawMessage, error) {
			var call struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(params, &call) != nil {
				return nil, errors.New("invalid fixture call")
			}
			if call.Name == "get_task_brief" {
				return json.RawMessage(`{"candidate":"flag{local-fixture}"}`), nil
			}
			return json.RawMessage(`{"verdict":"matched"}`), nil
		}, (&net.Dialer{Timeout: 10 * time.Second}).DialContext)
		if e == nil {
			if result.ExitCode != 0 {
				t.Fatal("fixture exit", result.ExitCode)
			}
			break
		}
		var preSpawn *vmSSHPreSpawnError
		if !errors.As(e, &preSpawn) {
			t.Fatal(e)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func TestVMRuntimeDestroysReadonlySeed(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	b := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "451-3")
	ref, err := b.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(spec.Workspace, vmConfigSubdir, "seed.iso")
	if err = os.WriteFile(seed, []byte("non-sensitive-test-seed"), 0400); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(seed, 0400); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Destroy(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Fatal("workspace remains", err)
	}
}

func TestVMRuntimeDuplicatePreservesCleanup(t *testing.T) {
	for _, phase := range []string{"completed", "in-flight", "failed-destroy"} {
		t.Run(phase, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			entered, release := make(chan struct{}), make(chan struct{})
			fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
				if phase == "in-flight" && args[0] == vmScriptStopRun {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return "", "", ctx.Err(), true
					}
				}
				if phase == "failed-destroy" && args[0] == vmScriptRemoveRun {
					return "", "", errors.New("injected destroy failure"), true
				}
				return "", "", nil, false
			}
			r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))}
			payload := runtimeTestPayload(p)
			done := make(chan error, 1)
			go func() {
				_, err := v.RunReady(context.Background(), payload, nil, func() error { return nil })
				done <- err
			}()
			var firstErr error
			var original string
			if phase == "in-flight" {
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("first execution did not reach Stop")
				}
				defer func() {
					if release != nil {
						close(release)
						<-done
					}
				}()
				if evidence, err := v.Clean(context.Background(), payload); err == nil || evidence != "" {
					t.Fatal("in-flight cleanup accepted before Destroy")
				}
			} else {
				firstErr = <-done
				original, _ = v.Clean(context.Background(), payload)
				if phase == "completed" && original == "" {
					t.Fatal("first Destroy did not publish evidence")
				}
			}
			before := len(fake.allCalls())
			if _, err := v.RunReady(context.Background(), payload, nil, func() error { t.Error("duplicate became ready"); return nil }); !errors.Is(err, ErrRequestRejected) {
				t.Fatalf("duplicate not rejected: %v", err)
			}
			if len(fake.allCalls()) != before {
				t.Fatal("duplicate reached backend side effects")
			}
			if phase == "in-flight" {
				close(release)
				firstErr = <-done
				release = nil
			}
			if firstErr == nil || len(fake.callsFor(vmScriptStopRun)) != 1 || len(fake.callsFor(vmScriptRemoveRun)) != 1 {
				t.Fatal("first execution did not exercise initialization failure and real cleanup path", firstErr)
			}
			for i := 0; i < 2; i++ {
				evidence, err := v.Clean(context.Background(), payload)
				if phase == "failed-destroy" {
					if !errors.Is(firstErr, ErrCleanupFailed) || !errors.Is(err, ErrCleanupFailed) || evidence != "" {
						t.Fatal("failed Destroy produced evidence", err)
					}
					continue
				}
				if err != nil || evidence == "" || (original != "" && evidence != original) {
					t.Fatalf("duplicate invalidated first Destroy evidence: %q %v", evidence, err)
				}
				original = evidence
			}
			for _, field := range []string{"session", "epoch"} {
				wrong := payload
				if field == "session" {
					wrong.SessionID++
				} else {
					wrong.Epoch++
				}
				if evidence, err := v.Clean(context.Background(), wrong); err == nil || evidence != "" {
					t.Fatal("cleanup accepted mismatched " + field)
				}
			}
			before = len(fake.allCalls())
			if _, err := v.RunReady(context.Background(), payload, nil, func() error { return nil }); !errors.Is(err, ErrRequestRejected) || len(fake.allCalls()) != before || len(fake.callsFor(vmScriptNewRun)) != 1 {
				t.Fatal("consumed identity was allowed to spawn again", err)
			}
			if phase != "failed-destroy" && fake.hasVM(hyperVName(payload.RunID)) {
				t.Fatal("successful Destroy left owned VM")
			}
		})
	}
}

func TestVMRuntimeDuplicateIdentity(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r)), evidence: map[string]string{}}
	payload := runtimeTestPayload(p)
	_, _ = v.RunReady(context.Background(), payload, nil, func() error { return nil })
	original, cleanErr := v.Clean(context.Background(), payload)
	if cleanErr != nil || original == "" {
		t.Fatal("first cleanup did not succeed", cleanErr)
	}
	before := len(fake.callsFor(vmScriptVhdDigest))
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptRemoveRun {
			return "", "", errors.New("second destroy must never run"), true
		}
		return "", "", nil, false
	}
	_, err := v.RunReady(context.Background(), payload, nil, func() error { return nil })
	if !errors.Is(err, ErrRequestRejected) || len(fake.callsFor(vmScriptVhdDigest)) != before || len(fake.callsFor(vmScriptNewRun)) != 1 {
		t.Fatal("duplicate identity reached side effects", err)
	}
	if evidence, err := v.Clean(context.Background(), payload); err != nil || evidence != original {
		t.Fatal("duplicate invalidated first cleanup evidence", err)
	}
}

func TestVMRuntimeConcurrentIdentityClaim(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	entered, release := make(chan struct{}), make(chan struct{})
	fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptVhdDigest {
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "", "", errors.New("end before creation"), true
		}
		return "", "", nil, false
	}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake), evidence: map[string]string{}}
	payload := runtimeTestPayload(p)
	done := make(chan error, 1)
	go func() {
		_, err := v.RunReady(context.Background(), payload, nil, func() error { return nil })
		done <- err
	}()
	<-entered
	defer func() { close(release); <-done }()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := v.RunReady(ctx, payload, nil, func() error { return nil })
	if !errors.Is(err, ErrRequestRejected) || len(fake.callsFor(vmScriptVhdDigest)) != 1 {
		t.Fatal("concurrent identity not atomically rejected", err)
	}
	if evidence, err := v.Clean(context.Background(), payload); evidence != "" || err == nil {
		t.Fatal("in-flight evidence accepted")
	}
	other := payload
	other.Epoch++
	other.RunID = runIdentity(other.SessionID, other.Epoch)
	other.Workspace = other.RunID
	_, err = v.RunReady(ctx, other, nil, func() error { return nil })
	if !errors.Is(err, ErrRequestRejected) || len(fake.callsFor(vmScriptVhdDigest)) != 1 {
		t.Fatal("concurrent different identity reached side effects", err)
	}
}

type observerPanicValue struct{ formatted *bool }

func (p observerPanicValue) String() string {
	*p.formatted = true
	return "observer-panic-private-value"
}

func TestVMRuntimeObserverPanicStillCleans(t *testing.T) {
	for _, phase := range []string{"prepare", "partial-prepare", "stop", "destroy"} {
		t.Run(phase, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			if phase == "partial-prepare" {
				fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
					if args[0] == vmScriptNewRun {
						fake.addVM(hyperVName(argAfter(args, "-RunID")), argAfter(args, "-RunID"))
						return "", "", errors.New("partial creation"), true
					}
					return "", "", nil, false
				}
			}
			r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))}
			formatted, observed, escaped := false, false, false
			v.OnStage = func(stage string, _ time.Duration, _ error) {
				if stage == phase || (phase == "partial-prepare" && stage == "prepare") {
					observed = true
					panic(observerPanicValue{formatted: &formatted})
				}
			}
			payload := runtimeTestPayload(p)
			var result RunResult
			var runErr error
			func() {
				defer func() { escaped = recover() != nil }()
				result, runErr = v.RunReady(context.Background(), payload, nil, func() error { t.Error("failed initialization became ready"); return nil })
			}()
			if !observed {
				t.Fatal("observer panic was not exercised")
			}
			if len(fake.callsFor(vmScriptStopRun)) != 1 || len(fake.callsFor(vmScriptRemoveRun)) != 1 || fake.hasVM(hyperVName(payload.RunID)) {
				t.Error("observer panic prevented Stop/Destroy")
			}
			evidence, cleanErr := v.Clean(context.Background(), payload)
			if cleanErr != nil || !strings.Contains(evidence, "vm_state=absent") {
				t.Error("observer panic prevented readable cleanup evidence")
			}
			if escaped || formatted || strings.Contains(evidence, "observer-panic-private-value") {
				t.Error("observer panic escaped or its value was exposed")
			}
			if runErr == nil || result.ExitCode != -1 || errors.Is(runErr, ErrCleanupFailed) {
				t.Error("observer changed initialization error semantics")
			} else if strings.Contains(runErr.Error(), "observer-panic-private-value") {
				t.Error("observer panic value leaked into runtime error")
			}
			if phase != "partial-prepare" && runErr != nil && runErr.Error() != "VM seed attachment failed" {
				t.Error("observer replaced original seed attachment error")
			}
		})
	}
}

func TestVMRuntimeBusinessPanicStillPropagates(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	businessPanic := &struct{}{}
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == "set-run-vm-network.ps1" {
			panic(businessPanic)
		}
		return "", "", nil, false
	}
	r := &runtimeSeedRunner{fakePowerShell: fake}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))}
	payload := runtimeTestPayload(p)
	var caught any
	func() {
		defer func() { caught = recover() }()
		_, _ = v.RunReady(context.Background(), payload, nil, func() error { return nil })
	}()
	if caught != businessPanic {
		t.Fatal("business panic was swallowed or replaced")
	}
	if _, err := v.Clean(context.Background(), payload); err != nil || len(fake.callsFor(vmScriptRemoveRun)) != 1 {
		t.Fatal("business panic prevented cleanup")
	}
}

func TestVMRuntimeCanceledInitializationZeroSpawn(t *testing.T) {
	v := &VMRuntime{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := v.RunReady(ctx, RunStartPayload{}, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled initialization not rejected first: %v", err)
	}
}

func TestVMRuntimeInitializationFailureCleanup(t *testing.T) {
	for _, failCleanup := range []bool{false, true} {
		t.Run(fmt.Sprint(failCleanup), func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
			b := newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))
			if failCleanup {
				fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
					if args[0] == vmScriptRemoveRun {
						return "", "", errors.New("blocked cleanup"), true
					}
					return "", "", nil, false
				}
			}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# trusted fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: b, evidence: map[string]string{}}
			payload := RunStartPayload{ProtocolVersion: 1, RunID: "451-5", SessionID: 451, Epoch: 5, ConnectionID: 1, ConnectorID: 1, Backend: BackendLinuxVM, RuntimeKind: "claude", Image: p.Images[0].ID, Disk: p.Disks[0].ID, Network: p.Networks[0].Name, Workspace: "451-5", PolicyDigest: p.Digest(), Resources: RunResources{VCPUs: p.Limits.VCPUs, MemoryBytes: p.Limits.MemoryBytes, DiskBytes: p.Limits.DiskBytes, ArtifactBytes: p.Limits.ArtifactBytes}, Deadline: time.Now().Add(time.Minute), TimeoutMS: 60000, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "synthetic"}}
			ready := false
			_, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { ready = true; return nil })
			if err == nil || ready || len(fake.callsFor(vmScriptStartRun)) != 0 {
				t.Fatal("failed initialization started worker", err)
			}
			evidence, cleanErr := v.Clean(context.Background(), payload)
			if failCleanup {
				if !errors.Is(err, ErrCleanupFailed) || cleanErr == nil || evidence != "" {
					t.Fatal("uncertain cleanup accepted")
				}
			} else if cleanErr != nil || !strings.Contains(evidence, "vm_state=absent") {
				t.Fatal("cleanup absent", cleanErr)
			}
		})
	}
}

type canceledSeedRunner struct {
	*fakePowerShell
	cancel context.CancelFunc
}

func (r *canceledSeedRunner) RunStdin(ctx context.Context, _ []string, _ []byte) (string, string, error) {
	r.cancel()
	<-ctx.Done()
	return "", "", ctx.Err()
}

func TestVMRuntimeCancellationAfterPrepareCleans(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &canceledSeedRunner{fakePowerShell: fake, cancel: cancel}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r)), evidence: map[string]string{}}
	payload := runtimeTestPayload(p)
	_, err := v.RunReady(ctx, payload, func(string, string) error { return nil }, func() error { t.Error("ready after canceled init"); return nil })
	if err == nil || ctx.Err() == nil || len(fake.callsFor(vmScriptStartRun)) != 0 {
		t.Fatal("cancellation was ignored", err)
	}
	if _, err := v.Clean(context.Background(), payload); err != nil {
		t.Fatal("cancellation prevented independent cleanup", err)
	}
	if fake.hasVM(hyperVName(payload.RunID)) {
		t.Fatal("owned VM remains")
	}
}

func TestVMRuntimeCleanupBudgets(t *testing.T) {
	for _, failDestroy := range []bool{false, true} {
		t.Run(fmt.Sprint(failDestroy), func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
				if args[0] == vmScriptStopRun || args[0] == vmScriptCollect {
					<-ctx.Done()
					return "", "", ctx.Err(), true
				}
				if args[0] == vmScriptRemoveRun && (ctx.Err() != nil || failDestroy) {
					return "", "", errors.New("cleanup uncertain"), true
				}
				return "", "", nil, false
			}
			r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r)), evidence: map[string]string{}, cleanupBudget: 30 * time.Millisecond}
			payload := runtimeTestPayload(p)
			_, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { return nil })
			evidence, cleanErr := v.Clean(context.Background(), payload)
			if len(fake.callsFor(vmScriptRemoveRun)) != 1 {
				t.Fatal("Destroy not attempted after hung Stop/Collect")
			}
			if failDestroy {
				if !errors.Is(err, ErrCleanupFailed) || cleanErr == nil || evidence != "" {
					t.Fatal("uncertain cleanup falsely closed")
				}
			} else if cleanErr != nil || evidence == "" {
				t.Fatalf("Destroy budget exhausted by earlier phases: %v", err)
			}
		})
	}
}

func TestVMRuntimeDirectDeadline(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptVhdDigest {
			select {
			case <-ctx.Done():
				return "", "", ctx.Err(), true
			case <-time.After(time.Second):
				return "", "", errors.New("payload deadline ignored"), true
			}
		}
		return "", "", nil, false
	}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake), evidence: map[string]string{}}
	payload := runtimeTestPayload(p)
	payload.Deadline = time.Now().Add(50 * time.Millisecond)
	start := time.Now()
	_, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { return nil })
	if err == nil || time.Since(start) > 500*time.Millisecond || len(fake.callsFor(vmScriptNewRun)) != 0 {
		t.Fatalf("direct entry ignored deadline: %v elapsed=%v", err, time.Since(start))
	}
}

func runtimeTestPayload(p *Policy) RunStartPayload {
	return RunStartPayload{ProtocolVersion: 1, RunID: "451-5", SessionID: 451, Epoch: 5, ConnectionID: 1, ConnectorID: 1, Backend: BackendLinuxVM, RuntimeKind: "claude", Image: p.Images[0].ID, Disk: p.Disks[0].ID, Network: p.Networks[0].Name, Workspace: "451-5", PolicyDigest: p.Digest(), Resources: RunResources{VCPUs: p.Limits.VCPUs, MemoryBytes: p.Limits.MemoryBytes, DiskBytes: p.Limits.DiskBytes, ArtifactBytes: p.Limits.ArtifactBytes}, Deadline: time.Now().Add(time.Minute), TimeoutMS: 60000, MCP: &RunMCPCapability{EndpointID: MCPEndpointSession, Token: "synthetic"}}
}

func TestVMRuntimeInvalidPayloadZeroSpawn(t *testing.T) {
	v := &VMRuntime{}
	if _, err := v.RunReady(context.Background(), RunStartPayload{}, nil, nil); err == nil {
		t.Fatal("invalid payload accepted")
	}
}

type runtimeSeedRunner struct {
	*fakePowerShell
	input []byte
	args  []string
	fail  bool
}

func (r *runtimeSeedRunner) RunStdin(_ context.Context, args []string, input []byte) (string, string, error) {
	r.input = append([]byte(nil), input...)
	r.args = append([]string(nil), args...)
	if r.fail {
		return "sensitive-output", "sensitive-output", errors.New("sensitive-output")
	}
	return "seed=attached\nrun_id=" + argAfter(args, "-RunID") + "\n", "", nil
}

type seedBufferRunner struct {
	*fakePowerShell
	buffer []byte
}

func (r *seedBufferRunner) RunStdin(_ context.Context, _ []string, input []byte) (string, string, error) {
	r.buffer = input
	return "", "", errors.New("injected attach failure")
}

func TestVMRuntimeSeedEnvelopeCleared(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	r := &seedBufferRunner{fakePowerShell: fake}
	b := newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))
	ref, err := b.Prepare(context.Background(), hyperVTestSpec(t, p, "451-9"))
	if err != nil {
		t.Fatal(err)
	}
	seed, err := newVMSeed(seedInput())
	if err != nil {
		t.Fatal(err)
	}
	defer seed.destroy()
	if b.attachSeed(context.Background(), ref, seed) == nil {
		t.Fatal("injected failure ignored")
	}
	if len(r.buffer) == 0 {
		t.Fatal("stdin not exercised")
	}
	for _, value := range r.buffer {
		if value != 0 {
			t.Fatal("stdin envelope backing buffer not cleared")
		}
	}
}

func TestVMRuntimeSeedStdinOnly(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	r := &runtimeSeedRunner{fakePowerShell: fake}
	b := newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r))
	spec := hyperVTestSpec(t, p, "451-4")
	ref, err := b.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := newVMSeed(vmSeedInput{RunID: spec.RunID, GuestIPv4Prefix: "192.168.253.2/29", InterfaceMAC: "02:15:5d:fa:00:02", FixtureSource: "# trusted"})
	if err != nil {
		t.Fatal(err)
	}
	if err = b.attachSeed(context.Background(), ref, seed); err != nil {
		t.Fatal(err)
	}
	var files map[string]string
	if err = json.Unmarshal(r.input, &files); err != nil || len(files) != 3 {
		t.Fatal("not bounded seed envelope")
	}
	if strings.Contains(strings.Join(r.args, " "), "PRIVATE KEY") || strings.Contains(string(r.input), string(seed.workerKey)) {
		t.Fatal("private material crossed forbidden boundary")
	}
	r.fail = true
	if err = b.attachSeed(context.Background(), ref, seed); err == nil || strings.Contains(err.Error(), "sensitive-output") {
		t.Fatal("seed failure not redacted")
	}
	clear(r.input)
	clear(seed.workerKey)
}

func TestVMRuntimeNetworkFailureNeverStarts(t *testing.T) {
	for _, phase := range []string{"before-deny", "after-deny", "after-allow", "readback"} {
		t.Run(phase, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
				if args[0] == "set-run-vm-network.ps1" {
					return "network_state=partial", "", errors.New(phase), true
				}
				return "", "", nil, false
			}
			r := &runtimeSeedRunner{fakePowerShell: fake}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r)), evidence: map[string]string{}}
			payload := runtimeTestPayload(p)
			_, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { t.Error("ready after failed ACL"); return nil })
			if err == nil || len(fake.callsFor(vmScriptStartRun)) != 0 || len(fake.callsFor("set-run-vm-network.ps1")) != 1 {
				t.Fatal("failed ACL started or retried", err)
			}
			if _, err := v.Clean(context.Background(), payload); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVMRuntimeNetworkRequiresEvidence(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	b := newTestHyperVBackend(t, p, fake)
	spec := hyperVTestSpec(t, p, "451-2")
	ref, err := b.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == "set-run-vm-network.ps1" {
			return "network_state=configured\nrun_id=other\n", "", nil, true
		}
		return "", "", nil, false
	}
	if err := b.configureNetwork(context.Background(), ref, spec.Network, VMNetwork{}); err == nil {
		t.Fatal("unbound network evidence accepted")
	}
}

func TestVMRuntimeFixedScriptsAllowed(t *testing.T) {
	for _, name := range []string{"mount-run-vm-seed.ps1", "set-run-vm-network.ps1"} {
		if !hyperVScriptAllowed(name) {
			t.Errorf("fixed runtime script rejected: %s", name)
		}
	}
}

// A run rejected before Prepare never creates a VM. Its cleanup must close with
// a session/epoch-bound no-op instead of fencing the whole executor, and it must
// never claim that a VM was found absent.
func TestVMRuntimeUntouchedRunPublishesNoopEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*RunStartPayload)
	}{
		{name: "container_backend", mutate: func(payload *RunStartPayload) { payload.Backend = BackendContainer }},
		{name: "run_id_mismatch", mutate: func(payload *RunStartPayload) { payload.RunID = "451-6" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			fake := newFakePowerShell()
			fake.hook = func(context.Context, []string) (string, string, error, bool) {
				return "", "", errors.New("rejected run touched the backend"), true
			}
			v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake), evidence: map[string]string{}}
			payload := runtimeTestPayload(p)
			tc.mutate(&payload)
			if _, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { t.Error("rejected run became ready"); return nil }); !errors.Is(err, ErrRequestRejected) {
				t.Fatalf("untouched run not rejected: %v", err)
			}
			if calls := fake.allCalls(); len(calls) != 0 {
				t.Fatalf("rejected run reached backend: %v", calls)
			}
			evidence, err := v.Clean(context.Background(), payload)
			if err != nil {
				t.Fatalf("untouched run did not close: %v", err)
			}
			for _, want := range []string{"vm=none", "diff_disk=none", "workspace=none", "residue=0", "session=451", "epoch=5", "run_id=451-5"} {
				if !strings.Contains(evidence, want) {
					t.Fatalf("no-op evidence %q misses %q", evidence, want)
				}
			}
			if strings.Contains(evidence, "vm_state=absent") || strings.Contains(evidence, "workspace_state=removed") {
				t.Fatalf("no-op evidence impersonates a destroyed VM: %q", evidence)
			}
			again, err := v.Clean(context.Background(), payload)
			if err != nil || again != evidence {
				t.Fatalf("no-op evidence not fixed: %q %v", again, err)
			}
			for _, field := range []string{"session", "epoch"} {
				wrong := payload
				if field == "session" {
					wrong.SessionID++
				} else {
					wrong.Epoch++
				}
				if evidence, err := v.Clean(context.Background(), wrong); err == nil || evidence != "" {
					t.Fatal("no-op evidence leaked across " + field)
				}
			}
		})
	}
}

// A partial Prepare keeps its ref; if the real Destroy then fails, the run must
// stay fenced instead of borrowing the no-op closure.
func TestVMRuntimePartialPrepareFailureStaysFenced(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		switch args[0] {
		case vmScriptNewRun:
			runID := argAfter(args, "-RunID")
			fake.addVM(hyperVName(runID), runID)
			return "", "", errors.New("partial creation"), true
		case vmScriptRemoveRun:
			return "", "", errors.New("uncertain remove"), true
		}
		return "", "", nil, false
	}
	r := &runtimeSeedRunner{fakePowerShell: fake, fail: true}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(r)), evidence: map[string]string{}}
	payload := runtimeTestPayload(p)
	_, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { t.Error("partial prepare became ready"); return nil })
	if !errors.Is(err, ErrCleanupFailed) {
		t.Fatalf("partial prepare failure lost cleanup uncertainty: %v", err)
	}
	if evidence, cleanErr := v.Clean(context.Background(), payload); cleanErr == nil || evidence != "" {
		t.Fatalf("partial prepare failure falsely closed: %q %v", evidence, cleanErr)
	}
}

// The executor loop must not fence, or block later claims, when the runtime
// rejected a run before it reached the backend.
func TestLoopRejectedVMRunDoesNotFence(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	fake.hook = func(context.Context, []string) (string, string, error, bool) {
		return "", "", errors.New("rejected run touched the backend"), true
	}
	v := &VMRuntime{policy: p, base: "http://127.0.0.1:1", source: "# fixture", network: VMNetwork{GuestIPv4: "192.168.253.2", GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake), evidence: map[string]string{}}
	payloads := make([]RunStartPayload, 0, 3)
	for _, session := range []int64{451, 452, 453} {
		payload := runtimeTestPayload(p)
		payload.SessionID, payload.Epoch = session, 1
		payload.RunID, payload.Workspace = runIdentity(session, 1), runIdentity(session, 1)
		payload.Backend = BackendContainer
		payloads = append(payloads, payload)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	options := LoopOptions{Client: &serveFakeClient{}, PolicyDigest: p.Digest(), LedgerPath: path, RunReady: v.RunReady, Clean: v.Clean}
	loop, err := NewLoop(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range payloads[:2] {
		if err := loop.RunOne(context.Background(), payload); !errors.Is(err, ErrRequestRejected) {
			t.Fatalf("rejected run did not surface its rejection: %v", err)
		}
	}
	reopened, err := NewLoop(options)
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.RunOne(context.Background(), payloads[2]); errors.Is(err, ErrCleanupFenced) {
		t.Fatalf("untouched run fenced the restarted loop: %v", err)
	} else if !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("restarted loop lost the rejection: %v", err)
	}
	ledger, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records map[string]loopRecord
	if err = json.Unmarshal(ledger, &records); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"451:1", "452:1", "453:1"} {
		if record, ok := records[key]; !ok || !record.Closed {
			t.Fatalf("untouched run %s left unresolved: %+v", key, record)
		}
	}
	if calls := fake.allCalls(); len(calls) != 0 {
		t.Fatalf("rejected runs reached backend: %v", calls)
	}
}

func TestVMRuntimePrepareFailurePreservesOwnership(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	fake := newFakePowerShell()
	spec := hyperVTestSpec(t, p, "451-1")
	fake.hook = func(ctx context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptNewRun {
			fake.addVM(hyperVName(spec.RunID), spec.RunID)
			if err := os.WriteFile(filepath.Join(spec.Workspace, vmDiffDiskRel), []byte("partial-diff"), 0600); err != nil {
				t.Fatal(err)
			}
			return "", "", errors.New("partial creation"), true
		}
		return "", "", nil, false
	}
	b := newTestHyperVBackend(t, p, fake)
	ref, err := b.Prepare(context.Background(), spec)
	if err == nil {
		t.Fatal("partial prepare succeeded")
	}
	if ref != hyperVName(spec.RunID) {
		t.Fatalf("lost cleanup reference: %q", ref)
	}
	if _, err := os.Stat(filepath.Join(spec.Workspace, vmRunMarker)); err != nil {
		t.Fatal("ownership marker erased before cleanup", err)
	}
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] == vmScriptRemoveRun {
			return "", "", errors.New("uncertain remove"), true
		}
		return "", "", nil, false
	}
	if evidence, err := b.Destroy(context.Background(), ref); err == nil || evidence != "" {
		t.Fatal("uncertain cleanup accepted")
	}
	for _, file := range []string{vmRunMarker, vmDiffDiskRel} {
		if _, err := os.Stat(filepath.Join(spec.Workspace, file)); err != nil {
			t.Fatal("uncertain cleanup erased evidence", err)
		}
	}
	if !fake.hasVM(ref) {
		t.Fatal("partial VM unexpectedly absent")
	}
	fake.hook = nil
	evidence, err := b.Destroy(context.Background(), ref)
	if err != nil || !strings.Contains(evidence, "vm_state=absent") {
		t.Fatalf("cleanup: %s %v", evidence, err)
	}
	if fake.hasVM(ref) {
		t.Fatal("VM remains")
	}
	if _, err := os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Fatal("workspace remains", err)
	}
}
