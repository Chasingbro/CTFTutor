package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
)

const defaultBenchmarkToolImage = "ctf-toolbox-slim:local"

func benchmarkToolImage() string {
	if v := strings.TrimSpace(os.Getenv("CTF_TOOL_IMAGE")); v != "" {
		return v
	}
	return defaultBenchmarkToolImage
}

func benchmarkWorkerContainerName(taskID int64) string {
	return fmt.Sprintf("ctftutor-bench-worker-%d", taskID)
}

func runDockerCLI(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// EnsureBenchmarkWorkerContainer 为无人评测任务拉起（或复用）专属的 Linux 工具容器。
// 当绑定了 sidecar VPN（kind != "host"）时，容器以 `--network=container:<vpn>` 共享
// OpenVPN 的网络命名空间：10.x 靶场网段透明走 tun0，TSecBench 公网 API 透明走 eth0，
// 完全不受 Windows 宿主机 Clash 代理干扰，且原生支持 nc/nmap/pwntools/python/curl。
func (s *Server) EnsureBenchmarkWorkerContainer(ctx context.Context, taskID int64, vpnConnID int64) (string, error) {
	name := benchmarkWorkerContainerName(taskID)
	// 若同名容器已在运行，先校验是否健康可用。
	if out, err := runDockerCLI(ctx, "inspect", "-f", "{{.State.Running}}", name); err == nil && strings.TrimSpace(out) == "true" {
		return name, nil
	}
	_, _ = runDockerCLI(ctx, "rm", "-f", name)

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

	img := benchmarkToolImage()
	args = append(args, "--entrypoint", "tail", img, "-f", "/dev/null")

	if out, err := runDockerCLIWithEnv(ctx, dockerEnv, args...); err != nil {
		return "", fmt.Errorf("启动评测工具容器（%s）失败: %v: %s", img, err, redactArenaOutput(strings.TrimSpace(out), dockerEnv))
	}

	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := runDockerCLI(checkCtx, "exec", name, "true"); err != nil {
		_, _ = runDockerCLI(context.Background(), "rm", "-f", name)
		return "", fmt.Errorf("评测工具容器就绪检查失败: %v: %s", err, strings.TrimSpace(out))
	}
	return name, nil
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
	_, _ = runDockerCLI(ctx, "rm", "-f", benchmarkWorkerContainerName(taskID))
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
		_, _ = runDockerCLI(ctx, "rm", "-f", name)
		if _, err := s.EnsureBenchmarkWorkerContainer(ctx, tid, vpnConnID); err != nil {
			fmt.Printf("[benchmark-container] 重建任务 %d 工具容器失败: %v\n", tid, err)
		}
	}
}

// benchmarkDockerBashConfig 查询该任务是否应通过 Docker 工具容器执行 Bash。
// 仅对启用了无人评测（benchmark.enabled）且工具容器在运行中的任务返回容器名。
func (s *Server) benchmarkDockerBashConfig(taskID int64) agent.DockerBashConfig {
	if s.m == nil || s.m.pg == nil || taskID <= 0 {
		return agent.DockerBashConfig{}
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Benchmark == nil || !card.Benchmark.Enabled {
		return agent.DockerBashConfig{}
	}
	name := benchmarkWorkerContainerName(taskID)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := runDockerCLI(ctx, "inspect", "-f", "{{.State.Running}}", name); err == nil && strings.TrimSpace(out) == "true" {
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
