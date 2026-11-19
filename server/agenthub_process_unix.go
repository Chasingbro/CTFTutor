//go:build unix

package server

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// CLI 进程分组与后代终止（Linux/macOS）。
//
// 每次 CLI 启动都自成进程组，正常退出、取消、watchdog 与服务关闭都按组收尾。
// 后代可能 setsid 或自建进程组逃出本组，所以按组杀之前先沿 /proc 的 ppid 链
// 采集一遍后代：采集必须在杀之前，父进程先死会把后代 reparent 到 1，ppid 链
// 断掉后这些后代就再也找不回来了。

// cliSysProcAttr 让子进程成为独立进程组组长（pgid == pid）。
func cliSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killCLITree 终止 pid 的进程组以及采集到的全部后代；进程已消失时容忍。
func killCLITree(pid int) {
	if pid <= 0 {
		return
	}
	descendants := collectDescendants(pid)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	for _, d := range descendants {
		_ = syscall.Kill(d, syscall.SIGKILL)
	}
}

// killCLILeftovers 在父进程自然退出后清理仍留在组里的后代（后台 nc -l、
// 循环写文件的子进程）。父进程已退出，ppid 链已断，只剩按组清理这一条路。
func killCLILeftovers(pid int) { killCLITree(pid) }

// collectDescendants 沿 ppid 链收集 pid 的全部后代（含已 setsid 的）。
// /proc 不可用（非 Linux 的 unix）时返回 nil，调用方只做进程组清理。
func collectDescendants(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range entries {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		ppid, ok := procStatPPID(data)
		if !ok {
			continue
		}
		children[ppid] = append(children[ppid], child)
	}
	var out []int
	seen := map[int]bool{pid: true}
	queue := []int{pid}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range children[cur] {
			if seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// procStatPPID 从 /proc/<pid>/stat 取 ppid。comm 字段可能含空格和括号，
// 因此从最后一个 ')' 之后开始数：state 是第 3 字段，ppid 是第 4 字段。
func procStatPPID(data []byte) (int, bool) {
	i := strings.LastIndexByte(string(data), ')')
	if i < 0 || i+1 >= len(data) {
		return 0, false
	}
	fields := strings.Fields(string(data[i+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, false
	}
	return ppid, true
}
