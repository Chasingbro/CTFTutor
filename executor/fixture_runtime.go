package executor

import (
	"context"
	"errors"
	"sync"
)

type FixtureRuntime struct {
	policy       *Policy
	base, script string
	mu           sync.Mutex
	evidence     map[string]string
}

func NewFixtureRuntime(p *Policy, base, script string) (*FixtureRuntime, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if !p.Enabled(BackendContainer) {
		return nil, errors.New("container backend not enabled")
	}
	if _, err := NewClient(base, "origin-validation-only"); err != nil {
		return nil, err
	}
	return &FixtureRuntime{policy: p, base: base, script: script, evidence: map[string]string{}}, nil
}
func (f *FixtureRuntime) Run(ctx context.Context, p RunStartPayload, emit func(string, string) error) (RunResult, error) {
	if p.Backend != BackendContainer || p.PolicyDigest != f.policy.Digest() {
		return RunResult{}, errors.New("fixture backend or policy rejected")
	}
	spec, err := f.policy.resolveSpec(Request{RunID: p.RunID, Backend: p.Backend, Image: p.Image, Disk: p.Disk, Network: p.Network, Workspace: p.Workspace, Resources: Resources{VCPUs: p.Resources.VCPUs, MemoryBytes: p.Resources.MemoryBytes, DiskBytes: p.Resources.DiskBytes, ArtifactBytes: p.Resources.ArtifactBytes}})
	if err != nil {
		return RunResult{}, err
	}
	worker, err := NewContainerWorker(ContainerWorkerConfig{Image: spec.ImageDigest, Script: f.script}, p.RunID, spec.Resources)
	if err != nil {
		return RunResult{}, err
	}
	mcp, err := NewSessionMCP(f.base, p)
	if err != nil {
		return RunResult{}, err
	}
	result, err := worker.Run(ctx, WorkerInput{Prompt: p.Prompt}, emit, mcp.Call)
	f.mu.Lock()
	f.evidence[p.RunID] = result.Evidence
	f.mu.Unlock()
	return RunResult{ExitCode: result.ExitCode}, err
}
func (f *FixtureRuntime) Clean(_ context.Context, p RunStartPayload) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	evidence := f.evidence[p.RunID]
	if evidence != "container=absent network=absent" {
		return "", errors.New("runtime cleanup evidence unavailable")
	}
	return evidence, nil
}
