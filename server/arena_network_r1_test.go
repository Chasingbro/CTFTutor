package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
)

// Task 8 修复轮 R1 的单元/登记层验收：资源登记完整性（F1）、停止失败进收口
// 重试（F2）、start/close 串行化（F4）、宿主别名改写（F5 的纯函数部分）。
// 真容器验收在 arena_network_lab_test.go。

// createR1ArenaAttempt 建一个带单题绑定的 active attempt 并返回它和绑定的任务 id。
func createR1ArenaAttempt(t *testing.T, s *Server, do func(string, string, any) (int, map[string]any),
	accountID int64, competitionID string) (db.ArenaAttempt, int64) {
	t.Helper()
	taskID := createArenaTestTask(t, do)
	code, out := do("POST", "/api/arena/attempts", map[string]any{
		"account_id": accountID, "competition_id": competitionID,
		"bindings": []map[string]any{{"task_id": taskID, "challenge_id": "ch-1", "unique_code": "UC-R1"}},
	})
	if code != 201 {
		t.Fatalf("create attempt: %d (%v)", code, out)
	}
	attemptID := int64(out["attempt"].(map[string]any)["id"].(float64))
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		t.Fatalf("读 attempt %d: %v", attemptID, err)
	}
	return att, taskID
}

func countArenaRows(t *testing.T, s *Server, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.m.pg.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

// TestArenaWireGuardRegisterThenCloseCleansResidual 覆盖 F1：
// 连接行一落地就带通道登记；重复准备复用同一行（不撞 attempt 唯一索引）；
// 登记缺失的残留也能被 close 补查并连同配置目录一起清掉；终态 attempt 拒绝再准备。
func TestArenaWireGuardRegisterThenCloseCleansResidual(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, _ := createR1ArenaAttempt(t, s, do, accountID, "comp-r1-wg")

	cidrs := []string{"10.0.0.0/8"}
	connID, err := s.registerArenaWireGuardChannel(att, "10.8.0.1:51820", cidrs)
	if err != nil {
		t.Fatalf("登记 WireGuard 通道: %v", err)
	}
	if connID <= 0 {
		t.Fatalf("连接 id = %d", connID)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, att.ID); n != 1 {
		t.Fatalf("建行后通道登记 = %d 行, want 1（登记必须先于写配置/起 sidecar）", n)
	}
	ch, err := s.m.pg.ArenaChannelByKind(att.ID, db.ArenaChannelWireGuard)
	if err != nil || ch.VPNConnectionID != connID || ch.Endpoint != "10.8.0.1:51820" {
		t.Fatalf("通道登记 = %+v, %v, want conn %d", ch, err, connID)
	}

	// 再次准备（同一 access 重放）必须复用同一行：attempt 唯一索引不允许第二行。
	again, err := s.registerArenaWireGuardChannel(att, "10.8.0.1:51820", cidrs)
	if err != nil || again != connID {
		t.Fatalf("重复登记 = %d, %v, want 复用 %d", again, err, connID)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM vpn_connections WHERE arena_attempt_id=$1`, att.ID); n != 1 {
		t.Fatalf("重复登记后 sidecar 行 = %d, want 1", n)
	}

	// 模拟「配置已写、sidecar 未起、通道登记丢失」：连接行与配置目录都在，容器不存在。
	cfgDir := s.vpnSup().configDir(connID)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, arenaWireGuardConfigFile), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.DeleteArenaChannels(att.ID); err != nil {
		t.Fatal(err)
	}

	// 通道登记缺失时 prepare 也要认领残留行，而不是新建（新建会撞唯一索引）。
	adopted, err := s.registerArenaWireGuardChannel(att, "10.8.0.1:51820", cidrs)
	if err != nil || adopted != connID {
		t.Fatalf("残留认领 = %d, %v, want %d", adopted, err, connID)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM vpn_connections WHERE arena_attempt_id=$1`, att.ID); n != 1 {
		t.Fatalf("认领后 sidecar 行 = %d, want 1", n)
	}
	// 再模拟一次登记丢失：close 只凭连接行也必须收干净。
	if _, err := s.m.pg.DeleteArenaChannels(att.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM vpn_connections WHERE arena_attempt_id=$1`, att.ID); n != 0 {
		t.Fatalf("close 后 sidecar 行残留 %d", n)
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("close 后配置目录应已删除: %v", err)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, att.ID); n != 0 {
		t.Fatalf("close 后通道登记残留 %d 行", n)
	}

	// 终态 attempt 拒绝再准备：否则 close 收回之后又会建出带凭据的通道。
	if _, err := s.prepareArenaNetwork(context.Background(), att, platform.AttemptAccess{}); !errors.Is(err, db.ErrArenaAttemptClosed) {
		t.Fatalf("终态 attempt 准备通道 = %v, want ErrArenaAttemptClosed", err)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, att.ID); n != 0 {
		t.Fatalf("被拒的准备留下了 %d 行通道登记", n)
	}
}

// TestArenaCloseReportsContainerStopFailure 覆盖 F2 的失败语义：容器停止失败时
// close 不得宣称成功（收口错误要能出界），恢复后重试必须清零。
func TestArenaCloseReportsContainerStopFailure(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, _ := createR1ArenaAttempt(t, s, do, accountID, "comp-r1-stopfail")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}

	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(context.Context, ...string) (string, error) {
		return "", errors.New("injected docker daemon failure")
	}
	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err == nil {
		t.Fatal("容器停止失败时 close 必须返回收口错误")
	} else {
		var teardown *arenaChannelTeardownError
		if !errors.As(err, &teardown) {
			t.Fatalf("close 错误 = %T %v, want *arenaChannelTeardownError", err, err)
		}
	}
	// 本地终态照落（授权收回不是尽力而为），残留由重试清。
	closed, err := s.m.pg.GetAttempt(att.ID)
	if err != nil || closed.Status != db.ArenaAttemptClosed {
		t.Fatalf("close 失败时的本地终态 = %+v, %v", closed, err)
	}

	arenaDockerRun = orig
	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("docker 恢复后重试 close: %v", err)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, att.ID); n != 0 {
		t.Fatalf("重试后通道登记残留 %d 行", n)
	}
	if _, err := os.Stat(s.arenaSecretsDir(att.ID)); !os.IsNotExist(err) {
		t.Fatalf("重试后凭据目录应已删除: %v", err)
	}
}

// TestArenaDockerStopFailureEntersCleanupRetry 覆盖 F2 与 Task 6 的衔接：
// 容器停止失败让收口返回错误，批次落待清理意图而不是被标记清理成功；
// docker 恢复后下一 tick 重试成功并落原定终态。
func TestArenaDockerStopFailureEntersCleanupRetry(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	batchID, attemptID, _ := pendingArenaBatch(t, s, do, accountID, "comp-r1-marker", "flag{arena-r1-marker}")
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, attemptID); n != 1 {
		t.Fatalf("派题后通道登记 = %d, want 1（环境准备要触发通道准备）", n)
	}

	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(context.Context, ...string) (string, error) {
		return "", errors.New("injected docker daemon failure")
	}
	path := "/api/ctf/evaluations/" + strconv.FormatInt(batchID, 10) + "/cancel"
	if code, body := do("POST", path, nil); code != 500 {
		t.Fatalf("容器停不下来时取消 = %d, want 500 (%v)", code, body)
	}
	assertCleanupMarker(t, s, batchID)

	arenaDockerRun = orig
	s.tickEvaluations()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "canceled" {
		t.Fatalf("重试后批次 = %+v, %v, want canceled", batch, err)
	}
}

// ---------- F4：start 与 close 的串行化 ----------

// TestArenaInteractiveStartCloseSerialized 覆盖 F4：start 通过预检后阻塞在
// 远程 access，close 必须等它结束再收口；close 之后 attempt 拒绝再启动。
// 全程用 channel 屏障（无 sleep）。
func TestArenaInteractiveStartCloseSerialized(t *testing.T) {
	s, do, fake, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r1-serialize")
	if _, err := s.m.pg.Exec(`UPDATE arena_attempts SET solver_token_ref=$2 WHERE id=$1`,
		att.ID, "env:CTF_R1_SOLVER_TOKEN"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTF_R1_SOLVER_TOKEN", "{{SECRET_2wqk9sx3}}")
	if _, err := s.m.pg.Exec(`UPDATE tasks SET mode='solve', challenge_card=jsonb_set(COALESCE(challenge_card,'{}'::jsonb),'{verify_mode}', to_jsonb('auto'::text)) WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	// 模型出口留空：start 会在组装容器环境时被拒（422），因此 unit 用例里不跑 docker。
	// 屏障要证明的是锁的顺序，不是容器能不能起。
	t.Setenv("ARENA_MODEL_PROXY_URL", "")
	t.Setenv("ARENA_MODEL_PROXY_MODEL", "")
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("LLM_MODEL", "")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	closeSignals := make(chan struct{}, 1)
	fake.mu.Lock()
	fake.accessEntered = entered
	fake.accessRelease = release
	fake.closeSignals = closeSignals
	fake.mu.Unlock()

	startDone := make(chan int, 1)
	closeDone := make(chan int, 1)
	startPath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/interactive/start"
	closePath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/close"

	go func() {
		code, _ := do("POST", startPath, map[string]any{"task_id": taskID})
		startDone <- code
	}()
	<-entered // start 已拿到锁并阻塞在 access

	go func() {
		code, _ := do("POST", closePath, nil)
		closeDone <- code
	}()
	<-closeSignals // close 已打完平台 close，接下来必须等在途 start

	// 在途 start 还卡在 access 上：close 的销毁必须在它落地之后才能开始，
	// 因此这里不允许看到 close 完成（有界等待，判据是完成顺序而不是睡眠）。
	select {
	case code := <-closeDone:
		t.Fatalf("close 未等待在途 start 就完成了（code=%d）", code)
	case <-time.After(2 * time.Second):
	}

	close(release)
	startCode := <-startDone
	closeCode := <-closeDone
	// start 苏醒时 attempt 已落终态：它必须被拒（prepare 的 active 复核），不能
	// 在 close 收回之后再建出带凭据的通道或容器。
	if startCode != 502 {
		t.Fatalf("start = %d, want 502（终态 attempt 的通道准备被拒）", startCode)
	}
	if closeCode != 200 {
		t.Fatalf("close = %d, want 200", closeCode)
	}

	closed, err := s.m.pg.GetAttempt(att.ID)
	if err != nil || closed.Status != db.ArenaAttemptClosed {
		t.Fatalf("close 后 attempt = %+v, %v", closed, err)
	}
	if n := countArenaRows(t, s, `SELECT count(*) FROM arena_channels WHERE attempt_id=$1`, att.ID); n != 0 {
		t.Fatalf("并发后通道登记残留 %d 行", n)
	}
	if _, err := os.Stat(s.arenaSecretsDir(att.ID)); !os.IsNotExist(err) {
		t.Fatalf("并发后凭据目录残留: %v", err)
	}

	// 终态 attempt 上的 start 必须被拒。
	if code, body := do("POST", startPath, map[string]any{"task_id": taskID}); code != 409 {
		t.Fatalf("终态 attempt 启动 = %d, want 409 (%v)", code, body)
	}
}

// TestArenaInteractiveStopClosedRejected 覆盖 I1 残留：close 的终态写入不持
// attempt 锁，stop 预检读到的 active 可能已经过期；拿到锁后必须复核并拒绝，
// 不许对终态 attempt 执行 docker 副作用（前端 GET 复核挡不住 GET 与 POST 之间的
// 并发 close）。active stop 对照步证明记录器确实观察到 stop 的 docker 路径，
// 终态零调用不是恒真。
func TestArenaInteractiveStopClosedRejected(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r1-stopguard")
	stopPath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/interactive/stop"
	closePath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/close"

	dockerTouched := false
	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		dockerTouched = true
		if args[0] == "inspect" {
			return strconv.FormatInt(att.ID, 10) + " " + strconv.FormatInt(taskID, 10), nil
		}
		return "", nil
	}

	// 对照：active attempt 上的 stop 走到 docker 缝并被记录器捕获。
	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 200 {
		t.Fatalf("active attempt 停止 = %d, want 200 (%v)", code, body)
	}
	if !dockerTouched {
		t.Fatal("记录器未观察到 stop 的 docker 路径，后续零调用断言将恒真")
	}
	dockerTouched = false

	if code, body := do("POST", closePath, nil); code != 200 {
		t.Fatalf("close = %d, want 200 (%v)", code, body)
	}
	dockerTouched = false

	code, body := do("POST", stopPath, map[string]any{"task_id": taskID})
	if code != 409 {
		t.Fatalf("终态 attempt 停止 = %d, want 409 (%v)", code, body)
	}
	if dockerTouched {
		t.Fatal("终态 stop 不许触达 docker 副作用")
	}
}

// TestArenaInteractiveStopForeignTaskRejected 覆盖 Task 10 I1：stop 按 body 的
// task_id 推导容器名，不校验绑定就会让同 owner 停掉另一 attempt 的容器。
// 绑定到别的 attempt 的 task 必须被拒且零 docker 调用；绑定内对照步证明
// 零调用断言非恒真。
func TestArenaInteractiveStopForeignTaskRejected(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	attA, taskA := createR1ArenaAttempt(t, s, do, accountID, "comp-t10-stopA")
	_, taskB := createR1ArenaAttempt(t, s, do, accountID, "comp-t10-stopB")
	stopA := "/api/arena/attempts/" + strconv.FormatInt(attA.ID, 10) + "/interactive/stop"

	dockerCalls := 0
	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		dockerCalls++
		if args[0] == "inspect" {
			return strconv.FormatInt(attA.ID, 10) + " " + strconv.FormatInt(taskA, 10), nil
		}
		return "", nil
	}

	if code, body := do("POST", stopA, map[string]any{"task_id": taskB}); code != 422 {
		t.Fatalf("跨 attempt 停止 = %d, want 422 (%v)", code, body)
	}
	if dockerCalls != 0 {
		t.Fatalf("跨 attempt 停止触达 docker %d 次，必须为零", dockerCalls)
	}

	if code, body := do("POST", stopA, map[string]any{"task_id": taskA}); code != 200 {
		t.Fatalf("绑定内停止 = %d, want 200 (%v)", code, body)
	}
	if dockerCalls == 0 {
		t.Fatal("记录器未观察到 stop 的 docker 路径，负例零调用断言恒真")
	}
}

// TestArenaInteractiveStopLabelMismatchRejected 覆盖 Task 10 I1 容器侧复核：
// 绑定校验通过后，同名容器若 attempt/task 标签不属于本 attempt（遗留或外部
// 占用），rm 必须被拒绝；标签匹配的对照步必须放行删除。
func TestArenaInteractiveStopLabelMismatchRejected(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-t10-stoplabel")
	stopPath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/interactive/stop"

	rmCalls := 0
	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rm" {
			rmCalls++
		}
		// 标签属于别的 attempt/task：容器存在但归属不符。
		return "99999 88888", nil
	}

	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 409 {
		t.Fatalf("标签不符停止 = %d, want 409 (%v)", code, body)
	}
	if rmCalls != 0 {
		t.Fatalf("标签不符停止执行了 %d 次 rm，必须为零", rmCalls)
	}

	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rm" {
			rmCalls++
		}
		return strconv.FormatInt(att.ID, 10) + " " + strconv.FormatInt(taskID, 10), nil
	}
	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 200 {
		t.Fatalf("标签匹配停止 = %d, want 200 (%v)", code, body)
	}
	if rmCalls != 1 {
		t.Fatalf("标签匹配停止 rm = %d, want 1", rmCalls)
	}
}

// ---------- F5：宿主别名改写（纯函数部分） ----------

// TestArenaInteractiveEnvDockerHostRewrite 覆盖 F5 的地址改写与端口收集：
// 共享 sidecar netns 时宿主别名要换成 netns 内可达地址，并据此放通围栏端口。
func TestArenaInteractiveEnvDockerHostRewrite(t *testing.T) {
	env := arenaInteractiveEnv{
		Public: []string{
			"ARENA_MODEL_PROXY_URL=http://host.docker.internal:4010/v1",
			"BENCHMARK_BASE_URL=https://arena.example.test",
		},
		Secret: []string{"BENCHMARK_TOKEN"},
		Extra:  []string{"ARENA_SOLVER_BASE_URL=http://host.docker.internal:4010"},
	}
	if ports := env.dockerHostPorts(); !reflect.DeepEqual(ports, []int{4010}) {
		t.Fatalf("宿主端口 = %v, want [4010]", ports)
	}
	rewritten := env.rewriteDockerHost("172.17.0.1")
	for _, kv := range append(append([]string{}, rewritten.Public...), rewritten.Extra...) {
		if strings.Contains(kv, arenaDockerHostAlias) {
			t.Fatalf("地址未改写: %s", kv)
		}
	}
	if rewritten.Public[0] != "ARENA_MODEL_PROXY_URL=http://172.17.0.1:4010/v1" {
		t.Fatalf("改写结果 = %q", rewritten.Public[0])
	}
	if rewritten.Secret[0] != "BENCHMARK_TOKEN" {
		t.Fatalf("凭据变量名不该被改写: %q", rewritten.Secret[0])
	}
	if env.Public[0] != "ARENA_MODEL_PROXY_URL=http://host.docker.internal:4010/v1" {
		t.Fatal("rewriteDockerHost 不应修改原值")
	}
	// 没有宿主引用时不产生端口，调用方也不会去放通围栏。
	bare := arenaInteractiveEnv{Public: []string{"BENCHMARK_BASE_URL=https://arena.example.test"}}
	if ports := bare.dockerHostPorts(); len(ports) != 0 {
		t.Fatalf("无宿主引用时端口 = %v, want 空", ports)
	}
	if bare.referencesDockerHost() {
		t.Fatal("无宿主引用时不应要求改写")
	}
}

// TestArenaInteractiveStopUnverifiableRejected 覆盖 Task 10 re-review I1 残留：
// 容器归属无法核验（缺标签、inspect 非「不存在」错误）必须拒绝删除；
// 容器确认不在则幂等成功且无需 rm。绑定校验已在前面挡掉跨 attempt 场景。
func TestArenaInteractiveStopUnverifiableRejected(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-t10-unverif")
	stopPath := "/api/arena/attempts/" + strconv.FormatInt(att.ID, 10) + "/interactive/stop"

	rmCalls := 0
	orig := arenaDockerRun
	t.Cleanup(func() { arenaDockerRun = orig })
	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rm" {
			rmCalls++
		}
		// 容器存在但标签缺失：docker 模板对缺标签回 <no value>。
		return "<no value> <no value>", nil
	}
	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 409 {
		t.Fatalf("缺标签停止 = %d, want 409 (%v)", code, body)
	}
	if rmCalls != 0 {
		t.Fatalf("缺标签停止执行了 %d 次 rm，必须为零", rmCalls)
	}

	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rm" {
			rmCalls++
		}
		// inspect 失败且不是「容器不存在」：daemon/权限错误一律拒绝。
		return "Error response from daemon: permission denied", errors.New("docker daemon error")
	}
	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 409 {
		t.Fatalf("inspect 错误停止 = %d, want 409 (%v)", code, body)
	}
	if rmCalls != 0 {
		t.Fatalf("inspect 错误停止执行了 %d 次 rm，必须为零", rmCalls)
	}

	arenaDockerRun = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "rm" {
			rmCalls++
		}
		return "Error: No such object: " + arenaInteractiveContainerName(taskID), errors.New("exit 1")
	}
	if code, body := do("POST", stopPath, map[string]any{"task_id": taskID}); code != 200 {
		t.Fatalf("容器确认不在 = %d, want 200 (%v)", code, body)
	}
	if rmCalls != 0 {
		t.Fatalf("容器确认不在仍执行了 %d 次 rm，必须为零", rmCalls)
	}
}
