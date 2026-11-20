//go:build windows

package connector

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Windows 发现实现（计划 2026-11-20 U3 / KTD8）。
//
// 扫描范围只有三处：进程 PATH、npm 全局 node_modules 的用户目录，以及这些包里的
// 受控入口（原生 exe 或 Node bundle）。只读文件内容/包元数据；.cmd/.bat/.ps1 包装器
// 一律不执行，只在同种类没有任何其它安装时作为 unsupported 提示返回。

const (
	nativeClaudeExe = "claude.exe"

	npmPackageClaude = "@anthropic-ai/claude-code"
	// Claude Code 2.1.x 的 npm 包用 bin/claude.exe（原生）作为 bin 目标，不再附带 cli.js；
	// 旧版本仍是 Node bundle，两种都认，原生优先。
	npmNativeClaude = "bin/claude.exe"
	npmBundleClaude = "cli.js"

	npmPackagePi = "@earendil-works/pi-coding-agent"
	npmBundlePi  = "dist/bundle/cli.js"
)

// DefaultDiscoveryEnv 用当前进程的 PATH、npm 全局目录与 node 路径构造生产环境。
func DefaultDiscoveryEnv() DiscoveryEnv {
	env := DiscoveryEnv{
		PathDirs: filepath.SplitList(os.Getenv("PATH")),
	}
	for _, base := range []string{os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")} {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		env.NPMModuleDirs = append(env.NPMModuleDirs, filepath.Join(base, "npm", "node_modules"))
	}
	if node, err := exec.LookPath("node"); err == nil {
		env.NodePath = node
	}
	return env
}

// npmEntry 是包内一个受控启动入口：native 表示包自带的原生可执行文件（直接作 argv[0]），
// 否则是可被 node 加载的 bundle。entries 的顺序即优先级。
type npmEntry struct {
	rel    string
	native bool
}

type npmCandidate struct {
	pkgRel  string
	entries []npmEntry
	kind    string
	label   string
}

// npmCandidates 是首版承认的两种 Node 包与各自的受控入口。
var npmCandidates = []npmCandidate{
	{
		pkgRel:  npmPackageClaude,
		entries: []npmEntry{{npmNativeClaude, true}, {npmBundleClaude, false}},
		kind:    ClientKindClaude,
		label:   "Claude Code（npm 包）",
	},
	{
		pkgRel:  npmPackagePi,
		entries: []npmEntry{{npmBundlePi, false}},
		kind:    ClientKindPi,
		label:   "pi（npm 包）",
	},
}

// DiscoverClients 按 KTD8 发现 Claude/pi。返回结果已规范化、去重、稳定排序；
// 任何单项失败只影响该项状态，不让整体发现失败。
func DiscoverClients(env DiscoveryEnv) ([]DiscoveredInstall, error) {
	timeout := env.VersionTimeout
	if timeout <= 0 {
		timeout = DiscoveryVersionTimeout
	}
	runner := env.RunVersion
	if runner == nil {
		runner = runVersionCommand
	}
	var node string
	if strings.TrimSpace(env.NodePath) != "" {
		if p, err := absCleanPath(env.NodePath); err == nil {
			node = p
		}
	}

	found := make([]DiscoveredInstall, 0, 4)
	wrappers := make([]DiscoveredInstall, 0, 2)
	seenWrappers := map[string]struct{}{}

	for _, dir := range env.PathDirs {
		dir = strings.Trim(strings.TrimSpace(dir), `"`)
		if dir == "" {
			continue
		}
		exe := filepath.Join(dir, nativeClaudeExe)
		if info, err := os.Stat(exe); err == nil && info.Mode().IsRegular() {
			if inst, ok := buildNativeClaude(exe, runner, timeout); ok {
				found = append(found, inst)
			}
			continue
		}
		for _, ext := range []string{".cmd", ".bat", ".ps1"} {
			p, err := absCleanPath(filepath.Join(dir, "claude"+ext))
			if err != nil {
				continue
			}
			info, statErr := os.Stat(p)
			if statErr != nil || !info.Mode().IsRegular() {
				continue
			}
			key := strings.ToLower(p)
			if _, ok := seenWrappers[key]; ok {
				continue
			}
			seenWrappers[key] = struct{}{}
			wrappers = append(wrappers, rejectedWrapperInstall(p))
		}
	}

	for _, root := range env.NPMModuleDirs {
		root = strings.Trim(strings.TrimSpace(root), `"`)
		if root == "" {
			continue
		}
		for _, spec := range npmCandidates {
			if inst, ok := buildNPMInstall(root, spec, node); ok {
				found = append(found, inst)
			}
		}
	}

	found = dedupeInstalls(found)
	// 包装器只在完全没有同种类安装时提示；否则 npm 包与 shim 会重复出现。
	known := map[string]struct{}{}
	for _, inst := range found {
		known[inst.ClientKind] = struct{}{}
	}
	for _, w := range wrappers {
		if _, ok := known[w.ClientKind]; ok {
			continue
		}
		found = append(found, w)
	}
	sortInstalls(found)
	return found, nil
}

// buildNativeClaude 计算 exe 身份并做一次带超时的版本查询。
func buildNativeClaude(exe string, runner VersionRunner, timeout time.Duration) (DiscoveredInstall, bool) {
	path, err := absCleanPath(exe)
	if err != nil {
		return DiscoveredInstall{}, false
	}
	inst := DiscoveredInstall{
		ClientKind: ClientKindClaude,
		Label:      "Claude Code（原生安装）",
		Source:     DiscoverSourcePath,
		Executable: path,
		Argv:       []string{path},
	}
	identity, err := hashFileHex(path)
	if err != nil {
		inst.State = DiscoverStateUnsupported
		inst.Reason = "无法读取可执行文件内容，不能计算身份摘要"
		inst.Executable = ""
		inst.Argv = nil
		return inst, true
	}
	inst.Identity = identity
	raw, verr := runner(path, []string{"--version"}, timeout)
	if verr != nil {
		inst.State = DiscoverStateVersionUnavailable
		if errors.Is(verr, context.DeadlineExceeded) {
			inst.Reason = "版本查询超时"
		} else {
			// 不转发 CLI 输出/错误正文：其中可能带环境值或路径信息。
			inst.Reason = "版本查询失败（非零退出或无法启动）"
		}
		return inst, true
	}
	inst.Version = firstVersionToken(raw)
	if inst.Version == "" {
		inst.State = DiscoverStateVersionUnavailable
		inst.Reason = "版本输出为空"
		return inst, true
	}
	inst.State = DiscoverStateDiscovered
	return inst, true
}

// buildNPMInstall 只读包元数据与受控入口。版本取自 package.json，不执行 CLI；
// 包不存在时返回 ok=false（该目录只是没装这个包，不算发现异常）；包存在但元数据
// 损坏、缺受控入口或缺 node 时降级为 unsupported，仍保留可上报的定位摘要。
// 原生入口（如 bin/claude.exe）直接作 argv[0]，不需要 node。
func buildNPMInstall(root string, spec npmCandidate, node string) (DiscoveredInstall, bool) {
	inst := DiscoveredInstall{
		ClientKind: spec.kind,
		Label:      spec.label,
		Source:     DiscoverSourceNPM,
	}
	pkgDir := filepath.Join(root, filepath.FromSlash(spec.pkgRel))
	// 解析不了入口时用它做稳定身份：同一包的同一个坏安装反复上报仍命中同一行。
	unresolved := digestOf("npm-unresolved", spec.pkgRel, strings.ToLower(filepath.Clean(pkgDir)))
	raw, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DiscoveredInstall{}, false
		}
		return npmUnresolved(inst, unresolved, "package.json 不可读")
	}
	var meta struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return npmUnresolved(inst, unresolved, "package.json 无法解析")
	}
	if strings.TrimSpace(meta.Name) != spec.pkgRel {
		return npmUnresolved(inst, unresolved, "package.json 名称与目录不符")
	}
	inst.Version = strings.TrimSpace(meta.Version)
	if inst.Version == "" {
		return npmUnresolved(inst, unresolved, "package.json 缺少 version")
	}
	entry, entryPath, ok := resolveNPMEntry(pkgDir, spec.entries)
	if !ok {
		return npmUnresolved(inst, unresolved, "未找到受控入口："+entryRels(spec.entries))
	}
	entrySum, err := hashFileHex(entryPath)
	if err != nil {
		return npmUnresolved(inst, unresolved, "受控入口不可读："+entry.rel)
	}
	if entry.native {
		// 原生 exe 的身份就是文件内容，argv 只有它自己；版本仍来自包元数据。
		inst.Identity = entrySum
		inst.Executable = entryPath
		inst.Argv = []string{entryPath}
		inst.State = DiscoverStateDiscovered
		return inst, true
	}
	inst.Identity = digestOf("npm", meta.Name, inst.Version, entry.rel, entrySum)
	if node == "" {
		inst.State = DiscoverStateUnsupported
		inst.Reason = "未找到 node 可执行文件，无法启动 Node 包"
		return inst, true
	}
	inst.Executable = node
	inst.Argv = []string{node, entryPath}
	inst.State = DiscoverStateDiscovered
	return inst, true
}

// npmUnresolved 把包存在但不可用的项降级为 unsupported：只保留非秘密原因与稳定身份，
// 不构造 argv——平台据此只做「已发现/未就绪」提示。
func npmUnresolved(inst DiscoveredInstall, identity, reason string) (DiscoveredInstall, bool) {
	inst.State = DiscoverStateUnsupported
	inst.Reason = reason
	inst.Identity = identity
	return inst, true
}

// resolveNPMEntry 按优先级返回包内第一个存在的普通文件入口。
func resolveNPMEntry(pkgDir string, entries []npmEntry) (npmEntry, string, bool) {
	for _, entry := range entries {
		p, err := absCleanPath(filepath.Join(pkgDir, filepath.FromSlash(entry.rel)))
		if err != nil {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return entry, p, true
		}
	}
	return npmEntry{}, "", false
}

func entryRels(entries []npmEntry) string {
	rels := make([]string, 0, len(entries))
	for _, e := range entries {
		rels = append(rels, e.rel)
	}
	return strings.Join(rels, " 或 ")
}

// rejectedWrapperInstall 只记录定位信息：不读包装器正文、不构造可执行 argv。
func rejectedWrapperInstall(path string) DiscoveredInstall {
	return DiscoveredInstall{
		ClientKind: ClientKindClaude,
		Label:      "Claude Code（.cmd 包装器，未支持）",
		Source:     DiscoverSourcePath,
		Identity:   digestOf("rejected-wrapper", strings.ToLower(path)),
		State:      DiscoverStateUnsupported,
		Reason:     "只发现 .cmd/.bat/.ps1 包装器；连接器不会执行包装器，请安装原生 exe 或 npm 包",
	}
}

// runVersionCommand 是默认版本查询：stdout 限量读取，stderr 丢弃（可能含环境值）。
func runVersionCommand(exe string, args []string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	out, err := cmd.Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", err
	}
	if len(out) > 4096 {
		out = out[:4096]
	}
	return string(out), nil
}
