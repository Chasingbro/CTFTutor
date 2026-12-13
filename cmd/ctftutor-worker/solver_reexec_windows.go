//go:build windows

package main

import "errors"

// reexecSelf 在 Windows 开发机上不支持（worker 的运行时是 Linux 容器）：返回错误，
// 调用方退回进程内净化（子进程仍拿不到敏感变量，只是 /proc 路径的残留仍在）。
func reexecSelf(env []string) error {
	return errors.New("re-exec 不支持 windows")
}
