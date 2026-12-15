package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// DockerBashConfig 描述任务级 Docker 工具容器的执行目标。
// Container 非空时，内置 Worker/Planner 的 Bash 工具通过 `docker exec` 在容器内执行，
// 避免在 Windows 宿主机上运行 Linux CTF 工具或被宿主机代理（如 Clash）劫持。
type DockerBashConfig struct {
	Container   string
	WorkDir     string
	HostWorkDir string // 宿主机上挂载到容器 WorkDir(/work) 的真实目录，供 Read/Write/Edit/LS 透明映射
	// KeepProxy 保留容器自带的代理环境：Arena SOCKS5 通道把带凭据的出口注入容器
	// env，exec 时清空 ALL_PROXY 等于把工具链打回直连，靶场就不可达了。
	KeepProxy bool
}

var dockerCatastrophicBash = []*regexp.Regexp{
	regexp.MustCompile(`\brm\s+(-[a-zA-Z]*\s+)*-[a-zA-Z]*[rf][a-zA-Z]*\s+(-[a-zA-Z]+\s+)*/(\s|$)`),
	regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;`),
	regexp.MustCompile(`\bmkfs\.\w+\s+/dev/`),
	regexp.MustCompile(`\bdd\b[^\n]*\bof=/dev/(sd|nvme|hd)`),
}

// NewDockerBash 构造与 norma 默认 Bash 同名同 schema 的工具，但将命令经 `docker exec`
// 路由到目标 Linux 工具容器内执行（L3 透明网络，不注入宿主机代理变量）。
func NewDockerBash(cfg DockerBashConfig, extraEnv func() []string) actool.CoreTool {
	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		workDir = "/work"
	}
	return actool.Build(actool.Spec{
		Name:        "Bash",
		Description: "Executes a Linux shell command inside the isolated CTF tool container (sharing the benchmark VPN network namespace) and returns combined stdout and stderr.",
		Prompt:      "Commands run inside a Linux CTF tool container (bash -lc) with working directory " + workDir + ". All VPN target ranges route transparently via kernel tun0 and public platform APIs route via eth0; do not set HTTP_PROXY/ALL_PROXY. A timeout (default 120s, max 600s) applies.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command":    map[string]any{"type": "string", "description": "The bash command to execute inside the tool container."},
				"timeout_ms": map[string]any{"type": "integer", "description": "Timeout in ms (default 120000, max 600000)."},
			},
			"required": []any{"command"},
		},
		Permissions: func(_ context.Context, input json.RawMessage, _ permission.Context) permission.Decision {
			var in struct {
				Command string `json:"command"`
			}
			_ = json.Unmarshal(input, &in)
			for _, re := range dockerCatastrophicBash {
				if re.MatchString(in.Command) {
					return permission.Denied("denied: command appears irreversibly destructive and is blocked by the safety floor")
				}
			}
			return permission.AskUser("run container shell command: " + in.Command)
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				Command   string `json:"command"`
				TimeoutMS int    `json:"timeout_ms"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Result{}, err
			}
			if strings.TrimSpace(in.Command) == "" {
				return actool.Errorf("Error: command is required"), nil
			}
			timeout := 120 * time.Second
			if in.TimeoutMS > 0 {
				timeout = time.Duration(in.TimeoutMS) * time.Millisecond
				if timeout > 600*time.Second {
					timeout = 600 * time.Second
				}
			}
			runCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			args := []string{"exec", "-w", workDir}
			if !cfg.KeepProxy {
				// 显式清空代理变量，确保容器内工具直接走内核路由（tun0 + eth0），不受宿主机 Clash 干扰。
				args = append(args,
					"-e", "HTTP_PROXY=",
					"-e", "HTTPS_PROXY=",
					"-e", "ALL_PROXY=",
					"-e", "http_proxy=",
					"-e", "https_proxy=",
					"-e", "all_proxy=",
				)
			}
			if extraEnv != nil {
				for _, kv := range extraEnv() {
					if strings.TrimSpace(kv) == "" {
						continue
					}
					args = append(args, "-e", kv)
				}
			}
			args = append(args, cfg.Container, "bash", "-lc", in.Command)

			// 若 OpenVPN sidecar 中途自动重连并联动重建工具容器，有 2–3 秒瞬断窗口；
			// 命中容器瞬时不可达错误时退避重试最多 2 次，让短时重连对 Worker/LLM 无感。
			var out string
			var err error
			const maxRetries = 2
			for attempt := 0; attempt <= maxRetries; attempt++ {
				cmd := exec.CommandContext(runCtx, "docker", args...)
				var buf bytes.Buffer
				cmd.Stdout = &buf
				cmd.Stderr = &buf
				err = cmd.Run()
				out = buf.String()
				if err == nil || attempt == maxRetries || !isTransientDockerExecError(out) {
					break
				}
				select {
				case <-runCtx.Done():
					break
				case <-time.After(2500 * time.Millisecond):
				}
			}
			if len(out) > 64*1024 {
				out = out[:32*1024] + "\n...[truncated]...\n" + out[len(out)-32*1024:]
			}
			if err != nil {
				if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
					return actool.Errorf(fmt.Sprintf("Command timed out after %s.\n%s", timeout, out)), nil
				}
				return actool.Errorf(formatDockerBashExitErr(err, out)), nil
			}
			if strings.TrimSpace(out) == "" {
				out = "(no output)"
			}
			return actool.Text(out), nil
		},
	})
}

// formatDockerBashExitErr 格式化容器内 Bash 的非零退出；对 pwn/内存安全场景中常见的
// 崩溃信号（139 SIGSEGV / 134 SIGABRT / 132 SIGILL）附加语义提示，避免模型把预期崩溃
// 误当失败而反复重试同一输入（#2775 rc-6）。
func formatDockerBashExitErr(err error, out string) string {
	base := fmt.Sprintf("Exit error: %v\n%s", err, out)
	code := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if s := err.Error(); strings.Contains(s, "exit status ") {
		for _, cand := range []int{139, 134, 132} {
			if strings.Contains(s, fmt.Sprintf("exit status %d", cand)) {
				code = cand
				break
			}
		}
	}
	var sig string
	switch code {
	case 139:
		sig = "SIGSEGV"
	case 134:
		sig = "SIGABRT"
	case 132:
		sig = "SIGILL"
	default:
		return base
	}
	return fmt.Sprintf("[信号提示: exit %d (%s) — 在 pwn/崩溃复现场景中这通常是漏洞已触发的预期成功信号，非执行失败；请记录信号与输入偏移并进入利用/确认阶段，切勿原样重跑]\n%s", code, sig, base)
}

// isTransientDockerExecError 判断是否为容器重建/重启期间的瞬时 docker exec 报错。
func isTransientDockerExecError(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "no such container") ||
		strings.Contains(low, "is not running") ||
		strings.Contains(low, "is restarting") ||
		strings.Contains(low, "cannot exec in a stopped state")
}

// replaceBashTool 将工具列表中的默认 Bash 替换为指定实现；若原列表不含 Bash 则原样返回。
func replaceBashTool(tools []actool.CoreTool, replacement actool.CoreTool) []actool.CoreTool {
	out := make([]actool.CoreTool, len(tools))
	for i, t := range tools {
		if t.Name() == "Bash" {
			out[i] = replacement
		} else {
			out[i] = t
		}
	}
	return out
}

// dockerWorkPathTool 包装 Read/Write/Edit/LS，把容器内 /work/... 路径透明映射到宿主机挂载目录，
// 彻底解决 Bash 在容器 /work 写文件而宿主机 Read/Write 找不到文件的双文件系统分裂问题（BUG-4）。
type dockerWorkPathTool struct {
	actool.CoreTool
	containerWorkDir string
	hostWorkDir      string
}

func mapContainerWorkPath(rawPath, containerDir, hostDir string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" || hostDir == "" {
		return rawPath
	}
	cDir := strings.TrimRight(containerDir, "/")
	if cDir == "" {
		cDir = "/work"
	}
	if p == cDir {
		return hostDir
	}
	if strings.HasPrefix(p, cDir+"/") {
		rel := strings.TrimPrefix(p, cDir+"/")
		joined := filepath.Clean(filepath.Join(hostDir, filepath.FromSlash(rel)))
		absHost := filepath.Clean(hostDir)
		if joined == absHost || strings.HasPrefix(joined, absHost+string(filepath.Separator)) {
			return joined
		}
	}
	return rawPath
}

func (d dockerWorkPathTool) Call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if len(input) > 0 {
		var m map[string]any
		if json.Unmarshal(input, &m) == nil {
			changed := false
			for _, k := range []string{"path", "file_path", "dir", "directory"} {
				if v, ok := m[k].(string); ok {
					mapped := mapContainerWorkPath(v, d.containerWorkDir, d.hostWorkDir)
					if mapped != v {
						m[k] = mapped
						changed = true
					}
				}
			}
			if changed {
				if b, err := json.Marshal(m); err == nil {
					input = b
				}
			}
		}
	}
	return d.CoreTool.Call(ctx, input, tc)
}

func wrapDockerWorkPathTools(tools []actool.CoreTool, cfg DockerBashConfig) []actool.CoreTool {
	hostDir := strings.TrimSpace(cfg.HostWorkDir)
	if hostDir == "" {
		return tools
	}
	out := make([]actool.CoreTool, len(tools))
	for i, t := range tools {
		switch t.Name() {
		case "Read", "Write", "Edit", "LS":
			out[i] = dockerWorkPathTool{CoreTool: t, containerWorkDir: cfg.WorkDir, hostWorkDir: hostDir}
		default:
			out[i] = t
		}
	}
	return out
}
