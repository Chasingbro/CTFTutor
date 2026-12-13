package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/engine"
)

// kbDefaultDir 是镜像内嵌技能 playbook 的默认位置（Dockerfile COPY skills/
// 到这里）。本机开发没有该目录时不注册工具，行为与现状一致。
const kbDefaultDir = "/opt/arena/skills"

// SearchLocalKBTool 构造 solver 模式的离线知识检索工具：只读、确定性、零外网，
// 复用 engine.SearchSkills 扫描镜像内嵌的 CTF 技能 playbook（skills/*/SKILL.md）。
// 与本地平台 server 侧的同名工具同源，但只含 playbook 片段一路来源（worker
// 没有数据库）。
func SearchLocalKBTool(dir string) tool.CoreTool {
	return tool.Build(tool.Spec{
		Name: "search_local_kb",
		Description: "离线检索镜像内置的 CTF 技能 playbook（web/pwn/rev/crypto/forensics/misc 的解题套路与工具用法）。" +
			"运行环境没有外网：遇到不熟悉的组件、漏洞类型、加密或逆向手法时，先调本工具查套路，不要假设能联网搜索。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "检索关键词：组件名、CVE 编号、漏洞类型或算法名（如 SSTI / ROP / ChaCha20 / UPX）"},
				"limit": map[string]any{"type": "integer", "description": "最多返回条数，默认 8，上限 20"},
			},
			"required": []any{"query"},
		},
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			q := strings.TrimSpace(a.Query)
			if q == "" {
				return tool.Errorf("query 不能为空"), nil
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 8
			}
			if limit > 20 {
				limit = 20
			}
			hits := engine.SearchSkills(dir, q, limit)
			if len(hits) == 0 {
				return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(
					"本地 playbook 无命中。换更通用的关键词再试一次；仍无命中则按你已有的知识继续。")}}, nil
			}
			var b strings.Builder
			b.WriteString("本地 playbook 命中 ")
			fmt.Fprintf(&b, "%d 条：", len(hits))
			for _, h := range hits {
				b.WriteString("\n- [")
				b.WriteString(h.SkillName)
				b.WriteString(" > ")
				b.WriteString(h.Heading)
				b.WriteString("]\n")
				b.WriteString(h.Snippet)
			}
			return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(b.String())}}, nil
		},
	})
}

// kbToolFor 按目录解析可用的知识检索工具：目录存在且可读才注册，
// 否则返回 nil（solver 行为与无该能力时完全一致）。
func kbToolFor(dir string) tool.CoreTool {
	if dir == "" {
		return nil
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	return SearchLocalKBTool(dir)
}

// kbSystemHint 是注册了知识检索工具时附加到系统提示词的离线指引。
const kbSystemHint = "The runtime has no internet access. When you meet an unfamiliar component, " +
	"vulnerability pattern, or crypto/reversing technique, call the read-only search_local_kb tool " +
	"to consult the offline CTF playbook bundled in this image before guessing."
