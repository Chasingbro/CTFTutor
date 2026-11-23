package executor

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	vmClientTestBase     = "http://127.0.0.1:8080"
	vmClientTestHost     = "192.168.253.1"
	vmClientTestGuest    = "192.168.253.2"
	vmClientTestEndpoint = "http://192.168.253.1:3425"
)

// vmClientTestBundle 造一个与部署脚本同形的 bundle：根下一份 wrapper，config/ 下
// 至少一份声明配置。测试不联网、不启动 VM。
func vmClientTestBundle(t *testing.T, members map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range members {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "client.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func validVMClientTestBundle(t *testing.T) string {
	t.Helper()
	return vmClientTestBundle(t, map[string]string{
		"client-wrapper.mjs":          "// trusted wrapper\n",
		"config/claude/settings.json": `{"env":{}}`,
	})
}

func vmClientTestConfig(t *testing.T) VMClientRuntimeConfig {
	t.Helper()
	return VMClientRuntimeConfig{
		Kind:            WorkerRuntimeClaude,
		BundlePath:      validVMClientTestBundle(t),
		WrapperPath:     runtimeTestScript(t, "client-wrapper.mjs"),
		ClientConfigDir: t.TempDir(),
		ModelEndpoint:   vmClientTestEndpoint,
	}
}

func vmClientTestNetwork() VMNetwork {
	return VMNetwork{HostIPv4: vmClientTestHost, GuestIPv4: vmClientTestGuest, GuestMAC: "02:15:5d:fa:00:02"}
}

// vmClientTestRuntime 用假 PowerShell + 本地假 SSH 组装一个可跑通到 worker 的运行
// 时；脚本不启动 VM、不碰 Docker、不发模型请求。
func vmClientTestRuntime(t *testing.T, fake *fakePowerShell, sshFake *vmSSHFake) *VMRuntime {
	t.Helper()
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	v, err := NewVMClientRuntime(p, vmClientTestBase, runtimeTestScript(t, "fixture.py"), vmClientTestNetwork(), vmClientTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	v.backend = newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(&runtimeSeedRunner{fakePowerShell: fake}))
	v.sshAddr = sshFake.address
	v.newSeed = func(vmSeedInput) (*vmSeedSensitive, error) { return sshFake.seed, nil }
	return v
}

// vmClientTestNetworkHook 让固定网络脚本返回与本次运行绑定的成功证据，并记录 argv。
func vmClientTestNetworkHook(fake *fakePowerShell, seen *[][]string) {
	fake.hook = func(_ context.Context, args []string) (string, string, error, bool) {
		if args[0] != "set-run-vm-network.ps1" {
			return "", "", nil, false
		}
		*seen = append(*seen, append([]string(nil), args...))
		return "vm_name=" + argAfter(args, "-VMName") + "\nrun_id=" + argAfter(args, "-RunID") + "\nnetwork_state=configured\n", "", nil, true
	}
}

func TestVMClientRuntimeRejectsUntrustedConfiguration(t *testing.T) {
	wrapper := runtimeTestScript(t, "client-wrapper.mjs")
	configDir := t.TempDir()
	bundle := validVMClientTestBundle(t)
	vmOnly := hyperVTestPolicy(t, nil)
	containerOnly := hyperVTestPolicy(t, func(p *Policy) { p.Backends = []string{BackendContainer} })
	badBundle := vmClientTestBundle(t, map[string]string{"config/claude/settings.json": `{}`})
	traversal := vmClientTestBundle(t, map[string]string{"client-wrapper.mjs": "x", "config/../../escape": "x"})
	plain := filepath.Join(t.TempDir(), "plain.tar.gz")
	if err := os.WriteFile(plain, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty.tar.gz")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		policy *Policy
		cfg    VMClientRuntimeConfig
	}{
		{"nil policy", nil, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"container-only policy", containerOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"fixture kind", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeFixture, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"unknown kind", vmOnly, VMClientRuntimeConfig{Kind: "custom", BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"missing bundle", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: filepath.Join(configDir, "absent.tar.gz"), WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"relative bundle", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: "client.tar.gz", WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"empty bundle", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: empty, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"plain text bundle", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: plain, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"bundle without wrapper", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: badBundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"bundle path traversal", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: traversal, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"missing wrapper", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: filepath.Join(configDir, "absent.mjs"), ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"relative wrapper", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: "client-wrapper.mjs", ClientConfigDir: configDir, ModelEndpoint: vmClientTestEndpoint}},
		{"missing config dir", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: filepath.Join(configDir, "absent"), ModelEndpoint: vmClientTestEndpoint}},
		{"foreign endpoint host", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: "http://192.168.253.3:3425"}},
		{"foreign endpoint port", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: "http://192.168.253.1:8080"}},
		{"https endpoint", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: "https://192.168.253.1:3425"}},
		{"endpoint with path", vmOnly, VMClientRuntimeConfig{Kind: WorkerRuntimeClaude, BundlePath: bundle, WrapperPath: wrapper, ClientConfigDir: configDir, ModelEndpoint: "http://192.168.253.1:3425/v1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewVMClientRuntime(tc.policy, vmClientTestBase, runtimeTestScript(t, "fixture.py"), vmClientTestNetwork(), tc.cfg); err == nil {
				t.Fatal("untrusted VM client configuration accepted")
			}
		})
	}
}

// 客户端命令只能由固定模板派生：任务文本、额外参数、管道与其他端口都必须被拒绝。
func TestVMClientRuntimeFixedCommands(t *testing.T) {
	claude, err := vmClientWorkerCommand(WorkerRuntimeClaude, vmClientTestEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := vmClientWorkerCommand(WorkerRuntimePi, vmClientTestEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(claude, "CTF_CLIENT_CONFIG_SRC="+vmClientConfigPath) || !strings.Contains(claude, "CTF_MODEL_ENDPOINT="+vmClientTestEndpoint) ||
		!strings.HasSuffix(claude, " node "+vmClientWrapperPath) || !strings.Contains(claude, "env -i HOME="+vmClientHome) {
		t.Fatalf("fixed client command misses trusted env/paths: %s", claude)
	}
	for _, command := range []string{vmFixtureWorkerCommand, claude, pi} {
		if !validVMWorkerCommand(command) {
			t.Fatalf("fixed worker command rejected: %q", command)
		}
	}
	allowed := map[string]bool{vmClientUploadCommand: true, vmClientExtractCommand: true}
	if !allowed[vmClientUploadCommand] || !allowed[vmClientExtractCommand] {
		t.Fatal("fixed upload commands missing")
	}
	for _, command := range []string{
		"",
		"sh -c id",
		claude + "; id",
		claude + " --help",
		strings.Replace(claude, vmClientTestEndpoint, "http://192.168.253.1:8080", 1),
		strings.Replace(claude, vmClientHome, "/tmp", 1),
		strings.Replace(claude, "env -i ", "", 1),
		"cat /etc/shadow",
		"tar -xzf /tmp/evil.tar.gz -C /",
		claude + "\nrm -rf /",
	} {
		if validVMWorkerCommand(command) {
			t.Fatalf("arbitrary worker command accepted: %q", command)
		}
		if validVMFixedCommand(command) {
			t.Fatalf("arbitrary upload command accepted: %q", command)
		}
	}
	if _, err := vmClientWorkerCommand(WorkerRuntimeFixture, vmClientTestEndpoint); err == nil {
		t.Fatal("fixture kind produced a client command")
	}
	if _, err := vmClientWorkerCommand(WorkerRuntimeClaude, "http://192.168.253.1:8080"); err == nil {
		t.Fatal("non-forward port accepted for the client command")
	}
}

// 客户端运行要在 guest 里预建 worker 可写的固定目录；fixture 运行的 seed 不能被改宽。
func TestVMSeedClientBundleDirOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		in := seedInput()
		in.ClientBundleDir = enabled
		seed, err := newVMSeed(in)
		if err != nil {
			t.Fatal(err)
		}
		u := seedMap(t, seed.userData)
		found := false
		for _, entry := range u["write_files"].([]any) {
			f := entry.(map[string]any)
			if f["path"] != vmClientRoot+"/" {
				continue
			}
			found = true
			if f["owner"] != "worker:worker" || f["permissions"] != "0755" {
				t.Fatal("client bundle directory is not worker-owned")
			}
			if _, ok := f["content"]; ok {
				t.Fatal("client bundle directory must not carry content")
			}
		}
		if found {
			t.Fatal("seed write_files must not create a bundle-directory file")
		}
		seed.destroy()
	}
}

// bundle 内容与 wrapper 启动帧都走受信路径：上传字节到固定路径、解包命令随后执行、
// wrapper 收到的 kind 来自配置而不是载荷。
func TestVMClientRuntimeRunsFixedWrapper(t *testing.T) {
	for _, kind := range []string{WorkerRuntimeClaude, WorkerRuntimePi} {
		t.Run(kind, func(t *testing.T) {
			fake := newFakePowerShell()
			config := vmClientTestConfig(t)
			config.Kind = kind
			p := hyperVTestPolicy(t, nil)
			p.digest = "sha256:" + strings.Repeat("a", 64)
			v, err := NewVMClientRuntime(p, vmClientTestBase, runtimeTestScript(t, "fixture.py"), vmClientTestNetwork(), config)
			if err != nil {
				t.Fatal(err)
			}
			startFrame := make(chan WorkerInput, 1)
			sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 127) })
			sshFake.setClient(func(ch ssh.Channel) {
				reader := bufio.NewReader(ch)
				line, _ := reader.ReadString('\n')
				var start struct {
					Type  string      `json:"type"`
					Input WorkerInput `json:"input"`
				}
				_ = json.Unmarshal([]byte(line), &start)
				startFrame <- start.Input
				_, _ = io.WriteString(ch, `{"type":"event","stream":"stdout","text":"hello"}`+"\n")
				vmSSHExit(ch, 0)
			})
			var networkArgs [][]string
			var seedInputs []vmSeedInput
			vmClientTestNetworkHook(fake, &networkArgs)
			v.backend = newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(&runtimeSeedRunner{fakePowerShell: fake}))
			v.sshAddr = sshFake.address
			v.newSeed = func(in vmSeedInput) (*vmSeedSensitive, error) {
				seedInputs = append(seedInputs, in)
				return sshFake.seed, nil
			}

			payload := runtimeTestPayload(p)
			payload.RuntimeKind = kind
			ready := 0
			result, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error { ready++; return nil })
			if err != nil || result.ExitCode != 0 || ready != 1 {
				t.Fatalf("client run failed: exit=%d ready=%d err=%v", result.ExitCode, ready, err)
			}
			input := <-startFrame
			if input.RuntimeKind != kind || input.Prompt != payload.Prompt {
				t.Fatalf("start frame not bound to trusted kind: %+v", input)
			}
			uploads := sshFake.uploaded()
			if len(uploads) != 1 || len(uploads[0]) == 0 {
				t.Fatalf("bundle not uploaded to the fixed path: %d", len(uploads))
			}
			commands := sshFake.seenCommands()
			want := []string{vmClientReadyCommand, vmClientUploadCommand, vmClientExtractCommand, vmClientReadyCommand}
			if len(commands) < 5 || strings.Join(commands[:4], "\n") != strings.Join(want, "\n") || !vmClientWorkerPattern.MatchString(commands[4]) {
				t.Fatalf("unexpected guest command sequence: %v", commands)
			}
			if sshFake.fixtures.Load() != 0 {
				t.Fatal("fixture worker started in the client path")
			}
			if len(networkArgs) != 1 {
				t.Fatalf("network configured %d times", len(networkArgs))
			}
			if argAfter(networkArgs[0], "-ModelForwardPort") != "3425" {
				t.Fatalf("model forward ACL not requested: %v", networkArgs[0])
			}
			if len(seedInputs) != 1 || !seedInputs[0].ClientBundleDir {
				t.Fatalf("client run did not request the bundle directory: %+v", seedInputs)
			}
			evidence, err := v.Clean(context.Background(), payload)
			if err != nil || !strings.Contains(evidence, "vm_state=absent") || !strings.Contains(evidence, "diff_disk_state=absent") {
				t.Fatalf("cleanup evidence missing: %q %v", evidence, err)
			}
			if fake.hasVM(hyperVName(payload.RunID)) {
				t.Fatal("owned VM remains after the client run")
			}
		})
	}
}

// 上传或解包失败必须结束本轮并销毁实例：不能记 ready，也不能留下可复用的 VM。
func TestVMClientRuntimeUploadFailureCleansVM(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
		want    error
	}{
		{"upload rejected", vmClientUploadCommand, errVMClientUploadFailed},
		{"unpack rejected", vmClientExtractCommand, errVMClientUnpackFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakePowerShell()
			sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 127) })
			var networkArgs [][]string
			vmClientTestNetworkHook(fake, &networkArgs)
			v := vmClientTestRuntime(t, fake, sshFake)
			sshFake.setExit(tc.command, 3)
			payload := runtimeTestPayload(v.policy)
			result, err := v.RunReady(context.Background(), payload, func(string, string) error { return nil }, func() error {
				t.Error("failed upload became ready")
				return nil
			})
			if !errors.Is(err, tc.want) || result.ExitCode != -1 {
				t.Fatalf("upload failure not fixed: exit=%d err=%v", result.ExitCode, err)
			}
			if strings.Contains(err.Error(), "trusted wrapper") {
				t.Fatal("bundle content leaked into the error")
			}
			if len(fake.callsFor(vmScriptStopRun)) != 1 || len(fake.callsFor(vmScriptRemoveRun)) != 1 {
				t.Fatal("failed upload skipped Stop/Destroy")
			}
			if fake.hasVM(hyperVName(payload.RunID)) {
				t.Fatal("failed upload left an owned VM")
			}
			evidence, cleanErr := v.Clean(context.Background(), payload)
			if cleanErr != nil || !strings.Contains(evidence, "vm_state=absent") || !strings.Contains(evidence, "workspace_state=removed") {
				t.Fatalf("cleanup evidence unavailable: %q %v", evidence, cleanErr)
			}
			if sshFake.fixtures.Load() != 0 {
				t.Fatal("fixture worker started after a failed upload")
			}
			for _, command := range sshFake.seenCommands() {
				if vmClientWorkerPattern.MatchString(command) {
					t.Fatal("wrapper started after a failed upload/unpack")
				}
			}
		})
	}
}

// 载荷里的 kind 与受信配置不符时，创建 VM 之前就拒绝，且该 identity 仍可正常关闭。
func TestVMClientRuntimeRejectsForeignKind(t *testing.T) {
	fake := newFakePowerShell()
	fake.hook = func(context.Context, []string) (string, string, error, bool) {
		return "", "", errors.New("rejected run touched the backend"), true
	}
	sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 127) })
	v := vmClientTestRuntime(t, fake, sshFake)
	payload := runtimeTestPayload(v.policy)
	payload.RuntimeKind = WorkerRuntimePi
	if _, err := v.RunReady(context.Background(), payload, nil, func() error { t.Error("foreign kind became ready"); return nil }); !errors.Is(err, ErrRequestRejected) {
		t.Fatalf("foreign runtime kind accepted: %v", err)
	}
	if calls := fake.allCalls(); len(calls) != 0 {
		t.Fatalf("rejected run reached the backend: %v", calls)
	}
	if evidence, err := v.Clean(context.Background(), payload); err != nil || !strings.Contains(evidence, "vm=none") {
		t.Fatalf("rejected identity did not close: %q %v", evidence, err)
	}
}

// fixture 运行不带客户端字段，网络也只保留 U10 的三条 ACL。
func TestVMRuntimeFixtureKeepsNetworkClosed(t *testing.T) {
	p := hyperVTestPolicy(t, nil)
	p.digest = "sha256:" + strings.Repeat("a", 64)
	fake := newFakePowerShell()
	sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	sshFake.setClient(func(ch ssh.Channel) {
		_, _ = bufio.NewReader(ch).ReadString('\n')
		vmSSHExit(ch, 0)
	})
	var networkArgs [][]string
	vmClientTestNetworkHook(fake, &networkArgs)
	v := &VMRuntime{policy: p, base: vmClientTestBase, source: "# fixture", network: VMNetwork{GuestIPv4: vmClientTestGuest, GuestMAC: "02:15:5d:fa:00:02"}, backend: newTestHyperVBackend(t, p, fake, WithHyperVPSRunner(&runtimeSeedRunner{fakePowerShell: fake})), evidence: map[string]string{}}
	v.sshAddr = sshFake.address
	var seedInputs []vmSeedInput
	v.newSeed = func(in vmSeedInput) (*vmSeedSensitive, error) {
		seedInputs = append(seedInputs, in)
		return sshFake.seed, nil
	}
	payload := runtimeTestPayload(p)
	if _, err := v.RunReady(context.Background(), payload, nil, func() error { return nil }); err != nil {
		t.Fatalf("fixture run failed: %v", err)
	}
	if len(seedInputs) != 1 || seedInputs[0].ClientBundleDir {
		t.Fatalf("fixture run requested the client bundle directory: %+v", seedInputs)
	}
	if len(networkArgs) != 1 || hasFlag(networkArgs[0], "-ModelForwardPort") {
		t.Fatalf("fixture run opened the model forward rule: %v", networkArgs)
	}
	if sshFake.fixtures.Load() != 1 {
		t.Fatal("fixture worker did not run")
	}
	if _, err := v.Clean(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
}

// readiness 标记属于别的运行时，上传不得开始：只能返回可重试的未就绪信号。
func TestVMClientUploadRequiresReadyMarker(t *testing.T) {
	sshFake := newVMSSHFake(t, "999-1\n", func(ch ssh.Channel) { vmSSHExit(ch, 127) })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := uploadVMClientBundle(ctx, sshFake.address, "451-5", sshFake.seed, []byte("bundle"))
	var preSpawn *vmSSHPreSpawnError
	if !errors.As(err, &preSpawn) {
		t.Fatalf("foreign readiness marker not rejected: %v", err)
	}
	if uploads := sshFake.uploaded(); len(uploads) != 0 {
		t.Fatal("bundle uploaded before the run's readiness marker")
	}
}

// 上传连接同样受调用方 deadline 约束：握手不完成时必须按时返回，不能挂死。
func TestVMClientUploadObeysDeadline(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, e := l.Accept()
		if e == nil {
			defer c.Close()
			_, _ = io.Copy(io.Discard, c)
		}
	}()
	sshFake := newVMSSHFake(t, "451-5\n", func(ch ssh.Channel) { vmSSHExit(ch, 127) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = uploadVMClientBundle(ctx, l.Addr().String(), "451-5", sshFake.seed, []byte("bundle"))
	if err == nil || !errors.Is(err, errVMClientUploadFailed) || time.Since(start) > 2*time.Second {
		t.Fatalf("upload ignored the caller deadline: %v in %v", err, time.Since(start))
	}
	<-done
}
