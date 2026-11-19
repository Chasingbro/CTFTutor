// Package probe 是 CTF 教学系统的唯一裁决点（计划书 §3.1 / §7.3）。
//
// 硬原则：LLM 提议，确定性探针裁决。flag 与 checkpoint 判定全部走这里，
// 不允许模型自证。Run 是纯函数式的：给定同样的工作区状态，结果必然一致，
// 无随机、无网络副作用（port_open 的目标受 ScopeGuard 白名单约束）。
package probe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// 探针类型（计划书 §7.3 三类基础 + 两个 CTF 专属扩展）。
const (
	TypeFileExists    = "file_exists"
	TypeOutputMatches = "output_matches"
	TypePredicate     = "predicate"
	TypeFlagMatch     = "flag_match"
	TypePortOpen      = "port_open"
	// TypePlatformSubmission 由 server 层查 DB facts 后调 EvaluatePlatformSubmission，
	// 不进 Run 的 switch。
	TypePlatformSubmission = "platform_submission"
)

// defaultTimeout 是单条探针的默认墙钟上限（秒）。
const defaultTimeout = 30

// Probe 是一次可判定的 checkpoint 检查。
type Probe struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Spec    map[string]any `json:"spec"`
	Timeout int            `json:"timeout,omitempty"`
}

// Result 是探针执行结果。Observed 会被截断，避免把大文件内容灌进 DB。
type Result struct {
	ProbeID   string        `json:"probe_id"`
	Type      string        `json:"type"`
	Pass      bool          `json:"pass"`
	Observed  string        `json:"observed"`
	Elapsed   time.Duration `json:"-"`
	ElapsedMs int           `json:"elapsed_ms"`
	Error     string        `json:"error,omitempty"`
}

// maxObserved 是 Observed 的截断长度。诊断只需要看个开头，存全量只会撑大表。
const maxObserved = 2000

// Parse 把 JSON 定义解析成 Probe。
func Parse(raw []byte) (Probe, error) {
	var p Probe
	if err := json.Unmarshal(raw, &p); err != nil {
		return Probe{}, fmt.Errorf("解析探针定义失败: %w", err)
	}
	return p, p.Validate()
}

// Validate 只校验结构，不执行。未知类型直接拒绝，避免打错字变成「永远失败」。
func (p Probe) Validate() error {
	if strings.TrimSpace(p.ID) == "" {
		return errors.New("探针缺少 id")
	}
	switch p.Type {
	case TypeFileExists, TypeOutputMatches, TypePredicate, TypeFlagMatch, TypePortOpen, TypePlatformSubmission:
		return nil
	case "":
		return errors.New("探针缺少 type")
	default:
		return fmt.Errorf("未知探针类型 %q", p.Type)
	}
}

// Run 是唯一裁决入口。幂等、无副作用、可重复调用。
// workdirs 是任务可用的工作目录，按优先级排列：agent 的任务工作目录在前，
// 附件目录在后。文件类探针依次在每个目录中查找相对路径，防止题目定义借
// 探针读到宿主机的任意文件。
func Run(ctx context.Context, p Probe, workdirs ...string) (Result, error) {
	if len(workdirs) == 0 {
		return Result{ProbeID: p.ID, Type: p.Type, Error: "探针缺少工作目录"}, errors.New("探针缺少工作目录")
	}
	if err := p.Validate(); err != nil {
		return Result{ProbeID: p.ID, Type: p.Type, Error: err.Error()}, err
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	start := time.Now()
	var res Result
	var err error
	switch p.Type {
	case TypeFileExists:
		res = runFileExists(cctx, p, workdirs)
	case TypeOutputMatches:
		res = runOutputMatches(cctx, p, workdirs)
	case TypePredicate:
		res, err = runPredicate(cctx, p, workdirs[0])
	case TypeFlagMatch:
		res = runFlagMatch(cctx, p, workdirs)
	case TypePortOpen:
		res, err = runPortOpen(cctx, p)
	}
	res.Elapsed = time.Since(start)
	res.ElapsedMs = int(res.Elapsed / time.Millisecond)
	if len(res.Observed) > maxObserved {
		res.Observed = res.Observed[:maxObserved] + "…（已截断）"
	}
	if errors.Is(cctx.Err(), context.DeadlineExceeded) && res.Error == "" {
		res.Pass = false
		res.Error = fmt.Sprintf("探针超时（%ds）", timeout)
	}
	return res, err
}

// resolveInWorkdir 把探针里的相对路径钉在工作目录内；绝对路径与越界路径一律
// 拒绝。这是探针层唯一需要防「题目定义本身有恶意」的地方。
func resolveInWorkdir(workdir, rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", errors.New("探针缺少路径")
	}
	// Windows 上 filepath.IsAbs("/etc/passwd") 为 false，必须同时拒绝以分隔符
	// 开头的路径与带盘符的路径，否则题目定义可以借正斜杠逃出工作目录。
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" ||
		strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("探针路径必须相对于工作目录: %q", rel)
	}
	base, err := filepath.Abs(workdir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(base, filepath.Clean(rel))
	abs, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if abs != base && !strings.HasPrefix(abs, base+string(os.PathSeparator)) {
		return "", fmt.Errorf("探针路径越出工作目录: %q", rel)
	}
	return abs, nil
}

// resolveFirst 依次在各工作目录中解析同一个相对路径，返回第一个存在的文件；
// 都不存在时返回首个目录的解析结果，让探针如实报告「文件不存在」。
func resolveFirst(workdirs []string, rel string) (string, error) {
	var first string
	for i, dir := range workdirs {
		path, err := resolveInWorkdir(dir, rel)
		if err != nil {
			return "", err
		}
		if i == 0 {
			first = path
		}
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return first, nil
}

func specString(p Probe, key string) string {
	if v, ok := p.Spec[key].(string); ok {
		return v
	}
	return ""
}

func specInt(p Probe, key string) (int64, bool) {
	switch v := p.Spec[key].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case string:
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// runFileExists 判定文件存在且不小于 min_bytes。min_bytes 默认 1：这是
// 防「touch 一个空文件就算解压成功」的最小代价。
func runFileExists(ctx context.Context, p Probe, workdirs []string) Result {
	res := Result{ProbeID: p.ID, Type: p.Type}
	path, err := resolveFirst(workdirs, specString(p, "path"))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	minBytes, ok := specInt(p, "min_bytes")
	if !ok {
		minBytes = 1
	}
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			res.Observed = "文件不存在"
			return res
		}
		res.Error = err.Error()
		return res
	}
	if fi.IsDir() {
		res.Observed = "路径是目录而非文件"
		return res
	}
	res.Observed = fmt.Sprintf("size=%d", fi.Size())
	res.Pass = fi.Size() >= minBytes
	if !res.Pass {
		res.Error = fmt.Sprintf("文件仅 %d 字节，小于要求 %d", fi.Size(), minBytes)
	}
	return res
}

// runOutputMatches 判定文件内容匹配锚定正则。正则必须能匹配到非空子串，
// 这与计划书「正则必须锚定，禁止匹配空串」的要求对应。
func runOutputMatches(ctx context.Context, p Probe, workdirs []string) Result {
	res := Result{ProbeID: p.ID, Type: p.Type}
	path, err := resolveFirst(workdirs, specString(p, "path"))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	pattern := specString(p, "pattern")
	re, err := regexp.Compile(pattern)
	if err != nil {
		res.Error = "正则无效: " + err.Error()
		return res
	}
	if re.MatchString("") {
		res.Error = "正则不能匹配空串"
		return res
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			res.Observed = "文件不存在"
			return res
		}
		res.Error = err.Error()
		return res
	}
	// 先做大小上限，避免正则在大文件上跑出病态复杂度。
	const maxScan = 4 << 20
	if len(data) > maxScan {
		res.Observed = fmt.Sprintf("文件过大（%d 字节），仅扫描前 %d 字节", len(data), maxScan)
		data = data[:maxScan]
	}
	match := re.Find(data)
	res.Pass = len(match) > 0
	res.Observed = string(match)
	return res
}

// runPredicate 执行脚本，退出码 0 为通过。脚本幂等、有超时、禁写工作区外。
func runPredicate(ctx context.Context, p Probe, workdir string) (Result, error) {
	res := Result{ProbeID: p.ID, Type: p.Type}
	script := specString(p, "script")
	if strings.TrimSpace(script) == "" {
		res.Error = "predicate 缺少 script"
		return res, errors.New(res.Error)
	}
	interp := specString(p, "interpreter")
	if interp == "" {
		if runtime.GOOS == "windows" {
			interp = "cmd"
		} else {
			interp = "sh"
		}
	}
	var args []string
	switch filepath.Base(interp) {
	case "cmd", "cmd.exe":
		args = []string{"/c", script}
	default:
		args = []string{"-c", script}
	}
	cmd := exec.CommandContext(ctx, interp, args...)
	cmd.Dir = workdir
	// 基础环境只给 PATH，不注入凭据。仅当 server 经 WithProxyEnv 注入活跃 VPN 的
	// 代理环境时才追加（无 VPN 时为空，逐字节保持现状）；网络命令由此走 VPN 出口。
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, proxyEnvFrom(ctx)...)
	out, err := cmd.CombinedOutput()
	res.Observed = strings.TrimSpace(string(out))
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.Error = "退出码 " + strconv.Itoa(ee.ExitCode())
			return res, nil
		}
		res.Error = err.Error()
		return res, err
	}
	res.Pass = true
	return res, nil
}

// runFlagMatch 判定 flag 字面量与预期哈希双条件同时成立（计划书 §7.3）。
// 只比哈希不比明文：challenge_card.flag_hash 存的是 sha256(flag)，这样
// 即使 DB 泄漏也拿不到真 flag，也满足「answer 不进入上下文」的原则。
func runFlagMatch(ctx context.Context, p Probe, workdirs []string) Result {
	res := Result{ProbeID: p.ID, Type: p.Type}
	expected := strings.ToLower(strings.TrimSpace(specString(p, "expected_sha256")))
	pattern := specString(p, "pattern")
	value := specString(p, "value")

	// value 是选手/agent 提交的候选 flag；path 是候选落在文件里的场景。
	if value == "" && specString(p, "path") != "" {
		path, err := resolveFirst(workdirs, specString(p, "path"))
		if err != nil {
			res.Error = err.Error()
			return res
		}
		data, err := os.ReadFile(path)
		if err != nil {
			res.Observed = "候选文件不可读"
			return res
		}
		value = strings.TrimSpace(string(data))
	}
	if pattern != "" {
		re, err := regexp.Compile(pattern)
		if err != nil {
			res.Error = "正则无效: " + err.Error()
			return res
		}
		if re.MatchString("") {
			res.Error = "正则不能匹配空串"
			return res
		}
		m := re.FindString(value)
		if m == "" {
			res.Observed = "候选值不符合 flag 形态"
			return res
		}
		value = m
	}
	if value == "" {
		res.Observed = "候选 flag 为空"
		return res
	}
	sum := sha256.Sum256([]byte(value))
	got := hex.EncodeToString(sum[:])
	// 只回报长度与前缀，避免把候选明文写进历史表。
	res.Observed = fmt.Sprintf("sha256=%.12s… len=%d", got, len(value))
	if expected == "" {
		res.Error = "探针未配置 expected_sha256"
		return res
	}
	res.Pass = got == expected
	if !res.Pass {
		res.Error = "flag 哈希不匹配"
	}
	return res
}

// runPortOpen 判定 TCP 可连通。目标必须命中 ScopeGuard 的允许范围，否则
// 直接拒绝——这是 §9.2 契约变更在探针层的强制点。
func runPortOpen(ctx context.Context, p Probe) (Result, error) {
	res := Result{ProbeID: p.ID, Type: p.Type}
	host := specString(p, "host")
	port, ok := specInt(p, "port")
	if host == "" || !ok || port <= 0 || port > 65535 {
		res.Error = "port_open 需要合法的 host 与 port"
		return res, errors.New(res.Error)
	}
	scope, _ := p.Spec["scope"].([]any)
	allow := make([]string, 0, len(scope))
	for _, v := range scope {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			allow = append(allow, s)
		}
	}
	if !AllowedTarget(host, allow) {
		res.Error = fmt.Sprintf("目标 %s 不在授权范围（task_scope）内", host)
		return res, errors.New(res.Error)
	}
	addr := net.JoinHostPort(host, strconv.FormatInt(port, 10))
	var conn net.Conn
	var err error
	if dial := dialerFrom(ctx); dial != nil {
		conn, err = dial(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		res.Observed = "连接失败"
		res.Error = err.Error()
		return res, nil
	}
	_ = conn.Close()
	res.Pass = true
	res.Observed = fmt.Sprintf("%s:%d 可连通", host, port)
	return res, nil
}

// AllowedTarget 是 ScopeGuard 的纯函数内核（计划书 §9.2）。allow 来自
// task_scope 的 host/CIDR 白名单；空白名单只放行 local/sandbox 语义的地址，
// 这样「没登记范围就什么都不能连」，而不是「没登记就全部放行」。
func AllowedTarget(host string, allow []string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	// local 层：回环地址无需声明。
	if ip != nil && ip.IsLoopback() {
		return true
	}
	if host == "localhost" {
		return true
	}
	for _, raw := range allow {
		entry := strings.TrimSpace(strings.ToLower(raw))
		if entry == "" {
			continue
		}
		// domain 形式：精确匹配或子域匹配，避免 example.com 放行 evil-example.com。
		if !strings.Contains(entry, "/") {
			if eip := net.ParseIP(strings.Trim(entry, "[]")); eip != nil {
				if ip != nil && eip.Equal(ip) {
					return true
				}
				continue
			}
			if host == entry || strings.HasSuffix(host, "."+entry) {
				return true
			}
			continue
		}
		// CIDR 形式。
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if ip != nil && network.Contains(ip) {
				return true
			}
		}
	}
	return false
}
