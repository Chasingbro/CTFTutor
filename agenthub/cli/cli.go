// Package cli 构造与管理本机 CLI 智能体（claude / 自定义命令）的 argv。
//
// 纪律：本包不做 flag 裁决；凭据、会话令牌不进日志、不进 argv。
// argv 由空格分词直构（不经 shell），prompt 走 stdin，避免引号与转义面。
package cli

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agenthub"
)

// KnownKind 判断是否 CLI 型智能体。
func KnownKind(kind string) bool {
	return kind == agenthub.KindClaudeCLI || kind == agenthub.KindPiCLI || kind == agenthub.KindCustomCLI
}

// IsCLIKind 与 KnownKind 同义，保留两个名字以贴近计划与调用点语义。
func IsCLIKind(kind string) bool { return KnownKind(kind) }

// RuntimeKindFor 把连接型别映射为会话的运行协议标识；空值表示未声明协议，
// 此类连接不允许进入无人值守评测，但保留人工派题的既有能力。
func RuntimeKindFor(adapterKind string) string {
	switch adapterKind {
	case agenthub.KindClaudeCLI:
		return "claude"
	case agenthub.KindPiCLI:
		return "pi"
	case agenthub.KindCustomCLI:
		return "custom"
	}
	return ""
}

// EvaluableRuntime 报告该协议能否进入无人值守评测：只接受已经过真机验收的解析器。
func EvaluableRuntime(runtime string) bool {
	return runtime == "claude" || runtime == "pi"
}

// ParseCommand 把连接上登记的 command 模板拆成 argv；不支持引号参数。
func ParseCommand(cmd string) ([]string, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return nil, errors.New("command 不能为空")
	}
	if strings.ContainsAny(cmd, "\"'") {
		return nil, errors.New("command 不支持引号参数（空格分词、argv 直构）")
	}
	return strings.Fields(cmd), nil
}

// BuildClaudeArgs 生成 headless claude 的 argv：prompt 由调用方经 stdin 灌入。
func BuildClaudeArgs(mcpConfigPath string, bypass bool) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if bypass {
		args = append(args, "--dangerously-skip-permissions")
	}
	return append(args, "--mcp-config", mcpConfigPath)
}

// RunSelfTest 探活：spawn 一次并把固定短提示喂给 stdin，退出码 0 即通过。
// 真机（claude）验收在 Task 15，单测只覆盖 argv 构造。
func RunSelfTest(ctx context.Context, argv []string, timeout time.Duration) error {
	if len(argv) == 0 {
		return errors.New("argv 不能为空")
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("reply with exactly: ok")
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return errors.New("探活失败: " + err.Error() + " " + msg)
	}
	return nil
}
