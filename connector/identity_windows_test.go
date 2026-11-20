//go:build windows

package connector

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDPAPIRoundTrip(t *testing.T) {
	secret := []byte("tok-dpapi-" + strings.Repeat("x", 40))
	blob, err := protectSecret(secret)
	if err != nil {
		t.Fatalf("protect: %v", err)
	}
	if strings.Contains(string(blob), string(secret)) {
		t.Fatal("ciphertext contains plaintext")
	}
	plain, err := unprotectSecret(blob)
	if err != nil {
		t.Fatalf("unprotect: %v", err)
	}
	if string(plain) != string(secret) {
		t.Fatalf("roundtrip mismatch: %q", string(plain))
	}
}

func TestProtectRejectsEmpty(t *testing.T) {
	if _, err := protectSecret(nil); err == nil {
		t.Fatal("empty secret must fail")
	}
	if _, err := unprotectSecret([]byte("not-a-dpapi-blob")); err == nil {
		t.Fatal("corrupt blob must fail")
	}
}

func TestSaveAndLoadTokenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "connector-token.bin")
	token := "tok-file-secret-9876"
	if err := SaveTokenFile(path, token); err != nil {
		t.Fatalf("save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatal("token stored in plaintext")
	}
	got, err := LoadTokenFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got != token {
		t.Fatalf("load mismatch: %q", got)
	}
	// 覆盖写入：同一路径重写后只保留新 token。
	if err := SaveTokenFile(path, "tok-second"); err != nil {
		t.Fatalf("resave: %v", err)
	}
	if got, err := LoadTokenFile(path); err != nil || got != "tok-second" {
		t.Fatalf("resave mismatch: %q %v", got, err)
	}
}

func TestSaveTokenFileRejectsEmptyAndMissingFile(t *testing.T) {
	if err := SaveTokenFile(filepath.Join(t.TempDir(), "t.bin"), "  "); err == nil {
		t.Fatal("empty token must fail")
	}
	if _, err := LoadTokenFile(filepath.Join(t.TempDir(), "absent.bin")); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestDefaultTokenPathUnderLocalAppData(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	path, err := DefaultTokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, dir) || !strings.HasSuffix(path, tokenFileName) {
		t.Fatalf("unexpected token path: %q", path)
	}
}
