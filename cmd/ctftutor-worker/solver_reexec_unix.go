//go:build !windows

package main

import (
	"os"
	"syscall"
)

// reexecSelf 用给定环境重新 exec 自身：PID、信号与 stdio 都不变，成功时不返回。
// 目的：让敏感变量彻底不出现在新进程的 /proc/<pid>/environ 里——进程内 os.Unsetenv
// 抹不掉内核保留的原始环境块，同容器子进程仍可读到 token。
func reexecSelf(env []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, os.Args, env)
}
