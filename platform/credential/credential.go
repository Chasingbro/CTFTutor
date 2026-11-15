// Package credential 管理主密钥、AES-256-GCM 密文与 HKDF 派生的 flag HMAC。
// 不写日志；解密失败一律 fail closed。
package credential

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Box struct{ encKey, hmacKey []byte }

// LoadOrCreateBox 只在「无账号且无密钥」时生成新主密钥；已有账号但密钥
// 丢失属于灾难场景，必须报错让平台功能整体禁用，绝不静默重建（重建后旧
// 密文全部不可解）。
func LoadOrCreateBox(keyDir string, hasAccounts bool) (*Box, error) {
	path := filepath.Join(keyDir, "secrets", "master.key")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if hasAccounts {
			return nil, errors.New("master.key 丢失且存在平台账号：平台功能已禁用，请恢复密钥后重启")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		buf := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, buf); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(buf)), 0o600); err != nil {
			return nil, err
		}
		raw = []byte(base64.StdEncoding.EncodeToString(buf))
	} else if err != nil {
		return nil, err
	}
	master, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(master) != 32 {
		return nil, errors.New("master.key 格式错误（需要 32 字节 base64）")
	}
	return &Box{encKey: derive(master, "ctftutor-platform-enc"), hmacKey: derive(master, "ctftutor-platform-hmac")}, nil
}

func derive(master []byte, info string) []byte {
	key, err := hkdf.Key(sha256.New, master, nil, info, 32)
	if err != nil {
		// hkdf.Key 只有在长度参数非法时才报错；这里恒为 32，出错说明调用被改坏。
		panic("credential: hkdf derive failed: " + err.Error())
	}
	return key
}

func (b *Box) aead() (cipher.AEAD, error) {
	blk, err := aes.NewCipher(b.encKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func (b *Box) Encrypt(plain string) (string, error) {
	a, err := b.aead()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := a.Seal(nonce, nonce, []byte(plain), nil)
	return "v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

func (b *Box) Decrypt(enc string) (string, error) {
	if !strings.HasPrefix(enc, "v1:") {
		return "", errors.New("未知密文版本")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	if err != nil || len(raw) < 13 {
		return "", errors.New("密文格式错误")
	}
	a, err := b.aead()
	if err != nil {
		return "", err
	}
	pt, err := a.Open(nil, raw[:12], raw[12:], nil)
	if err != nil {
		return "", fmt.Errorf("解密失败: %w", err)
	}
	return string(pt), nil
}

func (b *Box) FlagHMAC(flag string) string {
	m := hmac.New(sha256.New, b.hmacKey)
	m.Write([]byte(flag))
	return hex.EncodeToString(m.Sum(nil))
}
