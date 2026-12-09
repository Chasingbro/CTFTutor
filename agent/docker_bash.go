package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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
	Container string
	WorkDir   string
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

			args := []string{
				"exec",
				"-w", workDir,
				// 显式清空代理变量，确保容器内工具直接走内核路由（tun0 + eth0），不受宿主机 Clash 干扰。
				"-e", "HTTP_PROXY=",
				"-e", "HTTPS_PROXY=",
				"-e", "ALL_PROXY=",
				"-e", "http_proxy=",
				"-e", "https_proxy=",
				"-e", "all_proxy=",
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
				return actool.Errorf(fmt.Sprintf("Exit error: %v\n%s", err, out)), nil
			}
			if strings.TrimSpace(out) == "" {
				out = "(no output)"
			}
			return actool.Text(out), nil
		},
	})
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
