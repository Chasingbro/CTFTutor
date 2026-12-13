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

// kbDefaultDir / kbDefaultCorpusPath 是镜像内嵌技能 playbook 与离线知识库语料的默认位置
// （Dockerfile COPY skills/ 与 kb-corpus/ 到这里）。本机开发均不存在时不注册工具。
const (
	kbDefaultDir        = "/opt/arena/skills"
	kbDefaultCorpusPath = "/opt/arena/kb-corpus/corpus.jsonl"
)

// SearchLocalKBTool 构造仅含 playbook 单源的离线知识检索工具（保持既有签名兼容）。
func SearchLocalKBTool(dir string) tool.CoreTool {
	return SearchLocalKBMultiTool(dir, nil)
}

// SearchLocalKBMultiTool 构造双源离线知识检索工具（M1）：
// 同时检索镜像内嵌 CTF 技能 playbook（engine.SearchSkills）与启动一次性构建的
// 离线知识库内存倒排索引（KBCorpusIndex），结果标注来源（[playbook] / [kb]）。
func SearchLocalKBMultiTool(dir string, corpus *KBCorpusIndex) tool.CoreTool {
	hasPlaybook := false
	if dir != "" {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			hasPlaybook = true
		}
	}
	return tool.Build(tool.Spec{
		Name: "search_local_kb",
		Description: "离线检索镜像内置的 CTF 技能 playbook 与漏洞/渗透知识库（web/pwn/rev/crypto/misc 的解题套路、启发式与工具用法）。" +
			"运行环境没有外网：遇到不熟悉的组件、漏洞类型、内存破坏、加密或逆向手法时，先调本工具查套路，不要假设能联网搜索。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "检索关键词：组件名、CVE 编号、漏洞类型或算法名（如 SSTI / tcache / FSOP / ChaCha20 / UPX）"},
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

			var pbHits []engine.SkillSearchHit
			if hasPlaybook {
				pbHits = engine.SearchSkills(dir, q, limit)
			}
			var kbHits []KBCorpusHit
			if corpus != nil && corpus.Count() > 0 {
				kbHits = corpus.Search(q, limit)
			}
			if len(pbHits) == 0 && len(kbHits) == 0 {
				return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(
					"本地知识库无命中。换更通用的关键词再试一次；仍无命中则按你已有的知识继续。")}}, nil
			}

			// 双源合并：当两路均有命中时交替配额（避免单一来源挤占全部 slot）。
			var b strings.Builder
			total := len(pbHits) + len(kbHits)
			if total > limit {
				total = limit
			}
			fmt.Fprintf(&b, "本地知识库命中 %d 条（playbook=%d, kb=%d）：", total, len(pbHits), len(kbHits))
			emitted := 0
			pi, ki := 0, 0
			for emitted < limit && (pi < len(pbHits) || ki < len(kbHits)) {
				if pi < len(pbHits) {
					h := pbHits[pi]
					pi++
					emitted++
					fmt.Fprintf(&b, "\n- [playbook | %s > %s]\n%s", h.SkillName, h.Heading, h.Snippet)
					if emitted >= limit {
						break
					}
				}
				if ki < len(kbHits) {
					h := kbHits[ki]
					ki++
					emitted++
					fmt.Fprintf(&b, "\n- [kb | %s/%s | %s]\n%s", h.Category, h.Kind, h.Name, h.Snippet)
				}
			}
			return tool.Result{Content: []llm.ContentBlock{llm.TextBlock(b.String())}}, nil
		},
	})
}

// kbToolFor 保持单目录签名兼容。
func kbToolFor(dir string) tool.CoreTool {
	tl, _ := kbToolForSources(dir, "")
	return tl
}

// kbToolForSources 按 playbook 目录与静态语料文件解析可用的知识检索工具：
// 任意一路可用即注册，否则返回 (nil, 0)。返回第二个值为加载的静态语料条目数。
func kbToolForSources(dir, corpusPath string) (tool.CoreTool, int) {
	hasDir := false
	if dir != "" {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			hasDir = true
		}
	}
	var corpus *KBCorpusIndex
	if corpusPath != "" {
		if idx, err := LoadKBCorpus(corpusPath); err == nil && idx.Count() > 0 {
			corpus = idx
		}
	}
	if !hasDir && corpus == nil {
		return nil, 0
	}
	return SearchLocalKBMultiTool(dir, corpus), corpus.Count()
}

// kbSystemHint 是注册了知识检索工具时附加到系统提示词的离线指引。
const kbSystemHint = "The runtime has no internet access. When you meet an unfamiliar component, " +
	"vulnerability pattern, or crypto/reversing technique, call the read-only search_local_kb tool " +
	"to consult the offline CTF playbook and vulnerability knowledge base bundled in this image before guessing."
