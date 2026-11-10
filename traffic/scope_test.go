package traffic

import (
	"testing"
)

// SetScopeGuard / 清除必须幂等且不改变默认行为（计划书 §9.2）。
func TestScopeGuardDefaultAllows(t *testing.T) {
	tr := &Traffic{}
	// 未设置时 scopeAddon 不做任何拦截。
	if fn := tr.scopeGuard.Load(); fn != nil {
		t.Fatal("default scope guard must be nil")
	}
	allow := func(host string) bool { return host == "ok.local" }
	tr.SetScopeGuard(allow)
	got := tr.scopeGuard.Load()
	if got == nil || !(*got)("ok.local") || (*got)("bad.local") {
		t.Fatal("scope guard not applied")
	}
	tr.SetScopeGuard(nil)
	if tr.scopeGuard.Load() != nil {
		t.Fatal("SetScopeGuard(nil) must clear the guard")
	}
}
