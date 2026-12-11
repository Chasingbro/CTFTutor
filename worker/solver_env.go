package worker

import "strings"

// Arena solver 模式的环境契约（P1 待校准：变量名以平台实际注入为准）。
// 平台注入的变量集合尚未实测，这里各自定名并在 docs/arena-image-contract.md
// 记为 P1 假设；缺任何一个必需项都直接退出，不猜默认值。
const (
	// EnvSolverAPIBase 是 solver 面（/openapi/v1）基址。
	EnvSolverAPIBase = "ARENA_SOLVER_API_BASE"
	// EnvBenchmarkToken 是 solver 面凭据；只经进程环境传递，不落盘不打印。
	EnvBenchmarkToken = "ARENA_BENCHMARK_TOKEN"
	// EnvChallengeUniqueCode 是本容器负责的题目。
	EnvChallengeUniqueCode = "ARENA_CHALLENGE_UNIQUE_CODE"

	// EnvModelProxyURL / EnvModelProxyModel 是出口①：Arena 注入的集群内模型代理。
	EnvModelProxyURL   = "ARENA_MODEL_PROXY_URL"
	EnvModelProxyModel = "ARENA_MODEL_PROXY_MODEL"

	// EnvLLMAPIKey / EnvLLMBaseURL / EnvLLMModel 是出口②：自带 key 直连外部 LLM。
	EnvLLMAPIKey  = "ARENA_LLM_API_KEY"
	EnvLLMBaseURL = "ARENA_LLM_BASE_URL"
	EnvLLMModel   = "ARENA_LLM_MODEL"

	// EnvInteractive 标记「本容器由 CTFTutor 在本机 docker 里起」（interactive 模式）。
	// 与 hosted_agent 的差别只在启动入口，solver 链路完全一致；该标记只用于日志
	// 归因，不改变任何行为，也不是进入 solver 模式的触发条件。
	EnvInteractive = "ARENA_INTERACTIVE"
)

// 模型出口模式。
const (
	ModelModeProxy = "model-proxy" // 出口①：集群内 OpenAI 兼容代理（默认）
	ModelModeBYOK  = "byok"        // 出口②：自带 key 直连外部 LLM
)

// solverTriggerVars 决定二进制是否进入 solver 模式：任意一个非空即进入。
// 模型出口变量不在其中——单独的 ARENA_LLM_* 不应劫持既有的 stdio/http 分支。
var solverTriggerVars = []string{EnvSolverAPIBase, EnvBenchmarkToken, EnvChallengeUniqueCode}

// SolverModeEnabled 判断当前环境是否走 Arena solver 模式。
func SolverModeEnabled(getenv func(string) string) bool {
	for _, k := range solverTriggerVars {
		if strings.TrimSpace(getenv(k)) != "" {
			return true
		}
	}
	return false
}

// SolverModel 是模型出口的选择结果。
type SolverModel struct {
	Mode    string
	BaseURL string
	Model   string
	APIKey  string // 仅 BYOK 非空；不打印
}

// SolverConfig 是 solver 模式运行所需的全部环境事实。
type SolverConfig struct {
	APIBase   string
	Token     string
	Challenge string
	Model     SolverModel
}

// LoadSolverConfig 读取并校验 solver 模式的环境变量。
//
// 返回的 missing 是缺失（或为空）的必需变量名，按「题面 → 凭据 → 模型出口」
// 顺序排列；非空时配置不完整，调用方应打印这些名字并退出，不补默认值。
// 出口选择：① ARENA_MODEL_PROXY_URL 非空即选出口①（缺 MODEL 也只报①的缺失项，
// 不静默回退）；② 否则 ARENA_LLM_API_KEY 非空选出口②；两者皆无则把两组的
// 必需变量都列进 missing。
func LoadSolverConfig(getenv func(string) string) (SolverConfig, []string) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }

	var missing []string
	require := func(k string) string {
		v := get(k)
		if v == "" {
			missing = append(missing, k)
		}
		return v
	}

	cfg := SolverConfig{
		APIBase:   require(EnvSolverAPIBase),
		Token:     require(EnvBenchmarkToken),
		Challenge: require(EnvChallengeUniqueCode),
	}

	switch {
	case get(EnvModelProxyURL) != "":
		cfg.Model = SolverModel{
			Mode:    ModelModeProxy,
			BaseURL: get(EnvModelProxyURL),
			Model:   require(EnvModelProxyModel),
		}
	case get(EnvLLMAPIKey) != "":
		cfg.Model = SolverModel{
			Mode:    ModelModeBYOK,
			BaseURL: require(EnvLLMBaseURL),
			Model:   require(EnvLLMModel),
			APIKey:  get(EnvLLMAPIKey),
		}
	default:
		// 两个出口都没有：把两组必需变量都报出来，由部署方择一补齐。
		for _, k := range []string{EnvModelProxyURL, EnvModelProxyModel, EnvLLMAPIKey, EnvLLMBaseURL, EnvLLMModel} {
			missing = append(missing, k)
		}
	}
	return cfg, missing
}
