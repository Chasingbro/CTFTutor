package probe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// 探针要同时看到 agent 的解题产物目录（tasks/<id>）与附件目录（files/<id>）：
// 任务目录优先，附件目录兜底。
func TestRunFallsBackToSecondWorkdir(t *testing.T) {
	taskDir, filesDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(filesDir, "out.txt"), []byte("flag{deadbeefdeadbeef}"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := Probe{ID: "out", Type: TypeOutputMatches, Spec: map[string]any{
		"path": "out.txt", "pattern": `flag\{[a-f0-9]{16}\}`,
	}}
	res, err := Run(context.Background(), p, taskDir, filesDir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass {
		t.Fatalf("second workdir should be searched, got %+v", res)
	}
	// 任务目录存在同名文件时以 agent 产物为准，不再回落到附件。
	if err := os.WriteFile(filepath.Join(taskDir, "out.txt"), []byte("no flag here"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = Run(context.Background(), p, taskDir, filesDir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pass {
		t.Fatalf("first workdir should win on name collision, got %+v", res)
	}
}

func TestRunFlagMatchReadsSecondWorkdir(t *testing.T) {
	taskDir, filesDir := t.TempDir(), t.TempDir()
	const flag = "flag{0123456789abcdef}"
	if err := os.WriteFile(filepath.Join(filesDir, "flag.txt"), []byte(flag+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(flag))
	p := Probe{ID: "flag", Type: TypeFlagMatch, Spec: map[string]any{
		"path": "flag.txt", "expected_sha256": hex.EncodeToString(sum[:]),
	}}
	res, err := Run(context.Background(), p, taskDir, filesDir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass {
		t.Fatalf("flag in attachment dir should pass, got %+v", res)
	}
}

func TestRunRejectsEmptyWorkdirs(t *testing.T) {
	p := Probe{ID: "f", Type: TypeFileExists, Spec: map[string]any{"path": "x"}}
	if _, err := Run(context.Background(), p); err == nil {
		t.Fatal("empty workdirs must be rejected")
	}
}
