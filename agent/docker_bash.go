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
	"strconv"
	"strings"
	"sync/atomic"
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

// runDockerExec 是后台作业工具调用 docker 的执行缝（测试可替换）。
var runDockerExec = func(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func dockerCatastrophicCommand(command string) bool {
	for _, re := range dockerCatastrophicBash {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

func dockerBashExecArgs(cfg DockerBashConfig, workDir string) []string {
	args := []string{"exec", "-w", workDir}
	if !cfg.KeepProxy {
		args = append(args,
			"-e", "HTTP_PROXY=",
			"-e", "HTTPS_PROXY=",
			"-e", "ALL_PROXY=",
			"-e", "http_proxy=",
			"-e", "https_proxy=",
			"-e", "all_proxy=",
		)
	}
	return args
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var (
	bgJobIDRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
	bgJobSeq       atomic.Uint64
	bgRunTimeout   = 600
	bgRunMaxTime   = 900
	bgMaxJobs      = 2
	bgLogTailMax   = 120
	bgStatusDefau  = 40
	bgTailByteMax  = 4096
	bgDockerExecTO = 30 * time.Second
)

func newBgJobID() string {
	return fmt.Sprintf("bg-%d-%d", time.Now().UnixNano(), bgJobSeq.Add(1))
}

func bgDirs(cfg DockerBashConfig) (workDir, bgDir string) {
	workDir = strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		workDir = "/work"
	}
	bgDir = strings.TrimRight(workDir, "/") + "/.bg"
	return workDir, bgDir
}

func runBgDockerExec(ctx context.Context, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, bgDockerExecTO)
	defer cancel()
	return runDockerExec(runCtx, args...)
}

// NewDockerBgTools 返回后台异步作业工具组（bg_run / bg_status / bg_stop），
// 用于在工具容器内启动长时任务（如 afl++ fuzz、长扫描）并轮询/终止。
func NewDockerBgTools(cfg DockerBashConfig) []actool.CoreTool {
	workDir, bgDir := bgDirs(cfg)
	container := strings.TrimSpace(cfg.Container)

	bgRun := actool.Build(actool.Spec{
		Name:        "bg_run",
		Description: "在隔离工具容器内后台启动长时命令（setsid + timeout 独立进程组），立即返回 job_id、PID 与日志路径。单容器最多同时 2 个存活后台作业，timeout_sec 默认 600、上限 900。",
		Prompt:      "使用 bg_run 启动长时作业（如 afl-fuzz），不要用前台 Bash 死等。返回 job_id 后用 bg_status 轮询日志尾部与 AFL 统计，用 bg_stop 终止整个进程组。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command":     map[string]any{"type": "string", "description": "要在工具容器内后台执行的 shell 命令。"},
				"timeout_sec": map[string]any{"type": "integer", "description": "最长运行秒数（默认 600，上限 900，超时由 timeout 自动终止）。"},
			},
			"required": []any{"command"},
		},
		Permissions: func(_ context.Context, input json.RawMessage, _ permission.Context) permission.Decision {
			var in struct {
				Command string `json:"command"`
			}
			_ = json.Unmarshal(input, &in)
			if dockerCatastrophicCommand(in.Command) {
				return permission.Denied("denied: command appears irreversibly destructive and is blocked by the safety floor")
			}
			return permission.AskUser("run background container command: " + in.Command)
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				Command    string `json:"command"`
				TimeoutSec int    `json:"timeout_sec"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: 参数解析失败: %v", err)), nil
			}
			command := strings.TrimSpace(in.Command)
			if command == "" {
				return actool.Errorf("Error: command is required"), nil
			}
			if dockerCatastrophicCommand(command) {
				return actool.Errorf("Error: denied: command appears irreversibly destructive and is blocked by the safety floor"), nil
			}
			if container == "" {
				return actool.Errorf("Error: tool container is not configured"), nil
			}
			timeoutSec := in.TimeoutSec
			if timeoutSec <= 0 {
				timeoutSec = bgRunTimeout
			}
			if timeoutSec > bgRunMaxTime {
				timeoutSec = bgRunMaxTime
			}
			jobID := newBgJobID()
			logPath := bgDir + "/" + jobID + ".log"
			pidPath := bgDir + "/" + jobID + ".pid"
			metaPath := bgDir + "/" + jobID + ".meta"
			script := fmt.Sprintf(`set -u
mkdir -p %s
alive=0
for f in %s/*.pid; do
  [ -f "$f" ] || continue
  p=$(cat "$f" 2>/dev/null || true)
  case "$p" in ''|*[!0-9]*) continue;; esac
  if kill -0 "$p" 2>/dev/null; then alive=$((alive+1)); fi
done
if [ "$alive" -ge %d ]; then
  echo "BG_LIMIT: alive background jobs=$alive (max %d)"
  exit 42
fi
setsid timeout %d sh -lc %s > %s 2>&1 < /dev/null &
pid=$!
echo "$pid" > %s
printf 'command=%%s\ntimeout_sec=%%s\nstarted_at=%%s\npid=%%s\n' %s '%d' '%d' "$pid" > %s
echo "JOB_ID=%s"
echo "PID=$pid"
echo "LOG=%s"
`, shellSingleQuote(bgDir), shellSingleQuote(bgDir), bgMaxJobs, bgMaxJobs,
				timeoutSec, shellSingleQuote(command), shellSingleQuote(logPath),
				shellSingleQuote(pidPath), shellSingleQuote(command), timeoutSec, time.Now().Unix(),
				shellSingleQuote(metaPath), jobID, logPath)

			args := append(dockerBashExecArgs(cfg, workDir), container, "sh", "-lc", script)
			out, err := runBgDockerExec(ctx, args...)
			if strings.Contains(out, "BG_LIMIT") {
				return actool.Errorf("Error: " + strings.TrimSpace(out)), nil
			}
			if err != nil {
				return actool.Errorf(formatDockerBashExitErr(err, out)), nil
			}
			pid := parseBgKV(out, "PID")
			return actool.Text(fmt.Sprintf("Background job started.\njob_id: %s\npid: %s\nlog: %s\ntimeout_sec: %d\nPoll with bg_status(job_id=%q); stop with bg_stop(job_id=%q).", jobID, pid, logPath, timeoutSec, jobID, jobID)), nil
		},
	})

	bgStatus := actool.Build(actool.Spec{
		Name:        "bg_status",
		Description: "查看后台作业存活状态、已耗时、日志尾部（≤4096 字节）；检测到 afl++/fuzzer_stats/crashes 信息时附带结构化摘要（execs_done、execs_per_sec、saved_crashes、paths_total）。",
		Prompt:      "入参 job_id 必填，tail_lines 可选（默认 40，上限 120）。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":     map[string]any{"type": "string", "description": "bg_run 返回的 job_id。"},
				"tail_lines": map[string]any{"type": "integer", "description": "日志尾部行数（默认 40，上限 120）。"},
			},
			"required": []any{"job_id"},
		},
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				JobID     string `json:"job_id"`
				TailLines int    `json:"tail_lines"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: 参数解析失败: %v", err)), nil
			}
			jobID := strings.TrimSpace(in.JobID)
			if jobID == "" {
				return actool.Errorf("Error: job_id is required"), nil
			}
			if !bgJobIDRe.MatchString(jobID) {
				return actool.Errorf("Error: invalid job_id"), nil
			}
			if container == "" {
				return actool.Errorf("Error: tool container is not configured"), nil
			}
			tailLines := in.TailLines
			if tailLines <= 0 {
				tailLines = bgStatusDefau
			}
			if tailLines > bgLogTailMax {
				tailLines = bgLogTailMax
			}
			logPath := bgDir + "/" + jobID + ".log"
			pidPath := bgDir + "/" + jobID + ".pid"
			metaPath := bgDir + "/" + jobID + ".meta"
			script := fmt.Sprintf(`set -u
pidfile=%s
logfile=%s
metafile=%s
if [ ! -f "$pidfile" ]; then echo "JOB_MISSING"; exit 0; fi
pid=$(cat "$pidfile" 2>/dev/null || true)
alive=0
case "$pid" in ''|*[!0-9]*) alive=0;; *) if kill -0 "$pid" 2>/dev/null; then alive=1; fi;; esac
started=""
if [ -f "$metafile" ]; then started=$(sed -n 's/^started_at=//p' "$metafile" 2>/dev/null | head -n 1); fi
is_afl=0
if [ -f "$metafile" ] && grep -qiE 'afl|fuzzer' "$metafile" 2>/dev/null; then is_afl=1; fi
if [ -f "$logfile" ] && grep -qiE 'afl-fuzz|fuzzer_stats|american fuzzy lop' "$logfile" 2>/dev/null; then is_afl=1; fi
echo "ALIVE=$alive"
echo "PID=$pid"
echo "STARTED_AT=$started"
echo "IS_AFL=$is_afl"
echo "---LOG---"
if [ -f "$logfile" ]; then tail -n %d "$logfile" 2>/dev/null || true; fi
`, shellSingleQuote(pidPath), shellSingleQuote(logPath), shellSingleQuote(metaPath), tailLines)

			args := append(dockerBashExecArgs(cfg, workDir), container, "sh", "-lc", script)
			out, err := runBgDockerExec(ctx, args...)
			if err != nil {
				return actool.Errorf(formatDockerBashExitErr(err, out)), nil
			}
			if strings.Contains(out, "JOB_MISSING") {
				return actool.Errorf("Error: background job not found: " + jobID), nil
			}
			header, logTail := splitBgLogSection(out)
			alive := parseBgKV(header, "ALIVE") == "1"
			pid := parseBgKV(header, "PID")
			startedRaw := parseBgKV(header, "STARTED_AT")
			isAFL := parseBgKV(header, "IS_AFL") == "1"

			elapsedText := "unknown"
			if started, perr := strconv.ParseInt(strings.TrimSpace(startedRaw), 10, 64); perr == nil && started > 0 {
				elapsedText = time.Since(time.Unix(started, 0)).Round(time.Second).String()
			}

			var statsRaw string
			if isAFL {
				statsScript := fmt.Sprintf(`f=$(find %s -maxdepth 5 -name fuzzer_stats -type f 2>/dev/null | head -n 1)
if [ -n "$f" ]; then
  cat "$f"
else
  n=$(find %s -maxdepth 5 -type d -name crashes 2>/dev/null | while read -r d; do find "$d" -maxdepth 1 -type f ! -name README.txt 2>/dev/null; done | wc -l)
  if [ "$n" -gt 0 ] 2>/dev/null; then echo "saved_crashes : $n"; fi
fi
`, shellSingleQuote(workDir), shellSingleQuote(workDir))
				statsArgs := append(dockerBashExecArgs(cfg, workDir), container, "sh", "-lc", statsScript)
				if statsOut, serr := runBgDockerExec(ctx, statsArgs...); serr == nil {
					statsRaw = statsOut
				}
			}

			logTail = truncateTailBytes(logTail, bgTailByteMax)
			state := "exited"
			if alive {
				state = "running"
			}
			var b strings.Builder
			fmt.Fprintf(&b, "job_id: %s\nstate: %s\npid: %s\nelapsed: %s\nlog: %s\n--- log tail ---\n%s", jobID, state, pid, elapsedText, logPath, logTail)
			parseInput := strings.TrimSpace(statsRaw) + "\n" + logTail
			if stats, ok := parseAFLFuzzerStats(parseInput); ok {
				fmt.Fprintf(&b, "\n--- afl summary ---\nexecs_done=%d execs_per_sec=%.2f saved_crashes=%d paths_total=%d", stats.ExecsDone, stats.ExecsPerSec, stats.SavedCrashes, stats.PathsTotal)
			}
			return actool.Text(b.String()), nil
		},
	})

	bgStop := actool.Build(actool.Spec{
		Name:        "bg_stop",
		Description: "按负 PGID 终止后台作业整组进程（TERM → 1s → KILL）并清理 .pid。",
		Prompt:      "入参 job_id 必填。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string", "description": "bg_run 返回的 job_id。"},
			},
			"required": []any{"job_id"},
		},
		Permissions: func(_ context.Context, input json.RawMessage, _ permission.Context) permission.Decision {
			var in struct {
				JobID string `json:"job_id"`
			}
			_ = json.Unmarshal(input, &in)
			return permission.AskUser("stop background container job: " + in.JobID)
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: 参数解析失败: %v", err)), nil
			}
			jobID := strings.TrimSpace(in.JobID)
			if jobID == "" {
				return actool.Errorf("Error: job_id is required"), nil
			}
			if !bgJobIDRe.MatchString(jobID) {
				return actool.Errorf("Error: invalid job_id"), nil
			}
			if container == "" {
				return actool.Errorf("Error: tool container is not configured"), nil
			}
			pidPath := bgDir + "/" + jobID + ".pid"
			script := fmt.Sprintf(`set -u
pidfile=%s
if [ ! -f "$pidfile" ]; then echo "JOB_MISSING"; exit 0; fi
pid=$(cat "$pidfile" 2>/dev/null || true)
case "$pid" in
  ''|*[!0-9]*) echo "INVALID_PID"; rm -f "$pidfile"; exit 0;;
esac
if kill -0 "$pid" 2>/dev/null; then
  kill -TERM -"$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  sleep 1
  kill -KILL -"$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null || true
  echo "STOPPED=$pid"
else
  echo "ALREADY_EXITED=$pid"
fi
rm -f "$pidfile"
`, shellSingleQuote(pidPath))

			args := append(dockerBashExecArgs(cfg, workDir), container, "sh", "-lc", script)
			out, err := runBgDockerExec(ctx, args...)
			if err != nil {
				return actool.Errorf(formatDockerBashExitErr(err, out)), nil
			}
			if strings.Contains(out, "JOB_MISSING") {
				return actool.Text("background job not found or already cleaned: " + jobID), nil
			}
			return actool.Text(fmt.Sprintf("job_id: %s\n%s", jobID, strings.TrimSpace(out))), nil
		},
	})

	return []actool.CoreTool{bgRun, bgStatus, bgStop}
}

func parseBgKV(out, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func splitBgLogSection(out string) (header, logTail string) {
	const marker = "---LOG---"
	idx := strings.Index(out, marker)
	if idx < 0 {
		return out, out
	}
	header = out[:idx]
	logTail = strings.TrimPrefix(out[idx+len(marker):], "\n")
	return header, logTail
}

func truncateTailBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}

type aflFuzzerStats struct {
	ExecsDone    int64
	ExecsPerSec  float64
	SavedCrashes int64
	PathsTotal   int64
}

// parseAFLFuzzerStats 从 afl++ fuzzer_stats（或包含其内容的原始文本）解析关键指标。
func parseAFLFuzzerStats(raw string) (aflFuzzerStats, bool) {
	var stats aflFuzzerStats
	found := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch key {
		case "execs_done":
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				stats.ExecsDone = n
				found = true
			}
		case "execs_per_sec":
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				stats.ExecsPerSec = f
				found = true
			}
		case "saved_crashes", "unique_crashes":
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				stats.SavedCrashes = n
				found = true
			}
		case "paths_total":
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				stats.PathsTotal = n
				found = true
			}
		}
	}
	low := strings.ToLower(raw)
	indicated := strings.Contains(low, "fuzzer_stats") || strings.Contains(low, "crashes") || strings.Contains(low, "afl-fuzz")
	return stats, found || indicated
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
