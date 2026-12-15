package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

const (
	defaultBenchmarkToolImage       = "ctf-toolbox-slim:local"
	defaultBenchmarkBinaryToolImage = "ctf-toolbox-binary:local"
	defaultBenchmarkToolImageCloud  = "ctf-toolbox-cloud:local"

	ProfilePentest = "pentest"
	ProfileBinary  = "binary"
	ProfileCloud   = "cloud"

	defaultProfileContainerIdleTTL = 10 * time.Minute
)

func benchmarkToolImage() string {
	if v := strings.TrimSpace(os.Getenv("CTF_TOOL_IMAGE")); v != "" {
		return v
	}
	return defaultBenchmarkToolImage
}

func benchmarkToolImageForProfile(profile string) string {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case ProfileBinary:
		if v := strings.TrimSpace(os.Getenv("CTF_TOOL_IMAGE_BINARY")); v != "" {
			return v
		}
		return defaultBenchmarkBinaryToolImage
	case ProfileCloud:
		if v := strings.TrimSpace(os.Getenv("CTF_TOOL_IMAGE_CLOUD")); v != "" {
			return v
		}
		return defaultBenchmarkToolImageCloud
	}
	return benchmarkToolImage()
}

func benchmarkWorkerContainerName(taskID int64) string {
	return fmt.Sprintf("ctftutor-bench-worker-%d", taskID)
}

func benchmarkWorkerContainerNameForProfile(taskID int64, profile string) string {
	p := strings.ToLower(strings.TrimSpace(profile))
	if p == "" || p == ProfilePentest {
		return benchmarkWorkerContainerName(taskID)
	}
	return fmt.Sprintf("%s-%s", benchmarkWorkerContainerName(taskID), p)
}

func canonicalProfileKey(profile string) string {
	p := strings.ToLower(strings.TrimSpace(profile))
	if p == "" {
		return ProfilePentest
	}
	return p
}

func runDockerCLI(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// benchmarkDockerRun / benchmarkDockerRunEnv 是工具容器生命周期的 docker 调用缝
// （与 arenaDockerRun 同构）：测试据此注入创建参数、删除失败与 attempt 交错屏障。
var (
	benchmarkDockerRun    = runDockerCLI
	benchmarkDockerRunEnv = runDockerCLIWithEnv
	// arenaEnsureWorkerBarrier 在工具容器创建拿到 attempt 锁之前被调用，供测试
	// 制造「close 与 Ensure 交错」的确定性屏障（nil 表示不介入）。
	arenaEnsureWorkerBarrier func()

	benchmarkEnsureLocksMu sync.Mutex
	benchmarkEnsureLocks   = map[benchmarkEnsureLockKey]*sync.Mutex{}

	profileContainerLeasesMu sync.Mutex
	profileContainerLeases   = map[profileContainerKey]*profileContainerLease{}
)

type benchmarkEnsureLockKey struct {
	taskID  int64
	profile string
}

type profileContainerKey struct {
	taskID  int64
	profile string
}

type profileContainerLease struct {
	activeRefs    int
	lastUsedAt    time.Time
	containerName string
}

func lockBenchmarkWorkerEnsure(taskID int64) func() {
	return lockBenchmarkWorkerEnsureForProfile(taskID, ProfilePentest)
}

func lockBenchmarkWorkerEnsureForProfile(taskID int64, profile string) func() {
	key := benchmarkEnsureLockKey{taskID: taskID, profile: canonicalProfileKey(profile)}
	benchmarkEnsureLocksMu.Lock()
	mu := benchmarkEnsureLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		benchmarkEnsureLocks[key] = mu
	}
	benchmarkEnsureLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func registerProfileContainerLease(taskID int64, profile, containerName string) {
	if taskID <= 0 {
		return
	}
	key := profileContainerKey{taskID: taskID, profile: canonicalProfileKey(profile)}
	profileContainerLeasesMu.Lock()
	lease := profileContainerLeases[key]
	if lease == nil {
		lease = &profileContainerLease{containerName: containerName}
		profileContainerLeases[key] = lease
	}
	if containerName != "" {
		lease.containerName = containerName
	}
	lease.lastUsedAt = time.Now()
	profileContainerLeasesMu.Unlock()
}

// AcquireProfileContainer 记一次活跃意图引用；只要 activeRefs > 0，空闲回收器绝不回收该容器。
func AcquireProfileContainer(taskID int64, profile string) {
	if taskID <= 0 {
		return
	}
	key := profileContainerKey{taskID: taskID, profile: canonicalProfileKey(profile)}
	profileContainerLeasesMu.Lock()
	lease := profileContainerLeases[key]
	if lease == nil {
		lease = &profileContainerLease{containerName: benchmarkWorkerContainerNameForProfile(taskID, profile)}
		profileContainerLeases[key] = lease
	}
	lease.activeRefs++
	lease.lastUsedAt = time.Now()
	profileContainerLeasesMu.Unlock()
}

// ReleaseProfileContainer 释放一次活跃意图引用，并从此刻重新计算空闲 TTL。
func ReleaseProfileContainer(taskID int64, profile string) {
	if taskID <= 0 {
		return
	}
	key := profileContainerKey{taskID: taskID, profile: canonicalProfileKey(profile)}
	profileContainerLeasesMu.Lock()
	if lease := profileContainerLeases[key]; lease != nil {
		if lease.activeRefs > 0 {
			lease.activeRefs--
		}
		lease.lastUsedAt = time.Now()
	}
	profileContainerLeasesMu.Unlock()
}

// ReapIdleProfileContainers 回收非主容器（pentest 之外）且无活跃引用、空闲已超 TTL 的容器。
func ReapIdleProfileContainers(ctx context.Context, idleTTL time.Duration) []string {
	if idleTTL <= 0 {
		idleTTL = defaultProfileContainerIdleTTL
	}
	type victim struct {
		key  profileContainerKey
		name string
	}
	now := time.Now()
	var victims []victim
	profileContainerLeasesMu.Lock()
	for key, lease := range profileContainerLeases {
		if key.profile == ProfilePentest {
			continue
		}
		if lease.activeRefs > 0 || now.Sub(lease.lastUsedAt) < idleTTL {
			continue
		}
		name := lease.containerName
		if strings.TrimSpace(name) == "" {
			name = benchmarkWorkerContainerNameForProfile(key.taskID, key.profile)
		}
		victims = append(victims, victim{key: key, name: name})
		delete(profileContainerLeases, key)
	}
	profileContainerLeasesMu.Unlock()

	var reaped []string
	for _, v := range victims {
		_, _ = benchmarkDockerRun(ctx, "rm", "-f", v.name)
		reaped = append(reaped, v.name)
	}
	return reaped
}

func clearProfileContainerLeases(taskID int64) {
	if taskID <= 0 {
		return
	}
	profileContainerLeasesMu.Lock()
	for key := range profileContainerLeases {
		if key.taskID == taskID {
			delete(profileContainerLeases, key)
		}
	}
	profileContainerLeasesMu.Unlock()
}

// arenaAttemptIDForTask 返回任务题卡绑定的 attempt id（未绑定返回 0）。
func (s *Server) arenaAttemptIDForTask(taskID int64) int64 {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return 0
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Arena == nil || card.Arena.AttemptDBID <= 0 {
		return 0
	}
	return card.Arena.AttemptDBID
}

// EnsureBenchmarkWorkerContainer 为无人评测任务拉起（或复用）主（pentest）工具容器。
// 当绑定了 sidecar VPN（kind != "host"）时，容器以 `--network=container:<vpn>` 共享
// OpenVPN 的网络命名空间：10.x 靶场网段透明走 tun0，TSecBench 公网 API 透明走 eth0，
// 完全不受 Windows 宿主机 Clash 代理干扰，且原生支持 nc/nmap/pwntools/python/curl。
func (s *Server) EnsureBenchmarkWorkerContainer(ctx context.Context, taskID int64, vpnConnID int64) (string, error) {
	return s.EnsureBenchmarkWorkerContainerForProfile(ctx, taskID, vpnConnID, ProfilePentest)
}

// EnsureBenchmarkWorkerContainerForProfile 按 (taskID, profile) 懒拉起或复用专精工具容器。
// 同一 (taskID, profile) 串行防 125 Conflict，不同 Profile 互不阻塞；所有 Profile 共享
// 同一 OpenVPN 网络命名空间与宿主机 `/work` 卷。
func (s *Server) EnsureBenchmarkWorkerContainerForProfile(ctx context.Context, taskID int64, vpnConnID int64, profile string) (string, error) {
	profile = canonicalProfileKey(profile)
	unlockEnsure := lockBenchmarkWorkerEnsureForProfile(taskID, profile)
	defer unlockEnsure()

	name := benchmarkWorkerContainerNameForProfile(taskID, profile)
	// 绑定 Arena attempt 的任务，工具容器与 interactive 容器同属一次 attempt 的
	// 本地资源：创建必须与 attempt 的 close 串行（同一把 attempt 锁），并在锁内
	// 复核 attempt 仍 active——否则 close 收回之后还能建出一个带出口凭据的容器。
	arenaAttemptID := int64(0)
	if vpnConnID <= 0 {
		arenaAttemptID = s.arenaAttemptIDForTask(taskID)
	}
	if arenaAttemptID > 0 && s.m != nil && s.m.pg != nil {
		if arenaEnsureWorkerBarrier != nil {
			arenaEnsureWorkerBarrier()
		}
		release, lerr := s.m.pg.LockArenaAttempt(ctx, arenaAttemptID)
		if lerr != nil {
			return "", fmt.Errorf("串行化 attempt 工具容器创建失败: %w", lerr)
		}
		defer release()
		cur, gerr := s.m.pg.GetAttempt(arenaAttemptID)
		if gerr != nil {
			return "", fmt.Errorf("复核 attempt #%d 状态失败: %w", arenaAttemptID, gerr)
		}
		if cur.Status != db.ArenaAttemptActive {
			return "", fmt.Errorf("%w：attempt #%d 已关闭，拒绝创建评测工具容器", db.ErrArenaAttemptClosed, arenaAttemptID)
		}
	}
	// 若同名容器已在运行，先校验是否健康可用。Arena 路径还要求标签与本轮
	// attempt/task 一致：升级前遗留的无标签容器不能被直接复用（close 会按标签
	// 定位不到它，任务软删后名称兜底也可能失效），Docker 标签不可原地更新，
	// 只能删掉按新标签重建。非 Arena 路径保持原有复用语义。
	if out, err := benchmarkDockerRun(ctx, "inspect", "-f", "{{.State.Running}}", name); err == nil && strings.TrimSpace(out) == "true" {
		if arenaAttemptID <= 0 || s.arenaWorkerContainerLabeled(ctx, name, arenaAttemptID, taskID) {
			registerProfileContainerLease(taskID, profile, name)
			return name, nil
		}
	}
	_, _ = benchmarkDockerRun(ctx, "rm", "-f", name)

	workDir := filepath.Join(s.m.dir, "tasks", fmt.Sprintf("%d", taskID))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", fmt.Errorf("创建任务工作目录失败: %w", err)
	}
	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		absWorkDir = workDir
	}

	var dockerEnv []string
	args := []string{
		"run", "-d",
		"--name", name,
		"-v", absWorkDir + ":/work",
		"-w", "/work",
		"--restart", "no",
	}
	if arenaAttemptID > 0 {
		// 与 interactive 容器同一套标签：close 按 attempt 标签定位容器，
		// 任务行被删（题卡快照已不在）也照样能清。
		args = append(args,
			"--label", arenaAttemptLabelKey+"="+strconv.FormatInt(arenaAttemptID, 10),
			"--label", arenaTaskLabelKey+"="+strconv.FormatInt(taskID, 10),
		)
	}

	if vpnConnID > 0 && s.m != nil && s.m.pg != nil {
		conn, verr := s.m.pg.VPNConnectionByID(vpnConnID)
		if verr != nil {
			return "", fmt.Errorf("绑定的 VPN 通道 #%d 不存在: %w", vpnConnID, verr)
		}
		if conn.Kind != "host" {
			// 若 VPN sidecar 尚未启动，自动尝试拉起，避免用户手动切换页面。
			if conn.Status != db.VPNStateRunning {
				started, serr := s.vpnSup().Start(ctx, conn)
				if serr != nil {
					return "", fmt.Errorf("自动启动 VPN 通道「%s」失败: %w", conn.Label, serr)
				}
				conn = started
			}
			vpnName := strings.TrimSpace(conn.ContainerName)
			if vpnName == "" {
				vpnName = vpnContainerName(conn.ID)
			}
			args = append(args, "--network", "container:"+vpnName)
		}
	} else if s.m != nil && s.m.pg != nil {
		// 题卡绑定 arena attempt 时，工具容器按 attempt 登记的通道出站：有
		// WireGuard sidecar 就共享 netns，否则注入 SOCKS5 出口。未绑定的任务
		// 得到空视图，命令行与既有行为逐字节一致。
		net, nerr := s.arenaNetworkForTask(ctx, taskID)
		if nerr != nil {
			return "", fmt.Errorf("准备 Arena 网络通道失败: %w", nerr)
		}
		if net.Sidecar != "" {
			args = append(args, "--network", "container:"+net.Sidecar)
		} else if net.ProxyURL != "" {
			// 平台 API 留在 NO_PROXY 里直连：SOCKS5 出口只承载靶场流量，
			// 求解面/评测平台仍走 eth0（与 solver 客户端的 Proxy:nil 一致）。
			args = append(args, "-e", "ALL_PROXY", "-e", "all_proxy",
				"-e", "NO_PROXY", "-e", "no_proxy")
			noProxy := arenaNoProxy(s.arenaTaskPlatformHost(taskID))
			dockerEnv = append(dockerEnv,
				"ALL_PROXY="+net.ProxyURL, "all_proxy="+net.ProxyURL,
				"NO_PROXY="+noProxy, "no_proxy="+noProxy)
		}
	}

	img := benchmarkToolImageForProfile(profile)
	args = append(args, "--entrypoint", "tail", img, "-f", "/dev/null")

	if out, err := benchmarkDockerRunEnv(ctx, dockerEnv, args...); err != nil {
		return "", fmt.Errorf("启动评测工具容器（%s）失败: %v: %s", img, err, redactArenaOutput(strings.TrimSpace(out), dockerEnv))
	}

	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := benchmarkDockerRun(checkCtx, "exec", name, "true"); err != nil {
		_, _ = benchmarkDockerRun(context.Background(), "rm", "-f", name)
		return "", fmt.Errorf("评测工具容器就绪检查失败: %v: %s", err, strings.TrimSpace(out))
	}
	registerProfileContainerLease(taskID, profile, name)
	return name, nil
}

// arenaWorkerContainerLabeled 检查已存在的同名工具容器是否带着本轮 attempt/task
// 标签。无标签（升级前遗留）或标签不符都返回 false，调用方据此删除重建；inspect
// 本身失败同样按「不可复用」处理，宁可重建也不复用来源不明的容器。
func (s *Server) arenaWorkerContainerLabeled(ctx context.Context, name string, attemptID, taskID int64) bool {
	out, err := benchmarkDockerRun(ctx, "inspect", "-f",
		`{{index .Config.Labels "`+arenaAttemptLabelKey+`"}}|{{index .Config.Labels "`+arenaTaskLabelKey+`"}}`,
		name)
	if err != nil {
		return false
	}
	want := strconv.FormatInt(attemptID, 10) + "|" + strconv.FormatInt(taskID, 10)
	return strings.TrimSpace(out) == want
}

// StopBenchmarkWorkerContainer 停止并移除任务专属的工具容器（幂等）。
func (s *Server) StopBenchmarkWorkerContainer(ctx context.Context, taskID int64) {
	cleanupBenchmarkWorkerContainer(taskID)
}

func cleanupBenchmarkWorkerContainer(taskID int64) {
	if taskID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	names := []string{
		benchmarkWorkerContainerName(taskID),
		benchmarkWorkerContainerNameForProfile(taskID, ProfileBinary),
		benchmarkWorkerContainerNameForProfile(taskID, ProfileCloud),
	}
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}

	profileContainerLeasesMu.Lock()
	for key, lease := range profileContainerLeases {
		if key.taskID != taskID {
			continue
		}
		name := strings.TrimSpace(lease.containerName)
		if name == "" {
			name = benchmarkWorkerContainerNameForProfile(taskID, key.profile)
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		delete(profileContainerLeases, key)
	}
	profileContainerLeasesMu.Unlock()

	for _, name := range names {
		_, _ = benchmarkDockerRun(ctx, "rm", "-f", name)
	}
}

// ReattachBenchmarkContainersForVPN 在 OpenVPN/WireGuard sidecar 重建后，自动重建绑定该 VPN 的
// 活跃无人评测工具容器，防止旧工具容器仍挂在已销毁 sidecar 的孤儿 netns 上导致断网。
// 因为 /work 绑定挂载在宿主机 data/tasks/<id> 目录，重建容器不会丢失任何解题文件。
func (s *Server) ReattachBenchmarkContainersForVPN(ctx context.Context, vpnConnID, accountID int64) {
	if s == nil || s.m == nil || s.m.pg == nil || vpnConnID <= 0 {
		return
	}
	rows, err := s.m.pg.Query(`SELECT id FROM tasks
		WHERE status IN ('created','running','paused')
		  AND COALESCE(challenge_card->'benchmark'->>'enabled', '') = 'true'
		  AND (
			(CASE WHEN (challenge_card->'benchmark'->>'vpn_connection_id') ~ '^[0-9]+$'
			      THEN (challenge_card->'benchmark'->>'vpn_connection_id')::bigint ELSE 0 END) = $1
			OR (
				COALESCE((challenge_card->'benchmark'->>'vpn_connection_id'), '') IN ('', '0')
				AND (CASE WHEN (challenge_card->'benchmark'->>'account_id') ~ '^[0-9]+$'
				          THEN (challenge_card->'benchmark'->>'account_id')::bigint ELSE 0 END) = $2
			)
		  )`, vpnConnID, accountID)
	if err != nil {
		return
	}
	defer rows.Close()
	var taskIDs []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && id > 0 {
			taskIDs = append(taskIDs, id)
		}
	}
	for _, tid := range taskIDs {
		name := benchmarkWorkerContainerName(tid)
		_, _ = benchmarkDockerRun(ctx, "rm", "-f", name)
		if _, err := s.EnsureBenchmarkWorkerContainer(ctx, tid, vpnConnID); err != nil {
			fmt.Printf("[benchmark-container] 重建任务 %d 工具容器失败: %v\n", tid, err)
		}
	}
}

// benchmarkDockerBashConfig 查询该任务是否应通过 Docker 工具容器执行 Bash。
// 启用了无人评测（benchmark.enabled）或绑定了有效 Arena 通道的任务，且工具容器
// 在运行中时返回容器名；其余任务照旧走宿主机 Bash。
func (s *Server) benchmarkDockerBashConfig(taskID int64) agent.DockerBashConfig {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return agent.DockerBashConfig{}
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		return agent.DockerBashConfig{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if card.Benchmark == nil || !card.Benchmark.Enabled {
		// 普通 Arena 题卡只有 arena 段：同样需要容器执行（出站凭据只在容器 env 里）。
		if net, nerr := s.arenaNetworkForTask(ctx, taskID); nerr != nil || net.Kind() == "" {
			return agent.DockerBashConfig{}
		}
	}
	name := benchmarkWorkerContainerName(taskID)
	if out, err := benchmarkDockerRun(ctx, "inspect", "-f", "{{.State.Running}}", name); err == nil && strings.TrimSpace(out) == "true" {
		hostWorkDir := filepath.Join(s.m.dir, "tasks", fmt.Sprintf("%d", taskID))
		if abs, aerr := filepath.Abs(hostWorkDir); aerr == nil {
			hostWorkDir = abs
		}
		cfg := agent.DockerBashConfig{Container: name, WorkDir: "/work", HostWorkDir: hostWorkDir}
		// SOCKS5 通道把带凭据的出口注进容器 env；exec 时保留它，真实 Bash 才走同一出口。
		if net, nerr := s.arenaNetworkForTask(ctx, taskID); nerr == nil && net.ProxyURL != "" {
			cfg.KeepProxy = true
		}
		return cfg
	}
	return agent.DockerBashConfig{}
}
