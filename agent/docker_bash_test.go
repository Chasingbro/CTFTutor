package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

func TestReplaceBashToolAndCatastrophicFloor(t *testing.T) {
	dockerBash := NewDockerBash(DockerBashConfig{Container: "ctftutor-bench-worker-99", WorkDir: "/work"}, nil)
	if dockerBash.Name() != "Bash" {
		t.Fatalf("expected tool name Bash, got %q", dockerBash.Name())
	}

	base := actool.DefaultTools()
	replaced := replaceBashTool(base, dockerBash)
	if len(replaced) != len(base) {
		t.Fatalf("expected same tool count %d, got %d", len(base), len(replaced))
	}
	found := false
	for _, tl := range replaced {
		if tl.Name() == "Bash" {
			found = true
			if tl != dockerBash {
				t.Fatalf("expected Bash tool to be replaced by dockerBash")
			}
		}
	}
	if !found {
		t.Fatalf("Bash tool not found in replaced toolset")
	}

	// 验证灾难性命令安全底线正则命中。
	matched := false
	for _, re := range dockerCatastrophicBash {
		if re.MatchString("rm -rf /") {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("expected rm -rf / to match catastrophic floor")
	}

	if !isTransientDockerExecError("Error response from daemon: No such container: ctftutor-bench-worker-1") {
		t.Fatalf("expected No such container to be classified as transient")
	}
	if !isTransientDockerExecError("Error response from daemon: container xxx is not running") {
		t.Fatalf("expected is not running to be classified as transient")
	}
	if isTransientDockerExecError("bash: curl: command not found") {
		t.Fatalf("ordinary command error must not be classified as transient")
	}
}

func bgToolByName(tools []actool.CoreTool, name string) actool.CoreTool {
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	return nil
}

func installFakeRunDockerExec(t *testing.T, fn func(ctx context.Context, args ...string) (string, error)) {
	t.Helper()
	orig := runDockerExec
	runDockerExec = fn
	t.Cleanup(func() { runDockerExec = orig })
}

func TestNewDockerBgTools(t *testing.T) {
	tools := NewDockerBgTools(DockerBashConfig{Container: "ctf-worker", WorkDir: "/work"})
	if len(tools) != 3 {
		t.Fatalf("expected 3 bg tools, got %d", len(tools))
	}
	for _, name := range []string{"bg_run", "bg_status", "bg_stop"} {
		if bgToolByName(tools, name) == nil {
			t.Fatalf("missing tool %q", name)
		}
	}

	bgRun := bgToolByName(tools, "bg_run")
	bgStatus := bgToolByName(tools, "bg_status")

	// 安全底线：灾难性命令在权限阶段即拒绝。
	decision := bgRun.CheckPermissions(context.Background(), json.RawMessage(`{"command":"rm -rf /"}`), permission.Context{})
	if decision.Behavior != permission.Deny {
		t.Fatalf("expected safety floor deny, got %q", decision.Behavior)
	}
	// 非灾难性命令走用户确认。
	decision = bgRun.CheckPermissions(context.Background(), json.RawMessage(`{"command":"echo hi"}`), permission.Context{})
	if decision.Behavior != permission.Ask {
		t.Fatalf("expected ask for bg_run, got %q", decision.Behavior)
	}
	if bgStatus.CheckPermissions(context.Background(), json.RawMessage(`{"job_id":"bg-1"}`), permission.Context{}).Behavior != permission.Allow {
		t.Fatalf("bg_status should be allowed")
	}
	if !bgStatus.IsReadOnly(nil) || !bgStatus.IsConcurrencySafe(nil) {
		t.Fatalf("bg_status should be read-only and concurrency-safe")
	}

	// Run 路径同样拦截安全底线，不触发 docker 调用。
	called := false
	installFakeRunDockerExec(t, func(context.Context, ...string) (string, error) {
		called = true
		return "", errors.New("unexpected docker call")
	})
	res, err := bgRun.Call(context.Background(), json.RawMessage(`{"command":"rm -rf /"}`), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "safety floor") {
		t.Fatalf("expected safety floor error, got %+v", res)
	}
	if called {
		t.Fatalf("safety floor block must not invoke docker")
	}
}

func TestDockerBgRunParamBoundaries(t *testing.T) {
	bgRun := bgToolByName(NewDockerBgTools(DockerBashConfig{Container: "ctf-worker", WorkDir: "/work"}), "bg_run")

	var lastArgs []string
	installFakeRunDockerExec(t, func(_ context.Context, args ...string) (string, error) {
		lastArgs = append([]string(nil), args...)
		if strings.Contains(args[len(args)-1], "__force_limit__") {
			return "BG_LIMIT: alive background jobs=2 (max 2)\n", errors.New("exit status 42")
		}
		return "PID=4321\n", nil
	})

	// command 必填。
	res, err := bgRun.Call(context.Background(), json.RawMessage(`{"command":"   "}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "command is required") {
		t.Fatalf("empty command should fail: res=%+v err=%v", res, err)
	}

	// 未配置容器。
	noContainer := bgToolByName(NewDockerBgTools(DockerBashConfig{WorkDir: "/work"}), "bg_run")
	res, err = noContainer.Call(context.Background(), json.RawMessage(`{"command":"echo hi"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "container is not configured") {
		t.Fatalf("missing container should fail: res=%+v err=%v", res, err)
	}

	// 上限 900：超限被钳制。
	res, err = bgRun.Call(context.Background(), json.RawMessage(`{"command":"echo hi","timeout_sec":5000}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("bg_run failed: res=%+v err=%v", res, err)
	}
	script := lastArgs[len(lastArgs)-1]
	if !strings.Contains(script, "setsid timeout 900 sh -lc") {
		t.Fatalf("timeout should clamp to 900, script=%s", script)
	}
	if !strings.Contains(script, "echo \"$pid\" >") || !strings.Contains(script, ".pid") || !strings.Contains(script, ".meta") {
		t.Fatalf("script should persist pid/meta: %s", script)
	}
	flat := res.Flatten()
	if !strings.Contains(flat, "pid: 4321") || !strings.Contains(flat, "bg_status(job_id=") || !strings.Contains(flat, "/.bg/") {
		t.Fatalf("unexpected bg_run result: %s", flat)
	}
	if len(lastArgs) < 4 || lastArgs[0] != "exec" || lastArgs[1] != "-w" || lastArgs[2] != "/work" {
		t.Fatalf("unexpected docker exec args: %v", lastArgs)
	}
	if !strings.Contains(strings.Join(lastArgs, " "), "ctf-worker") {
		t.Fatalf("container missing from args: %v", lastArgs)
	}

	// 未传 / 负值 timeout 使用默认 600。
	for _, body := range []string{`{"command":"echo hi"}`, `{"command":"echo hi","timeout_sec":-5}`} {
		if _, err := bgRun.Call(context.Background(), json.RawMessage(body), nil); err != nil {
			t.Fatalf("bg_run failed: %v", err)
		}
		script = lastArgs[len(lastArgs)-1]
		if !strings.Contains(script, "setsid timeout 600 sh -lc") {
			t.Fatalf("default timeout should be 600 for %s, script=%s", body, script)
		}
	}

	// 并发上限：脚本检测存活 .pid 数 ≥2 时以 42 退出并报 BG_LIMIT。
	res, err = bgRun.Call(context.Background(), json.RawMessage(`{"command":"__force_limit__"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "BG_LIMIT") {
		t.Fatalf("BG_LIMIT should surface as error: res=%+v err=%v", res, err)
	}
	script = lastArgs[len(lastArgs)-1]
	if !strings.Contains(script, `if [ "$alive" -ge 2 ]`) || !strings.Contains(script, "alive=$((alive+1))") {
		t.Fatalf("bg_run script missing concurrency check: %s", script)
	}
}

func TestDockerBgStatusAndStop(t *testing.T) {
	tools := NewDockerBgTools(DockerBashConfig{Container: "ctf-worker", WorkDir: "/rel"})
	bgStatus := bgToolByName(tools, "bg_status")
	bgStop := bgToolByName(tools, "bg_stop")

	var statusScript, statsScript, stopScript string
	installFakeRunDockerExec(t, func(_ context.Context, args ...string) (string, error) {
		script := args[len(args)-1]
		switch {
		case strings.Contains(script, "---LOG---"):
			statusScript = script
			if strings.Contains(script, "bg-missing") {
				return "JOB_MISSING\n", nil
			}
			return "ALIVE=1\nPID=777\nSTARTED_AT=1700000000\nIS_AFL=1\n---LOG---\n" + strings.Repeat("Z", 5000), nil
		case strings.Contains(script, "-name fuzzer_stats"):
			statsScript = script
			return "execs_done        : 12345\nexecs_per_sec     : 99.5\nsaved_crashes     : 3\npaths_total       : 42\n", nil
		case strings.Contains(script, "kill -TERM -"):
			stopScript = script
			return "STOPPED=777\n", nil
		}
		return "", nil
	})

	// 参数校验：job_id 必填且禁止路径字符。
	for _, body := range []string{`{}`, `{"job_id":""}`, `{"job_id":"../etc"}`, `{"job_id":"a b"}`} {
		res, err := bgStatus.Call(context.Background(), json.RawMessage(body), nil)
		if err != nil || !res.IsError {
			t.Fatalf("invalid status input %s should fail: res=%+v err=%v", body, res, err)
		}
		res, err = bgStop.Call(context.Background(), json.RawMessage(body), nil)
		if err != nil || !res.IsError {
			t.Fatalf("invalid stop input %s should fail: res=%+v err=%v", body, res, err)
		}
	}

	// tail_lines 默认 40 / 上限 120。
	res, err := bgStatus.Call(context.Background(), json.RawMessage(`{"job_id":"bg-job1"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("bg_status failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(statusScript, "tail -n 40") {
		t.Fatalf("default tail should be 40, script=%s", statusScript)
	}
	flat := res.Flatten()
	if !strings.Contains(flat, "state: running") || !strings.Contains(flat, "pid: 777") {
		t.Fatalf("unexpected status result: %s", flat)
	}
	if got := strings.Count(flat, "Z"); got != bgTailByteMax {
		t.Fatalf("log tail bytes = %d, want truncated to %d", got, bgTailByteMax)
	}
	if !strings.Contains(flat, "--- afl summary ---") || !strings.Contains(flat, "execs_done=12345") ||
		!strings.Contains(flat, "saved_crashes=3") || !strings.Contains(flat, "paths_total=42") {
		t.Fatalf("afl summary missing: %s", flat)
	}
	if !strings.Contains(statsScript, "fuzzer_stats") {
		t.Fatalf("stats script should look for fuzzer_stats: %s", statsScript)
	}
	if !strings.Contains(statusScript, "/rel/.bg/bg-job1.pid") {
		t.Fatalf("status script should use configured container workdir: %s", statusScript)
	}

	res, err = bgStatus.Call(context.Background(), json.RawMessage(`{"job_id":"bg-job1","tail_lines":999}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("bg_status failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(statusScript, "tail -n 120") {
		t.Fatalf("tail should clamp to 120, script=%s", statusScript)
	}

	res, err = bgStatus.Call(context.Background(), json.RawMessage(`{"job_id":"bg-missing"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "not found") {
		t.Fatalf("missing job should error: res=%+v err=%v", res, err)
	}

	// bg_status 安全边界：非法 job_id 不得注入 shell。
	res, err = bgStatus.Call(context.Background(), json.RawMessage(`{"job_id":"x;rm -rf /"}`), nil)
	if err != nil || !res.IsError {
		t.Fatalf("shell injection job_id must be rejected: res=%+v err=%v", res, err)
	}

	// bg_stop 按负 PGID TERM → 1s → KILL，并清理 .pid。
	res, err = bgStop.Call(context.Background(), json.RawMessage(`{"job_id":"bg-job1"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("bg_stop failed: res=%+v err=%v", res, err)
	}
	for _, frag := range []string{`kill -TERM -"$pid"`, `kill -KILL -"$pid"`, `sleep 1`, `rm -f "$pidfile"`} {
		if !strings.Contains(stopScript, frag) {
			t.Fatalf("stop script missing %q: %s", frag, stopScript)
		}
	}
	if !strings.Contains(res.Flatten(), "STOPPED=777") {
		t.Fatalf("unexpected stop result: %s", res.Flatten())
	}

	// 缺少 pid 文件时幂等返回提示。
	installFakeRunDockerExec(t, func(context.Context, ...string) (string, error) {
		return "JOB_MISSING\n", nil
	})
	res, err = bgStop.Call(context.Background(), json.RawMessage(`{"job_id":"bg-gone"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("missing job stop should be graceful: res=%+v err=%v", res, err)
	}
}

func TestParseAFLFuzzerStats(t *testing.T) {
	raw := `fuzzer_stats
start_time        : 1700000000
last_update       : 1700000123
execs_done        : 123456
execs_per_sec     : 987.65
saved_crashes     : 4
paths_total       : 77
`
	stats, ok := parseAFLFuzzerStats(raw)
	if !ok {
		t.Fatalf("expected stats parsed")
	}
	if stats.ExecsDone != 123456 || stats.ExecsPerSec != 987.65 || stats.SavedCrashes != 4 || stats.PathsTotal != 77 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	stats, ok = parseAFLFuzzerStats("unique_crashes : 9\n")
	if !ok || stats.SavedCrashes != 9 {
		t.Fatalf("unique_crashes fallback failed: ok=%v stats=%+v", ok, stats)
	}

	// 只有 fuzzer_stats / crashes 目录提示时仍返回结构化摘要（数值为 0）。
	if _, ok := parseAFLFuzzerStats("found crashes directory in out/default"); !ok {
		t.Fatalf("crashes indicator should enable summary")
	}
	if _, ok := parseAFLFuzzerStats("no stats here"); ok {
		t.Fatalf("plain text must not yield stats")
	}
}

func TestFormatDockerBashExitErrCrashSignals(t *testing.T) {
	got139 := formatDockerBashExitErr(errors.New("exit status 139"), "Segmentation fault")
	if !strings.Contains(got139, "SIGSEGV") || !strings.Contains(got139, "Exit error: exit status 139") {
		t.Fatalf("expected SIGSEGV hint + Exit error preserved, got: %s", got139)
	}
	got134 := formatDockerBashExitErr(errors.New("exit status 134"), "Aborted")
	if !strings.Contains(got134, "SIGABRT") {
		t.Fatalf("expected SIGABRT hint, got: %s", got134)
	}
	got1 := formatDockerBashExitErr(errors.New("exit status 1"), "normal fail")
	if strings.Contains(got1, "信号提示") {
		t.Fatalf("unexpected crash signal hint for exit status 1: %s", got1)
	}
}
