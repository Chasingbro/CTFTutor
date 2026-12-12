package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform/arena"
	"github.com/Chasingbro/ctftutor/worker"
)

// ---------- Arena interactive 模式：本地起 worker 容器（Task 8） ----------
//
// interactive 与 hosted_agent 共用同一份 solver 代码与同一镜像契约
// （docs/arena-image-contract.md），差别只在这个启动入口：hosted 由平台在自己的
// 集群里按镜像契约注入环境，interactive 由 CTFTutor 在本机 docker 里起同一容器。
//
// 容器只做三件事：向 solver 面领题、调模型、交 flag；不碰本地库、不写任务状态。
// 凭据（solver token、模型 key、SOCKS5 口令）只经进程环境进入容器：
// docker CLI 侧用 `-e NAME`（继承 docker 进程自身环境）传值，值不出现在 argv，
// 也不进日志、API 响应或事件流。

const (
	arenaInteractiveLabel = "interactive"
	// arenaAttemptLabelKey / arenaTaskLabelKey 打在 interactive 容器上：收口按
	// attempt 标签定位容器，任务行被删（题卡快照已不在）也照样能清。
	arenaAttemptLabelKey = "arena-attempt-id"
	arenaTaskLabelKey    = "arena-task-id"
	// arenaDockerHostAlias 是容器内指代宿主的别名（Docker Desktop 自带解析，Linux 需 --add-host）。
	arenaDockerHostAlias = "host.docker.internal"
)

func arenaInteractiveContainerName(taskID int64) string {
	return fmt.Sprintf("ctftutor-arena-interactive-%d", taskID)
}

// arenaWorkerImage 是 interactive 容器用的镜像：与 hosted_agent 交给平台的同一份
// worker 镜像。镜像名属部署事实（P1），由 CTF_ARENA_WORKER_IMAGE 注入。
func arenaWorkerImage() string {
	if v := strings.TrimSpace(os.Getenv("CTF_ARENA_WORKER_IMAGE")); v != "" {
		return v
	}
	return "ctftutor-worker:latest"
}

// arenaInteractiveEnv 是容器环境的两段：public 直接写在 docker 命令行上（不含
// 凭据），secret 只用变量名传递，值由 docker CLI 自身的环境继承。
type arenaInteractiveEnv struct {
	Public []string // NAME=VALUE
	Secret []string // NAME（值取自 extraEnv）
	Extra  []string // NAME=VALUE，供 docker CLI 进程环境继承
}

// arenaSolverToken 解析 attempt 登记的 solver token 凭据引用。
// 与平台账号凭据同一套引用语义（env:/file:），正文只在本进程内出现。
func arenaSolverToken(att db.ArenaAttempt) (string, error) {
	ref := strings.TrimSpace(att.SolverTokenRef)
	switch {
	case ref == "":
		return "", errors.New("attempt 未登记 solver token 凭据引用（solver_token_ref 为空）")
	case strings.HasPrefix(ref, "env:"):
		name := strings.TrimSpace(strings.TrimPrefix(ref, "env:"))
		if name == "" {
			return "", errors.New("solver token 引用的 env: 后缺少变量名")
		}
		v := strings.TrimSpace(os.Getenv(name))
		if v == "" {
			return "", fmt.Errorf("solver token 环境变量 %s 未设置", name)
		}
		return v, nil
	case strings.HasPrefix(ref, "file:"):
		path := strings.TrimSpace(strings.TrimPrefix(ref, "file:"))
		if path == "" {
			return "", errors.New("solver token 引用的 file: 后缺少路径")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("读取 solver token 文件失败: %w", err)
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", errors.New("solver token 文件为空")
		}
		return v, nil
	}
	return "", errors.New("solver token 引用只支持 env:NAME 或 file:路径")
}

// arenaSolverAPIBase 是 worker 的 ARENA_SOLVER_API_BASE：平台根基址，/openapi/v1
// 前缀由 worker 侧客户端自己拼（solver 面的路径是它的内部事实）。solver 面与
// /v1 是否同源属 P1 待校准项（计划 §2）；本地容器访问宿主的地址通常与后端不同，
// 用 CTF_ARENA_SOLVER_BASE_URL 覆盖。
func arenaSolverAPIBase(account db.PlatformAccount) string {
	if v := strings.TrimSpace(os.Getenv("CTF_ARENA_SOLVER_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	base := strings.TrimSpace(account.BaseURL)
	if base == "" {
		base = arena.DefaultBaseURL
	}
	return strings.TrimRight(base, "/")
}

// arenaInteractiveModelEnv 组装模型出口环境，取值来自本进程环境——与 hosted
// 场景平台注入的是同一组变量名（worker/solver_env.go 是唯一 owner）。
// 出口①优先；缺项只报该出口的缺失项，不静默回退。
func arenaInteractiveModelEnv() (public, secret, extra []string, err error) {
	get := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	addPublic := func(k string) { public = append(public, k+"="+get(k)) }
	switch {
	case get(worker.EnvModelProxyURL) != "":
		addPublic(worker.EnvModelProxyURL)
		if get(worker.EnvModelProxyModel) == "" {
			return nil, nil, nil, fmt.Errorf("模型出口①缺少 %s", worker.EnvModelProxyModel)
		}
		addPublic(worker.EnvModelProxyModel)
	case get(worker.EnvLLMAPIKey) != "":
		var missing []string
		for _, k := range []string{worker.EnvLLMBaseURL, worker.EnvLLMModel} {
			if get(k) == "" {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return nil, nil, nil, fmt.Errorf("模型出口②缺少 %s", strings.Join(missing, " "))
		}
		secret = append(secret, worker.EnvLLMAPIKey)
		extra = append(extra, worker.EnvLLMAPIKey+"="+get(worker.EnvLLMAPIKey))
		addPublic(worker.EnvLLMBaseURL)
		addPublic(worker.EnvLLMModel)
	default:
		return nil, nil, nil, fmt.Errorf("未配置模型出口：需要 %s + %s，或 %s + %s + %s",
			worker.EnvModelProxyURL, worker.EnvModelProxyModel,
			worker.EnvLLMAPIKey, worker.EnvLLMBaseURL, worker.EnvLLMModel)
	}
	return public, secret, extra, nil
}

// buildArenaInteractiveEnv 组装一个 interactive worker 容器的完整环境。
// required 之外的东西一律不注入：容器环境越干净，凭据越不会从意外路径外泄。
func (s *Server) buildArenaInteractiveEnv(att db.ArenaAttempt, account db.PlatformAccount,
	card db.ChallengeCard, token string, net arenaNetwork) (arenaInteractiveEnv, error) {
	env := arenaInteractiveEnv{}
	if strings.TrimSpace(card.Arena.ChallengeID) == "" || strings.TrimSpace(card.Arena.UniqueCode) == "" {
		return env, errors.New("题卡 arena 段缺少 challenge_id 或 unique_code，无法启动 interactive worker")
	}
	env.Public = append(env.Public,
		worker.EnvSolverAPIBase+"="+arenaSolverAPIBase(account),
		worker.EnvChallengeUniqueCode+"="+strings.TrimSpace(card.Arena.UniqueCode),
		worker.EnvInteractive+"=1",
	)
	env.Secret = append(env.Secret, worker.EnvBenchmarkToken)
	env.Extra = append(env.Extra, worker.EnvBenchmarkToken+"="+token)
	if v := strings.TrimSpace(os.Getenv("CTF_WORKER_CONTEXT_WINDOW")); v != "" {
		env.Public = append(env.Public, "CTF_WORKER_CONTEXT_WINDOW="+v)
	}
	// 网络：有 WireGuard sidecar 就共享 netns；否则把 SOCKS5 出口注进 ALL_PROXY。
	// 两条通道都下发时只共享 netns——隧道覆盖全协议，比逐请求代理更完整。
	if net.Sidecar == "" && net.ProxyURL != "" {
		env.Secret = append(env.Secret, "ALL_PROXY", "all_proxy")
		env.Extra = append(env.Extra, "ALL_PROXY="+net.ProxyURL, "all_proxy="+net.ProxyURL)
	}
	pub, secret, extra, err := arenaInteractiveModelEnv()
	if err != nil {
		return env, err
	}
	env.Public = append(env.Public, pub...)
	env.Secret = append(env.Secret, secret...)
	env.Extra = append(env.Extra, extra...)
	return env, nil
}

// runDockerCLIWithEnv 跑 docker CLI 并附加环境（用于 `-e NAME` 形式的凭据继承）。
func runDockerCLIWithEnv(ctx context.Context, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// startArenaInteractiveWorker 起 interactive worker 容器（同名容器先清理，幂等）。
// 容器带 attempt/任务标签，收口不依赖任务行是否还在。
func (s *Server) startArenaInteractiveWorker(ctx context.Context, attemptID, taskID int64, net arenaNetwork, env arenaInteractiveEnv) (string, error) {
	name := arenaInteractiveContainerName(taskID)
	_, _ = runDockerCLI(ctx, "rm", "-f", name)
	args := []string{"run", "-d", "--name", name, "--restart", "no",
		"--label", arenaAttemptLabelKey + "=" + strconv.FormatInt(attemptID, 10),
		"--label", arenaTaskLabelKey + "=" + strconv.FormatInt(taskID, 10),
	}
	// 网络：共享 sidecar netns 时 docker 拒绝再传 --add-host（conflicting options:
	// custom host-to-IP mapping and the network mode），宿主地址改写为该 netns 内
	// 真实可达的等价地址（见 arenaHostGatewayAddr），并在 sidecar 围栏里按端口放通。
	switch {
	case net.Sidecar != "":
		args = append(args, "--network", "container:"+net.Sidecar)
		if env.referencesDockerHost() {
			addr, aerr := s.arenaHostGatewayAddr(ctx, net.Sidecar)
			if aerr != nil {
				return "", aerr
			}
			if aerr := s.allowArenaHostEgress(ctx, net.Sidecar, addr, env.dockerHostPorts()); aerr != nil {
				return "", aerr
			}
			env = env.rewriteDockerHost(addr)
		}
	case env.referencesDockerHost():
		// 独立 netns：环境里要用 host.docker.internal 指代宿主时显式映射 host-gateway：
		// 部分 Docker 版本不自动注入该名，Linux 上则本来就需要。
		args = append(args, "--add-host", "host.docker.internal:host-gateway")
	}
	for _, kv := range env.Public {
		args = append(args, "-e", kv)
	}
	for _, k := range env.Secret {
		args = append(args, "-e", k)
	}
	args = append(args, arenaWorkerImage())
	if out, err := runDockerCLIWithEnv(ctx, env.Extra, args...); err != nil {
		return "", fmt.Errorf("启动 interactive worker 容器失败: %v: %s", err, redactArenaOutput(strings.TrimSpace(out), env.Extra))
	}
	return name, nil
}

// arenaHostGatewayAddr 给出「共享 netns 里可达宿主」的地址：先在 sidecar 内解析
// 宿主别名（Docker Desktop 解析到宿主在 docker VM 里的地址，Linux 上是桥网关），
// 解析不到再退到 sidecar 的网络网关。共享 netns 的容器不能再传 --add-host
// （docker 拒绝自定义 host 映射与 container 网络模式并存），只能换地址。
func (s *Server) arenaHostGatewayAddr(ctx context.Context, sidecar string) (string, error) {
	if out, err := arenaDockerRun(ctx, "exec", sidecar, "getent", "ahostsv4", arenaDockerHostAlias); err == nil {
		for _, f := range strings.Fields(out) {
			if ip := net.ParseIP(f); ip != nil && ip.To4() != nil {
				return ip.To4().String(), nil
			}
		}
	}
	out, err := arenaDockerRun(ctx, "inspect", "-f",
		"{{range .NetworkSettings.Networks}}{{.Gateway}} {{end}}", sidecar)
	if err != nil {
		return "", fmt.Errorf("读取 sidecar %s 网络网关失败: %v: %s", sidecar, err, strings.TrimSpace(out))
	}
	for _, f := range strings.Fields(out) {
		if ip := net.ParseIP(f); ip != nil && !ip.IsUnspecified() {
			return f, nil
		}
	}
	return "", fmt.Errorf("sidecar %s 既解析不到宿主别名也没有网络网关地址，无法为共享 netns 准备宿主出口", sidecar)
}

// dockerHostPorts 收集环境里指向宿主的 URL 端口：网关地址要按端口在 sidecar
// 围栏里放通，否则私网目标会被围栏丢弃。
func (e arenaInteractiveEnv) dockerHostPorts() []int {
	seen := map[int]bool{}
	var out []int
	add := func(port int) {
		if port <= 0 || port > 65535 || seen[port] {
			return
		}
		seen[port] = true
		out = append(out, port)
	}
	for _, kv := range append(append([]string{}, e.Public...), e.Extra...) {
		if !strings.Contains(kv, arenaDockerHostAlias) {
			continue
		}
		i := strings.Index(kv, "=")
		if i <= 0 {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(kv[i+1:]))
		if err != nil || u.Hostname() != arenaDockerHostAlias {
			continue
		}
		if p := u.Port(); p != "" {
			if n, cerr := strconv.Atoi(p); cerr == nil {
				add(n)
			}
			continue
		}
		if u.Scheme == "https" {
			add(443)
		} else {
			add(80)
		}
	}
	return out
}

// rewriteDockerHost 把环境值里的宿主别名换成 netns 内可达的等价地址。
func (e arenaInteractiveEnv) rewriteDockerHost(addr string) arenaInteractiveEnv {
	rewrite := func(in []string) []string {
		if len(in) == 0 {
			return in
		}
		out := make([]string, len(in))
		for i, kv := range in {
			out[i] = strings.ReplaceAll(kv, arenaDockerHostAlias, addr)
		}
		return out
	}
	e.Public = rewrite(e.Public)
	e.Extra = rewrite(e.Extra)
	return e
}

// allowArenaHostEgress 在 sidecar 的出口围栏里放通宿主网关的指定端口。共享 netns
// 的容器出站只受 sidecar 的 iptables 约束，围栏默认丢弃私网目标，不放通则模型/
// 求解面根本到不了宿主（表现为容器起来但请求全超时）。规则幂等：先 -C 命中则跳过。
func (s *Server) allowArenaHostEgress(ctx context.Context, sidecar, addr string, ports []int) error {
	for _, port := range ports {
		rule := []string{"-d", addr, "-p", "tcp", "--dport", strconv.Itoa(port), "-j", "ACCEPT"}
		checkArgs := append([]string{"exec", sidecar, "iptables", "-C", "OUTPUT"}, rule...)
		if _, err := arenaDockerRun(ctx, checkArgs...); err == nil {
			continue
		}
		insertArgs := append([]string{"exec", sidecar, "iptables", "-I", "OUTPUT", "1"}, rule...)
		out, err := arenaDockerRun(ctx, insertArgs...)
		if err != nil {
			return fmt.Errorf("放通 sidecar 到宿主 %s:%d 的出口失败: %v: %s", addr, port, err, strings.TrimSpace(out))
		}
	}
	return nil
}

// referencesDockerHost 报告是否有环境值引用宿主别名（决定是否补 --add-host）。
func (e arenaInteractiveEnv) referencesDockerHost() bool {
	for _, kv := range append(append([]string{}, e.Public...), e.Extra...) {
		if strings.Contains(kv, "host.docker.internal") {
			return true
		}
	}
	return false
}

// redactArenaOutput 把 docker 报错里可能回显的凭据值替换掉（error 出界前的兜底）。
func redactArenaOutput(out string, extraEnv []string) string {
	for _, kv := range extraEnv {
		if i := strings.Index(kv, "="); i > 0 {
			if v := kv[i+1:]; len(v) >= 8 {
				out = strings.ReplaceAll(out, v, "***")
			}
		}
	}
	return out
}

type arenaInteractiveReq struct {
	TaskID int64 `json:"task_id"`
}

// POST /api/arena/attempts/{id}/interactive/start — 本地起 interactive worker。
func (s *Server) arenaAttemptInteractiveStart(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	var req arenaInteractiveReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if req.TaskID <= 0 {
		writeErr(w, http.StatusBadRequest, "task_id 必须为正整数")
		return
	}
	if att.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能启动 interactive worker")
		return
	}
	// per-attempt 串行化：close 会持同一把锁，因此「通过预检 → 阻塞在远程 access →
	// close 清零 → 醒来继续建容器」这条窗口被关掉；拿到锁后再复核一次状态，
	// 排队期间被关掉的 attempt 直接拒绝。
	release, lerr := s.m.pg.LockArenaAttempt(r.Context(), att.ID)
	if lerr != nil {
		writeErr(w, http.StatusInternalServerError, "串行化 attempt 启动失败: "+lerr.Error())
		return
	}
	defer release()
	if cur, gerr := s.m.pg.GetAttempt(att.ID); gerr != nil {
		writeErr(w, http.StatusInternalServerError, "读取 attempt 失败: "+gerr.Error())
		return
	} else if cur.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能启动 interactive worker")
		return
	}
	if !s.canAccessTask(r, req.TaskID) {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(req.TaskID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if mode != challengeModeSolve {
		writeErr(w, http.StatusUnprocessableEntity, "只有 solve 模式的题目可以起 interactive worker")
		return
	}
	if card.Arena == nil || card.Arena.AttemptDBID != att.ID {
		writeErr(w, http.StatusUnprocessableEntity, "题目未绑定本次 arena attempt")
		return
	}
	token, err := arenaSolverToken(att)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "solver token 不可用: "+err.Error())
		return
	}
	client, account, err := s.arenaClientForAccount(att.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "构造 Arena 客户端失败: "+err.Error())
		return
	}
	// 端点可能随环境起停变化：起容器前重新读一次 access，顺带刷新脱敏快照。
	ctx := r.Context()
	acc, err := client.GetAttemptAccess(ctx, att.AttemptRef)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "读取 attempt 接入信息失败: "+err.Error())
		return
	}
	if raw, serr := arenaAccessSnapshot(acc); serr == nil {
		_ = s.m.pg.UpdateAttemptAccess(att.ID, raw)
	}
	net, err := s.prepareArenaNetworkLocked(ctx, att, acc)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "准备网络通道失败: "+err.Error())
		return
	}
	env, err := s.buildArenaInteractiveEnv(att, account, card, token, net)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	name, err := s.startArenaInteractiveWorker(ctx, att.ID, req.TaskID, net, env)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"container": name,
		"task_id":   req.TaskID,
		"mode":      arenaInteractiveLabel,
		"network":   net.Kind(),
	})
}

// POST /api/arena/attempts/{id}/interactive/stop — 停掉本地 interactive worker（幂等）。
func (s *Server) arenaAttemptInteractiveStop(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatform(w) {
		return
	}
	att, ok := s.arenaAttemptForRequest(w, r)
	if !ok {
		return
	}
	var req arenaInteractiveReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if req.TaskID <= 0 {
		writeErr(w, http.StatusBadRequest, "task_id 必须为正整数")
		return
	}
	// 与 start 同一把锁：停容器不能与「正在创建的容器」交错，否则两边的 docker
	// 操作会互相覆盖（先停后建留下跑着的容器，先建后停留下已删的容器）。
	release, lerr := s.m.pg.LockArenaAttempt(r.Context(), att.ID)
	if lerr != nil {
		writeErr(w, http.StatusInternalServerError, "串行化 attempt 停止失败: "+lerr.Error())
		return
	}
	defer release()
	// close 的终态写入不持这把锁，因此排队/预检时读到的 active 可能已经过期；
	// 拿到锁后复核一次，终态 attempt 拒绝任何 interactive 副作用。
	if cur, gerr := s.m.pg.GetAttempt(att.ID); gerr != nil {
		writeErr(w, http.StatusInternalServerError, "读取 attempt 失败: "+gerr.Error())
		return
	} else if cur.Status != db.ArenaAttemptActive {
		writeErr(w, http.StatusConflict, "attempt 已关闭，不能操作 interactive worker")
		return
	}
	// 绑定校验与 start 同口径：容器名按 body 的 task_id 推导，不校验绑定就会
	// 让同 owner 停掉别的 attempt 的容器。
	if !s.canAccessTask(r, req.TaskID) {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(req.TaskID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if card.Arena == nil || card.Arena.AttemptDBID != att.ID {
		writeErr(w, http.StatusUnprocessableEntity, "题目未绑定本次 arena attempt")
		return
	}
	name := arenaInteractiveContainerName(req.TaskID)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	// 容器侧复核：同名容器可能是别的 attempt 的遗留或外部占用，起容器时打的
	// 标签才是唯一可信归属。只有「容器确认不在」与「双标签匹配」是可行动
	// 结论；缺标签、非法标签与 inspect 错误一律拒绝删除（fail-closed）。
	switch arenaInteractiveLabelProbe(ctx, name, att.ID, req.TaskID) {
	case arenaLabelMatch:
	case arenaLabelAbsent:
		writeJSON(w, http.StatusOK, map[string]any{"container": name, "stopped": true})
		return
	default:
		writeErr(w, http.StatusConflict, "容器归属无法核验或与本次 attempt 不符，拒绝删除")
		return
	}
	if out, err := arenaDockerRun(ctx, "rm", "-f", name); err != nil && !isNoSuchContainer(out) {
		writeErr(w, http.StatusBadGateway, "停止 interactive worker 失败: "+strings.TrimSpace(out))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"container": name, "stopped": true})
}

// arenaLabelProbe 是同名容器归属探测的可行动结论：确认不在、标签匹配、
// 标签不匹配、不可核验（缺标签/非法标签/inspect 错误）。
type arenaLabelProbe int

const (
	arenaLabelAbsent arenaLabelProbe = iota
	arenaLabelMatch
	arenaLabelMismatch
	arenaLabelUnverifiable
)

// arenaInteractiveLabelProbe 探测同名容器的 attempt/task 标签归属。
// inspect 的「容器不存在」（No such object）是唯一允许放行的错误形态；
// 其余任何错误与标签缺失都归为不可核验，调用方必须拒绝删除。
func arenaInteractiveLabelProbe(ctx context.Context, name string, attemptID, taskID int64) arenaLabelProbe {
	out, err := arenaDockerRun(ctx, "inspect", "-f",
		`{{index .Config.Labels "`+arenaAttemptLabelKey+`"}} {{index .Config.Labels "`+arenaTaskLabelKey+`"}}`, name)
	if err != nil {
		if isNoSuchContainer(out) {
			return arenaLabelAbsent
		}
		return arenaLabelUnverifiable
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 {
		return arenaLabelUnverifiable
	}
	a, aerr := strconv.ParseInt(fields[0], 10, 64)
	t, terr := strconv.ParseInt(fields[1], 10, 64)
	if aerr != nil || terr != nil {
		return arenaLabelUnverifiable
	}
	if a == attemptID && t == taskID {
		return arenaLabelMatch
	}
	return arenaLabelMismatch
}

// arenaInteractiveContainerStatus 读容器退出状态（测试与排障用；不存在时 ok=false）。
func arenaInteractiveContainerStatus(ctx context.Context, taskID int64) (running bool, exitCode int, ok bool) {
	out, err := runDockerCLI(ctx, "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", arenaInteractiveContainerName(taskID))
	if err != nil {
		return false, 0, false
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 {
		return false, 0, false
	}
	code, cerr := strconv.Atoi(fields[1])
	if cerr != nil {
		return false, 0, false
	}
	return fields[0] == "true", code, true
}
