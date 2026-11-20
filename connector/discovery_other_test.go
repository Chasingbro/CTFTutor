//go:build !windows

package connector

import (
	"errors"
	"testing"
)

// 非 Windows 只保留合同：必须明确返回「本平台不支持」，不能伪装成「未安装」。
func TestDiscoveryUnsupportedOnNonWindows(t *testing.T) {
	installs, err := DiscoverClients(DiscoveryEnv{})
	if !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("err = %v, want ErrUnsupportedPlatform", err)
	}
	if len(installs) != 0 {
		t.Fatalf("installs = %+v, want none", installs)
	}
	env := DefaultDiscoveryEnv()
	if len(env.PathDirs) != 0 || len(env.NPMModuleDirs) != 0 || env.NodePath != "" || env.RunVersion != nil {
		t.Fatalf("非 Windows 默认环境应为空: %+v", env)
	}
}
