package executor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"golang.org/x/crypto/ssh"
)

type vmSSHPreSpawnError struct{ stage string }

func (e *vmSSHPreSpawnError) Error() string {
	if e.stage == "dial" {
		return "VM SSH dial failed"
	}
	return "VM SSH readiness rejected"
}

// vmSSHKeepAliveInterval stays well below the ACL Stateful idle timeout (1800s)
// and below the platform run deadline (30min). A worker waiting on a model reply
// emits nothing, so only this traffic keeps the host-to-guest session tracked.
const vmSSHKeepAliveInterval = 30 * time.Second

// vmSSHKeepAlive sends OpenSSH keepalive global requests until ctx ends or stop is
// called. A failed send only ends the sender; transport failure still surfaces
// through the worker session's own reads and Wait.
func vmSSHKeepAlive(ctx context.Context, conn ssh.Conn, interval time.Duration) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				// Fire-and-forget: waiting for a reply would stall every later
				// request behind one silent peer, and the purpose is traffic.
				if _, _, err := conn.SendRequest("keepalive@openssh.com", false, nil); err != nil {
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// runID and address come from trusted deployment state, never worker input.
func runVMSSHWorker(ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (WorkerResult, error) {
	host, port, err := net.SplitHostPort(address)
	if _, e := netip.ParseAddr(host); err != nil || e != nil || port != "22" {
		return WorkerResult{ExitCode: -1}, errors.New("VM SSH requires IP:22")
	}
	return runVMSSHWorkerAt(ctx, address, runID, seed, input, emit, mcp)
}

// Only package tests use a nonstandard port. This helper does not accept commands.
func runVMSSHWorkerAt(ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerDial(ctx, address, runID, seed, input, emit, mcp, (&net.Dialer{Timeout: 10 * time.Second}).DialContext)
}

func runVMSSHWorkerDial(ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerContexts(ctx, ctx, address, runID, seed, input, emit, mcp, dial)
}

func runVMSSHWorkerContexts(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerContextsKeepAlive(prepCtx, ctx, address, runID, seed, input, emit, mcp, dial, vmSSHKeepAliveInterval)
}

// runVMSSHWorkerContextsKeepAlive is the only seam that varies the keepalive
// interval; package tests inject a short one, deployment keeps the constant.
func runVMSSHWorkerContextsKeepAlive(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error), keepAlive time.Duration) (result WorkerResult, err error) {
	result.ExitCode = -1
	if !runIDPattern.MatchString(runID) || seed == nil || seed.hostKey == nil || len(seed.workerKey) != ed25519.PrivateKeySize {
		return result, errors.New("invalid VM SSH binding")
	}
	config := seed.sshClientConfig()
	if config == nil {
		return result, errors.New("invalid VM SSH identity")
	}
	// The caller's deadline (p.Deadline in deployment) is the only hard upper
	// bound. An internal cap would end long runs while the loop's own deadline is
	// still live, so the loop would report run_exited/failed instead of
	// run_interrupted/canceled.
	runCtx := ctx
	// NewClientConn does not implement ClientConfig.Timeout; the socket deadline
	// and context-driven close cover banner exchange, KEX and authentication.
	if e := prepCtx.Err(); e != nil {
		return result, e
	}
	conn, e := dial(prepCtx, "tcp", address)
	if e != nil {
		if runCtx.Err() != nil {
			return result, runCtx.Err()
		}
		if prepCtx.Err() != nil {
			return result, prepCtx.Err()
		}
		return result, &vmSSHPreSpawnError{stage: "dial"}
	}
	stop := context.AfterFunc(runCtx, func() { _ = conn.Close() })
	defer stop()
	defer conn.Close()
	prepStop := context.AfterFunc(prepCtx, func() { _ = conn.Close() })
	defer prepStop()
	prepared := false
	defer func() {
		if prepCtx.Err() != nil && !prepared {
			err = prepCtx.Err()
		}
	}()
	deadline := time.Now().Add(config.Timeout)
	if d, ok := prepCtx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if e = conn.SetDeadline(deadline); e != nil {
		return result, errors.New("VM SSH deadline failed")
	}
	transport, channels, requests, e := ssh.NewClientConn(conn, address, config)
	if e != nil {
		if runCtx.Err() != nil {
			return result, runCtx.Err()
		}
		return result, errors.New("VM SSH handshake rejected")
	}
	client := ssh.NewClient(transport, channels, requests)
	// Register the sender before client.Close so the transport closes first: a send
	// blocked on a silent peer returns once the mux goes away.
	keepAliveStop := vmSSHKeepAlive(runCtx, client, keepAlive)
	defer keepAliveStop()
	defer client.Close()
	if e = conn.SetDeadline(time.Time{}); e != nil {
		return result, errors.New("VM SSH deadline reset failed")
	}
	defer func() {
		if runCtx.Err() != nil {
			err = runCtx.Err()
		}
	}()

	ready, e := client.NewSession()
	if e != nil {
		return result, errors.New("VM SSH ready session failed")
	}
	var readyBytes bytes.Buffer
	ready.Stdout = &workerCappedBuffer{dst: &readyBytes, left: 128}
	ready.Stderr = &workerCappedBuffer{dst: &bytes.Buffer{}, left: 128}
	readyStop := context.AfterFunc(runCtx, func() { _ = conn.Close(); _ = ready.Close() })
	e = ready.Run("cat " + vmReadyPath)
	readyStop()
	_ = ready.Close()
	if e != nil || readyBytes.String() != runID+"\n" {
		return result, &vmSSHPreSpawnError{stage: "readiness"}
	}
	if !prepStop() || prepCtx.Err() != nil {
		return result, prepCtx.Err()
	}
	prepared = true
	session, e := client.NewSession()
	if e != nil {
		return result, errors.New("VM SSH worker session failed")
	}
	defer session.Close()
	stdin, e := session.StdinPipe()
	if e != nil {
		return result, errors.New("VM SSH worker stdin failed")
	}
	defer stdin.Close()
	// Close the underlying socket first: SSH channel Close/EOF can themselves
	// block behind a peer that stops reading. Disconnect is not guest cleanup.
	workerStop := context.AfterFunc(runCtx, func() {
		_ = conn.Close()
		// stdin.Close (CloseWrite) races with channel.Write in x/crypto/ssh.
		// The socket close unblocks writes; defer closes stdin after Wait joins them.
		_ = session.Close()
		_ = client.Close()
	})
	defer workerStop()
	p := workerProtocol{ctx: runCtx, input: stdin, mcp: mcp, emit: emit}
	budget := workerBudget{limits: WorkerLimits{Bytes: 2 << 20, Lines: 4096, LineBytes: 64 << 10}}
	fail := func() { _ = conn.Close() }
	stdout := workerLines{budget: &budget, frame: p.frame, fail: fail}
	stderr := workerLines{budget: &budget, frame: p.frame, fail: fail}
	session.Stdout = &stdout
	session.Stderr = &stderr
	if e = session.Start("python3 " + vmFixturePath); e != nil {
		return result, errors.New("VM SSH worker start failed")
	}
	sendErr := p.send(struct {
		Type  string      `json:"type"`
		Input WorkerInput `json:"input"`
	}{"start", input})
	if sendErr != nil {
		fail()
	}
	waitErr := session.Wait()
	if waitErr == nil {
		result.ExitCode = 0
	} else {
		var exit *ssh.ExitError
		if errors.As(waitErr, &exit) {
			result.ExitCode = exit.ExitStatus()
		}
		// Do not propagate server error text (it may contain guest secrets).
		waitErr = fmt.Errorf("VM SSH worker exit %d", result.ExitCode)
	}
	if sendErr != nil {
		sendErr = errors.New("VM SSH worker input failed")
	}
	err = errors.Join(sendErr, waitErr, stdout.finish(), stderr.finish())
	// Exit zero is only transport status, not a probe verdict or cleanup evidence.
	return result, err
}
