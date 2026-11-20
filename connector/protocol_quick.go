package connector

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// 发现结果的回传合同（计划 2026-11-20 U3 平台侧接线）。
//
// 控制通道只下发 discovery_request（非秘密调度参数），结果走独立设备端点回传：
// 长轮询响应是只读的领取通道，不靠它承载可写载荷。既有 DiscoveryRequest /
// DiscoveryResult / DiscoveredClient 保持原样，这里只补「上报」这一跳与限额。
//
// 纪律：上报内容只有本机静态发现结果（种类、版本、身份摘要、结构化 argv），
// 不含用户配置正文、凭据或任意命令模板；平台按设备+owner 落库，client_key 不能跨设备复用。

const (
	// DiscoveryCommandKind 是控制通道里请求发现的 kind，与 agent_connector_commands 白名单一致。
	DiscoveryCommandKind = "discovery_request"

	MaxDiscoveryClients   = 64
	MaxDiscoveredArgv     = 32
	MaxDiscoveredArgBytes = 1024
	MaxClientKeyBytes     = 128
	MaxClientLabelBytes   = 128
	MaxClientVersionBytes = 64
	MaxDiscoveryRequestID = 64
)

var (
	ErrDiscoveryRejected  = errors.New("发现结果被拒绝")
	ErrCommandUnsupported = errors.New("命令尚未实现")
)

// DiscoveryReportRequest 是设备端回传的一次发现结果；CommandID 用于对账重投，
// RequestID 原样回带平台下发的值。
type DiscoveryReportRequest struct {
	ProtocolVersion int                `json:"protocol_version"`
	CommandID       int64              `json:"command_id,omitempty"`
	RequestID       string             `json:"request_id"`
	Clients         []DiscoveredClient `json:"clients"`
}

// DiscoveryReportResponse 只回报落库条数，不回显 argv 或路径。
type DiscoveryReportResponse struct {
	ProtocolVersion int    `json:"protocol_version"`
	RequestID       string `json:"request_id"`
	Stored          int    `json:"stored"`
}

// Validate 在设备端与平台端都跑一遍：同一份规则保证「连接器发得出去」等于「平台收得下」。
// 未知运行时直接拒绝，不做「尽力保存」——平台只认首版验证过的 claude/pi。
func (r DiscoveryReportRequest) Validate() error {
	if !validVersion(r.ProtocolVersion) {
		return fmt.Errorf("%w: %d", ErrUnsupportedProtocolVersion, r.ProtocolVersion)
	}
	if strings.TrimSpace(r.RequestID) == "" || len(r.RequestID) > MaxDiscoveryRequestID {
		return fmt.Errorf("%w: request_id 缺失或过长", ErrDiscoveryRejected)
	}
	if len(r.Clients) > MaxDiscoveryClients {
		return fmt.Errorf("%w: 发现项超过 %d 条", ErrDiscoveryRejected, MaxDiscoveryClients)
	}
	for i, c := range r.Clients {
		if err := c.validate(); err != nil {
			return fmt.Errorf("%w: 第 %d 项: %s", ErrDiscoveryRejected, i+1, err.Error())
		}
	}
	return nil
}

func (c DiscoveredClient) validate() error {
	kind := strings.TrimSpace(c.RuntimeKind)
	if kind != ClientKindClaude && kind != ClientKindPi {
		return fmt.Errorf("运行时 %q 不在首版支持范围", c.RuntimeKind)
	}
	key := strings.TrimSpace(c.ClientKey)
	if key == "" || len(key) > MaxClientKeyBytes {
		return errors.New("client_key 缺失或过长")
	}
	// client_key 形如 <runtime_kind>:<身份摘要前缀>，种类前缀必须与运行时一致，
	// 避免把一条发现项挂在另一种客户端名下。
	if !strings.HasPrefix(key, kind+":") {
		return fmt.Errorf("client_key 与运行时 %q 不匹配", kind)
	}
	if len(c.Label) > MaxClientLabelBytes || len(c.Version) > MaxClientVersionBytes {
		return errors.New("label 或 version 过长")
	}
	if id := strings.TrimSpace(c.IdentitySHA256); id != "" {
		if len(id) != 64 {
			return errors.New("identity_sha256 不是 sha256 十六进制摘要")
		}
		if _, err := hex.DecodeString(id); err != nil {
			return errors.New("identity_sha256 不是 sha256 十六进制摘要")
		}
	}
	if len(c.Argv) > MaxDiscoveredArgv {
		return fmt.Errorf("argv 超过 %d 项", MaxDiscoveredArgv)
	}
	for _, a := range c.Argv {
		if len(a) > MaxDiscoveredArgBytes {
			return fmt.Errorf("argv 单项超过 %d 字节", MaxDiscoveredArgBytes)
		}
	}
	return nil
}
