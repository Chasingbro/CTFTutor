package executor

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type vmSSHFake struct {
	address    string
	seed       *vmSeedSensitive
	closed     chan struct{}
	fixtures   atomic.Int32
	keepAlives atomic.Int32
	commandsMu sync.Mutex
	commands   []string
	// uploads 保存固定上传命令收到的字节，用于证明内容确实过界到 guest。
	uploads [][]byte
	// client 只对匹配 vmClientWorkerPattern 的固定 wrapper 命令生效。
	client func(ssh.Channel)
	// builtin 只对未匹配固定命令的内置 worker stdio 命令生效。
	builtin     func(ssh.Channel)
	builtinRuns atomic.Int32
	// exits 按命令注入退出码，用于上传/解包失败场景。
	exits     map[string]uint32
	closeOnce sync.Once
}

func (f *vmSSHFake) setExit(command string, status uint32) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	if f.exits == nil {
		f.exits = map[string]uint32{}
	}
	f.exits[command] = status
}

func (f *vmSSHFake) exitFor(command string) (uint32, bool) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	status, ok := f.exits[command]
	return status, ok
}

func (f *vmSSHFake) setClient(fn func(ssh.Channel)) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	f.client = fn
}

func (f *vmSSHFake) clientFor() func(ssh.Channel) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	return f.client
}

func (f *vmSSHFake) setBuiltin(fn func(ssh.Channel)) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	f.builtin = fn
}

func (f *vmSSHFake) builtinFor() func(ssh.Channel) {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	return f.builtin
}

func (f *vmSSHFake) uploaded() [][]byte {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	out := make([][]byte, len(f.uploads))
	copy(out, f.uploads)
	return out
}

func (f *vmSSHFake) seenCommands() []string {
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	out := make([]string, len(f.commands))
	copy(out, f.commands)
	return out
}

func newVMSSHFake(t *testing.T, ready string, fixture func(ssh.Channel)) *vmSSHFake {
	t.Helper()
	hostPub, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate host identity")
	}
	_, userPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate worker identity")
	}
	pin, _ := ssh.NewPublicKey(hostPub)
	signer, _ := ssh.NewSignerFromKey(hostPriv)
	user, _ := ssh.NewSignerFromKey(userPriv)
	f := &vmSSHFake{closed: make(chan struct{}), seed: &vmSeedSensitive{hostKey: pin, workerKey: userPriv}}
	config := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "worker" || string(key.Marshal()) != string(user.PublicKey().Marshal()) {
			return nil, errors.New("identity rejected")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.address = listener.Addr().String()
	var connections sync.WaitGroup
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done; connections.Wait() })
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go func() {
				defer connections.Done()
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				// 客户端路径会按上传/解包/worker 各开一条连接；closed 只表示
				// 第一条连接结束，供静默场景解阻塞，不能重复关闭。
				go func() { _ = server.Wait(); f.closeOnce.Do(func() { close(f.closed) }) }()
				go func() {
					for req := range requests {
						if req.Type == "keepalive@openssh.com" {
							f.keepAlives.Add(1)
						}
						if req.WantReply {
							_ = req.Reply(false, nil)
						}
					}
				}()
				var sessions sync.WaitGroup
				defer sessions.Wait()
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, reqs, err := incoming.Accept()
					if err != nil {
						continue
					}
					sessions.Add(1)
					go func() {
						defer sessions.Done()
						defer ch.Close()
						for req := range reqs {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							var payload struct{ Command string }
							if ssh.Unmarshal(req.Payload, &payload) != nil {
								_ = req.Reply(false, nil)
								return
							}
							f.commandsMu.Lock()
							f.commands = append(f.commands, payload.Command)
							f.commandsMu.Unlock()
							_ = req.Reply(true, nil)
							if status, ok := f.exitFor(payload.Command); ok {
								vmSSHExit(ch, status)
								return
							}
							switch payload.Command {
							case "cat " + vmReadyPath:
								if ready == "block" {
									<-f.closed
									return
								}
								_, _ = io.WriteString(ch, ready)
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							case vmFixtureWorkerCommand:
								f.fixtures.Add(1)
								fixture(ch)
							case vmClientUploadCommand:
								data, _ := io.ReadAll(ch)
								f.commandsMu.Lock()
								f.uploads = append(f.uploads, data)
								f.commandsMu.Unlock()
								vmSSHExit(ch, 0)
							case vmClientExtractCommand:
								vmSSHExit(ch, 0)
							default:
								if client := f.clientFor(); client != nil && vmClientWorkerPattern.MatchString(payload.Command) {
									client(ch)
									return
								}
								if builtin := f.builtinFor(); builtin != nil {
									f.builtinRuns.Add(1)
									builtin(ch)
									return
								}
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{127}))
							}
							return
						}
					}()
				}
			}()
		}
	}()
	return f
}

func vmSSHExit(ch ssh.Channel, status uint32) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
}

func TestVMSSHPreparationDeadline(t *testing.T) {
	f := newVMSSHFake(t, "block", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	prep, done := context.WithTimeout(ctx, 40*time.Millisecond)
	defer done()
	start := time.Now()
	_, err := runVMSSHWorkerContexts(prep, ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil, (&net.Dialer{}).DialContext)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second || f.fixtures.Load() != 0 {
		t.Fatalf("preparation deadline not enforced before spawn: %v fixtures=%d", err, f.fixtures.Load())
	}
}

func TestVMSSHPreparationDialDeadline(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	prep, done := context.WithTimeout(ctx, 30*time.Millisecond)
	defer done()
	start := time.Now()
	_, err := runVMSSHWorkerContexts(prep, ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil, func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 500*time.Millisecond || f.fixtures.Load() != 0 {
		t.Fatal("dial ignored preparation deadline", err)
	}
}

func TestVMSSHPreparationHandshakeDeadline(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	prep, done := context.WithTimeout(ctx, 30*time.Millisecond)
	defer done()
	client, peer := net.Pipe()
	defer peer.Close()
	start := time.Now()
	_, err := runVMSSHWorkerContexts(prep, ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil, func(context.Context, string, string) (net.Conn, error) { return client, nil })
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 500*time.Millisecond || f.fixtures.Load() != 0 {
		t.Fatal("handshake ignored preparation deadline", err)
	}
}

func TestVMSSHExecutionFailureNotRetryable(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { vmSSHExit(ch, 1) })
	_, err := runVMSSHWorkerAt(context.Background(), f.address, "12-34", f.seed, WorkerInput{}, nil, nil)
	var retry *vmSSHPreSpawnError
	if err == nil || errors.As(err, &retry) || f.fixtures.Load() != 1 {
		t.Fatal("post-spawn failure became retryable", err)
	}
}

func TestVMSSHPreparationDoesNotLimitExecution(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
		_, _ = bufio.NewReader(ch).ReadString('\n')
		time.Sleep(150 * time.Millisecond)
		vmSSHExit(ch, 0)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	prep, done := context.WithTimeout(ctx, 80*time.Millisecond)
	defer done()
	r, err := runVMSSHWorkerContexts(prep, ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil, (&net.Dialer{}).DialContext)
	if err != nil || r.ExitCode != 0 || f.fixtures.Load() != 1 {
		t.Fatalf("execution inherited preparation timeout: %v", err)
	}
}

func TestVMSSHReadyProtocol(t *testing.T) {
	inputOK := make(chan bool, 1)
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
		scanner := bufio.NewScanner(ch)
		if !scanner.Scan() {
			inputOK <- false
			return
		}
		var start struct {
			Type  string      `json:"type"`
			Input WorkerInput `json:"input"`
		}
		ok := json.Unmarshal(scanner.Bytes(), &start) == nil && start.Type == "start" && start.Input.Prompt == "user\n; arbitrary text"
		_, _ = io.WriteString(ch, "{\"type\":\"event\",\"stream\":\"stdout\",\"text\":\"hello\"}\n{\"type\":\"mcp\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"list_scope\",\"arguments\":{}}}\n")
		if !scanner.Scan() {
			inputOK <- false
			return
		}
		var reply struct {
			Type   string          `json:"type"`
			ID     int64           `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		ok = ok && json.Unmarshal(scanner.Bytes(), &reply) == nil && reply.Type == "mcp_result" && reply.ID == 1 && string(reply.Result) == `{"ok":true}`
		inputOK <- ok
		vmSSHExit(ch, 0)
	})
	var events, calls atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{Prompt: "user\n; arbitrary text"}, func(stream, text string) error {
		if stream == "stdout" && text == "hello" {
			events.Add(1)
		}
		return nil
	}, func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method == "tools/call" && strings.Contains(string(params), "list_scope") {
			calls.Add(1)
		}
		return json.RawMessage(`{"ok":true}`), nil
	})
	if err != nil || result.ExitCode != 0 || result.Evidence != "" {
		t.Fatalf("transport result: exit=%d evidence=%q error=%v", result.ExitCode, result.Evidence, err)
	}
	if !<-inputOK || events.Load() != 1 || calls.Load() != 1 || f.fixtures.Load() != 1 {
		t.Fatal("JSONL exchange not observed")
	}
	f.commandsMu.Lock()
	defer f.commandsMu.Unlock()
	if len(f.commands) != 2 || f.commands[0] != "cat "+vmReadyPath || f.commands[1] != "python3 "+vmFixturePath {
		t.Fatal("unexpected command sequence")
	}
}

func TestVMSSHRejectBeforeFixture(t *testing.T) {
	for _, mode := range []string{"pin", "ready", "ready-extra", "ready-large"} {
		t.Run(mode, func(t *testing.T) {
			ready := "12-34\n"
			switch mode {
			case "ready":
				ready = "12-35\n"
			case "ready-extra":
				ready = "12-34\nextra"
			case "ready-large":
				ready = strings.Repeat("x", 4097)
			}
			f := newVMSSHFake(t, ready, func(ch ssh.Channel) { vmSSHExit(ch, 0) })
			if mode == "pin" {
				pub, _, _ := ed25519.GenerateKey(rand.Reader)
				f.seed.hostKey, _ = ssh.NewPublicKey(pub)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			r, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil)
			if err == nil || f.fixtures.Load() != 0 || r.Evidence != "" {
				t.Fatal("unsafe fixture execution or invented evidence")
			}
		})
	}
}

func TestVMSSHBadFrames(t *testing.T) {
	for _, frame := range []struct {
		name, data string
		stderr     bool
	}{
		{"malicious", `{"type":"mcp","id":1,"method":"tools/call","params":{"name":"exec","arguments":{}}}` + "\n", false},
		{"oversize", strings.Repeat("x", (64<<10)+1), false},
		{"unterminated", `{"type":"event","stream":"stdout","text":"x"}`, false},
		{"stderr-invalid", "not json\n", true},
	} {
		t.Run(frame.name, func(t *testing.T) {
			f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
				r := bufio.NewReader(ch)
				_, _ = r.ReadString('\n')
				var dst io.Writer = ch
				if frame.stderr {
					dst = ch.Stderr()
				}
				_, _ = io.WriteString(dst, frame.data)
				if frame.name == "unterminated" {
					vmSSHExit(ch, 0)
					return
				}
				_, _ = io.Copy(io.Discard, ch)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			r, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{}, func(string, string) error { return nil }, nil)
			if err == nil || r.Evidence != "" {
				t.Fatal("invalid frame accepted")
			}
			if ctx.Err() != nil {
				t.Fatal("protocol failure did not promptly terminate transport")
			}
		})
	}
}

func TestVMSSHCancel(t *testing.T) {
	for _, mode := range []string{"read", "mcp-write", "ready"} {
		t.Run(mode, func(t *testing.T) {
			var f *vmSSHFake
			ready := "12-34\n"
			if mode == "ready" {
				ready = "block"
			}
			f = newVMSSHFake(t, ready, func(ch ssh.Channel) {
				if mode == "mcp-write" {
					scanner := bufio.NewScanner(ch)
					scanner.Scan()
					request := "{\"type\":\"mcp\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"list_scope\",\"arguments\":{}}}\n"
					_, _ = io.WriteString(ch, strings.Repeat(request, 100))
				}
				// No reads: exhaust the SSH stdin window with MCP responses.
				<-f.closed
			})
			input := WorkerInput{}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			start := time.Now()
			r, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, input, nil, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`"` + strings.Repeat("x", 60000) + `"`), nil
			})
			if err == nil || r.Evidence != "" || time.Since(start) > time.Second {
				t.Fatal("cancel failed or cleanup fabricated")
			}
		})
	}
}

func TestVMSSHInputLimit(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { _, _ = io.Copy(io.Discard, ch) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{Prompt: strings.Repeat("x", 64<<10)}, nil, nil)
	if err == nil || ctx.Err() != nil {
		t.Fatal("oversize input not rejected promptly")
	}
	for _, seed := range []*vmSeedSensitive{nil, {}, {hostKey: f.seed.hostKey}} {
		_, err = runVMSSHWorkerAt(ctx, f.address, "12-34", seed, WorkerInput{}, nil, nil)
		if err == nil {
			t.Fatal("invalid seed accepted")
		}
	}
}

func TestVMSSHNonzeroExit(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { _, _ = bufio.NewReader(ch).ReadString('\n'); vmSSHExit(ch, 7) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil)
	if err == nil || r.ExitCode != 7 || r.Evidence != "" {
		t.Fatal("exit status lost")
	}
}

func TestVMSSHAddressAndSeed(t *testing.T) {
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	for _, address := range []string{"localhost:22", "127.0.0.1:2222", "127.0.0.1", "127.0.0.1:22; id"} {
		r, err := runVMSSHWorker(context.Background(), address, "12-34", f.seed, WorkerInput{}, nil, nil)
		if err == nil || r.ExitCode != -1 {
			t.Fatal("invalid address/seed accepted")
		}
	}
}

type vmSSHBlockedConn struct {
	net.Conn
	block  atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (c *vmSSHBlockedConn) Write(p []byte) (int, error) {
	if c.block.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}
func (c *vmSSHBlockedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestVMSSHBlockedStdinCancel(t *testing.T) {
	var conn *vmSSHBlockedConn
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
		_, _ = bufio.NewReader(ch).ReadString('\n')
		_, _ = io.WriteString(ch, "{\"type\":\"mcp\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"list_scope\",\"arguments\":{}}}\n")
		_, _ = io.Copy(io.Discard, ch)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r, err := runVMSSHWorkerDial(ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		conn.block.Store(true)
		return json.RawMessage(`{}`), nil
	}, func(ctx context.Context, network, address string) (net.Conn, error) {
		c, e := (&net.Dialer{}).DialContext(ctx, network, address)
		if e != nil {
			return nil, e
		}
		conn = &vmSSHBlockedConn{Conn: c, closed: make(chan struct{})}
		return conn, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || r.Evidence != "" || !conn.block.Load() {
		t.Fatal("blocked stdin not canceled")
	}
}

func TestVMSSHHandshakeCancel(t *testing.T) {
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
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) { vmSSHExit(ch, 0) })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = runVMSSHWorkerAt(ctx, l.Addr().String(), "12-34", f.seed, WorkerInput{}, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("handshake did not obey context")
	}
	<-done
}

// The worker must run until the caller's deadline: an earlier internal cap would
// end long runs as run_exited instead of the loop's run_interrupted.
func TestVMSSHCallerDeadlineIsTheOnlyBound(t *testing.T) {
	deadline := time.Now().Add(10 * time.Minute)
	observed := make(chan time.Time, 1)
	f := newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
		scanner := bufio.NewScanner(ch)
		scanner.Scan()
		_, _ = io.WriteString(ch, "{\"type\":\"mcp\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"list_scope\",\"arguments\":{}}}\n")
		scanner.Scan()
		vmSSHExit(ch, 0)
	})
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	r, err := runVMSSHWorkerAt(ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, func(c context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		if dl, ok := c.Deadline(); ok {
			observed <- dl
		}
		return json.RawMessage(`{"ok":true}`), nil
	})
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("worker exchange failed: exit=%d error=%v", r.ExitCode, err)
	}
	select {
	case dl := <-observed:
		if !dl.Equal(deadline) {
			t.Fatalf("worker context deadline = %v, want caller deadline %v", dl, deadline)
		}
	default:
		t.Fatal("worker MCP call not observed")
	}
}

// A worker waiting on a model reply sends no stdout; keepalive requests keep the
// ACL Stateful session warm and must stop once the run ends.
func TestVMSSHKeepAliveWhileQuiet(t *testing.T) {
	var f *vmSSHFake
	f = newVMSSHFake(t, "12-34\n", func(ch ssh.Channel) {
		_, _ = bufio.NewReader(ch).ReadString('\n')
		<-f.closed
	})
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runVMSSHWorkerContextsKeepAlive(ctx, ctx, f.address, "12-34", f.seed, WorkerInput{}, nil, nil, (&net.Dialer{}).DialContext, 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("quiet run did not end on the caller deadline: %v", err)
	}
	sent := f.keepAlives.Load()
	if sent < 3 {
		t.Fatalf("keepalive requests while quiet = %d, want repeated requests", sent)
	}
	time.Sleep(100 * time.Millisecond)
	if after := f.keepAlives.Load(); after != sent {
		t.Fatalf("keepalive sender survived the run: %d -> %d", sent, after)
	}
}
