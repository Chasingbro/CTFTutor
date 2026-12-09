package agent

import "strings"

// WorkerStrategy defines a built-in heterogeneous strategy template for fused
// multi-route racing on the unified Engine.
type WorkerStrategy struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Description  string `json:"description"`
	PromptBlock  string `json:"-"`
	DefaultTurns int    `json:"default_turns"`
}

var builtinStrategies = []WorkerStrategy{
	{
		Key:          "hypothesis_first",
		Label:        "假设快攻",
		Description:  "快速提出高概率假设并用最小 PoC 验证，适合常规 Web/配置/弱口令/已知 CVE 速通。",
		DefaultTurns: 20,
		PromptBlock: `

【分支策略：假设快攻 (hypothesis_first)】
- 你是本赛马组的「假设驱动快攻」分支：优先基于已有 L1 线索和常见高危漏洞模式，迅速提出最直接的攻击假设并用最小命令验证。
- 不要在全量源码审计上耗时过久；每次测试必须有明确可区分的真假信号。
- 一旦验证某假设成立或证伪，立刻用 record_fact 写回（state=confirmed 或 dismissed），让同题兄弟分支共享事实、避免重复踩坑。`,
	},
	{
		Key:          "deep_analysis",
		Label:        "源码/二进制深挖",
		Description:  "系统化审计源码、逆向二进制、分析鉴权/内存布局与逻辑链，适合中难题与 Pwn/Rev/Crypto。",
		DefaultTurns: 30,
		PromptBlock: `

【分支策略：源码/二进制深挖 (deep_analysis)】
- 你是本赛马组的「深度审计」分支：不要盲目发包猜测，优先下载/读取源码、反编译二进制、检查路由表、鉴权逻辑、危险函数与内存边界。
- 先完整理清数据流或内存布局，写下精准 exploit 脚本一次打通。
- 把确认的组件版本、关键路由、保护机制和精确漏洞点及时通过 record_fact（state=confirmed）写回黑板，供全题共享。`,
	},
	{
		Key:          "waf_protocol",
		Label:        "WAF绕过/协议Fuzz",
		Description:  "专攻边界输入、编码混淆、WAF 绕过、非标准 HTTP/TCP 协议与隐蔽接口探测。",
		DefaultTurns: 24,
		PromptBlock: `

【分支策略：WAF绕过/协议Fuzz (waf_protocol)】
- 你是本赛马组的「边界绕过与协议探测」分支：重点检查输入过滤、WAF 拦截特征、编码差异（UTF-16/分块/大小写/双写/注释空格）、隐藏参数、Header 注入与非标准协议字段。
- 若遇到 403/WAF/拦截，先用最小探测样本定位过滤规则，再构造绕过载荷。
- 将已证实的拦截规则与绕过手法及时通过 record_fact 写回黑板。`,
	},
	{
		Key:          "scout_recon",
		Label:        "L1 侦察底座",
		Description:  "短预算横向摸底端口、服务指纹、目录/路由与附件，产出已证实线索供后续赛马分支共享。",
		DefaultTurns: 8,
		PromptBlock: `

【分支策略：L1 侦察底座 (scout_recon)】
- 你是本目标的「L1 侦察兵」：你的唯一目标是快速摸清攻击面并产出高质量的已证实线索（confirmed facts），不要陷入单一漏洞的深度利用！
- 必须快速查明并 record_fact：开放端口与协议、服务/框架与精确版本、首页/关键 API 路由、附件/源码获取情况、鉴权方式与明显 WAF/防护特征。
- 在 5~8 轮内完成摸底并用 record_fact 汇报后立即收尾，后续将由多路异构赛马分支基于你的线索分叉攻克。`,
	},
}

var strategyByKey = func() map[string]WorkerStrategy {
	m := make(map[string]WorkerStrategy, len(builtinStrategies))
	for _, s := range builtinStrategies {
		m[s.Key] = s
	}
	return m
}()

// ListWorkerStrategies returns all built-in strategy definitions for UI/API.
func ListWorkerStrategies() []WorkerStrategy {
	out := make([]WorkerStrategy, len(builtinStrategies))
	copy(out, builtinStrategies)
	return out
}

// StrategyPromptBlock returns the strategy prompt block for a strategy key (empty for default/unknown).
func StrategyPromptBlock(key string) string {
	key = strings.TrimSpace(strings.ToLower(key))
	if s, ok := strategyByKey[key]; ok {
		return s.PromptBlock
	}
	return ""
}

// NormalizeStrategy normalizes an input strategy key to a known key or "hypothesis_first".
func NormalizeStrategy(key string) string {
	key = strings.TrimSpace(strings.ToLower(key))
	if _, ok := strategyByKey[key]; ok {
		return key
	}
	switch key {
	case "tool_heavy", "systematic", "source_audit":
		return "deep_analysis"
	case "bypass", "fuzz", "protocol":
		return "waf_protocol"
	case "scout", "recon":
		return "scout_recon"
	default:
		return "hypothesis_first"
	}
}
