package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const clientRuntimeBase = "http://127.0.0.1:8080"

func clientRuntimeWrapper(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "client-wrapper.mjs")
	if err := os.WriteFile(p, []byte("// trusted wrapper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func clientRuntimeConfig(t *testing.T) ClientRuntimeConfig {
	t.Helper()
	return ClientRuntimeConfig{
		Kind:            WorkerRuntimeClaude,
		Wrapper:         clientRuntimeWrapper(t),
		ClientConfigDir: t.TempDir(),
		ClientNetwork:   runtimeTestClientNetwork,
		ModelEndpoint:   runtimeTestModelEndpoint,
	}
}

func TestClientRuntimeAcceptsTrustedConfiguration(t *testing.T) {
	for _, kind := range []string{WorkerRuntimeClaude, WorkerRuntimePi} {
		t.Run(kind, func(t *testing.T) {
			cfg := clientRuntimeConfig(t)
			cfg.Kind = kind
			c, err := NewClientRuntime(loadPolicy(t, nil), clientRuntimeBase, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if c.kind != kind {
				t.Fatalf("kind = %q", c.kind)
			}
			worker := c.workerConfig(runtimeTestImage)
			if worker.Image != runtimeTestImage || worker.ClientConfigDir != cfg.ClientConfigDir || worker.ClientNetwork != cfg.ClientNetwork || worker.ModelEndpoint != cfg.ModelEndpoint {
				t.Fatalf("worker config = %+v", worker)
			}
			w, err := NewContainerWorker(worker, "7-3", runtimeTestResources())
			if err != nil {
				t.Fatal(err)
			}
			joined := " " + strings.Join(w.createArgs(nil), " ") + " "
			if !strings.Contains(joined, "target="+clientConfigTarget+",readonly") || !strings.Contains(joined, " --env CTF_MODEL_ENDPOINT="+cfg.ModelEndpoint+" ") {
				t.Fatalf("trusted inputs missing: %s", joined)
			}
			if _, ok := w.networkConnectArgs("container-id"); !ok {
				t.Fatal("client worker does not join the trusted network")
			}
		})
	}
}

func TestClientRuntimeRejectsUntrustedConfiguration(t *testing.T) {
	wrapperFile := clientRuntimeWrapper(t)
	configDir := t.TempDir()
	vmOnly := loadPolicy(t, func(doc map[string]any) {
		doc["backends"] = []any{"linux_vm"}
	})
	for _, tc := range []struct {
		name   string
		policy *Policy
		base   string
		cfg    ClientRuntimeConfig
	}{
		{"nil policy", nil, clientRuntimeBase, clientRuntimeConfig(t)},
		{"container backend disabled", vmOnly, clientRuntimeBase, clientRuntimeConfig(t)},
		{"untrusted platform", loadPolicy(t, nil), "http://platform.example.com", clientRuntimeConfig(t)},
		{"fixture kind", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeFixture, Wrapper: wrapperFile, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"unknown kind", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: "custom", Wrapper: wrapperFile, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"relative wrapper", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: "client-wrapper.mjs", ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"missing wrapper", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: filepath.Join(configDir, "absent.mjs"), ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"missing config dir", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: wrapperFile, ClientConfigDir: filepath.Join(configDir, "absent"), ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"relative config dir", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: wrapperFile, ClientConfigDir: "deploy/client-config", ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: runtimeTestModelEndpoint}},
		{"untrusted network", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: wrapperFile, ClientConfigDir: configDir, ClientNetwork: "forward,privileged", ModelEndpoint: runtimeTestModelEndpoint}},
		{"untrusted endpoint", loadPolicy(t, nil), clientRuntimeBase, ClientRuntimeConfig{Kind: WorkerRuntimeClaude, Wrapper: wrapperFile, ClientConfigDir: configDir, ClientNetwork: runtimeTestClientNetwork, ModelEndpoint: "https://models.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewClientRuntime(tc.policy, tc.base, tc.cfg); err == nil {
				t.Fatal("untrusted client runtime configuration accepted")
			}
		})
	}
}

// 载荷里的 runtime kind / 后端与受信配置不符时，在创建任何容器前就拒绝。
func TestClientRuntimeRejectsForeignRunPayload(t *testing.T) {
	cfg := clientRuntimeConfig(t)
	p := loadPolicy(t, nil)
	c, err := NewClientRuntime(p, clientRuntimeBase, cfg)
	if err != nil {
		t.Fatal(err)
	}
	base := RunStartPayload{RunID: "7-3", Backend: BackendContainer, RuntimeKind: WorkerRuntimeClaude, PolicyDigest: p.Digest()}
	for _, tc := range []struct {
		name   string
		mutate func(*RunStartPayload)
	}{
		{"foreign backend", func(v *RunStartPayload) { v.Backend = BackendLinuxVM }},
		{"foreign policy digest", func(v *RunStartPayload) { v.PolicyDigest = "sha256:" + strings.Repeat("f", 64) }},
		{"foreign runtime kind", func(v *RunStartPayload) { v.RuntimeKind = WorkerRuntimePi }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := base
			tc.mutate(&payload)
			if _, err := c.Run(context.Background(), payload, func(string, string) error { return nil }); err == nil {
				t.Fatal("foreign payload accepted")
			}
		})
	}
}

func TestClientRuntimeCleanRequiresKindEvidence(t *testing.T) {
	cfg := clientRuntimeConfig(t)
	c, err := NewClientRuntime(loadPolicy(t, nil), clientRuntimeBase, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Clean(context.Background(), RunStartPayload{RunID: "7-3"}); err == nil {
		t.Fatal("missing evidence accepted")
	}
	c.evidence["7-3"] = "cleanup=unconfirmed"
	if _, err := c.Clean(context.Background(), RunStartPayload{RunID: "7-3"}); err == nil {
		t.Fatal("unconfirmed cleanup accepted")
	}
	c.evidence["7-3"] = "container=absent network=absent"
	if _, err := c.Clean(context.Background(), RunStartPayload{RunID: "7-3"}); err == nil {
		t.Fatal("fixture evidence accepted for a client run")
	}
	c.evidence["7-3"] = "kind=claude container=absent network=absent"
	evidence, err := c.Clean(context.Background(), RunStartPayload{RunID: "7-3"})
	if err != nil {
		t.Fatal(err)
	}
	if evidence != "kind=claude container=absent network=absent" {
		t.Fatalf("evidence = %q", evidence)
	}
}
