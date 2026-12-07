package engine

import "strings"

// StrategySpec 描述一个异构子 Agent 的专精边界与最小工具白名单（D-CIPHER）。
type StrategySpec struct {
	ID            Strategy `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	AllowedTools  []string `json:"allowed_tools"`
	SystemHint    string   `json:"system_hint"`
	DefaultBudget BudgetPolicy
}

var builtinStrategies = map[Strategy]StrategySpec{
	StrategyRecon: {
		ID:          StrategyRecon,
		Name:        "快速侦察 (Recon)",
		Description: "开题前 2-3 轮只读摸底：识别服务指纹、文件类型、保护机制与入口点。",
		AllowedTools: []string{
			"http_probe", "file_info", "strings", "checksec", "read_file", "list_scope",
		},
		SystemHint:    "你是快速侦察子 Agent：只做低成本只读探测，2-3 轮内输出明确的攻击面与漏洞假设，不深挖复杂利用。",
		DefaultBudget: BudgetPolicy{MaxTokens: 30_000, MaxToolCalls: 12, MaxWallTime: 3 * 60_000_000_000, MaxConsecutiveStalls: 3, WarnRatio: 0.75},
	},
	StrategyWeb: {
		ID:          StrategyWeb,
		Name:        "Web 专精",
		Description: "聚焦 Web 注入、SSTI、SSRF、反序列化、鉴权绕过与逻辑漏洞利用。",
		AllowedTools: []string{
			"bash", "python", "http_client", "playwright", "read_file", "write_file", "submit_flag",
		},
		SystemHint:    "你是 Web 安全专精 Agent：优先验证输入点、鉴权边界与源码泄漏，构造可复现的最小 HTTP/Python 利用脚本。",
		DefaultBudget: DefaultBudgetPolicy(),
	},
	StrategyPwnRev: {
		ID:          StrategyPwnRev,
		Name:        "Pwn / 逆向专精",
		Description: "聚焦 ELF/二进制逆向分析、内存破坏、ROP 与 pwntools 自动化利用。",
		AllowedTools: []string{
			"bash", "python", "gdb", "pwntools", "objdump", "readelf", "radare2", "read_file", "write_file", "submit_flag",
		},
		SystemHint:    "你是二进制与逆向专精 Agent：先查架构与保护（checksec/file），定位关键函数与偏移后再写 pwntools 利用脚本。",
		DefaultBudget: DefaultBudgetPolicy(),
	},
	StrategyCrypto: {
		ID:          StrategyCrypto,
		Name:        "密码学专精",
		Description: "聚焦古典密码、RSA/ECC/格规约、流密码与 Z3/SymPy 数学求解。",
		AllowedTools: []string{
			"bash", "python", "sage", "z3", "read_file", "write_file", "submit_flag",
		},
		SystemHint:    "你是密码学专精 Agent：先完整阅读加密脚本提取数学关系，优先用 Python/SymPy/Z3 编写确定性求解脚本，避免盲猜。",
		DefaultBudget: DefaultBudgetPolicy(),
	},
	StrategyMiscForensics: {
		ID:          StrategyMiscForensics,
		Name:        "杂项与取证专精",
		Description: "聚焦流量分析、隐写提取、磁盘/内存取证与编码还原。",
		AllowedTools: []string{
			"bash", "python", "tshark", "binwalk", "exiftool", "strings", "read_file", "write_file", "submit_flag",
		},
		SystemHint:    "你是杂项与取证专精 Agent：先做文件魔数、元数据与分层提取（file/binwalk/tshark），逐步验证中间产物。",
		DefaultBudget: DefaultBudgetPolicy(),
	},
}

// GetStrategySpec 返回指定策略的完整定义。
func GetStrategySpec(s Strategy) (StrategySpec, bool) {
	spec, ok := builtinStrategies[s]
	return spec, ok
}

// ListStrategies 返回所有内置策略定义（固定顺序，供前端与 API 展示）。
func ListStrategies() []StrategySpec {
	order := []Strategy{
		StrategyWeb,
		StrategyPwnRev,
		StrategyCrypto,
		StrategyMiscForensics,
		StrategyRecon,
	}
	out := make([]StrategySpec, 0, len(order))
	for _, id := range order {
		if spec, ok := builtinStrategies[id]; ok {
			out = append(out, spec)
		}
	}
	return out
}

// RouteStrategies 根据题目赛道与并发上限推荐多策略组合。
func RouteStrategies(category string, maxBranches int) []Strategy {
	if maxBranches <= 0 {
		maxBranches = 1
	}
	if maxBranches > MaxRaceBranches {
		maxBranches = MaxRaceBranches
	}

	cat := strings.ToLower(strings.TrimSpace(category))
	var primary Strategy
	var fallback Strategy
	switch cat {
	case "web":
		primary, fallback = StrategyWeb, StrategyRecon
	case "pwn", "rev", "reverse", "binary":
		primary, fallback = StrategyPwnRev, StrategyRecon
	case "crypto", "cryptography":
		primary, fallback = StrategyCrypto, StrategyMiscForensics
	case "misc", "forensics":
		primary, fallback = StrategyMiscForensics, StrategyRecon
	default:
		primary, fallback = StrategyRecon, StrategyWeb
	}

	out := []Strategy{primary}
	if maxBranches >= 2 && fallback != primary {
		out = append(out, fallback)
	}
	if maxBranches >= 3 {
		for _, cand := range []Strategy{StrategyWeb, StrategyMiscForensics, StrategyPwnRev} {
			if len(out) >= maxBranches {
				break
			}
			dup := false
			for _, ex := range out {
				if ex == cand {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, cand)
			}
		}
	}
	return out
}
