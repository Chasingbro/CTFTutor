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
	if !p.Enabled(executor.BackendContainer) {
		return nil
	}
	if len(p.Images) != 1 || len(p.Networks) != 1 {
		return errors.New("CTF_EXECUTOR_POLICY_FILE: container requires exactly one registered image and network")
	}
	profile := isolatedBackendProfile{Image: p.Images[0].ID, Network: p.Networks[0].Name, PolicyDigest: p.Digest(),
		Resources: db.ExecutionResources{VCPUs: p.Limits.VCPUs, MemoryBytes: p.Limits.MemoryBytes, DiskBytes: p.Limits.DiskBytes, ArtifactBytes: p.Limits.ArtifactBytes}}
	if err := profile.validate(executor.BackendContainer); err != nil {
		return fmt.Errorf("CTF_EXECUTOR_POLICY_FILE: %w", err)
	}
	s.isolatedProfiles = func(backend string) (isolatedBackendProfile, bool) {
		if backend != executor.BackendContainer {
			return isolatedBackendProfile{}, false
		}
		return profile, true
	}
	return nil
}
