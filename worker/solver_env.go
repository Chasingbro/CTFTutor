package worker

import (
	"encoding/json"
	"fmt"
	"github.com/Chasingbro/ctftutor/platform/solver"
	"os"
	"strconv"
	"strings"
	"time"
)

// Arena solver 模式的环境契约，按平台渲染的 agent bootstrap（arena-agent/1）校准。
// 平台注入的是 attempt 级事实：题面基址、attempt token 与一份接入文档；不注入题目，
// 一个容器负责整个 attempt 的题单。缺必需项直接退出，不猜默认值。
const (
	// EnvSolverBaseURL 是 solver 面根基址，不含 /openapi/v1（路径由客户端拼）。
	EnvSolverBaseURL = "ARENA_SOLVER_BASE_URL"
	// EnvBenchmarkToken 是 attempt token（请求头名同为 BENCHMARK_TOKEN）；只经进程
	// 环境传递，不落盘不打印。
	EnvBenchmarkToken = "BENCHMARK_TOKEN"
	// EnvSolverTokenAlias 是手册另一处对同一 token 的叫法，仅作兜底读取。
	EnvSolverTokenAlias = "ARENA_SOLVER_TOKEN"
	// EnvChallengeUniqueCode 平台不注入；只有 CTFTutor interactive 模式用它把容器
	// 限制在单题。为空表示处理题单里全部题目。
	EnvChallengeUniqueCode = "ARENA_CHALLENGE_UNIQUE_CODE"

	// 模型出口不由平台注入固定变量：镜像在 Harness 镜像页声明下列变量名，participant
	// 的模型配置按名映射进来。出口①沿用旧名，供自建集群内代理使用。

	// EnvModelProxyURL / EnvModelProxyModel 是出口①：OpenAI 兼容代理。
	EnvModelProxyURL   = "ARENA_MODEL_PROXY_URL"
	EnvModelProxyModel = "ARENA_MODEL_PROXY_MODEL"

	// EnvLLMAPIKey / EnvLLMBaseURL / EnvLLMModel 是出口②：直连 OpenAI 兼容端点。
	// 平台把 ARENA_ 前缀的变量名保留给 sidecar 注入，Harness 镜像页不能声明，所以
	// 正名用 CTFTUTOR_ 前缀；本机自建环境里的 ARENA_LLM_* 旧名仍被识别（见 llmEnvAlias）。
	EnvLLMAPIKey  = "CTFTUTOR_LLM_API_KEY"
	EnvLLMBaseURL = "CTFTUTOR_LLM_BASE_URL"
	EnvLLMModel   = "CTFTUTOR_LLM_MODEL"

	// EnvInteractive 标记「本容器由 CTFTutor 在本机 docker 里起」（interactive 模式）。
	// 与 hosted_agent 的差别只在启动入口，solver 链路完全一致；该标记只用于日志
	// 归因，不改变任何行为，也不是进入 solver 模式的触发条件。
	EnvInteractive = "ARENA_INTERACTIVE"
)

// CTF_WORKER_* 调优变量（hardening 计划 E3）：只影响数值，不参与模式分流
// （沿 ARENA_MODEL_PROXY_* 先例）。
const (
	EnvPreset              = "CTF_WORKER_PRESET"
	EnvStartTimeoutMS      = "CTF_WORKER_START_TIMEOUT_MS"
	EnvRequestTimeoutMS    = "CTF_WORKER_REQUEST_TIMEOUT_MS"
	EnvSubmitCap           = "CTF_WORKER_SUBMIT_CAP"
	EnvSubmitIntervalMS    = "CTF_WORKER_SUBMIT_INTERVAL_MS"
	EnvChallengeDeadlineMS = "CTF_WORKER_CHALLENGE_DEADLINE_MS"
	EnvBootRetries         = "CTF_WORKER_BOOT_RETRIES"
	EnvBootIntervalMS      = "CTF_WORKER_BOOT_INTERVAL_MS"
	EnvBudgetMS            = "CTF_WORKER_BUDGET_MS"
	EnvContextWindow       = "CTF_WORKER_CONTEXT_WINDOW"
	// parallel 计划新增调优变量（均只影响数值，不参与模式分流）。
	EnvConcurrency     = "CTF_WORKER_CONCURRENCY"
	EnvSweepDeadlineMS = "CTF_WORKER_SWEEP_DEADLINE_MS"
	EnvSettlementMS    = "CTF_WORKER_SETTLEMENT_MS"
	EnvTokenBudget     = "CTF_WORKER_TOKEN_BUDGET"
	EnvSweepModel      = "CTF_WORKER_SWEEP_MODEL"
	EnvPoCSubmitCap    = "CTF_WORKER_POC_SUBMIT_CAP"
	// capability-migration 计划新增调优变量（均只影响行为/数值，不参与模式分流）。
	EnvKBCorpus        = "CTF_WORKER_KB_CORPUS"
	EnvStrategyOrder   = "CTF_WORKER_STRATEGY_ORDER"
	EnvStrategyPosture = "CTF_WORKER_STRATEGY_POSTURE"
	EnvRaceForks       = "CTF_WORKER_RACE_FORKS"
)

// 策略姿态合法枚举值（M2）。
const (
	StrategyOrderDefault    = "default"
	StrategyOrderEasyFirst  = "easy_first"
	StrategyOrderHardFirst  = "hard_first"
	StrategyOrderScoreRatio = "score_ratio"

	StrategyPostureBalanced   = "balanced"
	StrategyPostureScoutFirst = "scout_first"
	StrategyPosturePoCFirst   = "poc_first"
)

// RuntimeTuning 是预设缺省 + env 覆盖合成的运行时数值。
type RuntimeTuning struct {
	PresetName            string
	BootRetries           int
	BootInterval          time.Duration
	StartTimeout          time.Duration
	RequestTimeout        time.Duration
	SubmitCap             int
	PoCSubmitCap          int
	SubmitInterval        time.Duration
	ChallengeSoftDeadline time.Duration
	SweepSoftDeadline     time.Duration
	SettlementDuration    time.Duration
	SettlementSet         bool
	Concurrency           int
	Budget                time.Duration
	TokenBudget           int64
	SweepModel            string
	ContextWindow         int
	KBCorpusPath          string
	StrategyOrder         string
	StrategyPosture       string
	RaceForks             int
}

// envMS 读毫秒时长覆盖；未设返回 (0,false,nil)，非法返回带变量名的错误。
func envMS(getenv func(string) string, name string, into *time.Duration) error {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fmt.Errorf("%s 非法: %q", name, v)
	}
	*into = time.Duration(n) * time.Millisecond
	return nil
}

// LoadRuntimeTuning 预设缺省 → env 逐项覆盖；非法值返回带变量名的错误
// （调用方按 exit 2 处理，同既有 CTF_WORKER_CONTEXT_WINDOW 语义）。
func LoadRuntimeTuning(getenv func(string) string) (RuntimeTuning, error) {
	name := strings.TrimSpace(getenv(EnvPreset))
	if name == "" {
		name = solver.CyberArenaPreset.Name
	}
	preset, ok := solver.PresetByName(name)
	if !ok {
		return RuntimeTuning{}, fmt.Errorf("%s 非法: %q（可选 cyber-arena / generic）", EnvPreset, name)
	}
	t := RuntimeTuning{
		PresetName:            preset.Name,
		BootRetries:           3,
		BootInterval:          30 * time.Second,
		StartTimeout:          preset.StartTimeout,
		RequestTimeout:        preset.RequestTimeout,
		SubmitCap:             preset.SubmitCap,
		PoCSubmitCap:          preset.PoCSubmitCap,
		SubmitInterval:        preset.SubmitInterval,
		ChallengeSoftDeadline: preset.ChallengeSoftDeadline,
		SweepSoftDeadline:     preset.SweepSoftDeadline,
		Concurrency:           preset.Concurrency,
		Budget:                preset.DefaultBudget,
		ContextWindow:         preset.ContextWindow,
		StrategyOrder:         StrategyOrderDefault,
		StrategyPosture:       StrategyPostureBalanced,
		RaceForks:             1,
	}
	for _, e := range []struct {
		name string
		into *time.Duration
	}{
		{EnvStartTimeoutMS, &t.StartTimeout},
		{EnvRequestTimeoutMS, &t.RequestTimeout},
		{EnvSubmitIntervalMS, &t.SubmitInterval},
		{EnvChallengeDeadlineMS, &t.ChallengeSoftDeadline},
		{EnvSweepDeadlineMS, &t.SweepSoftDeadline},
		{EnvBudgetMS, &t.Budget},
	} {
		if err := envMS(getenv, e.name, e.into); err != nil {
			return RuntimeTuning{}, err
		}
	}
	if v := strings.TrimSpace(getenv(EnvSettlementMS)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvSettlementMS, v)
		}
		t.SettlementDuration = time.Duration(n) * time.Millisecond
		t.SettlementSet = true
	}
	if v := strings.TrimSpace(getenv(EnvConcurrency)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvConcurrency, v)
		}
		t.Concurrency = n
	}
	if v := strings.TrimSpace(getenv(EnvTokenBudget)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvTokenBudget, v)
		}
		t.TokenBudget = n
	}
	if v := strings.TrimSpace(getenv(EnvSweepModel)); v != "" {
		t.SweepModel = v
	}
	if v := strings.TrimSpace(getenv(EnvPoCSubmitCap)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvPoCSubmitCap, v)
		}
		t.PoCSubmitCap = n
	}
	if v := strings.TrimSpace(getenv(EnvKBCorpus)); v != "" {
		t.KBCorpusPath = v
	}
	if v := strings.TrimSpace(getenv(EnvStrategyOrder)); v != "" {
		switch v {
		case StrategyOrderDefault, StrategyOrderEasyFirst, StrategyOrderHardFirst, StrategyOrderScoreRatio:
			t.StrategyOrder = v
		default:
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q（可选 default/easy_first/hard_first/score_ratio）", EnvStrategyOrder, v)
		}
	}
	if v := strings.TrimSpace(getenv(EnvStrategyPosture)); v != "" {
		switch v {
		case StrategyPostureBalanced, StrategyPostureScoutFirst, StrategyPosturePoCFirst:
			t.StrategyPosture = v
		default:
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q（可选 balanced/scout_first/poc_first）", EnvStrategyPosture, v)
		}
	}
	if v := strings.TrimSpace(getenv(EnvRaceForks)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q（可选 1–3）", EnvRaceForks, v)
		}
		t.RaceForks = n
	}
	if v := strings.TrimSpace(getenv(EnvBootRetries)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvBootRetries, v)
		}
		t.BootRetries = n
	}
	if err := envMS(getenv, EnvBootIntervalMS, &t.BootInterval); err != nil {
		return RuntimeTuning{}, err
	}
	if v := strings.TrimSpace(getenv(EnvSubmitCap)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvSubmitCap, v)
		}
		t.SubmitCap = n
	}
	if v := strings.TrimSpace(getenv(EnvContextWindow)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return RuntimeTuning{}, fmt.Errorf("%s 非法: %q", EnvContextWindow, v)
		}
		t.ContextWindow = n
	}
	return t, nil
}

// scrubEnvVars 是 solver 模式启动后必须从进程环境抹掉的点名变量：worker 已把值
// 装进内存配置，Bash 等子进程继承不到即可防止模型拿到 attempt token 直刷
// 提交或 finish（2026-12-13 CG-50 轨迹实测教训）。
var scrubEnvVars = []string{
	EnvBenchmarkToken,
	EnvSolverTokenAlias,
	EnvLLMAPIKey,
	llmEnvAlias[EnvLLMAPIKey],
	EnvLLMBaseURL,
	llmEnvAlias[EnvLLMBaseURL],
	EnvLLMModel,
	llmEnvAlias[EnvLLMModel],
	EnvSolverBaseURL,
	EnvModelProxyURL,
	EnvModelProxyModel,
	// 平台注入的接入文档也含端点与调用姿势，一并抹掉。
	"CYBER_ARENA_HELP_MARKDOWN",
}

// scrubEnvNamePartials 是通配清洗的名字片段（大小写不敏感包含即抹），
// 兜住不在点名清单里的第三方敏感变量（hardening A1）。
var scrubEnvNamePartials = []string{"TOKEN", "KEY", "SECRET", "PASSWORD"}

// ScrubSolverEnv 从进程环境抹掉 solver 凭据、端点与通配敏感名；只影响本进程
// 及其子进程（意图循环的 Bash 等工具拿净化后的环境）。
func ScrubSolverEnv() {
	for _, k := range scrubEnvVars {
		_ = os.Unsetenv(k)
	}
	for _, kv := range os.Environ() {
		name := kv
		if eq := strings.Index(kv, "="); eq >= 0 {
			name = kv[:eq]
		}
		upper := strings.ToUpper(name)
		for _, partial := range scrubEnvNamePartials {
			if strings.Contains(upper, partial) {
				_ = os.Unsetenv(name)
				break
			}
		}
	}
}


// EnvHandoffFile 是 re-exec 时把敏感变量交给新进程的文件路径变量。值只是一个（读后即删的）
// 路径，不含敏感内容；它只在 solver 模式内部被读取，不参与模式分流。
const EnvHandoffFile = "CTF_WORKER_ENV_FILE"

// scrubbedNames 返回 environ 里应被剥离的变量名集合：点名清单 + 通配敏感名。
func scrubbedNames(environ []string) map[string]bool {
	out := make(map[string]bool, len(scrubEnvVars))
	for _, k := range scrubEnvVars {
		out[k] = true
	}
	for _, kv := range environ {
		name := kv
		if eq := strings.Index(kv, "="); eq >= 0 {
			name = kv[:eq]
		}
		upper := strings.ToUpper(name)
		for _, partial := range scrubEnvNamePartials {
			if strings.Contains(upper, partial) {
				out[name] = true
				break
			}
		}
	}
	return out
}

// SolverSecrets 返回 environ 里会被净化掉的变量 name→value。re-exec 前先落到 handoff
// 文件交给新进程：敏感值因此不会出现在新进程的 /proc/<pid>/environ 里（进程内 unset
// 抹不掉内核保留的原始环境块）。
func SolverSecrets(environ []string) map[string]string {
	names := scrubbedNames(environ)
	out := make(map[string]string, len(names))
	for _, kv := range environ {
		eq := strings.Index(kv, "=")
		if eq < 0 {
			continue
		}
		// 与 SolverExecEnv 对齐：基址留在新进程环境里，不必再走 handoff。
		if name := kv[:eq]; names[name] && name != EnvSolverBaseURL {
			out[name] = kv[eq+1:]
		}
	}
	return out
}

// SolverExecEnv 返回 re-exec 传给新进程的环境：剥离全部敏感变量，但保留
// ARENA_SOLVER_BASE_URL——它不是凭据（契约标注敏感性「否」），且是进入 solver 模式的
// 分流条件之一，剥掉会让新进程落到 http 分支。新进程读完配置后再由 ScrubSolverEnv
// 把它从进程环境抹掉，意图循环的子进程依旧拿不到。
func SolverExecEnv(environ []string) []string {
	names := scrubbedNames(environ)
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name := kv
		if eq := strings.Index(kv, "="); eq >= 0 {
			name = kv[:eq]
		}
		if names[name] && name != EnvSolverBaseURL {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// WriteSolverSecrets 把敏感变量写进 0600 临时文件并返回路径；空 map 不写文件。
func WriteSolverSecrets(secrets map[string]string) (string, error) {
	if len(secrets) == 0 {
		return "", nil
	}
	body, err := json.Marshal(secrets)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "ctftutor-solver-env-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.Write(body); err != nil {
		f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// ReadSolverSecrets 读回 handoff 文件并立即删除，把敏感值在文件系统上的窗口压到
// 「新进程启动到读完」这一段（此时意图循环还没开始）。
func ReadSolverSecrets(path string) (map[string]string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	var out map[string]string
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// llmEnvAlias 是出口②变量的旧名：正名缺失时回退读取，仅用于本机自建环境。
var llmEnvAlias = map[string]string{
	EnvLLMAPIKey:  "ARENA_LLM_API_KEY",
	EnvLLMBaseURL: "ARENA_LLM_BASE_URL",
	EnvLLMModel:   "ARENA_LLM_MODEL",
}

// 模型出口模式。
const (
	ModelModeProxy = "model-proxy" // 出口①：集群内 OpenAI 兼容代理（默认）
	ModelModeBYOK  = "byok"        // 出口②：自带 key 直连外部 LLM
)

// solverTriggerVars 决定二进制是否进入 solver 模式：任意一个非空即进入。
// 模型出口变量不在其中——单独的 ARENA_LLM_* 不应劫持既有的 stdio/http 分支。
var solverTriggerVars = []string{EnvSolverBaseURL, EnvBenchmarkToken, EnvSolverTokenAlias, EnvChallengeUniqueCode}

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
	BaseURL string
	Token   string
	// Challenge 非空时只处理这一题；interactive 模式按任务注入。
	Challenge string
	Model     SolverModel
}

// LoadSolverConfig 读取并校验 solver 模式的环境变量。
//
// 返回的 missing 是缺失（或为空）的必需变量名，按「题面 → 凭据 → 模型出口」
// 顺序排列；非空时配置不完整，调用方应打印这些名字并退出，不补默认值。
// token 以 BENCHMARK_TOKEN 为准，缺失时才读 ARENA_SOLVER_TOKEN。
// 出口选择：① ARENA_MODEL_PROXY_URL 非空即选出口①（缺 MODEL 也只报①的缺失项，
// 不静默回退）；② 否则 ARENA_LLM_API_KEY 非空选出口②；两者皆无则把两组的
// 必需变量都列进 missing。
func LoadSolverConfig(getenv func(string) string) (SolverConfig, []string) {
	get := func(k string) string {
		v := strings.TrimSpace(getenv(k))
		if alias, ok := llmEnvAlias[k]; ok && v == "" {
			v = strings.TrimSpace(getenv(alias))
		}
		return v
	}

	var missing []string
	require := func(k string) string {
		v := get(k)
		if v == "" {
			missing = append(missing, k)
		}
		return v
	}

	cfg := SolverConfig{
		BaseURL:   require(EnvSolverBaseURL),
		Challenge: get(EnvChallengeUniqueCode),
	}
	cfg.Token = get(EnvBenchmarkToken)
	if cfg.Token == "" {
		cfg.Token = get(EnvSolverTokenAlias)
	}
	if cfg.Token == "" {
		missing = append(missing, EnvBenchmarkToken)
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
