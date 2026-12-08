package agent

import (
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
}
