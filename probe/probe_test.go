package probe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFileExistsPassAndFail(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "flag.txt", "flag{hello_world}")

	p := Probe{ID: "c1", Type: TypeFileExists, Spec: map[string]any{"path": "flag.txt"}}
	res, err := Run(context.Background(), p, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass {
		t.Fatalf("expected pass, got %+v", res)
	}

	missing := Probe{ID: "c2", Type: TypeFileExists, Spec: map[string]any{"path": "nope.txt"}}
	res, _ = Run(context.Background(), missing, dir)
	if res.Pass {
		t.Fatalf("missing file must fail: %+v", res)
	}
}

// 「什么都不做」保持红，且 touch 空文件仍判红——这是路线图 P2 的验收项。
func TestFileExistsRejectsEmptyFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "empty", "")
	p := Probe{ID: "c1", Type: TypeFileExists, Spec: map[string]any{"path": "empty"}}
	res, _ := Run(context.Background(), p, dir)
	if res.Pass {
		t.Fatalf("empty file must not pass: %+v", res)
	}

	p.Spec["min_bytes"] = float64(16)
	writeFile(t, dir, "empty", "12345678")
	res, _ = Run(context.Background(), p, dir)
	if res.Pass {
		t.Fatalf("file below min_bytes must not pass: %+v", res)
	}
}

func TestProbeRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"../secret.txt", "/etc/passwd", "a/../../b"} {
		p := Probe{ID: "c1", Type: TypeFileExists, Spec: map[string]any{"path": bad}}
		res, err := Run(context.Background(), p, dir)
		if err != nil {
			t.Fatalf("%q: unexpected err %v", bad, err)
		}
		if res.Pass {
			t.Fatalf("%q must not pass", bad)
		}
		if res.Error == "" {
			t.Fatalf("%q must record an error", bad)
		}
	}
}

func TestOutputMatchesAnchored(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "out.txt", "the password is s3cr3t-value\n")
	p := Probe{ID: "c1", Type: TypeOutputMatches, Spec: map[string]any{
		"path": "out.txt", "pattern": `password is [a-z0-9-]+`,
	}}
	res, _ := Run(context.Background(), p, dir)
	if !res.Pass || res.Observed != "password is s3cr3t-value" {
		t.Fatalf("expected match, got %+v", res)
	}

	// 能匹配空串的正则必须被拒绝，否则「什么都不做」也会变绿。
	empty := Probe{ID: "c2", Type: TypeOutputMatches, Spec: map[string]any{
		"path": "out.txt", "pattern": `x*`,
	}}
	res, _ = Run(context.Background(), empty, dir)
	if res.Pass || res.Error == "" {
		t.Fatalf("empty-match regex must be rejected: %+v", res)
	}
}

func TestPredicateExitCode(t *testing.T) {
	dir := t.TempDir()
	ok := Probe{ID: "c1", Type: TypePredicate, Spec: map[string]any{"script": "exit 0"}}
	res, err := Run(context.Background(), ok, dir)
	if err != nil || !res.Pass {
		t.Fatalf("exit 0 should pass: %+v err=%v", res, err)
	}
	bad := Probe{ID: "c2", Type: TypePredicate, Spec: map[string]any{"script": "exit 3"}}
	res, _ = Run(context.Background(), bad, dir)
	if res.Pass {
		t.Fatalf("exit 3 must fail: %+v", res)
	}
}

func TestFlagMatchRequiresHash(t *testing.T) {
	sum := sha256.Sum256([]byte("flag{real}"))
	expected := hex.EncodeToString(sum[:])
	p := Probe{ID: "flag", Type: TypeFlagMatch, Spec: map[string]any{
		"value": "flag{real}", "expected_sha256": expected, "pattern": `flag\{[^}]+\}`,
	}}
	res, _ := Run(context.Background(), p, t.TempDir())
	if !res.Pass {
		t.Fatalf("correct flag must pass: %+v", res)
	}
	// 形态正确、哈希不同 → 仍然红（双条件，防猜格式）。
	p.Spec["value"] = "flag{guess}"
	res, _ = Run(context.Background(), p, t.TempDir())
	if res.Pass {
		t.Fatalf("wrong flag must fail: %+v", res)
	}
	// 未配置哈希时必须失败而不是默认放行。
	delete(p.Spec, "expected_sha256")
	res, _ = Run(context.Background(), p, t.TempDir())
	if res.Pass {
		t.Fatalf("missing expected hash must fail: %+v", res)
	}
}

func TestAllowedTargetScope(t *testing.T) {
	cases := []struct {
		host  string
		allow []string
		want  bool
	}{
		{"127.0.0.1", nil, true},
		{"localhost", nil, true},
		{"10.0.1.5", nil, false},
		{"10.0.1.5", []string{"10.0.1.0/24"}, true},
		{"10.0.2.5", []string{"10.0.1.0/24"}, false},
		{"web1.ctf.example.edu.cn", []string{"ctf.example.edu.cn"}, true},
		{"evil-ctf.example.edu.cn", []string{"ctf.example.edu.cn"}, false},
		{"ctf.example.edu.cn.attacker.io", []string{"ctf.example.edu.cn"}, false},
		{"8.8.8.8", []string{"10.0.0.0/8"}, false},
	}
	for _, c := range cases {
		if got := AllowedTarget(c.host, c.allow); got != c.want {
			t.Errorf("AllowedTarget(%q, %v) = %v, want %v", c.host, c.allow, got, c.want)
		}
	}
}

func TestPortOpenRejectsOutOfScope(t *testing.T) {
	p := Probe{ID: "p1", Type: TypePortOpen, Spec: map[string]any{
		"host": "8.8.8.8", "port": float64(53),
	}}
	res, err := Run(context.Background(), p, t.TempDir())
	if res.Pass || err == nil {
		t.Fatalf("out-of-scope target must be rejected: %+v err=%v", res, err)
	}
}

// 同状态跑三次结果完全一致（路线图 P2 验收项）。
func TestProbeDeterministic(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "out.txt", "hello deterministic")
	p := Probe{ID: "c1", Type: TypeOutputMatches, Spec: map[string]any{
		"path": "out.txt", "pattern": `hello \w+`,
	}}
	var first Result
	for i := 0; i < 3; i++ {
		res, _ := Run(context.Background(), p, dir)
		if i == 0 {
			first = res
			continue
		}
		if res.Pass != first.Pass || res.Observed != first.Observed {
			t.Fatalf("run %d diverged: %+v vs %+v", i, res, first)
		}
	}
}

func TestUnknownTypeRejected(t *testing.T) {
	p := Probe{ID: "x", Type: "no_such_probe", Spec: map[string]any{}}
	if _, err := Run(context.Background(), p, t.TempDir()); err == nil {
		t.Fatal("unknown probe type must be rejected")
	}
}
