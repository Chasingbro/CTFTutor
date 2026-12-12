package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// TestArenaWireGuardInteractiveLab 覆盖 F5：WireGuard sidecar + interactive worker +
// 宿主模型/求解出口的组合。共享 netns 时不能再传 --add-host（docker 会 exit 125），
// 宿主别名改写为该 netns 内可达的网关地址，并在 sidecar 围栏里按端口放通。
func TestArenaWireGuardInteractiveLab(t *testing.T) {
	if os.Getenv("CTF_VPN_LAB") != "1" || os.Getenv("CTF_ARENA_LAB") != "1" {
		t.Skip("WireGuard 组合演练默认关闭：CTF_VPN_LAB=1 CTF_ARENA_LAB=1 + 独立测试库时运行")
	}
	requireArenaDocker(t)
	workerImage := buildArenaWorkerLabImage(t)
	sidecarImage := strings.TrimSpace(os.Getenv("CTF_VPN_SIDECAR_IMAGE"))
	if sidecarImage == "" {
		sidecarImage = vpnSidecarImageDefault
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if out, err := dockerRunOutput(t, ctx, nil, "image", "inspect", sidecarImage); err != nil {
		t.Fatalf("sidecar 镜像 %s 不可用: %v: %s", sidecarImage, err, out)
	}

	suffix := serverUniqueSuffix()
	srvName := "arena-wgint-srv-" + suffix
	dockerRemove(t, srvName)
	t.Cleanup(func() { dockerRemove(t, srvName) })

	wgKey := func(gen, stdin string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--entrypoint", "wg", sidecarImage, gen)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wg %s: %v: %s", gen, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	srvPriv := wgKey("genkey", "")
	srvPub := wgKey("pubkey", srvPriv)
	cliPriv := wgKey("genkey", "")
	cliPub := wgKey("pubkey", cliPriv)
	srvScript := strings.Join([]string{
		"set -e",
		"cat > /run/wg0.conf <<EOG",
		"[Interface]",
		"PrivateKey = $SRV_PRIV",
		"Address = 10.99.0.1/24",
		"ListenPort = 51820",
		"[Peer]",
		"PublicKey = $CLI_PUB",
		"AllowedIPs = 10.99.0.3/32",
		"EOG",
		"wg-quick up /run/wg0.conf",
		"exec sleep infinity",
	}, "\n")
	dockerMust(t, ctx, "run", "-d", "--name", srvName, "--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"-e", "SRV_PRIV="+srvPriv, "-e", "CLI_PUB="+cliPub, "--entrypoint", "sh", sidecarImage, "-c", srvScript)
	srvIP := dockerMust(t, ctx, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", srvName)

	s, do, fake, accountID := newArenaTestServer(t)
	const (
		solverToken = "arena-r1-solver-token-value"
		uniqueCode  = "UC-R1-WGINT"
		wantFlag    = "flag{arena_r1_wg_interactive}"
	)
	fake.mu.Lock()
	fake.accessOverride = map[string]any{
		"attempt_id": "att-1",
		"wireguard": map[string]any{
			"endpoint": srvIP + ":51820", "public_key": srvPub,
			"address": "10.99.0.3/32", "private_key": cliPriv,
		},
	}
	fake.mu.Unlock()

	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": "comp-r1-wgint", "mode": "interactive",
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-r1", "unique_code": uniqueCode}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	t.Setenv("CTF_ARENA_LAB_SOLVER_TOKEN", solverToken)
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET solver_token_ref=$2 WHERE id=$1`,
		attemptID, "env:CTF_ARENA_LAB_SOLVER_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE tasks SET mode='solve', challenge_card=jsonb_set(COALESCE(challenge_card,'{}'::jsonb),'{verify_mode}', to_jsonb('auto'::text)) WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.closeArenaAttemptChain(context.Background(), attemptID)
	})

	// 求解面必须让共享 netns 可达（容器内访问的是网关地址）：绑 0.0.0.0 的双 URL 服务。
	var solverMu sync.Mutex
	var solverSubmits []string
	var solverHeaders []string
	solverCloses := 0
	solverHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi/v1/challenges":
			solverMu.Lock()
			solverHeaders = append(solverHeaders, r.Header.Get("BENCHMARK_TOKEN"))
			solverMu.Unlock()
			writeTestJSON(w, 200, []map[string]any{{
				"unique_code": uniqueCode, "description": "Solve the local lab challenge.",
				"difficulty": "easy", "total_score": 100, "flag_count": 1,
			}})
		case "/openapi/v1/challenges/submit":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			solverMu.Lock()
			solverSubmits = append(solverSubmits, body["flag"])
			solverMu.Unlock()
			writeTestJSON(w, 200, map[string]any{"correct": body["flag"] == wantFlag, "message": "judged"})
		case "/openapi/v1/challenges/close":
			solverMu.Lock()
			solverCloses++
			solverMu.Unlock()
			writeTestJSON(w, 200, map[string]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, solverDockerURL := dualURLServer(t, solverHandler)

	var modelMu sync.Mutex
	modelHits := 0
	modelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelMu.Lock()
		modelHits++
		modelMu.Unlock()
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeFrame := func(v any) {
			raw, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeFrame(map[string]any{"choices": []map[string]any{{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": "Solved. The flag is " + wantFlag}, "finish_reason": nil,
		}}})
		writeFrame(map[string]any{
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 17, "completion_tokens": 8},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	_, modelDockerURL := dualURLServer(t, modelHandler)

	t.Setenv("CTF_ARENA_SOLVER_BASE_URL", solverDockerURL)
	t.Setenv("CTF_ARENA_WORKER_IMAGE", workerImage)
	t.Setenv("ARENA_MODEL_PROXY_URL", modelDockerURL+"/v1")
	t.Setenv("ARENA_MODEL_PROXY_MODEL", "arena-r1-wg-model")

	startPath := "/api/arena/attempts/" + strconv.FormatInt(attemptID, 10) + "/interactive/start"
	code, out = do("POST", startPath, map[string]any{"task_id": taskID})
	if code != 201 {
		t.Fatalf("WG + 宿主模型 interactive start = %d, want 201（%v）", code, out)
	}
	container, _ := out["container"].(string)
	if container == "" {
		t.Fatalf("响应缺少 container: %v", out)
	}
	t.Cleanup(func() { dockerRemove(t, container) })
	if body, _ := json.Marshal(out); strings.Contains(string(body), solverToken) || strings.Contains(string(body), cliPriv) {
		t.Fatalf("响应回显了凭据: %s", body)
	}

	// 共享 netns 的宿主出口：sidecar 围栏里必须有按端口的放通规则。
	sidecar := mustArenaChannelSidecar(t, s, attemptID)
	gw, gerr := s.arenaHostGatewayAddr(ctx, sidecar)
	if gerr != nil {
		t.Fatalf("读 sidecar 网关: %v", gerr)
	}
	for _, raw := range []string{solverDockerURL, modelDockerURL} {
		u, perr := url.Parse(raw)
		if perr != nil {
			t.Fatal(perr)
		}
		out, err := dockerRunOutput(t, ctx, nil, "exec", sidecar, "iptables", "-C", "OUTPUT",
			"-d", gw, "-p", "tcp", "--dport", u.Port(), "-j", "ACCEPT")
		if err != nil {
			t.Fatalf("sidecar 未放通宿主 %s:%s: %v: %s", gw, u.Port(), err, out)
		}
	}

	exitCode := -1
	deadline := time.Now().Add(3 * time.Minute)
	for {
		running, code, ok := arenaInteractiveContainerStatus(ctx, taskID)
		if ok && !running {
			exitCode = code
			break
		}
		if time.Now().After(deadline) {
			logs, _ := dockerRunOutput(t, ctx, nil, "logs", "--tail", "40", container)
			t.Fatalf("WG interactive worker 未在时限内退出；日志:\n%s", logs)
		}
		time.Sleep(time.Second)
	}
	logsRaw, _ := dockerRunOutput(t, context.Background(), nil, "logs", container)
	if exitCode != 0 {
		t.Fatalf("WG interactive worker 退出码 = %d, want 0；日志:\n%s", exitCode, logsRaw)
	}
	if !strings.Contains(logsRaw, "event=flag.accepted") {
		t.Fatalf("未看到交 flag 成功事件:\n%s", logsRaw)
	}
	solverMu.Lock()
	headers := append([]string(nil), solverHeaders...)
	submits := append([]string(nil), solverSubmits...)
	closes := solverCloses
	solverMu.Unlock()
	if len(headers) == 0 || headers[0] != solverToken {
		t.Fatalf("求解面收到的 BENCHMARK_TOKEN 不符")
	}
	if len(submits) != 1 || submits[0] != wantFlag {
		t.Fatalf("提交的 flag = %v", submits)
	}
	if closes != 1 {
		t.Fatalf("关闭环境调用 = %d, want 1", closes)
	}
	modelMu.Lock()
	hits := modelHits
	modelMu.Unlock()
	if hits == 0 {
		t.Fatal("宿主模型出口未收到请求")
	}
	t.Logf("[arena-lab] PASS F5：WG netns + interactive + 宿主出口（网关 %s，模型命中 %d 次）", gw, hits)
}

// mustArenaChannelSidecar 返回 attempt 登记的 WireGuard sidecar 容器名。
func mustArenaChannelSidecar(t *testing.T, s *Server, attemptID int64) string {
	t.Helper()
	ch, err := s.m.pg.ArenaChannelByKind(attemptID, db.ArenaChannelWireGuard)
	if err != nil || ch.VPNConnectionID <= 0 {
		t.Fatalf("WireGuard 通道登记缺失: %+v %v", ch, err)
	}
	conn, cerr := s.m.pg.VPNConnectionByID(ch.VPNConnectionID)
	if cerr != nil || conn.Status != db.VPNStateRunning {
		t.Fatalf("sidecar 状态 = %+v, %v", conn, cerr)
	}
	return conn.ContainerName
}
