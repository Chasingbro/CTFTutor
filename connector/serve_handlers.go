package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// 连接器 serve 的命令处理（计划 2026-11-20 U3）。
//
// 控制通道只负责「领取 + ack」：命令处理成功才 ack，失败不 ack，平台会重投；
// 因此每个处理分支必须自身幂等（发现上报按 (connector_id, client_key) upsert）。
// 运行生命周期命令（cancel_run 等）属于 U5，这里明确返回 ErrCommandUnsupported，
// 不假装处理过——ack 一条没执行的命令等于对平台撒谎。

// DiscoveryRunner 产出本机发现结果。生产实现是 DiscoverClients(DefaultDiscoveryEnv())；
// 测试注入假安装，绝不启动真实 CLI。
type DiscoveryRunner func() ([]DiscoveredInstall, error)

// DiscoveryReporter 把发现结果回传平台。生产实现是 (*Client).ReportDiscovery。
type DiscoveryReporter func(ctx context.Context, req DiscoveryReportRequest) (*DiscoveryReportResponse, error)

// CommandHandlerOptions 显式注入外部依赖：没有可用的 reporter 或 runner 就不构造 handler，
// 避免 serve 起来后对每条命令都以空指针失败。
type CommandHandlerOptions struct {
	Discover DiscoveryRunner
	Report   DiscoveryReporter
	Log      io.Writer
}

type CommandHandler struct {
	discover DiscoveryRunner
	report   DiscoveryReporter
	log      io.Writer
}

func NewCommandHandler(opts CommandHandlerOptions) (*CommandHandler, error) {
	if opts.Discover == nil {
		return nil, fmt.Errorf("%w: 缺少本机发现实现", ErrCommandUnsupported)
	}
	if opts.Report == nil {
		return nil, fmt.Errorf("%w: 缺少发现上报实现", ErrCommandUnsupported)
	}
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	return &CommandHandler{discover: opts.Discover, report: opts.Report, log: log}, nil
}

// Handle 执行一条命令；返回错误表示未完成，调用方不得 ack。
func (h *CommandHandler) Handle(ctx context.Context, cmd Command) error {
	switch cmd.Kind {
	case DiscoveryCommandKind:
		return h.handleDiscovery(ctx, cmd)
	case "notice":
		fmt.Fprintf(h.log, "平台通知 %d: %s\n", cmd.ID, compactPayload(cmd.Payload, 200))
		return nil
	default:
		return fmt.Errorf("%w: %s", ErrCommandUnsupported, cmd.Kind)
	}
}

func (h *CommandHandler) handleDiscovery(ctx context.Context, cmd Command) error {
	var payload DiscoveryRequest
	if len(cmd.Payload) > 0 {
		if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
			return fmt.Errorf("%w: 命令载荷不是合法 JSON", ErrDiscoveryRejected)
		}
	}
	// request_id 由平台生成；缺它就无法把这次结果对回请求，宁可失败重投。
	requestID := strings.TrimSpace(payload.RequestID)
	if requestID == "" {
		return fmt.Errorf("%w: 命令缺少 request_id", ErrDiscoveryRejected)
	}
	installs, err := h.discover()
	if err != nil {
		return fmt.Errorf("本机发现失败: %w", err)
	}
	clients := ProtocolClients(installs)
	resp, err := h.report(ctx, DiscoveryReportRequest{
		ProtocolVersion: ProtocolVersion,
		CommandID:       cmd.ID,
		RequestID:       requestID,
		Clients:         clients,
	})
	if err != nil {
		return fmt.Errorf("上报发现结果失败: %w", err)
	}
	stored := 0
	if resp != nil {
		stored = resp.Stored
	}
	fmt.Fprintf(h.log, "发现完成 %s：上报 %d 项，平台落库 %d 项\n", requestID, len(clients), stored)
	return nil
}

// compactPayload 只在终端提示里截断命令载荷；命令与载荷本身不含秘密。
func compactPayload(raw json.RawMessage, max int) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "{}"
	}
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// ReportDiscovery 把一次发现结果回传平台；失败时调用方保留命令不 ack，等待重投。
func (c *Client) ReportDiscovery(ctx context.Context, req DiscoveryReportRequest) (*DiscoveryReportResponse, error) {
	if req.ProtocolVersion == 0 {
		req.ProtocolVersion = ProtocolVersion
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var out DiscoveryReportResponse
	if err := c.post(ctx, "/api/agenthub/connector/discovery", req, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}
