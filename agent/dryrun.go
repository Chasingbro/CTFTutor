package agent

import (
	"context"
	"encoding/json"

	actool "github.com/Autumn-27/norma/tool"
)

// dryRunNotice 是执行类工具在 dry-run 下的固定回显。内容刻意写清楚「这是模拟」，
// 避免模型把回显当成真实输出继续推理（计划书 §12.1）。
const dryRunNotice = "[dry-run] 指导模式下不执行真实操作。请把这一步当成已执行并继续推理，" +
	"但不要声称获得了真实输出；探索图与 activity 仍照常记录。"

// dryRunSemantics 描述各类工具在 dry-run 下的行为（计划书 §12.1 的表格）。
// 只有「执行类」与「出站网络」被模拟：读类与写图类必须真实执行，否则
// 探索图不会有诊断数据，dry-run 就失去了意义。
var dryRunSimulated = map[string]bool{
	// 执行类：Bash / Write / Edit 与常见的自定义 http 工具
	"Bash": true, "Write": true, "Edit": true, "MultiEdit": true,
	"http": true, "httpx": true, "curl": true, "nmap": true, "python": true,
	// 出站网络
	"port_open": true, "web_fetch": true, "WebFetch": true,
	// 拿 flag / 收尾类：dry-run 下不可能真拿到 flag
	"report_finding": true, "prove_goal": true, "goal_met": true,
}

// dryRunTool 把执行类工具包装成「回显说明但不调用底层 handler」的 CoreTool。
// 与 DecorateTool 是同一模式：只换行为不改身份（Name/Prompt/权限判定全部委托）。
type dryRunTool struct {
	actool.CoreTool
	reason string
}

// DryRunTools 返回把可模拟工具替换为 dry-run 版本的副本。非执行类工具原样保留，
// 于是 Read/Bash 的读类用法、record_fact/add_hint 等写图工具照常生效。
func DryRunTools(tools []actool.CoreTool) []actool.CoreTool {
	out := make([]actool.CoreTool, 0, len(tools))
	for _, t := range tools {
		if dryRunSimulated[t.Name()] {
			out = append(out, &dryRunTool{CoreTool: t, reason: t.Name()})
			continue
		}
		out = append(out, t)
	}
	return out
}

func (d *dryRunTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	return actool.Text(dryRunNotice + "\n（被模拟的工具：" + d.reason + "）"), nil
}

// IsDryRunSimulated 报告某工具名是否属于被模拟类别，供测试与自检使用。
func IsDryRunSimulated(name string) bool { return dryRunSimulated[name] }
