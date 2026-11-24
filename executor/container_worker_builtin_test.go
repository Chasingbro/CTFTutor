package executor

import (
	"strings"
	"testing"
)

// U6：builtin_worker 容器启动路径的离线合同。只用 argv/env 断言，不启动容器、
// 不连平台；真实运行由 U8 双进程验收。

const (
	builtinTestBinary = "/opt/ctftutor/ctftutor-worker"
	builtinTestBase   = "http://127.0.0.1:8080"
	builtinTestMCP    = "1111111111111111111111111111111111111111111111111111111111111111"
	builtinTestModel  = "2222222222222222222222222222222222222222222222222222222222222222"
)

func builtinTestEnv() *BuiltinWorkerEnv {
	return &BuiltinWorkerEnv{
		BaseURL:    builtinTestBase,
		MCPToken:   builtinTestMCP,
		ModelToken: builtinTestModel,
		SessionID:  7,
		Epoch:      3,
		Slots:      2,
	}
}

// builtinTestConfig 刻意不带 Script/ClientScript/ModelEndpoint：builtin 不需要它们。
func builtinTestConfig() ContainerWorkerConfig {
	return ContainerWorkerConfig{
		Image:        runtimeTestImage,
		RuntimeKind:  WorkerRuntimeBuiltin,
		WorkerBinary: builtinTestBinary,
		WorkerEnv:    builtinTestEnv(),
	}
}

func TestContainerWorkerBuiltinCreateArgs(t *testing.T) {
	w, err := NewContainerWorker(builtinTestConfig(), "builtin-args", runtimeTestResources())
	if err != nil {
		t.Fatal(err)
	}
	if w.kind != WorkerRuntimeBuiltin || w.entry != builtinTestBinary || w.source != "" {
		t.Fatalf("kind=%q entry=%q source=%q", w.kind, w.entry, w.source)
	}
	args := w.createArgs([]string{"--label", "ctftutor.executor=worker"})
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" --entrypoint " + builtinTestBinary + " ",
		" --env CTF_WORKER_TRANSPORT=stdio ",
		" --env CTF_WORKER_SESSION_ID=7 ",
		" --env CTF_WORKER_EPOCH=3 ",
		" --env CTF_WORKER_SLOTS=2 ",
		" --cap-drop ALL ", " --read-only ", " --security-opt no-new-privileges=true ",
		" --user 10001:10001 ", " --pids-limit 128 ", " --log-driver none ",
		" --network " + w.network + " ", " --label ctftutor.executor=worker ",
		" --env HOME=/workspace ", " --tmpfs /tmp:",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing builtin create flag %q in %s", strings.TrimSpace(want), joined)
		}
	}
	// 只有 HOME 与四个固定项；基址与两个 audience 令牌不出 executor。
	if got := strings.Count(joined, " --env "); got != 5 {
		t.Fatalf("builtin env count = %d: %s", got, joined)
	}
	for _, banned := range []string{
		"CTF_WORKER_BASE_URL", "CTF_WORKER_MCP_TOKEN", "CTF_WORKER_MODEL_TOKEN",
		"CTF_MODEL_ENDPOINT", "CTF_CLIENT_CONFIG_SRC", "NO_PROXY", "HOME=/root",
		builtinTestBase, builtinTestMCP, builtinTestModel,
		"--mount", "type=bind,", "--entrypoint node", "docker.sock", "--privileged",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("builtin create args expose %q: %s", banned, joined)
		}
	}
	// 没有脚本可挂载也没有额外命令：镜像后直接以 WorkerBinary 为唯一入口。
	if args[len(args)-1] != runtimeTestImage {
		t.Fatalf("builtin create must not append a command: %v", args[len(args)-2:])
	}
}

func TestContainerWorkerBuiltinRejectsUntrustedInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch func(*ContainerWorkerConfig)
	}{
		{"relative binary", func(c *ContainerWorkerConfig) { c.WorkerBinary = "opt/ctftutor/ctftutor-worker" }},
		{"empty binary", func(c *ContainerWorkerConfig) { c.WorkerBinary = "" }},
		{"binary with shell separator", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/ctftutor/worker;id" }},
		{"binary with command substitution", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/$(id)/worker" }},
		{"binary with space", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/ctftutor/ worker" }},
		{"binary with traversal", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/ctftutor/../worker" }},
		{"binary with double slash", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt//worker" }},
		{"binary with trailing slash", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/ctftutor/" }},
		{"binary windows path", func(c *ContainerWorkerConfig) { c.WorkerBinary = "C:/opt/worker" }},
		{"binary with mount option", func(c *ContainerWorkerConfig) { c.WorkerBinary = "/opt/worker,rw" }},
		{"missing env", func(c *ContainerWorkerConfig) { c.WorkerEnv = nil }},
		{"env without base url", func(c *ContainerWorkerConfig) { c.WorkerEnv.BaseURL = "" }},
		{"env with base url query", func(c *ContainerWorkerConfig) { c.WorkerEnv.BaseURL = builtinTestBase + "/?x=1" }},
		{"env with base url credentials", func(c *ContainerWorkerConfig) {
			c.WorkerEnv.BaseURL = "http://" + "user" + ":" + "pw" + "@127.0.0.1:8080"
		}},
		{"env without mcp token", func(c *ContainerWorkerConfig) { c.WorkerEnv.MCPToken = "" }},
		{"env with short mcp token", func(c *ContainerWorkerConfig) { c.WorkerEnv.MCPToken = "abc" }},
		{"env without model token", func(c *ContainerWorkerConfig) { c.WorkerEnv.ModelToken = "" }},
		{"env with non hex model token", func(c *ContainerWorkerConfig) { c.WorkerEnv.ModelToken = builtinTestModel[:63] + ";" }},
		{"env without session", func(c *ContainerWorkerConfig) { c.WorkerEnv.SessionID = 0 }},
		{"env without epoch", func(c *ContainerWorkerConfig) { c.WorkerEnv.Epoch = 0 }},
		{"env without slots", func(c *ContainerWorkerConfig) { c.WorkerEnv.Slots = 0 }},
		{"env with too many slots", func(c *ContainerWorkerConfig) { c.WorkerEnv.Slots = workerMaxSlots + 1 }},
		{"builtin with client wrapper", func(c *ContainerWorkerConfig) { c.ClientScript = "/tmp/client-wrapper.mjs" }},
		{"builtin with client config dir", func(c *ContainerWorkerConfig) { c.ClientConfigDir = t.TempDir() }},
		{"builtin with client network", func(c *ContainerWorkerConfig) { c.ClientNetwork = runtimeTestClientNetwork }},
		{"builtin with model endpoint", func(c *ContainerWorkerConfig) { c.ModelEndpoint = runtimeTestModelEndpoint }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := builtinTestConfig()
			tc.patch(&c)
			if _, err := NewContainerWorker(c, "builtin-reject", runtimeTestResources()); err == nil {
				t.Fatal("untrusted builtin configuration accepted")
			}
		})
	}
}

// builtin 不接 model-forward 共享网络，清理证据沿用同一格式。
func TestContainerWorkerBuiltinSkipsClientNetwork(t *testing.T) {
	w, err := NewContainerWorker(builtinTestConfig(), "builtin-net", runtimeTestResources())
	if err != nil {
		t.Fatal(err)
	}
	if args, ok := w.networkConnectArgs("container-id"); ok || args != nil {
		t.Fatalf("builtin must not join a shared network: %v", args)
	}
	if got, want := w.cleanupEvidence(), "kind="+WorkerRuntimeBuiltin+" container=absent network=absent"; got != want {
		t.Fatalf("evidence = %q, want %q", got, want)
	}
	if got := w.workerInput(WorkerInput{Prompt: "x", RuntimeKind: WorkerRuntimeFixture}); got.RuntimeKind != WorkerRuntimeBuiltin {
		t.Fatalf("start frame kind = %q", got.RuntimeKind)
	}
}

// 转发器只从受信 WorkerEnv 组装：身份回显、能力留在 relay、握手后上报 ready。
func TestContainerWorkerBuiltinForwarderWiring(t *testing.T) {
	w, err := NewContainerWorker(builtinTestConfig(), "builtin-fwd", runtimeTestResources())
	if err != nil {
		t.Fatal(err)
	}
	ready := 0
	w.Ready = func() error {
		ready++
		return nil
	}
	fwd, err := w.builtinForwarder()
	if err != nil {
		t.Fatal(err)
	}
	if fwd.Identity.SessionID != 7 || fwd.Identity.Epoch != 3 || fwd.Identity.Slots != 2 || fwd.Identity.RuntimeKind != WorkerRuntimeBuiltin {
		t.Fatalf("identity = %+v", fwd.Identity)
	}
	if fwd.OnReady == nil {
		t.Fatal("builtin forwarder must report ready after handshake")
	}
	if err := fwd.OnReady(WorkerHello{}); err != nil {
		t.Fatal(err)
	}
	if ready != 1 {
		t.Fatalf("ready hook called %d times", ready)
	}
	relay, ok := fwd.Relay.(*PlatformRelay)
	if !ok {
		t.Fatalf("relay = %T", fwd.Relay)
	}
	if relay.base != builtinTestBase || relay.mcpToken != builtinTestMCP || relay.modelToken != builtinTestModel || relay.epoch != 3 {
		t.Fatal("relay must hold this run's fixed endpoint and capabilities")
	}
	if _, err := (&ContainerWorker{}).builtinForwarder(); err == nil {
		t.Fatal("forwarder assembled without handshake env")
	}
}
