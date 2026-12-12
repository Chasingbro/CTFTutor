package agent

import (
	"path/filepath"
	"testing"
)

func TestSafeWorkspaceRelRejectsEscape(t *testing.T) {
	root := filepath.Join("D:", "data", "tasks", "42")
	bad := []string{
		"",
		"   ",
		"/etc/passwd",
		`\windows\system32`,
		"..",
		"../43/secret.txt",
		"i1/../../43/secret.txt",
		"i1/../../../etc/passwd",
	}
	for _, raw := range bad {
		if _, err := safeWorkspaceRel(root, raw); err == nil {
			t.Fatalf("path %q 应被拒绝", raw)
		}
	}
}

func TestSafeWorkspaceRelNormalizesInside(t *testing.T) {
	root := filepath.Join("D:", "data", "tasks", "42")
	ok := map[string]string{
		"i7/exploit.py":       "i7/exploit.py",
		"./i7/exploit.py":     "i7/exploit.py",
		"i7/sub/../resp.json": "i7/resp.json",
	}
	for raw, want := range ok {
		got, err := safeWorkspaceRel(root, raw)
		if err != nil {
			t.Fatalf("path %q 不应被拒绝: %v", raw, err)
		}
		if got != want {
			t.Fatalf("path %q => %q, want %q", raw, got, want)
		}
	}
}
