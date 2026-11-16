package cli

import (
	"slices"
	"testing"
)

func TestParseCommand(t *testing.T) {
	argv, err := ParseCommand("claude -p --output-format stream-json")
	if err != nil || len(argv) != 4 || argv[0] != "claude" {
		t.Fatalf("got %v err=%v", argv, err)
	}
	if _, err := ParseCommand("   "); err == nil {
		t.Fatal("空命令必须报错")
	}
	if _, err := ParseCommand(`echo "a b"`); err == nil {
		t.Fatal("引号参数必须报错")
	}
}

func TestBuildClaudeArgs(t *testing.T) {
	got := BuildClaudeArgs("D:/tmp/cfg.json", true)
	want := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--mcp-config", "D:/tmp/cfg.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if BuildClaudeArgs("c.json", false)[4] != "--mcp-config" {
		t.Fatal("关 bypass 后不应包含 skip-permissions")
	}
}

func TestKnownKind(t *testing.T) {
	for _, k := range []string{"claude-cli", "custom-cli"} {
		if !KnownKind(k) || !IsCLIKind(k) {
			t.Fatalf("%s 应被识别为 CLI 型", k)
		}
	}
	for _, k := range []string{"openai-chat", "anthropic", "http-template", "pi-cli", ""} {
		if KnownKind(k) {
			t.Fatalf("%s 不应被识别为 CLI 型", k)
		}
	}
}
