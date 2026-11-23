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

const (
	runtimeTestClientNetwork = "ctftutor-u11-forward"
	runtimeTestModelEndpoint = "http://ctftutor-u11-forward:3425"
)

// runtimeTestClientConfig 造一个已存在的只读配置目录占位；内容不参与 worker 校验。
func runtimeTestClientConfig(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func runtimeTestClientConfigFor(t *testing.T, kind, wrapper, dir string) ContainerWorkerConfig {
	t.Helper()
	return ContainerWorkerConfig{
		Image:           runtimeTestImage,
		Script:          runtimeTestScript(t, "fixture-worker.mjs"),
		RuntimeKind:     kind,
		ClientScript:    wrapper,
		ClientConfigDir: dir,
		ClientNetwork:   runtimeTestClientNetwork,
		ModelEndpoint:   runtimeTestModelEndpoint,
	}
}

func TestContainerWorkerSelectsRuntimeEntry(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	configDir := runtimeTestClientConfig(t)
	for _, tc := range []struct {
		name       string
		config     ContainerWorkerConfig
		wantKind   string
		wantEntry  string
		wantSource string
		wantMounts int
	}{
		{"default is fixture", ContainerWorkerConfig{Image: runtimeTestImage, Script: script}, WorkerRuntimeFixture, fixtureWorkerTarget, script, 1},
		{"explicit fixture", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: "fixture"}, WorkerRuntimeFixture, fixtureWorkerTarget, script, 1},
		{"claude", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: "claude", ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}, WorkerRuntimeClaude, clientWrapperTarget, wrapper, 2},
		{"pi trims whitespace", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: " pi ", ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}, WorkerRuntimePi, clientWrapperTarget, wrapper, 2},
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
				if strings.HasPrefix(a, "type=bind,") && strings.Contains(a, "target="+tc.wantEntry+",readonly") {
					if !strings.Contains(a, "source="+filepath.ToSlash(tc.wantSource)) {
						t.Fatalf("unexpected mount: %s", a)
					}
				}
			}
			if mounts != tc.wantMounts {
				t.Fatalf("mount count = %d", mounts)
			}
		})
	}
}

func TestContainerWorkerRejectsUntrustedRuntime(t *testing.T) {
	script := runtimeTestScript(t, "fixture-worker.mjs")
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	configDir := runtimeTestClientConfig(t)
	for _, kind := range []string{"custom", "CLAUDE", "claude-p", "fixture/claude", "node"} {
		if _, err := NewContainerWorker(ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: kind, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}, "runtime-reject", runtimeTestResources()); err == nil {
			t.Fatalf("accepted runtime kind %q", kind)
		}
	}
	for _, tc := range []struct {
		name   string
		config ContainerWorkerConfig
	}{
		{"client without wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client relative wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: "client-wrapper.mjs", ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client wrapper with option injection", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimePi, ClientScript: wrapper + ",rw", ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"fixture with wrapper", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeFixture, ClientScript: wrapper}},
		{"fixture with client config", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeFixture, ClientConfigDir: configDir}},
		{"fixture with client network", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeFixture, ClientNetwork: runtimeTestClientNetwork}},
		{"fixture with model endpoint", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeFixture, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client without config dir", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client without network", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client without endpoint", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork}},
		{"client relative config dir", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: "deploy/client-config", ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client missing config dir", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: filepath.Join(configDir, "absent"), ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client config dir is a file", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: wrapper, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"client network with option injection", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: "forward,privileged", ModelEndpoint: runtimeTestModelEndpoint}},
		{"client network with cidr", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: "bbbb::/64", ModelEndpoint: runtimeTestModelEndpoint}},
		{"client network with space", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: "ctftutor forward", ModelEndpoint: runtimeTestModelEndpoint}},
		{"endpoint without port", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "http://ctftutor-u11-forward"}},
		{"endpoint with https", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "https://ctftutor-u11-forward:3425"}},
		{"endpoint with credentials", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "http://user:pass@ctftutor-u11-forward:3425"}},
		{"endpoint with path", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "http://ctftutor-u11-forward:3425/v1"}},
		{"endpoint with trailing slash", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint + "/"}},
		{"endpoint with query", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "http://ctftutor-u11-forward:3425?x=1"}},
		{"endpoint with fragment", ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: WorkerRuntimeClaude, ClientScript: wrapper, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "http://ctftutor-u11-forward:3425#v1"}},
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
	configDir := runtimeTestClientConfig(t)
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
				cfg.ClientConfigDir = configDir
				cfg.ClientNetwork = runtimeTestClientNetwork
				cfg.ModelEndpoint = runtimeTestModelEndpoint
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
	configDir := runtimeTestClientConfig(t)
	for _, kind := range []string{WorkerRuntimeFixture, WorkerRuntimeClaude} {
		t.Run(kind, func(t *testing.T) {
			cfg := ContainerWorkerConfig{Image: runtimeTestImage, Script: script, RuntimeKind: kind}
			wantEnv := 1
			if kind != WorkerRuntimeFixture {
				cfg.ClientScript = wrapper
				cfg.ClientConfigDir = configDir
				cfg.ClientNetwork = runtimeTestClientNetwork
				cfg.ModelEndpoint = runtimeTestModelEndpoint
				wantEnv = 4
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
				" --env HOME=/workspace ", " --tmpfs /tmp:",
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing hardening flag %q", strings.TrimSpace(want))
				}
			}
			if strings.Count(joined, " --env ") != wantEnv {
				t.Fatalf("unexpected env count %d: %s", strings.Count(joined, " --env "), joined)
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

// 客户端 kind 的只读配置挂载与固定 env 只能来自受信配置，载荷无法注入。
func TestContainerWorkerClientMountsTrustedConfig(t *testing.T) {
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	configDir := runtimeTestClientConfig(t)
	for _, kind := range []string{WorkerRuntimeClaude, WorkerRuntimePi} {
		t.Run(kind, func(t *testing.T) {
			w, err := NewContainerWorker(runtimeTestClientConfigFor(t, kind, wrapper, configDir), "client-mount", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			args := w.createArgs(nil)
			joined := " " + strings.Join(args, " ") + " "
			mount := " --mount type=bind,source=" + filepath.ToSlash(configDir) + ",target=" + clientConfigTarget + ",readonly "
			for _, want := range []string{
				mount,
				" --env CTF_CLIENT_CONFIG_SRC=" + clientConfigTarget + " ",
				" --env CTF_MODEL_ENDPOINT=" + runtimeTestModelEndpoint + " ",
				" --env NO_PROXY=" + runtimeTestClientNetwork + ",127.0.0.1,localhost ",
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing trusted client input %q in %s", strings.TrimSpace(want), joined)
				}
			}
			if strings.Contains(joined, configDir+",") {
				t.Fatalf("config mount is not read-only: %s", joined)
			}
		})
	}
}

// 客户端容器必须先进共享网络才启动；fixture 不接入任何额外网络。
func TestContainerWorkerClientNetworkConnect(t *testing.T) {
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	configDir := runtimeTestClientConfig(t)
	for _, tc := range []struct {
		name  string
		cfg   ContainerWorkerConfig
		want  []string
		fixtu bool
	}{
		{"fixture", ContainerWorkerConfig{Image: runtimeTestImage, Script: runtimeTestScript(t, "fixture-worker.mjs")}, nil, true},
		{"claude", runtimeTestClientConfigFor(t, WorkerRuntimeClaude, wrapper, configDir), []string{"network", "connect", runtimeTestClientNetwork, "container-id"}, false},
		{"pi", runtimeTestClientConfigFor(t, WorkerRuntimePi, wrapper, configDir), []string{"network", "connect", runtimeTestClientNetwork, "container-id"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := NewContainerWorker(tc.cfg, "client-connect", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			got, ok := w.networkConnectArgs("container-id")
			if ok == tc.fixtu {
				t.Fatalf("connect decision = %v", ok)
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Fatalf("connect args = %v", got)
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
