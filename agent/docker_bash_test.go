package agent

import (
	"errors"
	"strings"
	"testing"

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
