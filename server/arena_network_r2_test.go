package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
)

// Task 8 修复轮 R2：Arena 评测工具容器纳入 attempt 收口（N1）与普通 Arena 任务
// 不依赖 benchmark.enabled（F3）的单元验收。真容器链在 arena_network_lab_test.go。

// fakeLabelTemplate 匹配 docker inspect -f 里的单个标签占位。
var fakeLabelTemplate = regexp.MustCompile(`\{\{index \.Config\.Labels "([^"]+)"\}\}`)

// fakeArenaDocker 是工具容器生命周期的最小 docker 替身：记录创建参数（含标签）、
// 按名/按标签枚举、可注入指定容器的删除失败。
type fakeArenaDocker struct {
	mu      sync.Mutex
	calls   [][]string
	nextID  int
	byName  map[string]string            // 容器名 → 容器 id
	labels  map[string]map[string]string // 容器名 → 标签
	failRM  map[string]bool              // 容器名 → 删除注入失败
	runHits int
}

func newFakeArenaDocker() *fakeArenaDocker {
	return &fakeArenaDocker{
		byName: map[string]string{},
		labels: map[string]map[string]string{},
		failRM: map[string]bool{},
	}
}

func (f *fakeArenaDocker) install(t *testing.T) {
	t.Helper()
	origRun, origEnv, origArena := benchmarkDockerRun, benchmarkDockerRunEnv, arenaDockerRun
	benchmarkDockerRun = f.cli
	benchmarkDockerRunEnv = func(ctx context.Context, _ []string, args ...string) (string, error) {
		return f.cli(ctx, args...)
	}
	arenaDockerRun = f.cli
	t.Cleanup(func() {
		benchmarkDockerRun, benchmarkDockerRunEnv, arenaDockerRun = origRun, origEnv, origArena
	})
}

func (f *fakeArenaDocker) cli(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), args...))
	switch args[0] {
	case "run":
		name, labels := "", map[string]string{}
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--name":
				if i+1 < len(args) {
					name = args[i+1]
					i++
				}
			case "--label":
				if i+1 < len(args) {
					if k, v, ok := strings.Cut(args[i+1], "="); ok {
						labels[k] = v
					}
					i++
				}
			}
		}
		f.runHits++
		f.nextID++
		id := fmt.Sprintf("cid-%d", f.nextID)
		f.byName[name] = id
		f.labels[name] = labels
		return id + "\n", nil
	case "inspect":
		name := args[len(args)-1]
		if _, ok := f.byName[name]; !ok {
			msg := "Error: No such object: " + name
			return msg, errors.New(msg)
		}
		// 标签模板（-f '{{index .Config.Labels "k"}}|...'）按容器实际标签回填；
		// 缺失标签按 docker 的 <no value> 呈现，供复用前的标签校验断言。
		if len(args) >= 3 && args[1] == "-f" && strings.Contains(args[2], ".Config.Labels") {
			return fakeLabelTemplate.ReplaceAllStringFunc(args[2], func(m string) string {
				match := fakeLabelTemplate.FindStringSubmatch(m)
				if v, ok := f.labels[name][match[1]]; ok {
					return v
				}
				return "<no value>"
			}) + "\n", nil
		}
		return "true\n", nil
	case "rm":
		name := args[len(args)-1]
		if f.failRM[name] {
			msg := "injected rm failure for " + name
			return msg, errors.New(msg)
		}
		resolved := name
		if _, ok := f.byName[name]; !ok {
			for n, id := range f.byName {
				if id == name {
					resolved = n
					break
				}
			}
		}
		if _, ok := f.byName[resolved]; !ok {
			msg := "Error response from daemon: No such container: " + name
			return msg, errors.New(msg)
		}
		delete(f.byName, resolved)
		delete(f.labels, resolved)
		return resolved + "\n", nil
	case "ps":
		// ps -aq --filter label=k=v
		filterK, filterV := "", ""
		for i := 1; i < len(args); i++ {
			if args[i] == "--filter" && i+1 < len(args) {
				if v, ok := strings.CutPrefix(args[i+1], "label="); ok {
					filterK, filterV, _ = strings.Cut(v, "=")
				}
			}
		}
		var ids []string
		for name, labels := range f.labels {
			if filterK != "" && labels[filterK] != filterV {
				continue
			}
			ids = append(ids, f.byName[name])
		}
		return strings.Join(ids, "\n"), nil
	}
	return "", nil
}

func (f *fakeArenaDocker) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.byName[name]
	return ok
}

func (f *fakeArenaDocker) label(name, key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.labels[name][key]
}

// seedRunning 预置一个已运行的同名容器（labels 为空模拟升级前遗留的无标签容器）。
func (f *fakeArenaDocker) seedRunning(name string, labels map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.byName[name] = fmt.Sprintf("cid-%d", f.nextID)
	cp := map[string]string{}
	for k, v := range labels {
		cp[k] = v
	}
	f.labels[name] = cp
}

// dropLabels 抹掉容器标签，模拟 close 时遇到的无标签遗留容器（生产里来自旧版本）。
func (f *fakeArenaDocker) dropLabels(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels[name] = map[string]string{}
}

// TestArenaBenchWorkerContainerLabeledAndClosed 覆盖 N1：工具容器带 attempt 标签；
// close 在任务行已删除（按任务名查不到）时仍按标签回收。
func TestArenaBenchWorkerContainerLabeledAndClosed(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r2-label")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	docker := newFakeArenaDocker()
	docker.install(t)

	name, err := s.EnsureBenchmarkWorkerContainer(context.Background(), taskID, 0)
	if err != nil {
		t.Fatalf("EnsureBenchmarkWorkerContainer: %v", err)
	}
	if name != benchmarkWorkerContainerName(taskID) {
		t.Fatalf("容器名 = %q", name)
	}
	if got := docker.label(name, arenaAttemptLabelKey); got != strconv.FormatInt(att.ID, 10) {
		t.Fatalf("attempt 标签 = %q, want %d", got, att.ID)
	}
	if got := docker.label(name, arenaTaskLabelKey); got != strconv.FormatInt(taskID, 10) {
		t.Fatalf("任务标签 = %q, want %d", got, taskID)
	}

	// 任务行删除后 TasksBoundToArenaAttempt 不再列出它，只剩 attempt 标签可定位。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if bound, err := s.m.pg.TasksBoundToArenaAttempt(att.ID); err != nil || len(bound) != 0 {
		t.Fatalf("删除后绑定任务 = %v, %v", bound, err)
	}
	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if docker.has(name) {
		t.Fatalf("close 后工具容器仍在: %s", name)
	}
	assertArenaChannelsCleared(t, s, att.ID)
}

// TestArenaEnsureWorkerRejectedAfterClose 覆盖 N1 的交错：close 与 Ensure 同时在途时，
// Ensure 必须等 close 落下终态并拿到锁，再按 active 复核拒绝创建（屏障无 sleep）。
func TestArenaEnsureWorkerRejectedAfterClose(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r2-barrier")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	docker := newFakeArenaDocker()
	docker.install(t)

	release, err := s.m.pg.LockArenaAttempt(context.Background(), att.ID)
	if err != nil {
		t.Fatalf("hold attempt lock: %v", err)
	}
	entered := make(chan struct{})
	origBarrier := arenaEnsureWorkerBarrier
	t.Cleanup(func() { arenaEnsureWorkerBarrier = origBarrier })
	arenaEnsureWorkerBarrier = func() { close(entered) }

	ensureDone := make(chan error, 1)
	go func() {
		_, e := s.EnsureBenchmarkWorkerContainer(context.Background(), taskID, 0)
		ensureDone <- e
	}()
	<-entered // Ensure 已到锁前，此刻它还没有拿到锁
	if _, err := s.m.pg.CloseAttempt(att.ID); err != nil {
		t.Fatalf("close attempt: %v", err)
	}
	release()

	select {
	case e := <-ensureDone:
		if !errors.Is(e, db.ErrArenaAttemptClosed) {
			t.Fatalf("Ensure 错误 = %v, want ErrArenaAttemptClosed", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Ensure 未在持锁端释放后返回")
	}
	if docker.runHits != 0 {
		t.Fatalf("终态 attempt 上仍发起了 %d 次容器创建", docker.runHits)
	}
	if docker.has(benchmarkWorkerContainerName(taskID)) {
		t.Fatal("终态 attempt 上建出了工具容器")
	}
}

// TestArenaBenchWorkerRemoveFailureEntersCleanupRetry 覆盖 N1 的删除失败语义：
// 工具容器删不掉时收口报错并保留清理意图；docker 恢复后重试清零。
func TestArenaBenchWorkerRemoveFailureEntersCleanupRetry(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	docker := newFakeArenaDocker()
	docker.install(t)
	batchID, attemptID, taskID := pendingArenaBatch(t, s, do, accountID, "comp-r2-rmfail", "flag{arena-r2-rmfail}")

	name, err := s.EnsureBenchmarkWorkerContainer(context.Background(), taskID, 0)
	if err != nil {
		t.Fatalf("EnsureBenchmarkWorkerContainer: %v", err)
	}
	docker.mu.Lock()
	docker.failRM[name] = true
	docker.failRM[docker.byName[name]] = true // 标签枚举按容器 id 删除，同样要失败
	docker.mu.Unlock()

	path := "/api/ctf/evaluations/" + strconv.FormatInt(batchID, 10) + "/cancel"
	if code, body := do("POST", path, nil); code != 500 {
		t.Fatalf("工具容器删不掉时取消 = %d, want 500 (%v)", code, body)
	}
	assertCleanupMarker(t, s, batchID)
	if !docker.has(name) {
		t.Fatal("删除失败后工具容器不应被宣称已清理")
	}

	docker.mu.Lock()
	delete(docker.failRM, name)
	for _, id := range docker.byName {
		delete(docker.failRM, id)
	}
	docker.mu.Unlock()
	s.tickEvaluations()
	batch, err := s.m.pg.EvaluationBatchByID(batchID)
	if err != nil || batch.Status != "canceled" {
		t.Fatalf("重试后批次 = %+v, %v, want canceled", batch, err)
	}
	if docker.has(name) {
		t.Fatal("重试后工具容器仍在")
	}
	assertArenaChannelsCleared(t, s, attemptID)
}

// TestArenaTaskWithoutBenchmarkUsesContainer 覆盖 F3 的门禁判定：绑定有效 Arena
// 通道的题卡没有 benchmark 段时，容器执行链与宿主出口环境同样生效；未绑定通道
// 的普通任务保持原样。
func TestArenaTaskWithoutBenchmarkUsesContainer(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r2-gate")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	docker := newFakeArenaDocker()
	docker.install(t)

	// 容器不在时：宿主 Bash 仍要拿到 SOCKS5 出口（TaskEnv 门禁）。
	env := s.benchmarkTaskEnv(taskID)
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "ALL_PROXY=socks5h://") {
		t.Fatalf("普通 Arena 任务的宿主 env 缺少 ALL_PROXY: %v", env)
	}
	if !strings.Contains(joined, "u:") && !strings.Contains(joined, "10.8.0.1:1080") {
		t.Fatalf("ALL_PROXY 未指向 attempt 通道: %v", env)
	}

	// 派题准备入口：绑定通道的普通任务进入准备入口并幂等拉起工具容器，但不产出提示词。
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		t.Fatalf("读题卡: %v", err)
	}
	if !s.benchmarkPreparationNeeded(context.Background(), taskID, card) {
		t.Fatal("绑定 Arena 通道的题卡未进入派题准备入口")
	}
	if prompt, perr := s.PrepareBenchmarkContext(context.Background(), taskID, card); perr != nil {
		t.Fatalf("PrepareBenchmarkContext: %v", perr)
	} else if prompt != "" {
		t.Fatalf("普通 Arena 任务不应产出评测提示词: %q", prompt)
	}
	if !docker.has(benchmarkWorkerContainerName(taskID)) {
		t.Fatal("准备入口未拉起工具容器")
	}

	// 容器在跑时：docker_bash 走容器（DockerBashConfig 门禁）。
	cfg := s.benchmarkDockerBashConfig(taskID)
	if cfg.Container != benchmarkWorkerContainerName(taskID) || !cfg.KeepProxy {
		t.Fatalf("无 benchmark 段的 Arena 任务配置 = %+v, want 容器 + KeepProxy", cfg)
	}

	// 非 Arena 且未开 benchmark 的任务：两条链路都保持原样。
	plain := createArenaTestTask(t, do)
	if cfg := s.benchmarkDockerBashConfig(plain); cfg.Container != "" {
		t.Fatalf("普通任务被误判为容器执行: %+v", cfg)
	}
	if env := s.benchmarkTaskEnv(plain); len(env) != 0 {
		t.Fatalf("普通任务被误注入评测 env: %v", env)
	}
	plainCard, _, _, err := s.m.pg.TaskChallengeMeta(plain)
	if err != nil {
		t.Fatalf("读普通题卡: %v", err)
	}
	if s.benchmarkPreparationNeeded(context.Background(), plain, plainCard) {
		t.Fatal("普通任务不应进入派题准备入口")
	}
}

// TestArenaBenchWorkerLegacyUnlabeledContainerRebuilt 覆盖 N1 残留：升级前遗留的
// 同名无标签 running 容器不能被直接复用——Docker 标签不可原地更新，必须先删掉
// 再按本轮 attempt/task 标签重建，否则 close 按标签定位不到它。
func TestArenaBenchWorkerLegacyUnlabeledContainerRebuilt(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r3-legacy")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	docker := newFakeArenaDocker()
	docker.install(t)

	name := benchmarkWorkerContainerName(taskID)
	docker.seedRunning(name, nil) // 升级前遗留：running 但没有 attempt/task 标签

	if got, err := s.EnsureBenchmarkWorkerContainer(context.Background(), taskID, 0); err != nil {
		t.Fatalf("EnsureBenchmarkWorkerContainer: %v", err)
	} else if got != name {
		t.Fatalf("容器名 = %q, want %q", got, name)
	}
	if docker.runHits != 1 {
		t.Fatalf("无标签旧容器应被删除重建，实际创建 %d 次", docker.runHits)
	}
	if got := docker.label(name, arenaAttemptLabelKey); got != strconv.FormatInt(att.ID, 10) {
		t.Fatalf("重建后 attempt 标签 = %q, want %d", got, att.ID)
	}
	if got := docker.label(name, arenaTaskLabelKey); got != strconv.FormatInt(taskID, 10) {
		t.Fatalf("重建后任务标签 = %q, want %d", got, taskID)
	}

	// 任务软删后 close：按标签回收，任务行消失不影响结果。
	if _, err := s.m.pg.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if docker.has(name) {
		t.Fatalf("close 后工具容器仍在: %s", name)
	}
	assertArenaChannelsCleared(t, s, att.ID)
}

// TestArenaBenchWorkerSoftDeletedTaskNameFallback 覆盖 N1 的另一半：close 的任务名
// 兜底必须覆盖已软删除的绑定任务。抹掉容器标签模拟「按标签定位不到」的旧容器，
// 只剩任务名兜底可回收；任务软删除后仍有容器名可循。
func TestArenaBenchWorkerSoftDeletedTaskNameFallback(t *testing.T) {
	s, do, _, accountID := newArenaTestServer(t)
	att, taskID := createR1ArenaAttempt(t, s, do, accountID, "comp-r3-softdel")
	if err := s.prepareArenaSocksChannel(att, platform.SOCKS5Endpoint{
		Host: "10.8.0.1", Port: 1080, Username: "u", Password: "p",
	}); err != nil {
		t.Fatalf("prepare socks channel: %v", err)
	}
	docker := newFakeArenaDocker()
	docker.install(t)

	name, err := s.EnsureBenchmarkWorkerContainer(context.Background(), taskID, 0)
	if err != nil {
		t.Fatalf("EnsureBenchmarkWorkerContainer: %v", err)
	}
	docker.dropLabels(name) // 旧版本容器：标签枚举不到，只能按任务名兜底

	if _, err := s.m.pg.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if bound, err := s.m.pg.TasksBoundToArenaAttempt(att.ID); err != nil || len(bound) != 0 {
		t.Fatalf("软删后存活绑定 = %v, %v（兜底必须不依赖它）", bound, err)
	}
	if incl, err := s.m.pg.TasksBoundToArenaAttemptIncludingDeleted(att.ID); err != nil || len(incl) != 1 || incl[0] != taskID {
		t.Fatalf("含软删绑定 = %v, %v, want [%d]", incl, err, taskID)
	}

	if _, err := s.closeArenaAttemptChain(context.Background(), att.ID); err != nil {
		t.Fatalf("close chain: %v", err)
	}
	if docker.has(name) {
		t.Fatalf("close 未按任务名兜底回收软删任务的容器: %s", name)
	}
	assertArenaChannelsCleared(t, s, att.ID)
}
