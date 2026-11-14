package credential

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTripAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	box, err := LoadOrCreateBox(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Encrypt("secret-token")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "secret-token") {
		t.Fatalf("bad enc %q", enc)
	}
	got, err := box.Decrypt(enc)
	if err != nil || got != "secret-token" {
		t.Fatalf("roundtrip %q %v", got, err)
	}
	if _, err := box.Decrypt("v1:AAAA-corrupted"); err == nil {
		t.Fatal("corrupted ciphertext must fail closed")
	}
	if _, err := box.Decrypt("not-a-token"); err == nil {
		t.Fatal("bad format must fail")
	}
}

func TestMasterKeyLifecycle(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateBox(dir, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "secrets", "master.key"))
	if err != nil || len(b) == 0 {
		t.Fatalf("master key not written: %v", err)
	}
	// 已有 account 但 key 丢失 → 禁用平台（返回错误），不崩溃、不重新生成
	if err := os.Remove(filepath.Join(dir, "secrets", "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateBox(dir, true); err == nil {
		t.Fatal("missing key with accounts must error")
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets", "master.key")); !os.IsNotExist(err) {
		t.Fatal("must not silently regenerate master key")
	}
}

func TestFlagHMAC(t *testing.T) {
	box, err := LoadOrCreateBox(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := box.FlagHMAC("flag{x}"), box.FlagHMAC("flag{x}")
	if h1 != h2 || len(h1) != 64 {
		t.Fatalf("hmac unstable: %s %s", h1, h2)
	}
	if box.FlagHMAC("flag{y}") == h1 {
		t.Fatal("different flags must differ")
	}
	// 不同主密钥产生不同 HMAC（避免跨实例指纹关联）
	other, _ := LoadOrCreateBox(t.TempDir(), false)
	if other.FlagHMAC("flag{x}") == h1 {
		t.Fatal("different master keys must produce different hmac")
	}
}
