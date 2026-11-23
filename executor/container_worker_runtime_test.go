package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	runtimeTestImage  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	runtimeTestPrompt = "PROMPT-MARKER-never-echoed"
)

func runtimeTestScript(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("// trusted script\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runtimeTestResources() Resources {
	return Resources{VCPUs: 1, MemoryBytes: 128 << 20, DiskBytes: 16 << 20, ArtifactBytes: 1 << 20}
}

func TestContainerWorkerSelectsRuntimeEntry(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	for _, tc := range []struct {
		name       string
		config     ContainerWorkerConfig
		wantKind   string
		wantEntry  string
		wantSource string
	}{
		{"default is fixture", ContainerWorkerConfig{Image: runtimeTestImage, Script: script}, WorkerRuntimeFixture, fixtureWorkerTarget, script},
		{"explicit fixture", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: "fixture"}, WorkerRuntimeFixture, fixtureWorkerTarget, script},
		{"claude", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: "claude", ClientScript: wrapper}, WorkerRuntimeClaude, clientWrapperTarget, wrapper},
		{"pi trims whitespace", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: " pi ", ClientScript: wrapper}, WorkerRuntimePi, clientWrapperTarget, wrapper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := NewContainerWorker(tc.config, "runtime-select", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			if w.kind != tc.wantKind || w.entry != tc.wantEntry || w.source != tc.wantSource {
				t.Fatalf("kind=%q entry=%q source=%q", w.kind, w.entry, w.source)
			}
			args := w.createArgs(nil)
			if args[len(args)-1] != tc.wantEntry || args[len(args)-2] != runtimeTestImage {
				t.Fatalf("entry not selected: %v", args[len(args)-2:])
			}
			mounts := 0
			for _, a := range args {
				if a == "--mount" {
					mounts++
				}
				if strings.HasPrefix(a, "type=bind,") {
					if !strings.Contains(a, "target="+tc.wantEntry+",readonly") || !strings.Contains(a, "source="+filepath.ToSlash(tc.wantSource)) {
						t.Fatalf("unexpected mount: %s", a)
					}
				}
			}
			if mounts != 1 {
				t.Fatalf("mount count = %d", mounts)
			}
		})
	}
}

func TestContainerWorkerRejectsUntrustedRuntime(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	for _, kind := range []string{"custom", "CLAUDE", "claude-p", "fixture/claude", "node"} {
		if _, err := NewContainerWorker(ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: kind, ClientScript: wrapper}, "runtime-reject", runtimeTestResources()); err == nil {
			t.Fatalf("accepted runtime kind %q", kind)
		}
	}
	for _, tc := range []struct {
		name   string
		config ContainerWorkerConfig
	}{
		{"client without wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude}},
		{"client relative wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: "client-wrapper.mjs"}},
		{"client wrapper with option injection", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimePi, ClientScript: wrapper + ",rw"}},
		{"fixture with wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeFixture, ClientScript: wrapper}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewContainerWorker(tc.config, "runtime-reject", runtimeTestResources()); err == nil {
				t.Fatal("untrusted configuration accepted")
			}
		})
	}
}

func TestContainerWorkerStartFrameUsesTrustedKind(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	for _, tc := range []struct {
		name     string
		kind     string
		caller   string
		wantKind string
	}{
		{"fixture drops caller kind", WorkerRuntimeFixture, WorkerRuntimePi, ""},
		{"claude overrides caller kind", WorkerRuntimeClaude, WorkerRuntimePi, WorkerRuntimeClaude},
		{"pi overrides caller kind", WorkerRuntimePi, WorkerRuntimeFixture, WorkerRuntimePi},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: tc.kind}
			if tc.kind != WorkerRuntimeFixture {
				cfg.ClientScript = wrapper
			}
			w, err := NewContainerWorker(cfg, "runtime-frame", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			got := w.workerInput(WorkerInput{Prompt: runtimeTestPrompt, RuntimeKind: tc.caller})
			if got.RuntimeKind != tc.wantKind || got.Prompt != runtimeTestPrompt {
				t.Fatalf("worker input = %+v", got)
			}
			data, err := json.Marshal(map[string]any{"type": "start", "input": got})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"runtime_kind"`) != (tc.wantKind != "") {
				t.Fatalf("start frame = %s", data)
			}
		})
	}
}

func TestContainerWorkerCreateArgsKeepHardening(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	for _, kind := range []string{WorkerRuntimeFixture, WorkerRuntimeClaude} {
		t.Run(kind, func(t *testing.T) {
			cfg := ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: kind}
			if kind != WorkerRuntimeFixture {
				cfg.ClientScript = wrapper
			}
			w, err := NewContainerWorker(cfg, "runtime-args", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			args := w.createArgs([]string{"--label", "ctftutor.executor=worker"})
			joined := " " + strings.Join(args, " ") + " "
			for _, want := range []string{
				" --cap-drop ALL ", " --read-only ", " --security-opt no-new-privileges=true ",
				" --user 10001:10001 ", " --pids-limit 64 ", " --log-driver none ",
				" --entrypoint node ", " --label ctftutor.executor=worker ", " --network " + w.network + " ",
				" --env HOME=/workspace ",
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing hardening flag %q", strings.TrimSpace(want))
				}
			}
			if strings.Count(joined, " --env ") != 1 {
				t.Fatalf("unexpected extra env: %s", joined)
			}
			for _, banned := range []string{"docker.sock", "--privileged", "Authorization", "token", runtimeTestPrompt, "HOME=/root"} {
				if strings.Contains(joined, banned) {
					t.Fatalf("create args expose %q", banned)
				}
			}
			if kind == WorkerRuntimeFixture && strings.Contains(joined, clientWrapperTarget) {
				t.Fatal("fixture runtime mounts the client wrapper")
			}
			if kind != WorkerRuntimeFixture && strings.Contains(joined, fixtureWorkerTarget) {
				t.Fatal("client runtime mounts the fixture worker")
			}
		})
	}
}

func TestContainerWorkerCleanupEvidence(t *testing.T) {
	for _, tc := range []struct{ kind, want string }{
		{WorkerRuntimeFixture, "container=absent network=absent"},
		{WorkerRuntimeClaude, "kind=claude container=absent network=absent"},
		{WorkerRuntimePi, "kind=pi container=absent network=absent"},
	} {
		if got := (&ContainerWorker{kind: tc.kind}).cleanupEvidence(); got != tc.want {
			t.Fatalf("%s evidence = %q", tc.kind, got)
		}
	}
}
