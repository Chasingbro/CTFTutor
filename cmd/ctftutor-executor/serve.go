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

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fixture := fs.Bool("fixture-only", false, "run the deterministic no-model fixture only")
	mode := fs.String("runtime", "container", "trusted runtime: container or linux_vm")
	hostIP := fs.String("vm-host-ipv4", "", "trusted dedicated internal host IPv4")
	guestIP := fs.String("vm-guest-ipv4", "", "trusted dedicated internal guest IPv4")
	guestMAC := fs.String("vm-guest-mac", "", "trusted fixed guest MAC")
	policyPath := fs.String("policy", "", "trusted policy path")
	platform := fs.String("platform", "", "fixed platform origin")
	tokenFile := fs.String("device-token-file", "", "host-only device credential file")
	ledger := fs.String("ledger", "", "host-owned persistent run ledger")
	script := fs.String("fixture-script", "", "trusted fixture worker script")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *mode != executor.BackendContainer && *mode != executor.BackendLinuxVM {
		fmt.Fprintln(stderr, "runtime must be container or linux_vm")
		return 2
	}
	if !*fixture || *policyPath == "" || *platform == "" || *tokenFile == "" || *ledger == "" || *script == "" {
		fmt.Fprintln(stderr, "serve requires -fixture-only -policy -platform -device-token-file -ledger -fixture-script; real model clients are not enabled")
		return 2
	}
	p, err := executor.LoadPolicy(*policyPath)
	if err != nil {
		fmt.Fprintln(stderr, "policy rejected")
		return 1
	}
	if !p.Enabled(*mode) {
		fmt.Fprintf(stderr, "runtime %q not enabled by policy\n", *mode)
		return 1
	}
	credential, err := os.ReadFile(*tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, "device credential unavailable")
		return 1
	}
	client, err := executor.NewClient(*platform, strings.TrimSpace(string(credential)))
	clear(credential)
	if err != nil {
		fmt.Fprintln(stderr, "platform or credential rejected")
		return 1
	}
	absScript, err := filepath.Abs(*script)
	if err != nil {
		return 1
	}
	opts := executor.LoopOptions{Client: client, PolicyDigest: p.Digest(), LedgerPath: *ledger,
		OnRunError: func(runErr error) { fmt.Fprintln(stderr, "run failed; executor keeps serving:", runErr) }}
	if *mode == executor.BackendLinuxVM {
		runtime, runtimeErr := executor.NewVMRuntime(p, *platform, absScript, executor.VMNetwork{HostIPv4: *hostIP, GuestIPv4: *guestIP, GuestMAC: *guestMAC})
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "VM fixture runtime rejected")
			return 1
		}
		opts.RunReady, opts.Clean = runtime.RunReady, runtime.Clean
	} else {
		runtime, runtimeErr := executor.NewFixtureRuntime(p, *platform, absScript)
		if runtimeErr != nil {
			fmt.Fprintln(stderr, "container fixture runtime rejected")
			return 1
		}
		opts.Run, opts.Clean = runtime.Run, runtime.Clean
	}
	loop, err := executor.NewLoop(opts)
	if err != nil {
		fmt.Fprintln(stderr, "executor loop configuration rejected")
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	fmt.Fprintln(stdout, "fixture-only executor ready; model calls disabled")
	if err = loop.Serve(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "executor stopped; inspect cleanup and ledger before resuming")
		return 1
	}
	return 0
}
