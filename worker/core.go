package worker

import (
	"context"
	"iter"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

// LLM 循环核心（计划 2026-11-23 U5 / KTD4）。复用 norma agentcore（与宿主同一 SDK
// 框架），不依赖平台 db：Provider 由 RelayProvider 注入，工具是 guest 本地工具
// （tool.DefaultTools，沙箱内自动批准），不经宿主 AugmentTools/skills/扩展。
// 协作回写（record_fact/complete）由 supervisor 经 CollabClient 程序化完成。

// CoreConfig 是一次意图 LLM 循环的配置。
type CoreConfig struct {
	Provider      llm.Provider
	SystemPrompt  []string
	ContextWindow int // >0 启用 SDK Session compaction（首版禁后台 cold compactor）
	// ExtraTools 追加到默认工具集之后（如 solver 模式的 search_local_kb）；
	// 为空时工具集与既有行为完全一致。
	ExtraTools []tool.CoreTool
	// WorkingDir 是本意图循环的独立工作目录（并发路隔离，避免互写覆盖）。
	WorkingDir string
	// MaxDuration 与 Settlement 透传到 agentcore.Options，用于回合边界优雅收尾。
	MaxDuration time.Duration
	Settlement  *harness.Settlement
}

// CoreResult 是循环收尾结果。Reason 为 SDK 终态原因；不伪报 done（解题终态由探针裁决）。
type CoreResult struct {
	Summary string
	Turns   int
	Reason  string
	Usage   llm.Usage
}

// RunIntent 跑一个意图的完整 LLM—工具循环，drain 事件直到终态。ctx 取消即停止
// 模型请求与工具子进程（agentcore 随 ctx 取消）。db-free，可在 guest 独立运行。
func RunIntent(ctx context.Context, cfg CoreConfig, mandate string) (CoreResult, error) {
	tools := tool.DefaultTools()
	if len(cfg.ExtraTools) > 0 {
		tools = append(tools, cfg.ExtraTools...)
	}
	opts := agentcore.Options{
		Provider:       cfg.Provider,
		SystemPrompt:   cfg.SystemPrompt,
		Tools:          tools,
		PermissionMode: permission.ModeBypass, // guest 沙箱内本地工具自动批准
		WorkingDir:     cfg.WorkingDir,
		MaxDuration:    cfg.MaxDuration,
		Settlement:     cfg.Settlement,
	}
	if cfg.ContextWindow > 0 {
		opts.Compaction = &compaction.Config{ContextWindow: cfg.ContextWindow}
	}
	s := agentcore.NewSession(opts)
	defer s.Close()

	return drainPrompt(s.Prompt(ctx, mandate))
}

// drainPrompt 排空一次 Prompt 事件流并合成结果。流中途产出错误时也要把已收到的
// 文本带出去（hardening C5）：solver 收尾靠 Summary 收割 flag 候选，丢掉已产生的
// 文本等于白跑一轮；调用方仍按返回的 error 判失败，两者互不掩盖。
func drainPrompt(seq iter.Seq2[harness.Event, error]) (CoreResult, error) {
	var res CoreResult
	var text string
	var termErr error
	for ev, err := range seq {
		if err != nil {
			res.Summary = text
			return res, err
		}
		switch ev.Kind {
		case harness.KindText:
			text += ev.Text
		case harness.KindResult:
			if ev.Terminal != nil {
				res.Turns = ev.Terminal.Turns
				res.Reason = string(ev.Terminal.Reason)
				res.Usage = ev.Terminal.Usage
				termErr = ev.Terminal.Err
			}
		}
	}
	res.Summary = text
	return res, termErr
}
