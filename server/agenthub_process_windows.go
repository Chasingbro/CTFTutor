//go:build windows

package server

import (
	"fmt"
	"os/exec"
	"syscall"
)

// CLI 进程终止（Windows）：沿用 taskkill /T /F 的整棵树语义，不建进程组。

// cliSysProcAttr Windows 不需要额外属性。
func cliSysProcAttr() *syscall.SysProcAttr { return nil }

// killCLITree 结束 pid 及其进程树；进程已消失时容忍。
func killCLITree(pid int) {
	if pid <= 0 {
		return
	}
	_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(pid)).Run()
}

// killCLILeftovers Windows 保持原有语义：父进程退出后不再补杀，
// 只有显式取消/watchdog/服务关闭才终止进程树。
func killCLILeftovers(int) {}
