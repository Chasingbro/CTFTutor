package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WorkerLimits struct{ Bytes, Lines, LineBytes int }
type WorkerInput struct {
	Prompt      string `json:"prompt"`
	RuntimeKind string `json:"runtime_kind,omitempty"`
}
type WorkerResult struct {
	ExitCode int
	Evidence string
}

// Worker runtime kinds are chosen by trusted executor configuration, never by
// the run payload or task content.
const (
	WorkerRuntimeFixture = "fixture"
	WorkerRuntimeClaude  = "claude"
	WorkerRuntimePi      = "pi"

	fixtureWorkerTarget = "/fixture-worker.mjs"
	clientWrapperTarget = "/client-wrapper.mjs"

	// clientConfigTarget 是受信只读客户端配置在容器内的固定挂载点。wrapper
	// 只从这里复制声明清单，不触及宿主真实配置。
	clientConfigTarget = "/mnt/client-config"
	// 固定 env 名与 NO_PROXY 值由执行器写入，运行载荷无法覆盖。
	clientConfigEnv  = "CTF_CLIENT_CONFIG_SRC"
	modelEndpointEnv = "CTF_MODEL_ENDPOINT"
	noProxyEnv       = "NO_PROXY"
	noProxyLoopback  = ",127.0.0.1,localhost"
)

// ContainerWorkerConfig 的 RuntimeKind 为空即 fixture，保持既有默认。客户端
// kind 的其余字段全部来自部署配置，缺一即拒绝。
type ContainerWorkerConfig struct {
	Image        string
	Script       string
	RuntimeKind  string
	ClientScript string
	// ClientConfigDir 是宿主上只读的客户端配置目录，按目录挂载进容器。
	ClientConfigDir string
	// ClientNetwork 是已存在的固定共享网络；容器创建后、启动前接入。
	ClientNetwork string
	// ModelEndpoint 是容器内唯一允许的模型出口，形如 http://ctftutor-u11-forward:3425。
	ModelEndpoint string
}
type ContainerWorker struct {
	config               ContainerWorkerConfig
	kind                 string
	entry, source        string
	forwardHost          string
	runID, name, network string
	resources            Resources
	mu                   sync.Mutex
	used                 bool
}

func normalizeWorkerRuntime(kind string) (string, error) {
	switch strings.TrimSpace(kind) {
	case "", WorkerRuntimeFixture:
		return WorkerRuntimeFixture, nil
	case WorkerRuntimeClaude:
		return WorkerRuntimeClaude, nil
	case WorkerRuntimePi:
		return WorkerRuntimePi, nil
	default:
		return "", errors.New("unsupported worker runtime kind")
	}
}

// clientNamePattern 覆盖 Docker 网络名与容器内主机名：不含分隔符、空白或选项字符。
var clientNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validModelEndpoint 只接受容器内固定 http 出口：必须带端口，且无凭据、路径、
// 查询或片段，避免把宿主 URL 或代理形态混进客户端配置。
func validModelEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	if u.Path != "" {
		return false
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || !clientNamePattern.MatchString(host) {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535
}

// validateClientInputs 把受信客户端输入与 runtime kind 绑死：fixture 不得携带
// 任何客户端字段，客户端 kind 缺配置目录、网络或端点即拒绝。
func validateClientInputs(kind string, c ContainerWorkerConfig) error {
	if kind == WorkerRuntimeFixture {
		if strings.TrimSpace(c.ClientScript) != "" {
			return errors.New("fixture runtime must not mount a client wrapper")
		}
		if c.ClientConfigDir != "" || c.ClientNetwork != "" || c.ModelEndpoint != "" {
			return errors.New("fixture runtime must not carry client configuration")
		}
		return nil
	}
	if !filepath.IsAbs(c.ClientScript) || strings.ContainsAny(c.ClientScript, ",\r\n\x00") {
		return errors.New("client runtime requires absolute wrapper path")
	}
	if !filepath.IsAbs(c.ClientConfigDir) || strings.ContainsAny(c.ClientConfigDir, ",\r\n\x00") {
		return errors.New("client runtime requires absolute config directory")
	}
	info, err := os.Stat(c.ClientConfigDir)
	if err != nil || !info.IsDir() {
		return errors.New("client config directory must exist")
	}
	if !clientNamePattern.MatchString(c.ClientNetwork) {
		return errors.New("client network name rejected")
	}
	if !validModelEndpoint(c.ModelEndpoint) {
		return errors.New("model endpoint rejected")
	}
	return nil
}

// endpointHost 返回已校验端点的容器内主机名，用于固定 NO_PROXY。
func endpointHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host, _, err := net.SplitHostPort(u.Host)
	if err != nil {
		return ""
	}
	return host
}

func NewContainerWorker(c ContainerWorkerConfig, runID string, r Resources) (*ContainerWorker, error) {
	if !digestPattern.MatchString(c.Image) || !filepath.IsAbs(c.Script) || strings.ContainsAny(c.Script, ",\r\n\x00") {
		return nil, errors.New("worker requires image sha256 and absolute script path")
	}
	if err := validRunID(runID); err != nil {
		return nil, err
	}
	if r.VCPUs <= 0 || r.MemoryBytes <= 0 || r.DiskBytes <= 0 || r.ArtifactBytes <= 0 || r.ArtifactBytes > r.DiskBytes {
		return nil, errors.New("invalid worker resources")
	}
	kind, err := normalizeWorkerRuntime(c.RuntimeKind)
	if err != nil {
		return nil, err
	}
	if err := validateClientInputs(kind, c); err != nil {
		return nil, err
	}
	entry, source := fixtureWorkerTarget, c.Script
	forwardHost := ""
	if kind != WorkerRuntimeFixture {
		entry, source = clientWrapperTarget, c.ClientScript
		forwardHost = endpointHost(c.ModelEndpoint)
	}
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("worker script must be a regular file")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	name := "ctftutor-worker-" + hex.EncodeToString(nonce[:])
	return &ContainerWorker{config: c, kind: kind, entry: entry, source: source, forwardHost: forwardHost, runID: runID, name: name, network: name + "-net", resources: r}, nil
}

// workerInput stamps the trusted kind onto the start frame so a wrapper can
// never be switched by caller-supplied input.
func (w *ContainerWorker) workerInput(in WorkerInput) WorkerInput {
	if w.kind == WorkerRuntimeFixture {
		in.RuntimeKind = ""
	} else {
		in.RuntimeKind = w.kind
	}
	return in
}

// Fixture evidence stays byte-identical for existing callers.
func (w *ContainerWorker) cleanupEvidence() string {
	if w.kind == WorkerRuntimeFixture {
		return "container=absent network=absent"
	}
	return "kind=" + w.kind + " container=absent network=absent"
}

func (w *ContainerWorker) createArgs(labels []string) []string {
	r := w.resources
	args := []string{"create", "--name", w.name, "--network", w.network, "--pull", "never", "--interactive", "--cap-drop", "ALL", "--read-only", "--security-opt", "no-new-privileges=true", "--user", "10001:10001", "--pids-limit", "64", "--memory", strconv.FormatInt(r.MemoryBytes, 10), "--memory-swap", strconv.FormatInt(r.MemoryBytes, 10), "--cpus", strconv.Itoa(r.VCPUs), "--env", "HOME=/workspace", "--workdir", "/workspace", "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,uid=10001,gid=10001,mode=700,size=" + strconv.FormatInt(r.DiskBytes, 10), "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,uid=10001,gid=10001,mode=700", "--mount", "type=bind,source=" + filepath.ToSlash(w.source) + ",target=" + w.entry + ",readonly", "--entrypoint", "node", "--log-driver", "none"}
	if w.kind != WorkerRuntimeFixture {
		args = append(args,
			"--mount", "type=bind,source="+filepath.ToSlash(w.config.ClientConfigDir)+",target="+clientConfigTarget+",readonly",
			"--env", clientConfigEnv+"="+clientConfigTarget,
			"--env", modelEndpointEnv+"="+w.config.ModelEndpoint,
			"--env", noProxyEnv+"="+w.forwardHost+noProxyLoopback,
		)
	}
	args = append(args, labels...)
	return append(args, w.config.Image, w.entry)
}

// networkConnectArgs 只在客户端 kind 生效：容器创建后、启动前接入部署指定的
// 共享内部网络；连接失败时不启动并由清理路径接管。
func (w *ContainerWorker) networkConnectArgs(containerID string) ([]string, bool) {
	if w.kind == WorkerRuntimeFixture {
		return nil, false
	}
	return []string{"network", "connect", w.config.ClientNetwork, containerID}, true
}

type workerBudget struct {
	limits       WorkerLimits
	bytes, lines int
	mu           sync.Mutex
}
type workerLines struct {
	budget  *workerBudget
	frame   func([]byte) error
	pending []byte
	fail    func()
}

func (w *workerLines) Write(data []byte) (n int, err error) {
	defer func() {
		if err != nil && w.fail != nil {
			w.fail()
		}
	}()
	b := w.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range data {
		if b.bytes >= b.limits.Bytes {
			return n, errors.New("worker total byte limit exceeded")
		}
		b.bytes++
		n++
		if c != '\n' {
			if len(w.pending) >= b.limits.LineBytes {
				return n, errors.New("worker line byte limit exceeded")
			}
			w.pending = append(w.pending, c)
			continue
		}
		if b.lines >= b.limits.Lines {
			return n, errors.New("worker line count limit exceeded")
		}
		b.lines++
		if err := w.frame(w.pending); err != nil {
			return n, err
		}
		w.pending = w.pending[:0]
	}
	return n, nil
}
func (w *workerLines) finish() error {
	if len(w.pending) != 0 {
		return errors.New("unterminated worker JSONL")
	}
	return nil
}

type workerProtocol struct {
	ctx         context.Context
	input       io.Writer
	inputBudget workerBudget
	mcp         func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	emit        func(string, string) error
}

func workerDecode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("invalid worker frame")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("extra worker JSON")
	}
	return nil
}
func (p *workerProtocol) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b := &p.inputBudget
	b.mu.Lock()
	defer b.mu.Unlock()
	// Unconfigured relays use the same bounded input defaults.
	if b.limits == (WorkerLimits{}) {
		b.limits = WorkerLimits{Bytes: 2 << 20, Lines: 1024, LineBytes: 64 << 10}
	}
	if len(data) > b.limits.LineBytes || len(data)+1 > b.limits.Bytes-b.bytes || b.lines >= b.limits.Lines {
		return errors.New("worker input limit exceeded")
	}
	b.bytes += len(data) + 1
	b.lines++
	data = append(data, '\n')
	n, err := p.input.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}
func (p *workerProtocol) frame(data []byte) error {
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &header) != nil {
		return errors.New("invalid worker JSON")
	}
	switch header.Type {
	case "event":
		var v struct {
			Type   string `json:"type"`
			Stream string `json:"stream"`
			Text   string `json:"text"`
		}
		if err := workerDecode(data, &v); err != nil {
			return err
		}
		if v.Stream != "stdout" && v.Stream != "stderr" {
			return errors.New("invalid event stream")
		}
		if p.emit == nil {
			return errors.New("missing event sink")
		}
		return p.emit(v.Stream, v.Text)
	case "mcp":
		var v struct {
			Type   string          `json:"type"`
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := workerDecode(data, &v); err != nil {
			return err
		}
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := workerDecode(v.Params, &call); err != nil {
			return err
		}
		if v.ID <= 0 || v.Method != "tools/call" || p.mcp == nil {
			return errors.New("unauthorized MCP request")
		}
		switch call.Name {
		case "get_task_brief", "list_scope", "get_attachment", "submit_flag", "report_progress":
		default:
			return errors.New("unauthorized MCP tool")
		}
		if len(call.Arguments) > 0 && (call.Arguments[0] != '{' || !json.Valid(call.Arguments)) {
			return errors.New("invalid MCP arguments")
		}
		result, err := p.mcp(p.ctx, v.Method, v.Params)
		if err != nil {
			return errors.New("MCP relay failed")
		}
		return p.send(struct {
			Type   string          `json:"type"`
			ID     int64           `json:"id"`
			Result json.RawMessage `json:"result"`
		}{"mcp_result", v.ID, result})
	default:
		return errors.New("unsupported worker frame")
	}
}

// Management commands never expose daemon output or fixture data in errors.
func workerDocker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout = &workerCappedBuffer{dst: &out, left: 4096}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s failed", args[0])
	}
	return strings.TrimSpace(out.String()), nil
}

type workerCappedBuffer struct {
	dst  *bytes.Buffer
	left int
}

func (b *workerCappedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.left {
		return 0, errors.New("docker response oversized")
	}
	b.left -= len(p)
	return b.dst.Write(p)
}

func (w *ContainerWorker) Run(ctx context.Context, in WorkerInput, emit func(string, string) error, mcp func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (result WorkerResult, err error) {
	result.ExitCode = -1
	w.mu.Lock()
	if w.used {
		w.mu.Unlock()
		return result, errors.New("worker is single use")
	}
	w.used = true
	w.mu.Unlock()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var containerID, networkID string
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		var failures []error
		if containerID != "" {
			if _, e := workerDocker(cleanupCtx, "container", "rm", "--force", containerID); e != nil {
				failures = append(failures, e)
			}
		}
		if networkID != "" {
			if _, e := workerDocker(cleanupCtx, "network", "rm", networkID); e != nil {
				failures = append(failures, e)
			}
		}
		// Successful list queries prove absence; a daemon failure is not absence.
		c, ce := workerDocker(cleanupCtx, "container", "ls", "-aq", "--filter", "name=^/"+w.name+"$")
		n, ne := workerDocker(cleanupCtx, "network", "ls", "-q", "--filter", "name=^"+w.network+"$")
		if ce == nil && ne == nil && c == "" && n == "" && len(failures) == 0 {
			result.Evidence = w.cleanupEvidence()
		} else {
			result.Evidence = "cleanup=unconfirmed"
			failures = append(failures, ErrCleanupFailed, ce, ne)
		}
		err = errors.Join(append([]error{err}, failures...)...)
	}()
	labels := []string{"--label", dockerLabelExecutor + "=worker", "--label", dockerLabelRunID + "=" + w.runID}
	args := append([]string{"network", "create", "--internal"}, labels...)
	networkID, err = workerDocker(runCtx, append(args, w.network)...)
	if err != nil {
		return result, err
	}
	args = w.createArgs(labels)
	containerID, err = workerDocker(runCtx, args...)
	if err != nil {
		return result, err
	}
	if connectArgs, ok := w.networkConnectArgs(containerID); ok {
		if _, err = workerDocker(runCtx, connectArgs...); err != nil {
			// 未接入受信网络就不启动；defer 清理容器与网络。
			return result, errors.New("client network attach failed")
		}
	}
	cmd := exec.CommandContext(runCtx, "docker", "start", "--attach", "--interactive", containerID)
	stdin, e := cmd.StdinPipe()
	if e != nil {
		return result, e
	}
	defer stdin.Close()
	p := workerProtocol{ctx: runCtx, input: stdin, mcp: mcp, emit: emit}
	budget := workerBudget{limits: WorkerLimits{Bytes: 2 << 20, Lines: 4096, LineBytes: 64 << 10}}
	stdout := workerLines{budget: &budget, frame: p.frame, fail: cancel}
	stderr := workerLines{budget: &budget, frame: func(b []byte) error {
		if emit == nil {
			return nil
		}
		return emit("stderr", string(b))
	}, fail: cancel}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return result, errors.New("worker attach failed")
	}
	// Killing the attach CLI alone does not stop the container or unblock a pipe write.
	watchDone := make(chan struct{})
	watchStopped := make(chan struct{})
	go func() {
		defer close(watchStopped)
		select {
		case <-runCtx.Done():
			_ = stdin.Close()
			killCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_, _ = workerDocker(killCtx, "container", "kill", containerID)
		case <-watchDone:
		}
	}()
	sendErr := p.send(struct {
		Type  string      `json:"type"`
		Input WorkerInput `json:"input"`
	}{"start", w.workerInput(in)})
	if sendErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	close(watchDone)
	<-watchStopped
	if ctx.Err() != nil {
		err = ctx.Err()
	} else {
		err = errors.Join(sendErr, waitErr, stdout.finish(), stderr.finish())
	}
	inspectCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	code, e := workerDocker(inspectCtx, "container", "inspect", "--format", "{{.State.ExitCode}}", containerID)
	if e == nil {
		result.ExitCode, e = strconv.Atoi(code)
	}
	err = errors.Join(err, e)
	if err == nil && result.ExitCode != 0 {
		err = fmt.Errorf("worker exited %d", result.ExitCode)
	}
	return result, err
}
