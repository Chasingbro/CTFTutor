package server

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// ConfigureIsolatedExecutionFromEnv is called before the HTTP server starts.
// Only a local, explicitly configured trusted policy can enable dispatch.
func (s *Server) ConfigureIsolatedExecutionFromEnv() error {
	s.isolatedProfiles = nil
	path := strings.TrimSpace(os.Getenv("CTF_EXECUTOR_POLICY_FILE"))
	if path == "" {
		return nil
	}
	p, err := executor.LoadPolicy(path)
	if err != nil {
		return fmt.Errorf("CTF_EXECUTOR_POLICY_FILE: %w", err)
	}
	// Policy registries do not associate images, networks or disks with individual backends.
	if len(p.Backends) != 1 {
		return errors.New("CTF_EXECUTOR_POLICY_FILE: dispatch requires exactly one registered backend per policy")
	}
	backend := p.Backends[0]
	if len(p.Images) != 1 || len(p.Networks) != 1 {
		return fmt.Errorf("CTF_EXECUTOR_POLICY_FILE: %s requires exactly one registered image and network", backend)
	}
	if backend == executor.BackendContainer && len(p.Disks) != 0 {
		return errors.New("CTF_EXECUTOR_POLICY_FILE: container policy must not register disks")
	}
	if backend == executor.BackendLinuxVM && len(p.Disks) != 1 {
		return errors.New("CTF_EXECUTOR_POLICY_FILE: linux_vm requires exactly one registered disk")
	}
	placeholder := "sha256:" + strings.Repeat("0", 64)
	if p.Images[0].Digest == placeholder {
		return errors.New("CTF_EXECUTOR_POLICY_FILE: image digest must not be a placeholder")
	}
	profile := isolatedBackendProfile{Image: p.Images[0].ID, Network: p.Networks[0].Name, PolicyDigest: p.Digest(),
		Resources: db.ExecutionResources{VCPUs: p.Limits.VCPUs, MemoryBytes: p.Limits.MemoryBytes, DiskBytes: p.Limits.DiskBytes, ArtifactBytes: p.Limits.ArtifactBytes}}
	if backend == executor.BackendLinuxVM {
		if p.Disks[0].Digest == placeholder {
			return errors.New("CTF_EXECUTOR_POLICY_FILE: disk digest must not be a placeholder")
		}
		profile.Disk = p.Disks[0].ID
	}
	if err := profile.validate(backend); err != nil {
		return fmt.Errorf("CTF_EXECUTOR_POLICY_FILE: %w", err)
	}
	s.isolatedProfiles = func(requested string) (isolatedBackendProfile, bool) {
		if requested != backend {
			return isolatedBackendProfile{}, false
		}
		return profile, true
	}
	return nil
}
