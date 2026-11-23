package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func writePolicy(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	root := t.TempDir()
	doc := map[string]any{
		"version":        "2026-11-20.1",
		"backends":       []any{"container", "linux_vm"},
		"workspace_root": filepath.Join(root, "workspaces"),
		"limits": map[string]any{
			"vcpus":          2,
			"memory_bytes":   int64(4 << 30),
			"disk_bytes":     int64(20 << 30),
			"artifact_bytes": int64(64 << 20),
		},
		"images": []any{map[string]any{"id": "worker", "digest": "sha256:" + strings.Repeat("a", 64)}},
		"disks": []any{map[string]any{
			"id":          "ubuntu",
			"path":        filepath.Join(root, "ubuntu.vhdx"),
			"digest":      "sha256:" + strings.Repeat("b", 64),
			"secure_boot": false,
		}},
		"networks": []any{map[string]any{"name": "run-internal", "mode": "internal"}},
	}
	if mutate != nil {
		mutate(doc)
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "policy.yml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServeRejectsUnknownRuntimeMode(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"serve", "-fixture-only", "-runtime", "host"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "runtime must be container or linux_vm") {
		t.Fatalf("mode not explicitly rejected: %d %s", code, errOut.String())
	}
}

func TestServeRejectsRuntimeNotEnabledByPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		backends []any
	}{
		{name: "vm_runtime_without_vm_backend", mode: "linux_vm", backends: []any{"container"}},
		{name: "container_runtime_without_container_backend", mode: "container", backends: []any{"linux_vm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := writePolicy(t, func(doc map[string]any) { doc["backends"] = tc.backends })
			var out, errOut bytes.Buffer
			code := run([]string{"serve", "-fixture-only", "-runtime", tc.mode, "-policy", policy,
				"-platform", "http://127.0.0.1:1",
				"-device-token-file", filepath.Join(t.TempDir(), "token"),
				"-ledger", filepath.Join(t.TempDir(), "ledger.json"),
				"-fixture-script", filepath.Join(t.TempDir(), "worker.py")}, &out, &errOut)
			if code != 1 || !strings.Contains(errOut.String(), "not enabled by policy") {
				t.Fatalf("runtime/policy mismatch not rejected: %d %s", code, errOut.String())
			}
		})
	}
}

func TestServeAcceptsRuntimeEnabledByPolicy(t *testing.T) {
	policy := writePolicy(t, nil)
	var out, errOut bytes.Buffer
	code := run([]string{"serve", "-fixture-only", "-runtime", "linux_vm", "-policy", policy,
		"-platform", "http://127.0.0.1:1",
		"-device-token-file", filepath.Join(t.TempDir(), "token"),
		"-ledger", filepath.Join(t.TempDir(), "ledger.json"),
		"-fixture-script", filepath.Join(t.TempDir(), "worker.py")}, &out, &errOut)
	if code != 1 || strings.Contains(errOut.String(), "not enabled by policy") || !strings.Contains(errOut.String(), "device credential unavailable") {
		t.Fatalf("enabled runtime blocked before credential check: %d %s", code, errOut.String())
	}
}

func TestServeFailsClosedWithoutFixtureOptIn(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"serve"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "fixture-only") {
		t.Fatalf("unguarded serve: %d %s", code, errOut.String())
	}
}

func TestCheckAcceptsValidPolicy(t *testing.T) {
	path := writePolicy(t, nil)
	var out, errOut bytes.Buffer
	if code := run([]string{"check", "-policy", path}, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errOut.String())
	}
	stdout := out.String()
	if !strings.Contains(stdout, "sha256:") || !strings.Contains(stdout, "version=2026-11-20.1") {
		t.Fatalf("stdout = %s", stdout)
	}
	// 真实后端未实现时必须明说不可用，不能假装就绪。
	if !strings.Contains(stdout, "unavailable=") {
		t.Fatalf("必须报告后端不可用: %s", stdout)
	}
	if strings.Contains(errOut.String(), "postgres") || strings.Contains(stdout, "postgres") {
		t.Fatalf("不得输出数据库连接信息")
	}
}

func TestCheckRejectsInvalidPolicy(t *testing.T) {
	path := writePolicy(t, func(doc map[string]any) { doc["version"] = "" })
	var out, errOut bytes.Buffer
	if code := run([]string{"check", "-policy", path}, &out, &errOut); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "策略") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}

func TestCheckRequiresPolicyFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"check"}, &out, &errOut); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}

func TestUsageAndUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut); code != 2 {
		t.Fatalf("无参数 exit = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "ctftutor-executor") {
		t.Fatalf("usage = %s", errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"not-a-command"}, &out, &errOut); code != 2 {
		t.Fatalf("未知命令 exit = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "未知命令") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}

func TestVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out.String(), "ctftutor-executor") {
		t.Fatalf("stdout = %s", out.String())
	}
}
