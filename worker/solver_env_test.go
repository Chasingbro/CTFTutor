package worker

import (
	"github.com/Chasingbro/ctftutor/platform/solver"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// envMap 把 map 包成 LoadSolverConfig/SolverModeEnabled 需要的 getenv。
func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func fullProxyEnv() map[string]string {
	return map[string]string{
		EnvSolverBaseURL:       "http://solver.local",
		EnvBenchmarkToken:      "secret-token",
		EnvChallengeUniqueCode: "c-06",
		EnvModelProxyURL:       "http://model-proxy.local:8090/v1",
		EnvModelProxyModel:     "proxy-model",
	}
}

func fullBYOKEnv() map[string]string {
	return map[string]string{
		EnvSolverBaseURL:       "http://solver.local",
		EnvBenchmarkToken:      "secret-token",
		EnvChallengeUniqueCode: "c-06",
		EnvLLMAPIKey:           "sk-test-key",
		EnvLLMBaseURL:          "http://llm.local/v1",
		EnvLLMModel:            "byok-model",
	}
}

// 调优装载：预设缺省、改名、覆盖、非法值四路。
var solverCyberStart = solver.CyberArenaPreset.StartTimeout

func TestLoadRuntimeTuning(t *testing.T) {
	// 缺省 = cyber-arena 预设。
	tun, err := LoadRuntimeTuning(envMap(nil))
	if err != nil || tun.PresetName != "cyber-arena" || tun.StartTimeout != solverCyberStart {
		t.Fatalf("default: %v %+v", err, tun)
	}
	if tun.SubmitCap != 8 || tun.ContextWindow != 64000 {
		t.Fatalf("preset values: %+v", tun)
	}
	// generic 预设 + 覆盖。
	tun2, err := LoadRuntimeTuning(envMap(map[string]string{
		EnvPreset:              "generic",
		EnvStartTimeoutMS:      "70000",
		EnvSubmitCap:           "3",
		EnvChallengeDeadlineMS: "900000",
		EnvBudgetMS:            "3600000",
		EnvContextWindow:       "32000",
		EnvBootRetries:         "1",
		EnvBootIntervalMS:      "5",
	}))
	if err != nil || tun2.PresetName != "generic" {
		t.Fatalf("generic: %v %+v", err, tun2)
	}
	if tun2.StartTimeout != 70*1000*1000000 || tun2.SubmitCap != 3 ||
		tun2.ChallengeSoftDeadline != 15*time.Minute || tun2.Budget != time.Hour ||
		tun2.ContextWindow != 32000 || tun2.BootRetries != 1 {
		t.Fatalf("overrides: %+v", tun2)
	}
	// 非法值报变量名。
	if _, err := LoadRuntimeTuning(envMap(map[string]string{EnvSubmitCap: "zero"})); err == nil || !strings.Contains(err.Error(), EnvSubmitCap) {
		t.Fatalf("illegal cap: %v", err)
	}
	if _, err := LoadRuntimeTuning(envMap(map[string]string{EnvPreset: "nope"})); err == nil {
		t.Fatal("unknown preset must error")
	}
}

// 清洗后：凭据与端点都从进程环境消失，Bash 子进程读不到 attempt token。
func TestScrubSolverEnv(t *testing.T) {
	for _, k := range []string{
		EnvBenchmarkToken, EnvSolverTokenAlias,
		EnvLLMAPIKey, llmEnvAlias[EnvLLMAPIKey],
		EnvSolverBaseURL,
		EnvModelProxyURL, "CYBER_ARENA_HELP_MARKDOWN",
		// 通配片段：名字含 TOKEN/KEY/SECRET/PASSWORD 的一并抹。
		"GITHUB_TOKEN", "MY_SECRET_VALUE", "DB_PASSWORD",
	} {
		t.Setenv(k, "leak-"+k)
	}
	ScrubSolverEnv()
	for _, k := range []string{
		EnvBenchmarkToken, EnvSolverTokenAlias,
		EnvLLMAPIKey, llmEnvAlias[EnvLLMAPIKey],
		EnvSolverBaseURL,
		EnvModelProxyURL, "CYBER_ARENA_HELP_MARKDOWN",
		"GITHUB_TOKEN", "MY_SECRET_VALUE", "DB_PASSWORD",
	} {
		if v := os.Getenv(k); v != "" {
			t.Fatalf("%s still set after scrub: %q", k, v)
		}
	}
}

// 只有 solver 面变量能触发 solver 模式；单独的 LLM 出口变量不应劫持 stdio/http。
func TestSolverModeEnabled(t *testing.T) {
	if SolverModeEnabled(envMap(nil)) {
		t.Fatal("empty env must not enable solver mode")
	}
	for _, k := range solverTriggerVars {
		if !SolverModeEnabled(envMap(map[string]string{k: "x"})) {
			t.Fatalf("%s must enable solver mode", k)
		}
	}
	if SolverModeEnabled(envMap(map[string]string{EnvLLMAPIKey: "sk-x", EnvLLMBaseURL: "u", EnvLLMModel: "m"})) {
		t.Fatal("model exit vars alone must not enable solver mode")
	}
	// parallel 新增调优变量同样不得触发 solver 模式分流。
	if SolverModeEnabled(envMap(map[string]string{
		EnvConcurrency:     "3",
		EnvSweepDeadlineMS: "120000",
		EnvSettlementMS:    "60000",
		EnvTokenBudget:     "100000",
		EnvSweepModel:      "deepseek-reasoner",
		EnvPoCSubmitCap:    "15",
		EnvKBCorpus:        "/opt/arena/kb-corpus/corpus.jsonl",
		EnvStrategyOrder:   StrategyOrderScoreRatio,
		EnvStrategyPosture: StrategyPosturePoCFirst,
		EnvRaceForks:       "2",
	})) {
		t.Fatal("parallel/migration tuning vars alone must not enable solver mode")
	}
}

func TestLoadSolverConfigProxy(t *testing.T) {
	cfg, missing := LoadSolverConfig(envMap(fullProxyEnv()))
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	if cfg.BaseURL != "http://solver.local" || cfg.Token != "secret-token" || cfg.Challenge != "c-06" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Model.Mode != ModelModeProxy || cfg.Model.BaseURL != "http://model-proxy.local:8090/v1" || cfg.Model.Model != "proxy-model" {
		t.Fatalf("model = %+v", cfg.Model)
	}
	if cfg.Model.APIKey != "" {
		t.Fatal("proxy exit must not carry an API key")
	}
}

func TestLoadSolverConfigBYOK(t *testing.T) {
	cfg, missing := LoadSolverConfig(envMap(fullBYOKEnv()))
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	if cfg.Model.Mode != ModelModeBYOK || cfg.Model.APIKey != "sk-test-key" || cfg.Model.Model != "byok-model" {
		t.Fatalf("model = %+v", cfg.Model)
	}
}

// 旧名 ARENA_LLM_* 仅作回退：正名与旧名同时存在时以正名为准。
func TestLoadSolverConfigBYOKLegacyAlias(t *testing.T) {
	legacy := map[string]string{
		EnvSolverBaseURL: "http://solver.local", EnvBenchmarkToken: "secret-token",
		"ARENA_LLM_API_KEY": "sk-legacy", "ARENA_LLM_BASE_URL": "http://old/v1", "ARENA_LLM_MODEL": "old-model",
		EnvLLMModel: "new-model",
	}
	cfg, missing := LoadSolverConfig(envMap(legacy))
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	if cfg.Model.Mode != ModelModeBYOK || cfg.Model.APIKey != "sk-legacy" || cfg.Model.BaseURL != "http://old/v1" || cfg.Model.Model != "new-model" {
		t.Fatalf("model = %+v", cfg.Model)
	}
}

// 逐个去掉必需变量：缺失名必须逐字出现在 missing 里（main 据此打印变量名）。
func TestLoadSolverConfigMissingEachRequiredVar(t *testing.T) {
	proxyCases := []string{EnvSolverBaseURL, EnvBenchmarkToken, EnvModelProxyURL, EnvModelProxyModel}
	for _, drop := range proxyCases {
		env := fullProxyEnv()
		delete(env, drop)
		_, missing := LoadSolverConfig(envMap(env))
		if !containsString(missing, drop) {
			t.Fatalf("drop %s: missing = %v", drop, missing)
		}
	}
	byokCases := []string{EnvLLMAPIKey, EnvLLMBaseURL, EnvLLMModel}
	for _, drop := range byokCases {
		env := fullBYOKEnv()
		delete(env, drop)
		_, missing := LoadSolverConfig(envMap(env))
		if !containsString(missing, drop) {
			t.Fatalf("drop %s: missing = %v", drop, missing)
		}
	}
}

// 出口①优先：PROXY_URL 存在就是出口①，缺 MODEL 只报①的缺失项，不静默回退②。
func TestLoadSolverConfigProxyWins(t *testing.T) {
	env := fullBYOKEnv()
	env[EnvModelProxyURL] = "http://model-proxy.local:8090/v1"
	cfg, missing := LoadSolverConfig(envMap(env))
	if cfg.Model.Mode != ModelModeProxy {
		t.Fatalf("mode = %s, want proxy", cfg.Model.Mode)
	}
	if len(missing) != 1 || missing[0] != EnvModelProxyModel {
		t.Fatalf("missing = %v", missing)
	}
}

// 两个出口都没有：两组必需变量都报出来，由部署方择一补齐。
func TestLoadSolverConfigNoModelExit(t *testing.T) {
	env := fullProxyEnv()
	delete(env, EnvModelProxyURL)
	delete(env, EnvModelProxyModel)
	_, missing := LoadSolverConfig(envMap(env))
	for _, want := range []string{EnvModelProxyURL, EnvModelProxyModel, EnvLLMAPIKey, EnvLLMBaseURL, EnvLLMModel} {
		if !containsString(missing, want) {
			t.Fatalf("missing %v must contain %s", missing, want)
		}
	}
}

// 平台只注入基址与 token，不注入题目：题目变量为空是合法配置，表示处理整个题单。
func TestLoadSolverConfigPlatformEnv(t *testing.T) {
	env := fullBYOKEnv()
	delete(env, EnvChallengeUniqueCode)
	cfg, missing := LoadSolverConfig(envMap(env))
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	if cfg.Challenge != "" {
		t.Fatalf("Challenge = %q, want empty", cfg.Challenge)
	}
}

// 手册另一处把同一 token 叫 ARENA_SOLVER_TOKEN：BENCHMARK_TOKEN 缺失时才读它。
func TestLoadSolverConfigTokenAlias(t *testing.T) {
	env := fullBYOKEnv()
	delete(env, EnvBenchmarkToken)
	if _, missing := LoadSolverConfig(envMap(env)); !containsString(missing, EnvBenchmarkToken) {
		t.Fatalf("missing token must be reported: %v", missing)
	}
	env[EnvSolverTokenAlias] = "alias-token"
	cfg, missing := LoadSolverConfig(envMap(env))
	if len(missing) != 0 || cfg.Token != "alias-token" {
		t.Fatalf("cfg.Token = %q missing = %v", cfg.Token, missing)
	}
	env[EnvBenchmarkToken] = "primary-token"
	if cfg, _ := LoadSolverConfig(envMap(env)); cfg.Token != "primary-token" {
		t.Fatalf("BENCHMARK_TOKEN must win, got %q", cfg.Token)
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}

// 只设 CTF_WORKER_* 调优变量不得进入 solver 模式（分流条件不变，hardening E3）。
func TestSolverModeIgnoresWorkerTuningVars(t *testing.T) {
	for _, k := range []string{
		EnvPreset, EnvStartTimeoutMS, EnvRequestTimeoutMS, EnvSubmitCap, EnvSubmitIntervalMS,
		EnvChallengeDeadlineMS, EnvBootRetries, EnvBootIntervalMS, EnvBudgetMS, EnvContextWindow,
	} {
		if SolverModeEnabled(envMap(map[string]string{k: "x"})) {
			t.Fatalf("%s 不得触发 solver 模式", k)
		}
	}
}

// E2：两预设的每个字段与契约表一致，且每项都能被对应 env 覆盖。
func TestRuntimeTuningPresetTable(t *testing.T) {
	cases := []struct {
		preset string
		want   RuntimeTuning
	}{
		{"cyber-arena", RuntimeTuning{
			PresetName: "cyber-arena", BootRetries: 3, BootInterval: 30 * time.Second,
			StartTimeout: 60 * time.Second, RequestTimeout: 15 * time.Second,
			SubmitCap: 8, PoCSubmitCap: 15, SubmitInterval: 10 * time.Second,
			ChallengeSoftDeadline: 18 * time.Minute, SweepSoftDeadline: 35 * time.Minute,
			Concurrency: 3, Budget: 4 * time.Hour, ContextWindow: 64000,
			StrategyOrder: StrategyOrderDefault, StrategyPosture: StrategyPostureBalanced, RaceForks: 1,
		}},
		{"generic", RuntimeTuning{
			PresetName: "generic", BootRetries: 3, BootInterval: 30 * time.Second,
			StartTimeout: 90 * time.Second, RequestTimeout: 30 * time.Second,
			SubmitCap: 5, PoCSubmitCap: 10, SubmitInterval: 15 * time.Second,
			ChallengeSoftDeadline: 18 * time.Minute, SweepSoftDeadline: 30 * time.Minute,
			Concurrency: 2, Budget: 4 * time.Hour, ContextWindow: 64000,
			StrategyOrder: StrategyOrderDefault, StrategyPosture: StrategyPostureBalanced, RaceForks: 1,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.preset, func(t *testing.T) {
			got, err := LoadRuntimeTuning(envMap(map[string]string{EnvPreset: tc.preset}))
			if err != nil {
				t.Fatalf("LoadRuntimeTuning: %v", err)
			}
			if got != tc.want {
				t.Fatalf("tuning = %+v, want %+v", got, tc.want)
			}
		})
	}
	if tun, err := LoadRuntimeTuning(envMap(nil)); err != nil || tun.PresetName != "cyber-arena" {
		t.Fatalf("缺省预设应为 cyber-arena: %+v %v", tun, err)
	}
	overrides := []struct {
		env, val string
		check    func(RuntimeTuning) bool
	}{
		{EnvStartTimeoutMS, "1000", func(t RuntimeTuning) bool { return t.StartTimeout == time.Second }},
		{EnvRequestTimeoutMS, "2000", func(t RuntimeTuning) bool { return t.RequestTimeout == 2 * time.Second }},
		{EnvSubmitCap, "2", func(t RuntimeTuning) bool { return t.SubmitCap == 2 }},
		{EnvSubmitIntervalMS, "3000", func(t RuntimeTuning) bool { return t.SubmitInterval == 3 * time.Second }},
		{EnvChallengeDeadlineMS, "60000", func(t RuntimeTuning) bool { return t.ChallengeSoftDeadline == time.Minute }},
		{EnvBootRetries, "0", func(t RuntimeTuning) bool { return t.BootRetries == 0 }},
		{EnvBootIntervalMS, "4000", func(t RuntimeTuning) bool { return t.BootInterval == 4 * time.Second }},
		{EnvBudgetMS, "5000", func(t RuntimeTuning) bool { return t.Budget == 5 * time.Second }},
		{EnvContextWindow, "8000", func(t RuntimeTuning) bool { return t.ContextWindow == 8000 }},
		{EnvConcurrency, "4", func(t RuntimeTuning) bool { return t.Concurrency == 4 }},
		{EnvSweepDeadlineMS, "120000", func(t RuntimeTuning) bool { return t.SweepSoftDeadline == 2 * time.Minute }},
		{EnvSettlementMS, "0", func(t RuntimeTuning) bool { return t.SettlementSet && t.SettlementDuration == 0 }},
		{EnvSettlementMS, "60000", func(t RuntimeTuning) bool { return t.SettlementSet && t.SettlementDuration == time.Minute }},
		{EnvTokenBudget, "500000", func(t RuntimeTuning) bool { return t.TokenBudget == 500000 }},
		{EnvSweepModel, "deepseek-reasoner", func(t RuntimeTuning) bool { return t.SweepModel == "deepseek-reasoner" }},
		{EnvPoCSubmitCap, "20", func(t RuntimeTuning) bool { return t.PoCSubmitCap == 20 }},
		{EnvKBCorpus, "/tmp/kb.jsonl", func(t RuntimeTuning) bool { return t.KBCorpusPath == "/tmp/kb.jsonl" }},
		{EnvStrategyOrder, StrategyOrderHardFirst, func(t RuntimeTuning) bool { return t.StrategyOrder == StrategyOrderHardFirst }},
		{EnvStrategyPosture, StrategyPosturePoCFirst, func(t RuntimeTuning) bool { return t.StrategyPosture == StrategyPosturePoCFirst }},
		{EnvRaceForks, "3", func(t RuntimeTuning) bool { return t.RaceForks == 3 }},
	}
	for _, ov := range overrides {
		tun, err := LoadRuntimeTuning(envMap(map[string]string{ov.env: ov.val}))
		if err != nil || !ov.check(tun) {
			t.Fatalf("%s=%s 未生效: %+v %v", ov.env, ov.val, tun, err)
		}
	}
}

// /proc 泄露修复：re-exec 环境剥离全部敏感变量，但保留 solver 基址（模式分流条件）。
func TestSolverSecretsAndExecEnv(t *testing.T) {
	environ := []string{
		EnvSolverBaseURL + "=http://solver.local",
		EnvBenchmarkToken + "=secret-token",
		EnvSolverTokenAlias + "=alias-token",
		EnvLLMAPIKey + "=sk-test",
		EnvModelProxyURL + "=http://proxy",
		"CYBER_ARENA_HELP_MARKDOWN=docs",
		"GITHUB_TOKEN=gh",
		"PATH=/usr/bin",
		EnvChallengeUniqueCode + "=c-06",
	}
	secrets := SolverSecrets(environ)
	for _, k := range []string{EnvBenchmarkToken, EnvSolverTokenAlias, EnvLLMAPIKey, EnvModelProxyURL, "CYBER_ARENA_HELP_MARKDOWN", "GITHUB_TOKEN"} {
		if secrets[k] == "" {
			t.Fatalf("敏感变量 %s 未被捕获", k)
		}
	}
	if _, ok := secrets[EnvSolverBaseURL]; ok {
		t.Fatal("solver 基址不是凭据，不进 handoff")
	}
	if _, ok := secrets["PATH"]; ok {
		t.Fatal("PATH 不应被剥离")
	}

	env := SolverExecEnv(environ)
	joined := strings.Join(env, "\n")
	for _, bad := range []string{"secret-token", "alias-token", "sk-test", "http://proxy", "docs", "gh"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("re-exec 环境仍含敏感值 %q: %v", bad, env)
		}
	}
	if !strings.Contains(joined, EnvSolverBaseURL+"=http://solver.local") {
		t.Fatal("re-exec 环境必须保留 solver 基址，否则新进程会落到 http 分支")
	}
	if !strings.Contains(joined, "PATH=/usr/bin") || !strings.Contains(joined, EnvChallengeUniqueCode+"=c-06") {
		t.Fatalf("非敏感变量应保留: %v", env)
	}
}

// handoff 往返：写→读回一致，权限 0600，读后立即删除。
func TestSolverSecretsHandoffRoundTrip(t *testing.T) {
	in := map[string]string{EnvBenchmarkToken: "tok", EnvLLMAPIKey: "sk"}
	path, err := WriteSolverSecrets(in)
	if err != nil || path == "" {
		t.Fatalf("write: %v %q", err, path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	// 权限语义只在 POSIX 上成立（worker 运行时是 Linux 容器）。
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("handoff 权限应为 0600: %v", fi.Mode().Perm())
	}
	out, err := ReadSolverSecrets(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if out[EnvBenchmarkToken] != "tok" || out[EnvLLMAPIKey] != "sk" {
		t.Fatalf("round trip = %v", out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("读后应删除 handoff 文件: %v", err)
	}
	if p, err := WriteSolverSecrets(nil); err != nil || p != "" {
		t.Fatalf("空 secrets 不应写文件: %q %v", p, err)
	}
	if _, err := ReadSolverSecrets(path); err == nil {
		t.Fatal("读已删除的 handoff 必须报错")
	}
}
