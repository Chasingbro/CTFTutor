package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ClientRuntime 是容器内真实客户端（claude/pi）的运行入口。它只接受部署指定
// 的受信输入：wrapper 脚本、只读配置目录、固定共享网络与模型端点；运行载荷
// 仍然只能给登记标识与题面文字。
//
// 它刻意不接 serve.go：真实模型调用必须另有一次显式授权，不能靠启动参数打开。
type ClientRuntime struct {
	policy   *Policy
	base     string
	kind     string
	config   ContainerWorkerConfig
	mu       sync.Mutex
	evidence map[string]string
}

// ClientRuntimeConfig 是部署侧受信配置，与 ContainerWorkerConfig 同源。
type ClientRuntimeConfig struct {
	Kind            string
	Wrapper         string
	ClientConfigDir string
	ClientNetwork   string
	ModelEndpoint   string
}

func NewClientRuntime(p *Policy, base string, c ClientRuntimeConfig) (*ClientRuntime, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !p.Enabled(BackendContainer) {
		return nil, errors.New("container backend not enabled")
	}
	if _, err := NewClient(base, "origin-validation-only"); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(c.Wrapper) {
		return nil, errors.New("client runtime requires absolute wrapper path")
	}
	info, err := os.Stat(c.Wrapper)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("client wrapper must be a regular file")
	}
	config := ContainerWorkerConfig{
		Script:          c.Wrapper,
		RuntimeKind:     c.Kind,
		ClientScript:    c.Wrapper,
		ClientConfigDir: c.ClientConfigDir,
		ClientNetwork:   c.ClientNetwork,
		ModelEndpoint:   c.ModelEndpoint,
	}
	kind, err := normalizeWorkerRuntime(config.RuntimeKind)
	if err != nil || kind == WorkerRuntimeFixture {
		return nil, errors.New("client runtime requires claude or pi")
	}
	if err := validateClientInputs(kind, config); err != nil {
		return nil, err
	}
	return &ClientRuntime{policy: p, base: base, kind: kind, config: config, evidence: map[string]string{}}, nil
}

// workerConfig 只把策略解析出的镜像摘要叠加到受信配置上。
func (c *ClientRuntime) workerConfig(image string) ContainerWorkerConfig {
	config := c.config
	config.Image = image
	return config
}

func (c *ClientRuntime) Run(ctx context.Context, p RunStartPayload, emit func(string, string) error) (RunResult, error) {
	if p.Backend != BackendContainer || p.PolicyDigest != c.policy.Digest() || p.RuntimeKind != c.kind {
		return RunResult{}, errors.New("client backend, policy or runtime kind rejected")
	}
	spec, err := c.policy.resolveSpec(Request{RunID: p.RunID, Backend: p.Backend, Image: p.Image, Disk: p.Disk, Network: p.Network, Workspace: p.Workspace, Resources: Resources{VCPUs: p.Resources.VCPUs, MemoryBytes: p.Resources.MemoryBytes, DiskBytes: p.Resources.DiskBytes, ArtifactBytes: p.Resources.ArtifactBytes}})
	if err != nil {
		return RunResult{}, err
	}
	worker, err := NewContainerWorker(c.workerConfig(spec.ImageDigest), p.RunID, spec.Resources)
	if err != nil {
		return RunResult{}, err
	}
	mcp, err := NewSessionMCP(c.base, p)
	if err != nil {
		return RunResult{}, err
	}
	result, err := worker.Run(ctx, WorkerInput{Prompt: p.Prompt}, emit, mcp.Call)
	c.mu.Lock()
	c.evidence[p.RunID] = result.Evidence
	c.mu.Unlock()
	return RunResult{ExitCode: result.ExitCode}, err
}

// Clean 只放行本 kind 的真实清理证据；未确认的清理不能被记成已关闭。
func (c *ClientRuntime) Clean(_ context.Context, p RunStartPayload) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	evidence := c.evidence[p.RunID]
	if evidence != "kind="+c.kind+" container=absent network=absent" {
		return "", errors.New("runtime cleanup evidence unavailable")
	}
	return evidence, nil
}
