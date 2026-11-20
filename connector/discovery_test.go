//go:build windows

package connector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeDiscoveryFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func isHexSHA256(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func singleInstallOfKind(t *testing.T, installs []DiscoveredInstall, kind, source string) DiscoveredInstall {
	t.Helper()
	var hits []DiscoveredInstall
	for _, inst := range installs {
		if inst.ClientKind == kind && inst.Source == source {
			hits = append(hits, inst)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("%s/%s installs = %d, want 1: %+v", kind, source, len(hits), installs)
	}
	return hits[0]
}

// AE1：带空格与中文的原生 Claude 安装经 PATH 命中；版本查询注入假 runner。
func TestDiscoveryNativeClaudeUnderPathWithSpacesAndChinese(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "程序 文件", "Claude Code", "bin")
	exe := writeDiscoveryFile(t, filepath.Join(dir, "claude.exe"), "fake-claude-binary-v1")

	calls := 0
	var gotTimeout time.Duration
	installs, err := DiscoverClients(DiscoveryEnv{
		PathDirs: []string{dir},
		RunVersion: func(path string, args []string, timeout time.Duration) (string, error) {
			calls++
			gotTimeout = timeout
			if path != exe {
				t.Fatalf("runner exe = %q, want %q", path, exe)
			}
			if len(args) != 1 || args[0] != "--version" {
				t.Fatalf("runner args = %v", args)
			}
			return "2.1.326 (Claude Code)\n", nil
		},
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d, want 1: %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.ClientKind != ClientKindClaude || inst.Source != DiscoverSourcePath {
		t.Fatalf("kind/source = %s/%s", inst.ClientKind, inst.Source)
	}
	if inst.State != DiscoverStateDiscovered {
		t.Fatalf("state = %s (%s)", inst.State, inst.Reason)
	}
	if inst.Version != "2.1.326" {
		t.Fatalf("version = %q", inst.Version)
	}
	if len(inst.Argv) != 1 || inst.Argv[0] != exe || inst.Executable != exe {
		t.Fatalf("argv = %v, executable = %q, want %q", inst.Argv, inst.Executable, exe)
	}
	if !strings.Contains(inst.Argv[0], "程序 文件") {
		t.Fatalf("argv lost spaces/Chinese path: %q", inst.Argv[0])
	}
	if !isHexSHA256(inst.Identity) {
		t.Fatalf("identity = %q，不是小写 sha256 hex", inst.Identity)
	}
	if inst.ClientKey() != ClientKindClaude+":"+inst.Identity[:16] {
		t.Fatalf("client key = %q", inst.ClientKey())
	}
	if calls != 1 {
		t.Fatalf("version runner calls = %d, want 1", calls)
	}
	if gotTimeout != DiscoveryVersionTimeout {
		t.Fatalf("version timeout = %v, want %v", gotTimeout, DiscoveryVersionTimeout)
	}
}

// 拒绝 .cmd 包装器：不执行、不把包装器当 argv，只给 unsupported 定位提示。
func TestDiscoveryRejectsCommandWrapper(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "npm shim")
	writeDiscoveryFile(t, filepath.Join(dir, "claude.cmd"), "@echo off\r\nnode cli.js %*\r\n")

	calls := 0
	installs, err := DiscoverClients(DiscoveryEnv{
		PathDirs: []string{dir},
		RunVersion: func(string, []string, time.Duration) (string, error) {
			calls++
			return "9.9.9", nil
		},
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if calls != 0 {
		t.Fatalf("包装器被版本查询执行了 %d 次", calls)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d, want 1: %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.State != DiscoverStateUnsupported {
		t.Fatalf("state = %s, want unsupported", inst.State)
	}
	if len(inst.Argv) != 0 || inst.Executable != "" {
		t.Fatalf("包装器不得产生可执行前缀: argv=%v exe=%q", inst.Argv, inst.Executable)
	}
	if !strings.Contains(inst.Reason, "cmd") {
		t.Fatalf("reason = %q", inst.Reason)
	}
	if !isHexSHA256(inst.Identity) {
		t.Fatalf("identity = %q", inst.Identity)
	}
	// 包装器不执行，但仍要上报为 unsupported + 原因，页面才能显示「已发现/未就绪」。
	reported := ProtocolClients(installs)
	if len(reported) != 1 || reported[0].State != DiscoverStateUnsupported {
		t.Fatalf("reported = %+v", reported)
	}
	if reported[0].Reason == "" || !strings.Contains(reported[0].Reason, "cmd") {
		t.Fatalf("reported reason = %q", reported[0].Reason)
	}
	if len(reported[0].Argv) != 0 {
		t.Fatalf("上报了包装器 argv: %v", reported[0].Argv)
	}
}

// npm 用户目录命中 Claude/pi：只读元数据，版本不执行 CLI；argv 必须是 node + bundle。
func TestDiscoveryNPMClaudeAndPiReadMetadataOnly(t *testing.T) {
	root := t.TempDir()
	modules := filepath.Join(root, "npm", "node_modules")
	writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "package.json"),
		`{"name":"@anthropic-ai/claude-code","version":"2.1.326"}`)
	claudeBundle := writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "cli.js"),
		"#!/usr/bin/env node\nconsole.log('claude')\n")
	writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "package.json"),
		`{"name":"@earendil-works/pi-coding-agent","version":"1.5.2"}`)
	piBundle := writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "dist", "bundle", "cli.js"),
		"#!/usr/bin/env node\nconsole.log('pi')\n")
	nodePath := filepath.Join(root, "nodejs", "node.exe")

	calls := 0
	installs, err := DiscoverClients(DiscoveryEnv{
		NPMModuleDirs: []string{modules},
		NodePath:      nodePath,
		RunVersion: func(string, []string, time.Duration) (string, error) {
			calls++
			return "unexpected", nil
		},
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if calls != 0 {
		t.Fatalf("npm 发现执行了 CLI %d 次；首版只读元数据", calls)
	}

	claude := singleInstallOfKind(t, installs, ClientKindClaude, DiscoverSourceNPM)
	if claude.State != DiscoverStateDiscovered || claude.Version != "2.1.326" {
		t.Fatalf("claude npm: %+v", claude)
	}
	wantClaude := []string{nodePath, claudeBundle}
	if len(claude.Argv) != 2 || claude.Argv[0] != wantClaude[0] || claude.Argv[1] != wantClaude[1] {
		t.Fatalf("claude argv = %v, want %v", claude.Argv, wantClaude)
	}

	pi := singleInstallOfKind(t, installs, ClientKindPi, DiscoverSourceNPM)
	if pi.State != DiscoverStateDiscovered || pi.Version != "1.5.2" {
		t.Fatalf("pi npm: %+v", pi)
	}
	wantPi := []string{nodePath, piBundle}
	if len(pi.Argv) != 2 || pi.Argv[0] != wantPi[0] || pi.Argv[1] != wantPi[1] {
		t.Fatalf("pi argv = %v, want %v", pi.Argv, wantPi)
	}
	if !isHexSHA256(pi.Identity) || pi.ClientKey() == claude.ClientKey() {
		t.Fatalf("identity/key 冲突: pi=%q claude=%q", pi.ClientKey(), claude.ClientKey())
	}
}

// Claude Code 2.1.x 的真实 npm 布局：package.json 的 bin 指向 bin/claude.exe，
// 包内没有 cli.js。发现必须走原生入口，且不依赖 node。
func TestDiscoveryNPMClaudeNativeExe(t *testing.T) {
	root := t.TempDir()
	modules := filepath.Join(root, "npm", "node_modules")
	pkgDir := filepath.Join(modules, "@anthropic-ai", "claude-code")
	writeDiscoveryFile(t, filepath.Join(pkgDir, "package.json"),
		`{"name":"@anthropic-ai/claude-code","version":"2.1.326","bin":{"claude":"bin/claude.exe"}}`)
	exe := writeDiscoveryFile(t, filepath.Join(pkgDir, "bin", "claude.exe"), "fake-claude-native-v2")

	calls := 0
	installs, err := DiscoverClients(DiscoveryEnv{
		NPMModuleDirs: []string{modules},
		RunVersion: func(string, []string, time.Duration) (string, error) {
			calls++
			return "unexpected", nil
		},
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if calls != 0 {
		t.Fatalf("npm 原生入口不应执行 CLI，实际执行 %d 次", calls)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d, want 1: %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.ClientKind != ClientKindClaude || inst.Source != DiscoverSourceNPM {
		t.Fatalf("kind/source = %s/%s", inst.ClientKind, inst.Source)
	}
	if inst.State != DiscoverStateDiscovered || inst.Version != "2.1.326" {
		t.Fatalf("state/version = %s/%q (%s)", inst.State, inst.Version, inst.Reason)
	}
	if len(inst.Argv) != 1 || inst.Argv[0] != exe || inst.Executable != exe {
		t.Fatalf("argv = %v, executable = %q, want %q", inst.Argv, inst.Executable, exe)
	}
	// 原生入口不需要 node：NodePath 为空也要可用。
	if len(inst.Reason) != 0 {
		t.Fatalf("discovered 项不应带 reason: %q", inst.Reason)
	}
	if !isHexSHA256(inst.Identity) || inst.ClientKey() != ClientKindClaude+":"+inst.Identity[:16] {
		t.Fatalf("identity/key = %q/%q", inst.Identity, inst.ClientKey())
	}
	reported := ProtocolClients(installs)
	if len(reported) != 1 || reported[0].State != DiscoverStateDiscovered {
		t.Fatalf("reported = %+v", reported)
	}
	if reported[0].Reason != "" {
		t.Fatalf("discovered 项上报了 reason: %q", reported[0].Reason)
	}
}

// 同一份 exe 既在 PATH 又在 npm 包内时按身份合并，保留 PATH 来源；包装器不再重复提示。
func TestDiscoveryNativeExeInPathAndNPMDeduplicates(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	modules := filepath.Join(root, "npm", "node_modules")
	pkgDir := filepath.Join(modules, "@anthropic-ai", "claude-code")
	writeDiscoveryFile(t, filepath.Join(bin, "claude.exe"), "same-native-bytes")
	writeDiscoveryFile(t, filepath.Join(pkgDir, "package.json"),
		`{"name":"@anthropic-ai/claude-code","version":"2.1.326","bin":{"claude":"bin/claude.exe"}}`)
	writeDiscoveryFile(t, filepath.Join(pkgDir, "bin", "claude.exe"), "same-native-bytes")
	writeDiscoveryFile(t, filepath.Join(bin, "claude.cmd"), "@echo off\r\n")

	installs, err := DiscoverClients(DiscoveryEnv{
		PathDirs:      []string{bin},
		NPMModuleDirs: []string{modules},
		RunVersion:    func(string, []string, time.Duration) (string, error) { return "2.1.326", nil },
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d, want 1 (PATH 优先，npm/shim 合并): %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.Source != DiscoverSourcePath || inst.State != DiscoverStateDiscovered {
		t.Fatalf("source/state = %s/%s", inst.Source, inst.State)
	}
	if inst.Executable != filepath.Join(bin, "claude.exe") {
		t.Fatalf("executable = %q", inst.Executable)
	}
}

// 重复安装（同 PATH 目录重复、同包装进两个 npm root）按身份去重。
func TestDiscoveryDeduplicatesRepeatedInstall(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	writeDiscoveryFile(t, filepath.Join(bin, "claude.exe"), "same-claude-bytes")
	nodePath := filepath.Join(root, "nodejs", "node.exe")

	var roots []string
	for _, name := range []string{"npm-a", "npm-b"} {
		modules := filepath.Join(root, name, "node_modules")
		roots = append(roots, modules)
		writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "package.json"),
			`{"name":"@anthropic-ai/claude-code","version":"2.1.326"}`)
		writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "cli.js"), "same-bundle")
	}
	installs, err := DiscoverClients(DiscoveryEnv{
		PathDirs:      []string{bin, bin, bin + string(filepath.Separator)},
		NPMModuleDirs: roots,
		NodePath:      nodePath,
		RunVersion:    func(string, []string, time.Duration) (string, error) { return "2.1.326", nil },
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 2 {
		t.Fatalf("installs = %d, want 2 (native + npm): %+v", len(installs), installs)
	}
	native := singleInstallOfKind(t, installs, ClientKindClaude, DiscoverSourcePath)
	npm := singleInstallOfKind(t, installs, ClientKindClaude, DiscoverSourceNPM)
	if native.ClientKey() == npm.ClientKey() {
		t.Fatalf("原生与 npm 安装身份相同: %q", native.ClientKey())
	}
}

// 版本查询超时：保留 argv 供定位，但状态为 version_unavailable，不得当成可添加。
func TestDiscoveryVersionTimeoutMarksUnavailable(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	writeDiscoveryFile(t, filepath.Join(bin, "claude.exe"), "fake-claude")
	var gotTimeout time.Duration
	installs, err := DiscoverClients(DiscoveryEnv{
		PathDirs: []string{bin},
		RunVersion: func(_ string, _ []string, timeout time.Duration) (string, error) {
			gotTimeout = timeout
			return "", fmt.Errorf("runner: %w", context.DeadlineExceeded)
		},
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if gotTimeout != DiscoveryVersionTimeout {
		t.Fatalf("timeout = %v, want %v", gotTimeout, DiscoveryVersionTimeout)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d: %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.State != DiscoverStateVersionUnavailable || inst.Version != "" {
		t.Fatalf("state/version = %s/%q", inst.State, inst.Version)
	}
	if !strings.Contains(inst.Reason, "超时") {
		t.Fatalf("reason = %q", inst.Reason)
	}
	if len(inst.Argv) != 1 {
		t.Fatalf("argv = %v", inst.Argv)
	}
	// 与 discovered 项一样上报，但状态是 version_unavailable，页面据此显示「未就绪」。
	got := ProtocolClients(installs)
	if len(got) != 1 || got[0].State != DiscoverStateVersionUnavailable {
		t.Fatalf("reported = %+v", got)
	}
	if !strings.Contains(got[0].Reason, "超时") {
		t.Fatalf("reported reason = %q", got[0].Reason)
	}
}

// 身份只绑定内容，不绑定路径；内容变化后身份随之变化。
func TestDiscoveryIdentityStableAndContentBound(t *testing.T) {
	root := t.TempDir()
	binA := filepath.Join(root, "a")
	binB := filepath.Join(root, "b", "Program Files")
	exeA := writeDiscoveryFile(t, filepath.Join(binA, "claude.exe"), "same-content")
	writeDiscoveryFile(t, filepath.Join(binB, "claude.exe"), "same-content")
	runner := func(string, []string, time.Duration) (string, error) { return "2.1.326", nil }

	first, err := DiscoverClients(DiscoveryEnv{PathDirs: []string{binA}, RunVersion: runner})
	if err != nil {
		t.Fatal(err)
	}
	second, err := DiscoverClients(DiscoveryEnv{PathDirs: []string{binA, binB}, RunVersion: runner})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("first/second = %d/%d", len(first), len(second))
	}
	if first[0].Identity != second[0].Identity || first[0].ClientKey() != second[0].ClientKey() {
		t.Fatalf("同内容不同路径必须同身份: %q vs %q", first[0].Identity, second[0].Identity)
	}

	writeDiscoveryFile(t, exeA, "changed-content")
	third, err := DiscoverClients(DiscoveryEnv{PathDirs: []string{binA}, RunVersion: runner})
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 1 {
		t.Fatalf("third = %d", len(third))
	}
	if third[0].Identity == first[0].Identity {
		t.Fatalf("二进制变化后身份未变: %q", third[0].Identity)
	}
}

// 缺 node：Node 包仍列为 unsupported（保留版本定位），但不产生 argv。
func TestDiscoveryNodePackageWithoutNodeIsUnsupported(t *testing.T) {
	modules := filepath.Join(t.TempDir(), "npm", "node_modules")
	writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "package.json"),
		`{"name":"@earendil-works/pi-coding-agent","version":"1.5.2"}`)
	writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "dist", "bundle", "cli.js"), "bundle")

	installs, err := DiscoverClients(DiscoveryEnv{NPMModuleDirs: []string{modules}})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 1 {
		t.Fatalf("installs = %d: %+v", len(installs), installs)
	}
	inst := installs[0]
	if inst.State != DiscoverStateUnsupported || inst.Version != "1.5.2" {
		t.Fatalf("state/version = %s/%q", inst.State, inst.Version)
	}
	if !strings.Contains(strings.ToLower(inst.Reason), "node") {
		t.Fatalf("reason = %q", inst.Reason)
	}
	if len(inst.Argv) != 0 || inst.Executable != "" {
		t.Fatalf("缺 node 时不得产生 argv: %v", inst.Argv)
	}
}

// 损坏的 package.json：单项 unsupported，不影响同目录其他客户端。
func TestDiscoveryCorruptPackageMetadata(t *testing.T) {
	modules := filepath.Join(t.TempDir(), "npm", "node_modules")
	writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "package.json"), "{not-json")
	writeDiscoveryFile(t, filepath.Join(modules, "@anthropic-ai", "claude-code", "cli.js"), "bundle")
	writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "package.json"),
		`{"name":"@earendil-works/pi-coding-agent","version":"1.5.2"}`)
	writeDiscoveryFile(t, filepath.Join(modules, "@earendil-works", "pi-coding-agent", "dist", "bundle", "cli.js"), "bundle")

	installs, err := DiscoverClients(DiscoveryEnv{
		NPMModuleDirs: []string{modules},
		NodePath:      filepath.Join(t.TempDir(), "node.exe"),
	})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 2 {
		t.Fatalf("installs = %d, want 2: %+v", len(installs), installs)
	}
	claude := singleInstallOfKind(t, installs, ClientKindClaude, DiscoverSourceNPM)
	if claude.State != DiscoverStateUnsupported || !strings.Contains(claude.Reason, "解析") {
		t.Fatalf("claude = %+v", claude)
	}
	pi := singleInstallOfKind(t, installs, ClientKindPi, DiscoverSourceNPM)
	if pi.State != DiscoverStateDiscovered {
		t.Fatalf("pi 受同目录损坏项影响: %+v", pi)
	}
}

// 发现范围之外的用户目录（配置、个人安装）不得被读取或出现在结果里。
func TestDiscoveryIgnoresUserConfigDirectories(t *testing.T) {
	home := t.TempDir()
	const marker = "STANDIN-SECRET-MARKER-1234"
	writeDiscoveryFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"env":{"ANTHROPIC_API_KEY":"`+marker+`"}}`)
	writeDiscoveryFile(t, filepath.Join(home, ".local", "bin", "claude.exe"), "not-on-path")

	installs, err := DiscoverClients(DiscoveryEnv{})
	if err != nil {
		t.Fatalf("DiscoverClients: %v", err)
	}
	if len(installs) != 0 {
		t.Fatalf("发现了范围外安装: %+v", installs)
	}
	if strings.Contains(fmt.Sprintf("%+v", installs), marker) {
		t.Fatalf("发现结果泄漏了用户配置内容")
	}
}

// 协议结果带全部状态（页面要显示「已发现/未就绪」），并复制 argv（不共享切片）；
// 无身份与未知状态的项不上报。
func TestDiscoveryProtocolClientsCarryState(t *testing.T) {
	installs := []DiscoveredInstall{
		{
			ClientKind: ClientKindClaude,
			Label:      "Claude Code（原生安装）",
			Source:     DiscoverSourcePath,
			Executable: `C:\Program Files\Claude\claude.exe`,
			Argv:       []string{`C:\Program Files\Claude\claude.exe`},
			Version:    "2.1.326",
			Identity:   strings.Repeat("a", 64),
			State:      DiscoverStateDiscovered,
		},
		{
			ClientKind: ClientKindPi, Label: "pi", Identity: strings.Repeat("b", 64),
			State: DiscoverStateVersionUnavailable, Reason: "版本查询超时\n第二行",
		},
		{
			ClientKind: ClientKindClaude, Label: "shim", Identity: strings.Repeat("c", 64),
			State: DiscoverStateUnsupported, Reason: "只发现 .cmd/.bat/.ps1 包装器",
		},
		{ClientKind: ClientKindPi, Label: "unknown", Identity: strings.Repeat("d", 64), State: "pending"},
		{ClientKind: ClientKindPi, Label: "no identity", State: DiscoverStateDiscovered},
	}
	res := DiscoveryResultFor("req-1", installs)
	if res.ProtocolVersion != ProtocolVersion || res.RequestID != "req-1" {
		t.Fatalf("result header = %+v", res)
	}
	if len(res.Clients) != 3 {
		t.Fatalf("clients = %d, want 3: %+v", len(res.Clients), res.Clients)
	}
	byLabel := map[string]DiscoveredClient{}
	for _, c := range res.Clients {
		byLabel[c.Label] = c
	}
	got := res.Clients[0]
	if got.ClientKey != ClientKindClaude+":"+strings.Repeat("a", 16) || got.RuntimeKind != ClientKindClaude {
		t.Fatalf("client = %+v", got)
	}
	if got.Version != "2.1.326" || got.IdentitySHA256 != strings.Repeat("a", 64) {
		t.Fatalf("client = %+v", got)
	}
	if got.State != DiscoverStateDiscovered || got.Reason != "" {
		t.Fatalf("discovered state/reason = %q/%q", got.State, got.Reason)
	}
	if pi := byLabel["pi"]; pi.State != DiscoverStateVersionUnavailable || strings.Contains(pi.Reason, "\n") {
		t.Fatalf("version_unavailable state/reason = %q/%q", pi.State, pi.Reason)
	}
	if shim := byLabel["shim"]; shim.State != DiscoverStateUnsupported || shim.Reason == "" {
		t.Fatalf("unsupported state/reason = %q/%q", shim.State, shim.Reason)
	}
	installs[0].Argv[0] = `C:\tampered.exe`
	if got.Argv[0] != `C:\Program Files\Claude\claude.exe` {
		t.Fatalf("argv 与源切片共享: %+v", got.Argv)
	}
}

// reason 只有非 discovered 项保留，且压平空白并截到上限。
func TestDiscoveryReasonSanitized(t *testing.T) {
	long := strings.Repeat("原因", MaxDiscoveryReasonRunes)
	if got := SanitizeDiscoveryReason(DiscoverStateDiscovered, "不该出现"); got != "" {
		t.Fatalf("discovered reason = %q", got)
	}
	got := SanitizeDiscoveryReason(DiscoverStateUnsupported, "第一行\r\n第二行\t结尾  ")
	if got != "第一行 第二行 结尾" {
		t.Fatalf("flattened reason = %q", got)
	}
	if n := len([]rune(SanitizeDiscoveryReason(DiscoverStateUnsupported, long))); n != MaxDiscoveryReasonRunes {
		t.Fatalf("reason length = %d, want %d", n, MaxDiscoveryReasonRunes)
	}
}

// DefaultDiscoveryEnv 只从进程环境取 PATH/npm/node；不读取用户目录。
func TestDiscoveryDefaultEnvScopes(t *testing.T) {
	t.Setenv("APPDATA", `C:\Users\tester\AppData\Roaming`)
	t.Setenv("LOCALAPPDATA", `C:\Users\tester\AppData\Local`)
	env := DefaultDiscoveryEnv()
	if len(env.NPMModuleDirs) == 0 {
		t.Fatal("未从 APPDATA/LOCALAPPDATA 派生 npm 目录")
	}
	for _, dir := range env.NPMModuleDirs {
		if !strings.HasSuffix(strings.ToLower(dir), "npm"+string(filepath.Separator)+"node_modules") {
			t.Fatalf("npm 目录越界: %q", dir)
		}
	}
	if env.RunVersion != nil {
		t.Fatal("默认 runner 由 DiscoverClients 内部补齐，env 不应预制")
	}
}
