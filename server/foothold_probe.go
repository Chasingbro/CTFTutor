package server

// D4：接力前 1 秒隧道确定性探活。
//
// Worker 续命/换班前，从 Foothold 账本或前序摘要中提取已登记的本地
// SOCKS/转发端口，在容器内做一次短超时 TCP 连通性探测，把通道存活
// 状态（断开时附重建命令）置顶写入接力上下文喂养下一轮 Worker。

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	tunnelProbeTimeout     = 2 * time.Second
	tunnelProbeMaxTargets  = 3
	tunnelProbeMaxBlockLen = 500
)

// TunnelProbeTarget 描述一个已登记的本地转发/代理通道。
type TunnelProbeTarget struct {
	Name        string
	Host        string
	Port        int
	RebuildHint string
}

// tunnelProbeExec 是容器内探活执行的函数缝，单元测试可替换以注入假输出。
var tunnelProbeExec = func(ctx context.Context, containerName, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "exec", containerName, "sh", "-lc", script)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var (
	tunnelHostPortRe = regexp.MustCompile(`(?i)(127\.0\.0\.1|localhost|0\.0\.0\.0|\[::1\]|::1|[a-z0-9][a-z0-9.-]*\.[a-z]{2,}):(\d{1,5})`)
	tunnelSocksRe    = regexp.MustCompile(`(?i)socks5h?://(?:[^@\s/]+@)?([a-z0-9.-]+|\[[0-9a-f:]+\]):(\d{1,5})`)
	tunnelSSHRe      = regexp.MustCompile(`(?i)ssh\s+-D\s*(?:127\.0\.0\.1:|localhost:)?(\d{1,5})`)
	tunnelSSHLRe     = regexp.MustCompile(`(?i)ssh\s+-L\s*(?:127\.0\.0\.1:|localhost:)?(\d{1,5}):`)
	tunnelChiselRe   = regexp.MustCompile(`(?i)\b(\d{1,5}):socks\b`)
	tunnelHostSafeRe = regexp.MustCompile(`^[A-Za-z0-9.:_-]+$`)
)

type tunnelMatch struct {
	pos  int
	host string
	port int
}

// ExtractTunnelTargets 从 Foothold 账本/前序摘要文本中提取已登记的本地
// SOCKS/chisel/gost/ssh 转发端口，按出现顺序去重（最多 3 个）。
func ExtractTunnelTargets(text string) []TunnelProbeTarget {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var matches []tunnelMatch
	for _, m := range tunnelHostPortRe.FindAllStringSubmatchIndex(text, -1) {
		host := text[m[2]:m[3]]
		port := atoiClamped(text[m[4]:m[5]])
		if port <= 0 || port > 65535 {
			continue
		}
		if !isLocalTunnelHost(host) {
			continue
		}
		matches = append(matches, tunnelMatch{pos: m[0], host: normalizeTunnelHost(host), port: port})
	}
	for _, re := range []*regexp.Regexp{tunnelSSHRe, tunnelSSHLRe, tunnelChiselRe} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			port := atoiClamped(text[m[2]:m[3]])
			if port <= 0 || port > 65535 {
				continue
			}
			matches = append(matches, tunnelMatch{pos: m[0], host: "127.0.0.1", port: port})
		}
	}
	// socks5:// 指向非回环主机名时也视作代理入口（如容器内服务名）。
	for _, m := range tunnelSocksRe.FindAllStringSubmatchIndex(text, -1) {
		host := text[m[2]:m[3]]
		port := atoiClamped(text[m[4]:m[5]])
		if port <= 0 || port > 65535 || isLocalTunnelHost(host) {
			continue
		}
		matches = append(matches, tunnelMatch{pos: m[0], host: host, port: port})
	}
	if len(matches) == 0 {
		return nil
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].pos < matches[j].pos })

	seen := map[string]bool{}
	targets := make([]TunnelProbeTarget, 0, tunnelProbeMaxTargets)
	for _, m := range matches {
		key := fmt.Sprintf("%s:%d", strings.ToLower(m.host), m.port)
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, buildTunnelTarget(text, m.pos, m.host, m.port))
		if len(targets) >= tunnelProbeMaxTargets {
			break
		}
	}
	if len(targets) == 0 {
		return nil
	}
	return targets
}

func buildTunnelTarget(text string, pos int, host string, port int) TunnelProbeTarget {
	window := tunnelContextWindow(text, pos)
	var name, hint string
	switch {
	case strings.Contains(window, "chisel"):
		name = "chisel 隧道"
		hint = fmt.Sprintf("chisel client <SERVER:PORT> %d:socks", port)
	case strings.Contains(window, "gost"):
		name = "gost 转发"
		hint = fmt.Sprintf("gost -L socks5://%s:%d", host, port)
	case strings.Contains(window, "ssh"):
		name = "ssh 动态转发"
		hint = fmt.Sprintf("ssh -D %d -N <user>@<host>", port)
	case strings.Contains(window, "socks"):
		name = "SOCKS 代理"
		hint = fmt.Sprintf("重新执行原代理命令（监听 %s:%d）", host, port)
	default:
		name = "本地转发通道"
		hint = fmt.Sprintf("重新执行原转发命令（监听 %s:%d）", host, port)
	}
	return TunnelProbeTarget{
		Name:        fmt.Sprintf("%s %s:%d", name, host, port),
		Host:        host,
		Port:        port,
		RebuildHint: hint,
	}
}

func tunnelContextWindow(text string, pos int) string {
	lineStart := strings.LastIndex(text[:pos], "\n")
	if lineStart < 0 {
		lineStart = 0
	}
	lineEnd := strings.Index(text[pos:], "\n")
	if lineEnd < 0 {
		lineEnd = len(text)
	} else {
		lineEnd += pos
	}
	return strings.ToLower(text[lineStart:lineEnd])
}

func isLocalTunnelHost(host string) bool {
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "127.0.0.1", "localhost", "0.0.0.0", "::1":
		return true
	}
	return false
}

func normalizeTunnelHost(host string) string {
	if isLocalTunnelHost(host) {
		return "127.0.0.1"
	}
	return strings.Trim(host, "[]")
}

func atoiClamped(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
		if n > 100000 {
			return 0
		}
	}
	return n
}

func tunnelProbeScript(host string, port int) string {
	return fmt.Sprintf(`if python3 -c 'import socket,sys;s=socket.create_connection((sys.argv[1],int(sys.argv[2])),1);s.close()' '%s' %d >/dev/null 2>&1; then echo ALIVE; elif timeout 1 bash -c 'exec 3<>/dev/tcp/%s/%d' >/dev/null 2>&1; then echo ALIVE; else echo DEAD; fi`,
		host, port, host, port)
}

// ProbeContainerTunnels 对每个目标通道在容器内做 1 秒 TCP 探活，
// 返回紧凑 Markdown 首屏提示块（≤ 500 字节）；无目标返回空串。
func ProbeContainerTunnels(ctx context.Context, containerName string, targets []TunnelProbeTarget) string {
	if strings.TrimSpace(containerName) == "" || len(targets) == 0 {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var b strings.Builder
	b.WriteString("### [接力前隧道探活]\n")
	for _, t := range targets {
		alive := false
		host := strings.Trim(t.Host, "[]")
		if host != "" && t.Port > 0 && t.Port <= 65535 && tunnelHostSafeRe.MatchString(host) {
			pctx, cancel := context.WithTimeout(ctx, tunnelProbeTimeout)
			out, err := tunnelProbeExec(pctx, containerName, tunnelProbeScript(host, t.Port))
			cancel()
			alive = err == nil && strings.Contains(strings.ToUpper(out), "ALIVE")
		}
		label := strings.TrimSpace(t.Name)
		if label == "" {
			label = fmt.Sprintf("%s:%d", t.Host, t.Port)
		}
		if alive {
			fmt.Fprintf(&b, "- %s：✅ 存活\n", label)
			continue
		}
		hint := strings.TrimSpace(t.RebuildHint)
		if hint == "" {
			hint = fmt.Sprintf("重新执行原转发命令（监听 %s:%d）", t.Host, t.Port)
		}
		fmt.Fprintf(&b, "- %s：❌ 已断开（建议立即重建：%s）\n", label, hint)
	}
	return truncateRunesToBytes(b.String(), tunnelProbeMaxBlockLen)
}
