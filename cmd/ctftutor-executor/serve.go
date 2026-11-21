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
	policyPath := fs.String("policy", "", "trusted policy path")
	platform := fs.String("platform", "", "fixed platform origin")
	tokenFile := fs.String("device-token-file", "", "host-only device credential file")
	ledger := fs.String("ledger", "", "host-owned persistent run ledger")
	script := fs.String("fixture-script", "", "trusted fixture worker script")
	if err := fs.Parse(args); err != nil {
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
	runtime, err := executor.NewFixtureRuntime(p, *platform, absScript)
	if err != nil {
		fmt.Fprintln(stderr, "fixture runtime rejected")
		return 1
	}
	loop, err := executor.NewLoop(executor.LoopOptions{Client: client, PolicyDigest: p.Digest(), LedgerPath: *ledger, Run: runtime.Run, Clean: runtime.Clean,
		OnRunError: func(runErr error) { fmt.Fprintln(stderr, "run failed; executor keeps serving:", runErr) }})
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
