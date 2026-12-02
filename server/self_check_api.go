package server

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SelfCheckGuide 是版本化静态安装/启动指南（只含命令模板与占位符，绝不含真实密钥或用户路径）。
type SelfCheckGuide struct {
	Title   string   `json:"title"`
	Steps   []string `json:"steps"`
	Command string   `json:"command,omitempty"`
	DocPath string   `json:"doc_path,omitempty"`
}

// SelfCheckItem 表示服务自检页面的单项检测结果。
type SelfCheckItem struct {
	ID          string          `json:"id"`
	Category    string          `json:"category"` // core | llm | agent | execution | infra
	Name        string          `json:"name"`
	Status      string          `json:"status"` // ok | warn | error
	Optional    bool            `json:"optional,omitempty"`
	Summary     string          `json:"summary"`
	Detail      string          `json:"detail,omitempty"`
	ActionLabel string          `json:"action_label,omitempty"`
	ActionURL   string          `json:"action_url,omitempty"`
	SetupGuide  *SelfCheckGuide `json:"setup_guide,omitempty"`
}

// GET /api/system/self-check — 汇总数据库、LLM 引擎、Agent 平台/CLI、可选隔离执行器、
// Skills 与基础设施状态。
func (s *Server) systemSelfCheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := viewerFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}

	items := make([]SelfCheckItem, 0, 8)
	now := time.Now().UTC().Format(time.RFC3339)

	// 1. PostgreSQL 数据库
	dbItem := SelfCheckItem{ID: "database", Category: "core", Name: "PostgreSQL 数据库"}
	if s.m == nil || s.m.pg == nil {
		dbItem.Status = "error"
		dbItem.Summary = "数据库未初始化"
	} else {
		t0 := time.Now()
		var n int
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM tasks`).Scan(&n); err != nil {
			dbItem.Status = "error"
			dbItem.Summary = "数据库连接异常"
			dbItem.Detail = err.Error()
		} else {
			dbItem.Status = "ok"
			dbItem.Summary = fmt.Sprintf("连接正常（%dms · 共 %d 条任务）", time.Since(t0).Milliseconds(), n)
		}
	}
	items = append(items, dbItem)

	// 2. LLM 模型配置与内置引擎状态（复用权威 db.ListProfiles / db.ActiveProfile / engine.Ready）
	llmItem := SelfCheckItem{
		ID: "llm_engine", Category: "llm", Name: "LLM 引擎与模型配置",
		ActionLabel: "配置模型 (LLM)", ActionURL: "/system/llm",
	}
	if s.m != nil && s.m.pg != nil {
		profiles, listErr := s.m.pg.ListProfiles()
		active, actErr := s.m.pg.ActiveProfile()
		if listErr != nil || actErr != nil {
			llmItem.Status = "error"
			llmItem.Summary = "读取 LLM 配置失败（无法判定）"
			if listErr != nil {
				llmItem.Detail = listErr.Error()
			} else {
				llmItem.Detail = actErr.Error()
			}
		} else if active != nil {
			llmItem.Status = "ok"
			llmItem.Summary = fmt.Sprintf("已激活默认模型：%s（%s / %s）", active.Name, active.Format, active.Model)
			llmItem.Detail = fmt.Sprintf("共配置 %d 个模型 Profile，内置解题引擎就绪。", len(profiles))
		} else if s.engine != nil && s.engine.Ready() {
			llmItem.Status = "ok"
			llmItem.Summary = "已通过环境变量/全局引擎就绪"
			if len(profiles) > 0 {
				llmItem.Detail = fmt.Sprintf("另有 %d 个未设为默认的数据库 Profile。", len(profiles))
			}
		} else if len(profiles) > 0 {
			llmItem.Status = "warn"
			llmItem.Summary = fmt.Sprintf("已有 %d 个模型 Profile，但尚未设为默认", len(profiles))
			llmItem.Detail = "请前往「模型配置 (LLM)」将其中一个可用配置设为默认，内置引擎即可立即生效。"
		} else {
			llmItem.Status = "error"
			llmItem.Summary = "未配置任何 LLM Profile（内置引擎处于 idle 状态）"
			llmItem.Detail = "未配置模型时，内置解题引擎不会启动。请前往「模型配置 (LLM)」添加 DeepSeek / OpenAI / Anthropic 模型并设为默认。"
		}
	}
	items = append(items, llmItem)

	// 3. Agent 平台枢纽与连接
	hubItem := SelfCheckItem{
		ID: "agent_hub", Category: "agent", Name: "Agent 平台枢纽与连接",
		ActionLabel: "管理智能体连接", ActionURL: "/ctf/agent-hub",
	}
	if !s.agentHubEnabled() {
		hubItem.Status = "warn"
		hubItem.Summary = "Agent 平台枢纽已被显式关闭"
		hubItem.Detail = "已设置 CTF_AGENT_HUB_ENABLED=0 或 agent_platforms.enabled=0，外部智能体派题不可用。"
	} else if s.m != nil && s.m.pg != nil {
		conns, err := s.m.pg.ListAgentConnections(0)
		if err != nil {
			hubItem.Status = "error"
			hubItem.Summary = "读取智能体连接失败"
			hubItem.Detail = err.Error()
		} else if len(conns) == 0 {
			hubItem.Status = "warn"
			hubItem.Summary = "枢纽已开启，但尚未配置任何智能体连接"
			hubItem.Detail = "如需使用 Claude CLI / Pi CLI / OpenAI 兼容接口解题，请先新增并在连接卡片运行「深度自检」。"
		} else {
			cliCount, apiCount, okCount := 0, 0, 0
			for _, c := range conns {
				if c.Status == "ok" {
					okCount++
				}
				if strings.HasSuffix(c.AdapterKind, "-cli") || c.AdapterKind == "custom-cli" {
					cliCount++
				} else {
					apiCount++
				}
			}
			hubItem.Status = "ok"
			hubItem.Summary = fmt.Sprintf("已开启 · %d 个连接（%d CLI / %d API，%d 已验证）", len(conns), cliCount, apiCount, okCount)
			if apiCount > 0 && cliCount == 0 {
				hubItem.Status = "warn"
				hubItem.Detail = "注意：openai-chat / anthropic 等 API 连接为对话式接口，不会自动在本地循环执行命令。"
			}
		}
	}
	items = append(items, hubItem)

	// 4. 本机 CLI 工具可用性（claude / pi）
	cliItem := SelfCheckItem{
		ID: "local_cli", Category: "agent", Name: "本机 CLI 可执行文件检测",
		ActionLabel: "智能体深度自检", ActionURL: "/ctf/agent-hub",
	}
	foundCLI := []string{}
	missingCLI := []string{}
	for _, bin := range []string{"claude", "pi"} {
		if p, err := exec.LookPath(bin); err == nil && p != "" {
			foundCLI = append(foundCLI, bin)
		} else {
			missingCLI = append(missingCLI, bin)
		}
	}
	if len(foundCLI) > 0 {
		cliItem.Status = "ok"
		cliItem.Summary = "已检测到 CLI 程序：" + strings.Join(foundCLI, ", ")
		cliItem.Detail = "程序存在不代表已完成登录认证；请在「智能体」页面对单个连接运行「深度自检」。"
		if len(missingCLI) > 0 {
			cliItem.Detail += " 未在 PATH 中找到：" + strings.Join(missingCLI, ", ") + "。"
		}
	} else {
		cliItem.Status = "ok"
		cliItem.Optional = true
		cliItem.Summary = "未安装可选本机 CLI（claude / pi）"
		cliItem.Detail = "不影响使用内置 LLM 引擎解题；如需 direct_cli，请安装对应 CLI 并确保在 PATH 中可见。"
	}
	items = append(items, cliItem)

	// 5. 隔离执行器（可选高级服务，按需安装与启用；从未登记时不拉低总体健康度）
	execGuide := &SelfCheckGuide{
		Title: "按需安装与启动隔离执行器（ctftutor-executor）",
		Steps: []string{
			"1. 准备 Docker 或 Hyper-V 运行环境，并确认策略文件 deploy/executor/ 已就绪。",
			"2. 编译执行器二进制：go build -o ctftutor-executor ./cmd/ctftutor-executor",
			"3. 在平台「智能体」页签生成一次性配对码，然后以非特权平台参数启动执行器进程（切勿将真实密钥写入命令行历史，改用配置文件或环境变量注入）。",
			"4. 启动并心跳上线后，派题面板中的「协作隔离（planner_worker）」将自动解锁。",
		},
		Command: "go build -o ctftutor-executor ./cmd/ctftutor-executor && ./ctftutor-executor --server http://127.0.0.1:<HTTP_PORT> --config <EXECUTOR_CONFIG_PATH>",
		DocPath: "deploy/executor/ · docs/deploy.md",
	}
	execItem := SelfCheckItem{
		ID: "executors", Category: "execution", Name: "隔离执行器（可选高级服务 · planner_worker）",
		ActionLabel: "智能体与连接器", ActionURL: "/ctf/agent-hub",
		SetupGuide: execGuide,
	}
	if s.m != nil && s.m.pg != nil {
		var onlineCount, totalCount int
		err := s.m.pg.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE status='online' AND last_seen_at > now() - interval '60 seconds') FROM agent_connectors`).Scan(&totalCount, &onlineCount)
		if err != nil {
			execItem.Status = "error"
			execItem.Summary = "查询执行器状态失败"
			execItem.Detail = err.Error()
		} else if onlineCount > 0 {
			execItem.Status = "ok"
			execItem.Summary = fmt.Sprintf("%d 台隔离执行器在线（共登记 %d 台）", onlineCount, totalCount)
		} else if totalCount == 0 {
			execItem.Status = "ok"
			execItem.Optional = true
			execItem.Summary = "未启用（按需安装的高级服务，不影响内置 LLM 与本机 CLI）"
			execItem.Detail = "仅当需要容器/VM 强隔离的 planner_worker 协作模式时才需部署；展开下方指南可按需启动。"
		} else {
			execItem.Status = "warn"
			execItem.Optional = true
			execItem.Summary = fmt.Sprintf("已登记 %d 台执行器，但当前全部离线", totalCount)
			execItem.Detail = "需要隔离执行的任务将被阻断（不会静默回退宿主）；请重启执行器或改用内置 LLM / 本机 CLI。"
		}
	}
	items = append(items, execItem)

	// 6. 活跃会话与租约占用排查
	leaseItem := SelfCheckItem{
		ID: "active_sessions", Category: "execution", Name: "在跑任务与会话租约",
		ActionLabel: "查看题库与任务", ActionURL: "/ctf/challenges",
	}
	if s.m != nil && s.m.pg != nil {
		var openSessions int
		_ = s.m.pg.QueryRow(`SELECT COUNT(*) FROM agent_sessions WHERE status IN ('open','awaiting_reply')`).Scan(&openSessions)
		if openSessions > 0 {
			leaseItem.Status = "ok"
			leaseItem.Summary = fmt.Sprintf("当前有 %d 个活跃 Agent 会话", openSessions)
			leaseItem.Detail = "同一题目仅允许一个活跃执行会话；若派发新任务提示互斥，请在题目「执行」页先终止旧会话。"
		} else {
			leaseItem.Status = "ok"
			leaseItem.Summary = "当前无挂起或占用租约的活跃会话"
		}
	}
	items = append(items, leaseItem)

	// 7. Skills 目录加载
	skillItem := SelfCheckItem{
		ID: "skills", Category: "infra", Name: "CTF 赛道与图谱 Skill 库",
		ActionLabel: "管理技能 (Skill)", ActionURL: "/system/skills",
	}
	skillDir := s.skillDir
	if skillDir == "" {
		skillDir = "skills"
	}
	entries, err := os.ReadDir(skillDir)
	if err != nil {
		skillItem.Status = "warn"
		skillItem.Summary = "未能读取 skills 目录"
		skillItem.Detail = err.Error()
	} else {
		count := 0
		hasIntel := false
		for _, e := range entries {
			if e.IsDir() {
				if _, serr := os.Stat(filepath.Join(skillDir, e.Name(), "SKILL.md")); serr == nil {
					count++
					if e.Name() == "ctf-intel-graph" {
						hasIntel = true
					}
				}
			}
		}
		skillItem.Status = "ok"
		skillItem.Summary = fmt.Sprintf("已加载 %d 个 Skill（情报图谱 Skill：%s）", count, map[bool]string{true: "就绪", false: "缺失"}[hasIntel])
	}
	items = append(items, skillItem)

	// 8. 平台接入 / 流量代理
	infraItem := SelfCheckItem{
		ID: "platform_infra", Category: "infra", Name: "平台接入与入站 MCP",
		ActionLabel: "平台接入", ActionURL: "/ctf/platform",
	}
	platOn := s.platformEnabled()
	mcpOn := platformSwitch("CTF_MCP_INBOUND_ENABLED", "mcp.inbound_enabled", s.m.pg)
	infraItem.Status = "ok"
	infraItem.Optional = !platOn
	infraItem.Summary = fmt.Sprintf("平台接入:%s · 入站 MCP:%s", onOff(platOn), onOff(mcpOn))
	if !platOn {
		infraItem.Detail = "按需启用：如需对接外部 CTFd / GZCTF 平台拉题，可在「平台接入」或系统配置开启 platform.enabled。"
	}
	items = append(items, infraItem)

	overall := "ok"
	counts := map[string]int{"ok": 0, "warn": 0, "error": 0, "optional": 0}
	for _, it := range items {
		if it.Optional && it.Status == "ok" {
			counts["optional"]++
			continue
		}
		counts[it.Status]++
		if it.Status == "error" {
			overall = "error"
		} else if it.Status == "warn" && overall == "ok" {
			overall = "warn"
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"checked_at": now,
		"overall":    overall,
		"counts":     counts,
		"items":      items,
	})
}

func onOff(v bool) string {
	if v {
		return "开"
	}
	return "关"
}
