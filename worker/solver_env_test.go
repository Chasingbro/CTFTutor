package worker

import (
	"strings"
	"testing"
)

// envMap 把 map 包成 LoadSolverConfig/SolverModeEnabled 需要的 getenv。
func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func fullProxyEnv() map[string]string {
	return map[string]string{
		EnvSolverAPIBase:       "http://solver.local",
		EnvBenchmarkToken:      "secret-token",
		EnvChallengeUniqueCode: "c-06",
		EnvModelProxyURL:       "http://model-proxy.local:8090/v1",
		EnvModelProxyModel:     "proxy-model",
	}
}

func fullBYOKEnv() map[string]string {
	return map[string]string{
		EnvSolverAPIBase:       "http://solver.local",
		EnvBenchmarkToken:      "secret-token",
		EnvChallengeUniqueCode: "c-06",
		EnvLLMAPIKey:           "sk-test-key",
		EnvLLMBaseURL:          "http://llm.local/v1",
		EnvLLMModel:            "byok-model",
	}
}

// 只有 solver 面三件套能触发 solver 模式；单独的 LLM 出口变量不应劫持 stdio/http。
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
}

func TestLoadSolverConfigProxy(t *testing.T) {
	cfg, missing := LoadSolverConfig(envMap(fullProxyEnv()))
	if len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
	if cfg.APIBase != "http://solver.local" || cfg.Token != "secret-token" || cfg.Challenge != "c-06" {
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

// 逐个去掉必需变量：缺失名必须逐字出现在 missing 里（main 据此打印变量名）。
func TestLoadSolverConfigMissingEachRequiredVar(t *testing.T) {
	proxyCases := []string{EnvSolverAPIBase, EnvBenchmarkToken, EnvChallengeUniqueCode, EnvModelProxyURL, EnvModelProxyModel}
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

func containsString(list []string, want string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}
