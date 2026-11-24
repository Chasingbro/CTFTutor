// Command ctftutor-executor 是受信执行器管理器进程：Docker/Hyper-V 控制权限只属于它，
// 网页后端不承载该权限。U2 只提供策略门禁与入口边界；真实容器/VM 后端（U3/U5）与
// 平台协议（U6）尚未接入，因此当前只报告后端不可用，绝不回退到宿主执行。
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Chasingbro/ctftutor/executor"
)

const executorVersion = "0.1.0-u2"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `用法:
  ctftutor-executor check -policy <策略文件>
  ctftutor-executor version
  ctftutor-executor serve -fixture-only -policy <策略> -platform <固定地址> -device-token-file <设备凭据> -ledger <账本> -fixture-script <脚本>
  ctftutor-executor serve -runtime-kind builtin_worker -runtime container|linux_vm -policy <策略> -platform <固定地址> -device-token-file <设备凭据> -ledger <账本> -worker-manifest <清单> [-vm-host-ipv4 ... -vm-guest-ipv4 ... -vm-guest-mac ...]

check 校验版本化策略并把摘要提供给账本；后端不可用会被明确列出。
builtin_worker 是唯一真实运行入口，需策略登记、清单就绪与运行前授权三门禁同时满足。
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintf(stdout, "ctftutor-executor %s\n", executorVersion)
		return 0
	default:
		fmt.Fprintf(stderr, "未知命令: %s\n", args[0])
		usage(stderr)
		return 2
	}
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	policyPath := fs.String("policy", "", "版本化策略文件路径")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*policyPath) == "" {
		fmt.Fprintln(stderr, "check 需要 -policy")
		return 2
	}
	p, err := executor.LoadPolicy(*policyPath)
	if err != nil {
		fmt.Fprintf(stderr, "策略无效: %v\n", err)
		return 1
	}
	backends := map[string]executor.Backend{
		executor.BackendContainer: executor.UnavailableBackend(executor.BackendContainer),
		executor.BackendLinuxVM:   executor.UnavailableBackend(executor.BackendLinuxVM),
	}
	if _, err := executor.NewManager(p, backends); err != nil {
		fmt.Fprintf(stderr, "管理器无法装载策略: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "策略有效\nversion=%s\ndigest=%s\nbackends=%s\nunavailable=%s\n",
		p.Version, p.Digest(), strings.Join(p.Backends, ","), strings.Join(unavailableBackends(p), ","))
	return 0
}

func unavailableBackends(p *executor.Policy) []string {
	var list []string
	for _, name := range []string{executor.BackendContainer, executor.BackendLinuxVM} {
		if p.Enabled(name) {
			list = append(list, name)
		}
	}
	return list
}
