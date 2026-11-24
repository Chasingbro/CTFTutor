package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Chasingbro/ctftutor/executor"
)

// runtimeKindFixture 是默认的零模型 fixture 入口；真实 builtin_worker 必须显式选择。
const runtimeKindFixture = "fixture"

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fixture := fs.Bool("fixture-only", false, "run the deterministic no-model fixture only")
	runtimeKind := fs.String("runtime-kind", runtimeKindFixture, "trusted runtime kind: fixture or builtin_worker")
	mode := fs.String("runtime", "container", "trusted runtime: container or linux_vm")
	hostIP := fs.String("vm-host-ipv4", "", "trusted dedicated internal host IPv4")
	guestIP := fs.String("vm-guest-ipv4", "", "trusted dedicated internal guest IPv4")
	guestMAC := fs.String("vm-guest-mac", "", "trusted fixed guest MAC")
	policyPath := fs.String("policy", "", "trusted policy path")
	platform := fs.String("platform", "", "fixed platform origin")
	tokenFile := fs.String("device-token-file", "", "host-only device credential file")
	ledger := fs.String("ledger", "", "host-owned persistent run ledger")
	script := fs.String("fixture-script", "", "trusted fixture worker script")
	manifestPath := fs.String("worker-manifest", "", "trusted builtin worker manifest (image digest, worker binary, network)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *mode != executor.BackendContainer && *mode != executor.BackendLinuxVM {
		fmt.Fprintln(stderr, "runtime must be container or linux_vm")
		return 2
	}
	switch *runtimeKind {
	case runtimeKindFixture:
		return serveFixture(*fixture, *mode, *policyPath, *platform, *tokenFile, *ledger, *script, *hostIP, *guestIP, *guestMAC, stdout, stderr)
	case executor.KindBuiltinWorker:
		return serveBuiltin(*fixture, *mode, *policyPath, *platform, *tokenFile, *ledger, *script, *manifestPath, *hostIP, *guestIP, *guestMAC, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "runtime-kind must be fixture or builtin_worker")
		return 2
	}
}

// serveFixture 保持原有默认守卫：没有 -fixture-only 就一律拒绝，真实运行不经此路径。
func serveFixture(fixture bool, mode, policyPath, platform, tokenFile, ledger, script, hostIP, guestIP, guestMAC string, stdout, stderr io.Writer) int {
	if !fixture || policyPath == "" || platform == "" || tokenFile == "" || ledger == "" || script == "" {
		fmt.Fprintln(stderr, "serve requires -fixture-only -policy -platform -device-token-file -ledger -fixture-script; real model clients are not enabled")
		return 2
	}
	p, err := executor.LoadPolicy(policyPath)
	if err != nil {
		fmt.Fprintln(stderr, "policy rejected")
		return 1
	}
	if !p.Enabled(mode) {
		fmt.Fprintf(stderr, "runtime %q not enabled by policy\n", mode)
		return 1
	}
	client, ok := loadDeviceClient(platform, tokenFile, stderr)
	if !ok {
		return 1
	}
	absScript, err := filepath.Abs(script)
	if err != nil {
		return 1
	}
	opts := executor.LoopOptions{Client: client, PolicyDigest: p.Digest(), LedgerPath: ledger,
		OnRunError: func(runErr error) { fmt.Fprintln(stderr, "run failed; executor keeps serving:", runErr) }}
	if mode == executor.BackendLinuxVM {
		runtime, runtimeErr := executor.NewVMRuntime(p, platform, absScript, executor.VMNetwork{HostIPv4: hostIP, GuestIPv4: guestIP, GuestMAC: guestMAC})
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "VM fixture runtime rejected")
			return 1
		}
		opts.RunReady, opts.Clean = runtime.RunReady, runtime.Clean
	} else {
		runtime, runtimeErr := executor.NewFixtureRuntime(p, platform, absScript)
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "container fixture runtime rejected")
			return 1
		}
		opts.Run, opts.Clean = runtime.Run, runtime.Clean
	}
	return runLoop(opts, "fixture-only executor ready; model calls disabled", stdout, stderr)
}

// serveBuiltin 是唯一显式真实运行入口，三门禁全部通过才装配 builtin_worker 运行时：
//   1. 策略登记（后端启用 + 镜像/网络登记）；
//   2. 部署清单就绪（镜像 sha256、固定 worker 二进制、运行网络）；
//   3. 运行前授权（设备凭据装载；本次运行的 MCP/模型能力由运行时逐轮校验）。
func serveBuiltin(fixture bool, mode, policyPath, platform, tokenFile, ledger, script, manifestPath, hostIP, guestIP, guestMAC string, stdout, stderr io.Writer) int {
	if fixture {
		fmt.Fprintln(stderr, "builtin_worker cannot run in fixture-only mode")
		return 2
	}
	if policyPath == "" || platform == "" || tokenFile == "" || ledger == "" || manifestPath == "" || script != "" {
		fmt.Fprintln(stderr, "builtin_worker requires -runtime-kind builtin_worker -policy -platform -device-token-file -ledger -worker-manifest and no -fixture-only/-fixture-script")
		return 2
	}
	p, err := executor.LoadPolicy(policyPath)
	if err != nil {
		fmt.Fprintln(stderr, "policy rejected")
		return 1
	}
	if !p.Enabled(mode) {
		fmt.Fprintf(stderr, "runtime %q not enabled by policy\n", mode)
		return 1
	}
	manifest, err := executor.LoadBuiltinWorkerManifest(manifestPath)
	if err != nil {
		fmt.Fprintln(stderr, "worker manifest rejected")
		return 1
	}
	if err = p.CheckBuiltinManifest(mode, *manifest); err != nil {
		fmt.Fprintln(stderr, "worker manifest not registered by policy")
		return 1
	}
	client, ok := loadDeviceClient(platform, tokenFile, stderr)
	if !ok {
		return 1
	}
	opts := executor.LoopOptions{Client: client, PolicyDigest: p.Digest(), LedgerPath: ledger,
		OnRunError: func(runErr error) { fmt.Fprintln(stderr, "run failed; executor keeps serving:", runErr) }}
	if mode == executor.BackendLinuxVM {
		runtime, runtimeErr := executor.NewVMBuiltinRuntime(p, platform, executor.VMNetwork{HostIPv4: hostIP, GuestIPv4: guestIP, GuestMAC: guestMAC}, *manifest)
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "VM builtin worker runtime rejected")
			return 1
		}
		opts.RunReady, opts.Clean = runtime.RunReady, runtime.Clean
	} else {
		runtime, runtimeErr := executor.NewBuiltinContainerRuntime(p, platform, *manifest)
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "container builtin worker runtime rejected")
			return 1
		}
		opts.RunReady, opts.Clean = runtime.RunReady, runtime.Clean
	}
	return runLoop(opts, "builtin_worker executor ready; model calls restricted to the platform relay", stdout, stderr)
}

// loadDeviceClient 是启动时的授权门禁：设备凭据只在宿主读取，读完立刻清空缓冲区。
func loadDeviceClient(platform, tokenFile string, stderr io.Writer) (executor.Client, bool) {
	credential, err := os.ReadFile(tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, "device credential unavailable")
		return nil, false
	}
	client, err := executor.NewClient(platform, strings.TrimSpace(string(credential)))
	clear(credential)
	if err != nil {
		fmt.Fprintln(stderr, "platform or credential rejected")
		return nil, false
	}
	return client, true
}

func runLoop(opts executor.LoopOptions, readyMessage string, stdout, stderr io.Writer) int {
	loop, err := executor.NewLoop(opts)
	if err != nil {
		fmt.Fprintln(stderr, "executor loop configuration rejected")
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	fmt.Fprintln(stdout, readyMessage)
	if err = loop.Serve(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "executor stopped; inspect cleanup and ledger before resuming")
		return 1
	}
	return 0
}
