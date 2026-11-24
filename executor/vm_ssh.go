package executor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"regexp"
	"strconv"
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

// vmFixtureWorkerCommand is the default worker entry; the client path adds its own
// fixed command through runVMSSHWorkerCommand*.
const vmFixtureWorkerCommand = "python3 " + vmFixturePath

// vmClientWorkerPattern re-derives the wrapper command shape from the same
// constants used to build it, so free text (task content, extra args, pipelines)
// can never become an exec request.
var vmClientWorkerPattern = regexp.MustCompile(`\A` +
	regexp.QuoteMeta("env -i HOME="+vmClientHome+" PATH="+vmClientPath+" "+clientConfigEnv+"="+vmClientConfigPath+" "+modelEndpointEnv+"=http://") +
	`[0-9]{1,3}(?:\.[0-9]{1,3}){3}:` + strconv.Itoa(vmModelForwardPort) +
	regexp.QuoteMeta(" node "+vmClientWrapperPath) + `\z`)

// validVMWorkerCommand accepts only the fixture entry and the fixed client wrapper
// command; anything else is rejected before a session starts.
func validVMWorkerCommand(command string) bool {
	return command == vmFixtureWorkerCommand || vmClientWorkerPattern.MatchString(command)
}

// validVMFixedCommand limits upload/unpack exec strings to the fixed constants.
func validVMFixedCommand(command string) bool {
	return command == vmClientReadyCommand || command == vmClientUploadCommand || command == vmClientExtractCommand
}

// Only package tests use a nonstandard port. This helper does not accept commands.
func runVMSSHWorkerAt(ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerDial(ctx, address, runID, seed, input, emit, mcp, (&net.Dialer{Timeout: 10 * time.Second}).DialContext)
}

func runVMSSHWorkerDial(ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerContexts(ctx, ctx, address, runID, seed, input, emit, mcp, dial)
}

func runVMSSHWorkerContexts(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error)) (result WorkerResult, err error) {
	return runVMSSHWorkerCommandContextsKeepAlive(prepCtx, ctx, address, runID, seed, vmFixtureWorkerCommand, input, emit, mcp, dial, vmSSHKeepAliveInterval)
}

// runVMSSHWorkerCommandContexts 是客户端路径使用的固定命令入口；command 只接受
// validVMWorkerCommand 允许的两条形态。
func runVMSSHWorkerCommandContexts(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, command string, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error)) (WorkerResult, error) {
	return runVMSSHWorkerCommandContextsKeepAlive(prepCtx, ctx, address, runID, seed, command, input, emit, mcp, dial, vmSSHKeepAliveInterval)
}

// runVMSSHWorkerContextsKeepAlive keeps the historical signature used by tests;
// the command is the fixture worker.
func runVMSSHWorkerContextsKeepAlive(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error), keepAlive time.Duration) (result WorkerResult, err error) {
	return runVMSSHWorkerCommandContextsKeepAlive(prepCtx, ctx, address, runID, seed, vmFixtureWorkerCommand, input, emit, mcp, dial, keepAlive)
}

// runVMSSHWorkerCommandContextsKeepAlive is the only seam that varies the worker
// command and keepalive interval; package tests inject a short interval,
// deployment keeps the constant.
func runVMSSHWorkerCommandContextsKeepAlive(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, command string, input WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error), dial func(context.Context, string, string) (net.Conn, error), keepAlive time.Duration) (result WorkerResult, err error) {
	result.ExitCode = -1
	if !runIDPattern.MatchString(runID) || seed == nil || seed.hostKey == nil || len(seed.workerKey) != ed25519.PrivateKeySize {
		return result, errors.New("invalid VM SSH binding")
	}
	if !validVMWorkerCommand(command) {
		return result, errors.New("VM SSH worker command rejected")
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
	if e = session.Start(command); e != nil {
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

// vmSSHFixedCommand runs one allowlisted exec request over a freshly authenticated
// connection. The command is re-derived from package constants (never from task
// text), content and guest output never appear in returned errors, and the pinned
// host key, caller deadline and keepalive apply exactly as for the worker session.
func vmSSHFixedCommand(ctx context.Context, address, runID string, seed *vmSeedSensitive, command string, stdin []byte) (string, error) {
	if !validVMFixedCommand(command) {
		return "", errors.New("VM SSH fixed command rejected")
	}
	if !runIDPattern.MatchString(runID) || seed == nil || seed.hostKey == nil || len(seed.workerKey) != ed25519.PrivateKeySize || len(stdin) > vmClientBundleMax {
		return "", errors.New("invalid VM SSH binding")
	}
	config := seed.sshClientConfig()
	if config == nil {
		return "", errors.New("invalid VM SSH identity")
	}
	if e := ctx.Err(); e != nil {
		return "", e
	}
	conn, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	if e != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &vmSSHPreSpawnError{stage: "dial"}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer conn.Close()
	deadline := time.Now().Add(config.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if e = conn.SetDeadline(deadline); e != nil {
		return "", errors.New("VM SSH deadline failed")
	}
	transport, channels, requests, e := ssh.NewClientConn(conn, address, config)
	if e != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &vmSSHPreSpawnError{stage: "dial"}
	}
	client := ssh.NewClient(transport, channels, requests)
	keepAliveStop := vmSSHKeepAlive(ctx, client, vmSSHKeepAliveInterval)
	defer keepAliveStop()
	defer client.Close()
	if e = conn.SetDeadline(time.Time{}); e != nil {
		return "", errors.New("VM SSH deadline reset failed")
	}
	session, e := client.NewSession()
	if e != nil {
		return "", errors.New("VM SSH fixed session failed")
	}
	defer session.Close()
	stopSession := context.AfterFunc(ctx, func() { _ = conn.Close(); _ = session.Close() })
	defer stopSession()
	var out bytes.Buffer
	session.Stdout = &workerCappedBuffer{dst: &out, left: 4096}
	session.Stderr = &workerCappedBuffer{dst: &bytes.Buffer{}, left: 4096}
	if stdin != nil {
		session.Stdin = bytes.NewReader(stdin)
	}
	if e = session.Start(command); e != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("VM SSH fixed command start failed")
	}
	waitErr := session.Wait()
	if waitErr != nil {
		var exit *ssh.ExitError
		if errors.As(waitErr, &exit) {
			return "", fmt.Errorf("VM SSH fixed command exit %d", exit.ExitStatus())
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("VM SSH fixed command failed")
	}
	if e = ctx.Err(); e != nil {
		return "", e
	}
	return out.String(), nil
}

// uploadVMClientBundle 先确认本轮 readiness 标记，再把受信 bundle 写到固定 guest
// 路径并用固定命令解包。失败只保留固定错误与前缀；bundle 字节与 guest 输出都不会
// 进入错误或日志。readiness 不匹配按「未就绪」返回，交给调用方在启动窗口内重试。
func uploadVMClientBundle(ctx context.Context, address, runID string, seed *vmSeedSensitive, content []byte) error {
	if len(content) == 0 || len(content) > vmClientBundleMax {
		return errVMClientBundleInvalid
	}
	ready, err := vmSSHFixedCommand(ctx, address, runID, seed, vmClientReadyCommand, nil)
	if err != nil {
		return errors.Join(errVMClientUploadFailed, err)
	}
	if ready != runID+"\n" {
		return &vmSSHPreSpawnError{stage: "readiness"}
	}
	if _, err := vmSSHFixedCommand(ctx, address, runID, seed, vmClientUploadCommand, content); err != nil {
		return errors.Join(errVMClientUploadFailed, err)
	}
	if _, err := vmSSHFixedCommand(ctx, address, runID, seed, vmClientExtractCommand, nil); err != nil {
		return errors.Join(errVMClientUnpackFailed, err)
	}
	return nil
}

// vmBuiltinWorkerCommand 是 VM 内置 worker 的唯一命令形态：固定工作目录、stdio
// 握手 env 与镜像内固定二进制。端口、令牌与模型端点都不出现在 guest 侧。
func vmBuiltinWorkerCommand(binary string, session, epoch int64, slots int) string {
	command := "cd " + vmBuiltinWorkerWorkdir + " && env -i HOME=" + vmBuiltinWorkerWorkdir + " PATH=" + vmBuiltinWorkerPath
	for _, pair := range builtinStdioPairs(session, epoch, slots) {
		command += " " + pair[0] + "=" + pair[1]
	}
	return command + " " + binary
}

// runVMSSHBuiltinWorkerContexts 在 host pin 的 SSH 长驻 session 上以 stdio 协议运行
// 镜像内固定 worker：命令必须由常量重算得到，stdin/stdout 交给转发器，就绪只由
// 握手回调上报。握手前的失败一律返回可重试的未就绪信号。
func runVMSSHBuiltinWorkerContexts(prepCtx, ctx context.Context, address, runID string, seed *vmSeedSensitive, command, binary string, forwarder *WorkerForwarder, dial func(context.Context, string, string) (net.Conn, error)) (result WorkerResult, err error) {
	result.ExitCode = -1
	if forwarder == nil || forwarder.Relay == nil || forwarder.OnReady == nil {
		return result, errors.New("incomplete VM builtin worker configuration")
	}
	if !validWorkerBinary(binary) || !runIDPattern.MatchString(runID) || seed == nil || seed.hostKey == nil || len(seed.workerKey) != ed25519.PrivateKeySize {
		return result, errors.New("invalid VM SSH binding")
	}
	if command != vmBuiltinWorkerCommand(binary, forwarder.Identity.SessionID, forwarder.Identity.Epoch, forwarder.Identity.Slots) {
		return result, errors.New("VM SSH worker command rejected")
	}
	config := seed.sshClientConfig()
	if config == nil {
		return result, errors.New("invalid VM SSH identity")
	}
	runCtx := ctx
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
		return result, &vmSSHPreSpawnError{stage: "dial"}
	}
	client := ssh.NewClient(transport, channels, requests)
	keepAliveStop := vmSSHKeepAlive(runCtx, client, vmSSHKeepAliveInterval)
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
	defer prepStop()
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
	workerStop := context.AfterFunc(runCtx, func() {
		_ = conn.Close()
		_ = session.Close()
		_ = client.Close()
	})
	defer workerStop()
	// SSH 的 stdout 拷贝协程会一直写 PipeWriter；Wait 会等它结束，因此读端关闭必须
	// 显式解除阻塞，不能依赖 guest 主动退出。
	pr, pw := io.Pipe()
	defer pr.Close()
	session.Stdout = pw
	budget := workerBudget{limits: WorkerLimits{Bytes: 2 << 20, Lines: 4096, LineBytes: 64 << 10}}
	fail := func() { _ = conn.Close() }
	stderr := workerLines{budget: &budget, frame: func(b []byte) error {
		if forwarder.Emit == nil {
			return nil
		}
		return forwarder.Emit("stderr", string(b))
	}, fail: fail}
	session.Stderr = &stderr
	if e = session.Start(command); e != nil {
		return result, errors.New("VM SSH worker start failed")
	}
	waitCh := make(chan error, 1)
	go func() {
		waitErr := session.Wait()
		// guest 退出后关闭写端，转发器读循环才能看到 EOF 而不是永远阻塞。
		_ = pw.CloseWithError(io.EOF)
		waitCh <- waitErr
	}()
	forwardErr := forwarder.Serve(runCtx, pr, stdin)
	_ = stdin.Close()
	if runCtx.Err() != nil {
		// 取消路径不依赖退出码：先解除拷贝阻塞，再关闭会话。
		_ = pr.Close()
		_ = session.Close()
	}
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-time.After(5 * time.Second):
		// stop_ack 之后 guest 仍不退出：解除拷贝阻塞并强制回收，不无限等待。
		_ = pr.CloseWithError(io.ErrClosedPipe)
		_ = session.Close()
		select {
		case waitErr = <-waitCh:
		case <-time.After(5 * time.Second):
			return result, errors.New("VM SSH worker exit unconfirmed")
		}
	}
	if errors.Is(forwardErr, io.EOF) {
		forwardErr = nil
	}
	if waitErr == nil {
		result.ExitCode = 0
	} else {
		var exit *ssh.ExitError
		if errors.As(waitErr, &exit) {
			result.ExitCode = exit.ExitStatus()
		}
		// 不把 guest 输出或服务端错误文本带出去。
		waitErr = fmt.Errorf("VM SSH worker exit %d", result.ExitCode)
	}
	err = errors.Join(forwardErr, waitErr, stderr.finish())
	if err == nil && result.ExitCode != 0 {
		err = fmt.Errorf("worker exited %d", result.ExitCode)
	}
	return result, err
}
