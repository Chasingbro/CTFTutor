package connector

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Windows 本机发现合同（计划 2026-11-20 U3 / KTD8）。
//
// 发现只读文件与包元数据：不执行 .cmd/.bat/.ps1 包装器，不读取用户配置正文，
// 也不把「安装存在」当成「可运行」。平台只引用这里产出的结构化 argv 与身份摘要。
// 平台专属实现见 discovery_windows.go；其他平台只保留同名合同。

// 客户端种类与运行协议标识一致（claude/pi），即 agenthub 的 runtime_kind。
const (
	ClientKindClaude = "claude"
	ClientKindPi     = "pi"
)

// 发现状态。discovered 表示静态身份与版本都已取得，可用于快速添加；
// version_unavailable 仍有可执行前缀但版本未知；unsupported 只作定位提示，
// 不得用于添加连接，更不得据此启动进程。
const (
	DiscoverStateDiscovered         = "discovered"
	DiscoverStateUnsupported        = "unsupported"
	DiscoverStateVersionUnavailable = "version_unavailable"
)

// 发现来源只用于本地提示与排序，不上报平台。
const (
	DiscoverSourcePath = "path"
	DiscoverSourceNPM  = "npm"
)

// DiscoveryVersionTimeout 是版本查询的默认上限；超时的项标为 version_unavailable。
const DiscoveryVersionTimeout = 3 * time.Second

// VersionRunner 执行一次只读版本查询。默认实现运行 `--version` 并把 stderr 丢弃；
// 测试注入假 runner，绝不启动真实 CLI。
type VersionRunner func(exe string, args []string, timeout time.Duration) (string, error)

// DiscoveryEnv 把发现范围显式化以便测试注入；生产用 DefaultDiscoveryEnv。
// NodePath 为空表示没有可用的 node 可执行文件（Node 包只能标为 unsupported）。
type DiscoveryEnv struct {
	PathDirs       []string
	NPMModuleDirs  []string
	NodePath       string
	RunVersion     VersionRunner
	VersionTimeout time.Duration
}

// DiscoveredInstall 是一条本机发现结果。Argv 只是启动前缀：可执行文件绝对路径，
// 或 node + 受控 bundle；运行参数、prompt 与临时配置由后续单元生成，
// 不接受平台下发自由 command/env。
type DiscoveredInstall struct {
	ClientKind string
	Label      string
	Source     string // path|npm，仅本地提示
	Executable string // argv[0]；unsupported 时为空
	Argv       []string
	Version    string
	Identity   string // sha256 hex：exe 文件哈希，或 package.json+bundle 摘要
	State      string
	Reason     string // 非秘密原因，仅 unsupported / version_unavailable 有值
}

// ClientKey 是平台引用该安装的稳定 id：种类 + 身份摘要前缀，不含安装路径。
func (d DiscoveredInstall) ClientKey() string {
	if d.ClientKind == "" || d.Identity == "" {
		return ""
	}
	id := strings.ToLower(d.Identity)
	if len(id) > 16 {
		id = id[:16]
	}
	return d.ClientKind + ":" + id
}

// ProtocolClients 把所有带稳定身份的发现项交给平台，用 state/reason 说明「可运行性」：
// unsupported/version_unavailable 也上报，页面才能显示「已发现/未就绪」；
// 算不出身份的项（平台无法引用）与未知状态不上报。
func ProtocolClients(installs []DiscoveredInstall) []DiscoveredClient {
	out := make([]DiscoveredClient, 0, len(installs))
	for _, d := range installs {
		key := d.ClientKey()
		if key == "" {
			continue
		}
		state, ok := NormalizeDiscoveryState(d.State)
		if !ok {
			continue
		}
		out = append(out, DiscoveredClient{
			ClientKey:      key,
			RuntimeKind:    d.ClientKind,
			Label:          d.Label,
			Version:        d.Version,
			IdentitySHA256: d.Identity,
			Argv:           append([]string(nil), d.Argv...),
			State:          state,
			Reason:         SanitizeDiscoveryReason(state, d.Reason),
		})
	}
	return out
}

// SanitizeDiscoveryReason 是 reason 的唯一清洗入口：只有非 discovered 项保留原因，
// 换行/控制字符压平成单个空格，并按 MaxDiscoveryReasonRunes 截断。
func SanitizeDiscoveryReason(state, raw string) string {
	if state == DiscoverStateDiscovered {
		return ""
	}
	flat := strings.Join(strings.FieldsFunc(raw, func(r rune) bool {
		return r < 0x20 || r == 0x7f || unicode.IsSpace(r)
	}), " ")
	runes := []rune(flat)
	if len(runes) > MaxDiscoveryReasonRunes {
		runes = runes[:MaxDiscoveryReasonRunes]
	}
	return string(runes)
}

// DiscoveryResultFor 组装发现响应；请求 id 原样回带，便于平台对账。
func DiscoveryResultFor(requestID string, installs []DiscoveredInstall) DiscoveryResult {
	return DiscoveryResult{
		ProtocolVersion: ProtocolVersion,
		RequestID:       requestID,
		Clients:         ProtocolClients(installs),
	}
}

// digestOf 对有序片段做 sha256：用于与路径无关的身份摘要与配置结构指纹。
func digestOf(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// firstVersionToken 取版本输出第一行第一个 token（如 `2.1.326 (Claude Code)`）。
func firstVersionToken(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		return strings.TrimSpace(fields[0])
	}
	return ""
}

// absCleanPath 统一分隔符并转绝对路径；不解析符号链接，不改写大小写。
func absCleanPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("路径为空")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// sortInstalls 固定顺序（种类 → 状态 → 来源 → 身份），让重复发现结果稳定可比。
func sortInstalls(installs []DiscoveredInstall) {
	sort.SliceStable(installs, func(i, j int) bool {
		a, b := installs[i], installs[j]
		if a.ClientKind != b.ClientKind {
			return a.ClientKind < b.ClientKind
		}
		if a.State != b.State {
			return a.State < b.State
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.ClientKey() < b.ClientKey()
	})
}

// dedupeInstalls 按 ClientKey 去重并保留首次出现项（PATH 先于 npm）。
// 身份摘要不含路径，所以同一安装经不同 PATH/包目录发现只会剩一条。
func dedupeInstalls(installs []DiscoveredInstall) []DiscoveredInstall {
	seen := make(map[string]struct{}, len(installs))
	out := make([]DiscoveredInstall, 0, len(installs))
	for _, inst := range installs {
		key := inst.ClientKey()
		if key == "" {
			key = inst.ClientKind + "|" + strings.ToLower(filepath.Clean(inst.Executable))
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, inst)
	}
	return out
}
