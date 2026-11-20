//go:build !windows

package connector

// 非 Windows 平台没有 DPAPI；连接器只在 Windows 上作为受支持目标，
// 这里保留同名函数让 `go build ./...` 在 Linux 上仍能编译。

func DefaultTokenPath() (string, error) { return "", ErrUnsupportedPlatform }

func SaveTokenFile(path, token string) error { return ErrUnsupportedPlatform }

func LoadTokenFile(path string) (string, error) { return "", ErrUnsupportedPlatform }
