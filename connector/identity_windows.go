//go:build windows

package connector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// 本机 token 以 Windows DPAPI（CryptProtectData，当前用户作用域）保存：
// 只有同一用户能解开，复制到其他账户/机器不可用。这里用 syscall 直调 crypt32，
// 不引入 CGo 或新的 Go 依赖。

const tokenFileName = "connector-token.bin"

const cryptProtectUIForbidden = 0x1

type dataBlob struct {
	cbData uint32
	pbData *byte
}

var (
	procCryptProtectData   = syscall.NewLazyDLL("crypt32.dll").NewProc("CryptProtectData")
	procCryptUnprotectData = syscall.NewLazyDLL("crypt32.dll").NewProc("CryptUnprotectData")
	procLocalFree          = syscall.NewLazyDLL("kernel32.dll").NewProc("LocalFree")
)

// DefaultTokenPath 返回 %LOCALAPPDATA%\CTFTutor\connector\connector-token.bin。
func DefaultTokenPath() (string, error) {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		return "", errors.New("LOCALAPPDATA 未设置，无法确定 token 路径")
	}
	return filepath.Join(base, "CTFTutor", "connector", tokenFileName), nil
}

func protectSecret(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("待保护内容为空")
	}
	desc, err := syscall.UTF16PtrFromString("CTFTutor connector token")
	if err != nil {
		return nil, err
	}
	in := dataBlob{cbData: uint32(len(plain)), pbData: &plain[0]}
	var out dataBlob
	ok, _, callErr := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		uintptr(unsafe.Pointer(desc)),
		0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)))
	if ok == 0 {
		return nil, fmt.Errorf("CryptProtectData 失败: %v", callErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData))) //nolint:errcheck
	blob := make([]byte, out.cbData)
	copy(blob, unsafe.Slice(out.pbData, out.cbData))
	return blob, nil
}

func unprotectSecret(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("密文为空")
	}
	in := dataBlob{cbData: uint32(len(blob)), pbData: &blob[0]}
	var out dataBlob
	ok, _, callErr := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)))
	if ok == 0 {
		return nil, fmt.Errorf("CryptUnprotectData 失败: %v", callErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData))) //nolint:errcheck
	plain := make([]byte, out.cbData)
	copy(plain, unsafe.Slice(out.pbData, out.cbData))
	return plain, nil
}

// SaveTokenFile 以 DPAPI 加密后原子写入：先写同目录临时文件再 rename，
// 崩溃不会留下半截 token。文件继承用户 profile 目录的默认 ACL（未显式收紧）。
func SaveTokenFile(path, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("token 不能为空")
	}
	blob, err := protectSecret([]byte(token))
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".connector-token-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(blob); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// LoadTokenFile 读取并解密 token；文件缺失或解密失败都返回错误（不新建空 token）。
func LoadTokenFile(path string) (string, error) {
	blob, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	plain, err := unprotectSecret(blob)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(plain))
	if token == "" {
		return "", errors.New("token 文件内容为空")
	}
	return token, nil
}
