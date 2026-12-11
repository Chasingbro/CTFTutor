package worker

import (
	"fmt"
	"net/http"

	"github.com/Autumn-27/norma/llm"
)

// proxyPlaceholderKey 是走集群内 model-proxy 时的请求凭据占位：代理不做鉴权，
// 但显式给一个非空值可以阻止 norma 适配器回退读宿主 OPENAI_API_KEY，
// 避免把外部 key 带到集群代理上。它不是秘密。
const proxyPlaceholderKey = "arena-model-proxy"

// NewSolverProvider 按出口模式构造模型 provider。
//
// 两种出口都复用 norma 的 OpenAI 兼容适配器（chat completions），不改 llm 内核：
//   - 出口① model-proxy：Arena 注入的集群内代理，默认出口；协议按 OpenAI 兼容
//     处理（P1 假设，计划 §3.7）。
//   - 出口② BYOK：自带 key 直连外部 LLM API。
//
// hc 为 nil 时用适配器默认客户端（继承 *_PROXY 环境变量）；测试注入 httptest 客户端。
func NewSolverProvider(m SolverModel, hc *http.Client) (llm.Provider, error) {
	cfg := llm.Config{
		Format:     llm.FormatOpenAI,
		BaseURL:    m.BaseURL,
		Model:      m.Model,
		HTTPClient: hc,
	}
	switch m.Mode {
	case ModelModeProxy:
		cfg.APIKey = proxyPlaceholderKey
	case ModelModeBYOK:
		if m.APIKey == "" {
			return nil, fmt.Errorf("solver: BYOK 出口缺少 API key")
		}
		cfg.APIKey = m.APIKey
	default:
		return nil, fmt.Errorf("solver: 未知模型出口模式 %q", m.Mode)
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return nil, fmt.Errorf("solver: 模型出口缺少 base url 或 model")
	}
	return llm.NewProvider(cfg)
}
