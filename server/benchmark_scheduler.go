package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// ---------- 无人评测确定性调度器（容器租约 + 难度熔断 + L1 快扫 + 实时战况） ----------
//
// 解决 #2759 真实 Trace 暴露的三大痛点：
//  1. 难度分级单题硬熔断：Easy 20轮/5m、Medium 30轮/8m、Hard 40轮/12m，彻底杜绝单题烧掉 82M Token；
//  2. 引用计数容器租约：Worker 领题前后端确定性 start，退出时 defer close（同题双 Worker 共享 1 槽）；
//  3. L1 确定性快扫（零 LLM Token）：容器首次启动后 15 秒内探测 HTTP/端口并写入统一情报图；
//  4. 实时战况 API：GET /api/tasks/{id}/benchmark/status 直拉平台进度 + 本地已拿 Flag 汇总。

// 匹配通用题号格式（如 c-06、f1-05、g-05、bctf2026-16、chal-01 等）。
var tsecCodePattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9]{0,12}-[0-9]{1,4})\b`)
var maxActiveCapRe = regexp.MustCompile(`(?i)max active challenge instances reached\s*\((\d+)\)`)

type benchmarkIntentMeta struct {
	UniqueCode string
	Difficulty string // easy | medium | hard
}

// parseBenchmarkIntentMeta 从意图文本/JSON 中提取 TSecBench 题号（如 c-06、f1-05）与难度。
func parseBenchmarkIntentMeta(payload []byte) benchmarkIntentMeta {
	raw := string(payload)
	var p struct {
		Summary string `json:"summary"`
		Text    string `json:"text"`
	}
	if json.Unmarshal(payload, &p) == nil {
		if strings.TrimSpace(p.Summary) != "" {
			raw = p.Summary
		} else if strings.TrimSpace(p.Text) != "" {
			raw = p.Text
		}
	}
	meta := benchmarkIntentMeta{Difficulty: "medium"}
	if m := tsecCodePattern.FindStringSubmatch(raw); len(m) > 1 {
		meta.UniqueCode = strings.ToLower(m[1])
	}
	low := strings.ToLower(raw)
	switch {
	case strings.Contains(low, "hard") || strings.Contains(low, "500") || strings.Contains(low, "400") || strings.Contains(low, "高难"):
		meta.Difficulty = "hard"
	case strings.Contains(low, "easy") || strings.Contains(low, "100") || strings.Contains(low, "简单"):
		meta.Difficulty = "easy"
	default:
		meta.Difficulty = "medium"
	}
	return meta
}

// benchmarkBudgetForDifficulty 按难度返回单题硬熔断上限（轮数 + 墙钟时长）。
func benchmarkBudgetForDifficulty(diff string) agent.RunBudgetOverride {
	switch diff {
	case "easy":
		return agent.RunBudgetOverride{MaxTurns: 20, MaxDuration: 5 * time.Minute}
	case "hard":
		return agent.RunBudgetOverride{MaxTurns: 40, MaxDuration: 12 * time.Minute}
	default:
		return agent.RunBudgetOverride{MaxTurns: 30, MaxDuration: 8 * time.Minute}
	}
}

// benchmarkBudgetForChallenge 实现 S1-1 弹性步数预算：
// 多 Flag（flagCount >= 2）或 Hard 题使用 TaskStrategyConfig.MultiFlagTurnBudget（默认 70，30–120），
// 常规单 Flag Easy/Medium 保持 20/30 步轻量预算不变。
func benchmarkBudgetForChallenge(diff string, flagCount int, cfg db.TaskStrategyConfig) agent.RunBudgetOverride {
	if flagCount >= 2 || diff == "hard" {
		turns := cfg.MultiFlagTurnBudget
		if turns < 30 {
			turns = 70
		}
		dur := 22 * time.Minute
		if flagCount >= 2 {
			dur = 25 * time.Minute
		}
		return agent.RunBudgetOverride{MaxTurns: turns, MaxDuration: dur}
	}
	return benchmarkBudgetForDifficulty(diff)
}

type benchmarkLeaseKey struct {
	taskID     int64
	uniqueCode string
}

type benchmarkLeaseEntry struct {
	refcount  int
	addrs     []string
	reconRan  bool
	hotHeld   bool
	hotSince  time.Time
	idleTimer *time.Timer
	closeFn   func()
}

type benchmarkLeaseManager struct {
	mu               sync.Mutex
	leases           map[benchmarkLeaseKey]*benchmarkLeaseEntry
	effectiveCap     map[int64]int                          // taskID -> learned platform container hard cap (default min(config,3))
	ipUsage          map[int64]map[string]map[string]string // taskID -> ip -> uniqueCode -> addr
	ipWarned         map[string]bool                        // 去重键：同任务同题同碰撞对只写一次告警节点
	zeroYieldStreaks map[benchmarkLeaseKey]int              // consecutive exhausted intents with 0 new facts/findings
}

var globalBenchmarkLeases = &benchmarkLeaseManager{
	leases:           map[benchmarkLeaseKey]*benchmarkLeaseEntry{},
	effectiveCap:     map[int64]int{},
	ipUsage:          map[int64]map[string]map[string]string{},
	ipWarned:         map[string]bool{},
	zeroYieldStreaks: map[benchmarkLeaseKey]int{},
}

func (m *benchmarkLeaseManager) clearIPUsageLocked(taskID int64, uniqueCode string) {
	byIP := m.ipUsage[taskID]
	if byIP == nil {
		return
	}
	for ip, codes := range byIP {
		delete(codes, uniqueCode)
		if len(codes) == 0 {
			delete(byIP, ip)
		}
	}
}

func (m *benchmarkLeaseManager) activeCountLocked(taskID int64) int {
	n := 0
	for k := range m.leases {
		if k.taskID == taskID {
			n++
		}
	}
	return n
}

func (m *benchmarkLeaseManager) capForTaskLocked(taskID int64, configured int) int {
	if c, ok := m.effectiveCap[taskID]; ok && c > 0 {
		return c
	}
	if configured <= 0 {
		return 3
	}
	return configured
}

func extractHostFromAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	if idx := strings.IndexByte(addr, '/'); idx >= 0 {
		addr = addr[:idx]
	}
	if idx := strings.LastIndexByte(addr, ':'); idx > 0 {
		return addr[:idx]
	}
	return addr
}

// recordBenchmarkZeroYield tracks consecutive exhausted attempts with zero progress;
// after 2 consecutive zero-yield runs, writes a confirmed demotion fact so Planner sinks the challenge.
func (s *Server) recordBenchmarkZeroYield(t *Task, intent *db.Node, state string, wrote agent.WriteCounts) {
	if t == nil || t.Store == nil || intent == nil || state != "exhausted" {
		return
	}
	taskID := mustParseInt64(t.ID)
	meta := parseBenchmarkIntentMeta(intent.Payload)
	if meta.UniqueCode == "" {
		return
	}
	key := benchmarkLeaseKey{taskID: taskID, uniqueCode: meta.UniqueCode}
	globalBenchmarkLeases.mu.Lock()
	if wrote.Facts == 0 && wrote.Findings == 0 {
		globalBenchmarkLeases.zeroYieldStreaks[key]++
	} else {
		globalBenchmarkLeases.zeroYieldStreaks[key] = 0
	}
	streak := globalBenchmarkLeases.zeroYieldStreaks[key]
	globalBenchmarkLeases.mu.Unlock()

	if streak >= 2 {
		_, _ = t.Store.AddNode(db.KindFact, map[string]any{
			"summary":       fmt.Sprintf("【低产题沉底提示】%s 已连续 %d 轮耗尽且 0 突破，建议 Planner 暂缓/沉底该题，优先把容器槽位让给其他高把握题目。", meta.UniqueCode, streak),
			"challenge_key": "chal:" + meta.UniqueCode,
			"confidence":    "observed",
		}, 8, db.StateFactConfirmed, "scheduler", nil)
	}
}

func (s *Server) benchmarkPlatformCreds(card db.ChallengeCard) (baseURL, token string) {
	if card.Benchmark == nil || card.Benchmark.AccountID <= 0 || s.m == nil || s.m.pg == nil {
		return "", ""
	}
	acct, err := s.m.pg.PlatformAccountByID(card.Benchmark.AccountID)
	if err != nil {
		return "", ""
	}
	baseURL = strings.TrimSpace(acct.BaseURL)
	if baseURL == "" && card.Benchmark.AdapterID > 0 {
		if ad, aerr := s.m.pg.PlatformAdapterByID(card.Benchmark.AdapterID); aerr == nil {
			baseURL = specBaseURLFor(ad)
		}
	}
	creds, err := s.credsForAccount(acct)
	if err != nil {
		return baseURL, ""
	}
	token = strings.TrimSpace(creds["BENCHMARK_TOKEN"])
	if token == "" {
		for _, v := range creds {
			if strings.TrimSpace(v) != "" {
				token = strings.TrimSpace(v)
				break
			}
		}
	}
	return strings.TrimRight(baseURL, "/"), token
}

// solverForCreds 是 benchmark 调度器唯一的 Solver 构造边界：调用链（start/close/list）
// 只持有 solver.Solver 接口，具体平台的实现选择收敛在这里。目前只交付 TSecBench。
func solverForCreds(baseURL, token string) solver.Solver {
	return solver.NewTSecBench(baseURL, token, nil)
}

// callBenchmarkPlatformAPI 直接调用平台 API（禁用本机代理劫持）。容器 start/close
// 已收敛到 solver 接口；它只服务 status 的题单快照拉取——快照要存平台原文，
// solver.List 只回结构化结果，所以这条直连路径保留。
func callBenchmarkPlatformAPI(ctx context.Context, method, fullURL, token string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, fullURL, nil)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set("BENCHMARK_TOKEN", token)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	cli := &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	return resp.StatusCode, body, nil
}

// prepareBenchmarkWorkerRun 在 Worker 开始执行意图前挂载：
//  1. 按难度的单题硬熔断预算（MaxTurns + MaxDuration）；
//  2. 若意图绑定了具体题号（如 c-06），经引用计数租约确定性启动题目容器；
//  3. 首次启动容器时执行 15 秒确定性 L1 横向快扫并写入统一情报图（零 LLM Token）；
//  4. 返回 release() 供 Worker 结束/中断/超时时 defer 调用，引用归零自动 close 题目容器。
func (s *Server) prepareBenchmarkWorkerRun(ctx context.Context, t *Task, intent *db.Node) (context.Context, func()) {
	noop := func() {}
	if s == nil || s.m == nil || s.m.pg == nil || t == nil || intent == nil {
		return ctx, noop
	}
	taskID := mustParseInt64(t.ID)
	if taskID <= 0 {
		return ctx, noop
	}
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil || card.Benchmark == nil || !card.Benchmark.Enabled {
		return ctx, noop
	}

	meta := parseBenchmarkIntentMeta(intent.Payload)
	stratCfg := db.NormalizeStrategyConfig(card.Strategy, true)
	flagCount := 1
	if meta.UniqueCode != "" {
		if st, serr := s.m.pg.GetTaskChallengeState(taskID, "chal:"+meta.UniqueCode); serr == nil && st != nil && st.FlagsTotal > flagCount {
			flagCount = st.FlagsTotal
		}
	}
	var payloadHints struct {
		FlagCount int `json:"flag_count"`
	}
	_ = json.Unmarshal(intent.Payload, &payloadHints)
	if payloadHints.FlagCount > flagCount {
		flagCount = payloadHints.FlagCount
	}
	budget := benchmarkBudgetForChallenge(meta.Difficulty, flagCount, stratCfg)
	budgetCtx := agent.WithRunBudget(ctx, budget)

	if meta.UniqueCode == "" {
		return budgetCtx, noop
	}
	chalStateKey := "chal:" + meta.UniqueCode

	baseURL, token := s.benchmarkPlatformCreds(card)
	if baseURL == "" || token == "" {
		// 无平台凭据（如仅绑定 Arena attempt 的题）：仍按能力域 Profile 懒拉起专精
		// 容器并配对租约，保证二进制镜像就绪与接力前隧道探活不缺席。
		return s.prepareProfileRun(budgetCtx, taskID, card, chalStateKey, t, intent)
	}
	sc := solverForCreds(baseURL, token)

	key := benchmarkLeaseKey{taskID: taskID, uniqueCode: meta.UniqueCode}
	configuredCap := card.Benchmark.MaxActiveChallenges
	if configuredCap <= 0 {
		configuredCap = 3
	}
	// 槽位互斥排队：若本任务活跃租约已达平台真实上限，先优先回收其他题目的闲置热容器，
	// 仍满槽时再有序等待（最多 45s），避免盲目 start 撞额或互关别人容器。
	waitDeadline := time.Now().Add(45 * time.Second)
	var entry *benchmarkLeaseEntry
	firstAcquire := false
	reusedHot := false
	for {
		var evictedClose func()
		globalBenchmarkLeases.mu.Lock()
		if cur := globalBenchmarkLeases.leases[key]; cur != nil {
			if cur.idleTimer != nil {
				cur.idleTimer.Stop()
				cur.idleTimer = nil
			}
			if cur.hotHeld {
				reusedHot = true
				cur.hotHeld = false
			}
			entry = cur
			entry.refcount++
			globalBenchmarkLeases.mu.Unlock()
			break
		}
		capN := globalBenchmarkLeases.capForTaskLocked(taskID, configuredCap)
		if globalBenchmarkLeases.activeCountLocked(taskID) >= capN {
			// 槽位已满时，优先驱逐同任务中最老的一条热保活闲置容器（refcount==0 && hotHeld），腾出真实槽位。
			var oldestKey benchmarkLeaseKey
			var oldest *benchmarkLeaseEntry
			for k, v := range globalBenchmarkLeases.leases {
				if k.taskID == taskID && k != key && v.refcount == 0 && v.hotHeld {
					if oldest == nil || v.hotSince.Before(oldest.hotSince) {
						oldest = v
						oldestKey = k
					}
				}
			}
			if oldest != nil {
				if oldest.idleTimer != nil {
					oldest.idleTimer.Stop()
					oldest.idleTimer = nil
				}
				evictedClose = oldest.closeFn
				delete(globalBenchmarkLeases.leases, oldestKey)
				globalBenchmarkLeases.clearIPUsageLocked(oldestKey.taskID, oldestKey.uniqueCode)
			}
		}
		if globalBenchmarkLeases.activeCountLocked(taskID) < capN || time.Now().After(waitDeadline) || ctx.Err() != nil {
			entry = &benchmarkLeaseEntry{refcount: 1}
			globalBenchmarkLeases.leases[key] = entry
			firstAcquire = true
			globalBenchmarkLeases.mu.Unlock()
			if evictedClose != nil {
				evictedClose()
			}
			break
		}
		globalBenchmarkLeases.mu.Unlock()
		if evictedClose != nil {
			evictedClose()
			continue
		}
		select {
		case <-ctx.Done():
			return budgetCtx, noop
		case <-time.After(2 * time.Second):
		}
	}

	if reusedHot {
		hot := true
		_ = s.m.pg.RecordChallengeMetric(taskID, chalStateKey, db.ChallengeMetrics{HotReuses: 1}, &hot, nil, nil)
		log.Printf("[benchmark-lease] task=%d hot-reused container %s (0 restart)", taskID, meta.UniqueCode)
	}

	if firstAcquire {
		startRes, serr := sc.Start(ctx, meta.UniqueCode)
		if serr == nil && startRes.StatusCode == http.StatusOK {
			hot := true
			var ftPtr *int
			if flagCount > 1 {
				fc := flagCount
				ftPtr = &fc
			}
			_ = s.m.pg.RecordChallengeMetric(taskID, chalStateKey, db.ChallengeMetrics{ContainerRestarts: 1}, &hot, nil, ftPtr)
			if len(startRes.ContainerAddr) > 0 {
				var collisionPeers []string
				shouldEmitWarn := false
				globalBenchmarkLeases.mu.Lock()
				entry.addrs = startRes.ContainerAddr
				if globalBenchmarkLeases.ipUsage[taskID] == nil {
					globalBenchmarkLeases.ipUsage[taskID] = map[string]map[string]string{}
				}
				for _, addr := range startRes.ContainerAddr {
					ip := extractHostFromAddr(addr)
					if ip == "" {
						continue
					}
					if globalBenchmarkLeases.ipUsage[taskID][ip] == nil {
						globalBenchmarkLeases.ipUsage[taskID][ip] = map[string]string{}
					}
					for otherCode, otherAddr := range globalBenchmarkLeases.ipUsage[taskID][ip] {
						if otherCode == meta.UniqueCode {
							continue
						}
						// 仅对当前仍处于活跃租约中的其他题告警；已关闭/回收的旧题即时清出，避免平台复用动态 IP 池误报。
						if _, stillActive := globalBenchmarkLeases.leases[benchmarkLeaseKey{taskID: taskID, uniqueCode: otherCode}]; !stillActive {
							delete(globalBenchmarkLeases.ipUsage[taskID][ip], otherCode)
							continue
						}
						collisionPeers = append(collisionPeers, fmt.Sprintf("%s(%s)", otherCode, otherAddr))
					}
					globalBenchmarkLeases.ipUsage[taskID][ip][meta.UniqueCode] = addr
				}
				if len(collisionPeers) > 0 {
					sort.Strings(collisionPeers)
					warnKey := fmt.Sprintf("%d:%s:%s", taskID, meta.UniqueCode, strings.Join(collisionPeers, ","))
					if !globalBenchmarkLeases.ipWarned[warnKey] {
						globalBenchmarkLeases.ipWarned[warnKey] = true
						shouldEmitWarn = true
					}
				}
				globalBenchmarkLeases.mu.Unlock()

				// BUG-5 同 IP 多题复用告警：仅在两题确实同时在线且未重复写入时记入本题目局部黑板。
				if shouldEmitWarn && t.Store != nil {
					_, _ = t.Store.AddNode(db.KindFact, map[string]any{
						"summary":       fmt.Sprintf("⚠️ 同 IP 多题复用告警：%s 目标地址为 %s，同 IP 上存在其他题 %s，请严格只访问本题端口，切勿混淆或关闭其他题容器！", meta.UniqueCode, strings.Join(startRes.ContainerAddr, ", "), strings.Join(collisionPeers, ", ")),
						"challenge_key": "chal:" + meta.UniqueCode,
						"confidence":    "observed",
					}, 9, db.StateFactConfirmed, "scheduler", nil)
				}
				// 后台执行 15 秒确定性 L1 横向快扫（容器内原生走 tun0），结果写入统一情报图。
				go s.runDeterministicL1Scout(taskID, t, intent.ID, meta.UniqueCode, startRes.ContainerAddr)
			}
		} else {
			// 自动探测平台真实硬上限（如 max active challenge instances reached (3)）并永久降 Cap！
			if m := maxActiveCapRe.FindStringSubmatch(string(startRes.Body)); len(m) > 1 {
				var learned int
				if _, scanErr := fmt.Sscanf(m[1], "%d", &learned); scanErr == nil && learned > 0 {
					globalBenchmarkLeases.mu.Lock()
					globalBenchmarkLeases.effectiveCap[taskID] = learned
					globalBenchmarkLeases.mu.Unlock()
					log.Printf("[benchmark-lease] task=%d auto-clamped container cap to platform hard limit=%d", taskID, learned)
				}
			}
			if serr != nil {
				log.Printf("[benchmark-lease] task=%d start %s failed: %v", taskID, meta.UniqueCode, serr)
			}
		}
	}

	// D2/D4：按题面/账本判定本轮生效 Profile，懒拉起对应工具容器并记一次租约
	// （release 时归还）；接力意图在启动前做一次 1 秒隧道探活，结果挂到 ctx 上。
	budgetCtx, profileRelease := s.prepareProfileRun(budgetCtx, taskID, card, chalStateKey, t, intent)

	closeRemote := func() {
		code := 0
		cerr := retryBenchmarkClose(context.Background(), 3, func(attemptCtx context.Context) error {
			subCtx, cancel := context.WithTimeout(attemptCtx, benchmarkCloseAttemptTimeout)
			defer cancel()
			c, err := sc.Close(subCtx, meta.UniqueCode)
			if err == nil {
				code = c
			}
			return err
		})
		hot := false
		_ = s.m.pg.RecordChallengeMetric(taskID, chalStateKey, db.ChallengeMetrics{}, &hot, nil, nil)
		if cerr != nil {
			log.Printf("[benchmark-lease] task=%d close %s failed: %v", taskID, meta.UniqueCode, cerr)
		} else {
			log.Printf("[benchmark-lease] task=%d auto-closed %s (HTTP %d)", taskID, meta.UniqueCode, code)
		}
	}

	released := false
	release := func() {
		// 先检查是否需要热保活（同题仍有待接力意图，或处于 Phase 2 / 未全通关且配置了 HotContainerTTLSec）。
		holdHot := false
		if t != nil && t.Store != nil {
			if hasPending, herr := t.Store.HasOpenIntentForChallenge(chalStateKey); herr == nil && hasPending {
				holdHot = true
			}
		}
		if !holdHot && stratCfg.HotContainerTTLSec > 0 {
			if st, serr := s.m.pg.GetTaskChallengeState(taskID, chalStateKey); serr == nil && st != nil {
				if st.Phase == db.ChallengePhaseIntranetLateral || (st.FlagsTotal > 1 && st.FlagsSolved < st.FlagsTotal) {
					holdHot = true
				}
			}
		}

		globalBenchmarkLeases.mu.Lock()
		if released {
			globalBenchmarkLeases.mu.Unlock()
			return
		}
		released = true
		e := globalBenchmarkLeases.leases[key]
		shouldClose := false
		if e != nil {
			e.refcount--
			if e.refcount <= 0 {
				if holdHot {
					ttl := time.Duration(stratCfg.HotContainerTTLSec) * time.Second
					if ttl < 30*time.Second {
						ttl = 300 * time.Second
					}
					e.refcount = 0
					e.hotHeld = true
					e.hotSince = time.Now()
					e.closeFn = closeRemote
					if e.idleTimer != nil {
						e.idleTimer.Stop()
					}
					e.idleTimer = time.AfterFunc(ttl, func() {
						globalBenchmarkLeases.mu.Lock()
						cur := globalBenchmarkLeases.leases[key]
						if cur == e && cur.refcount == 0 && cur.hotHeld {
							delete(globalBenchmarkLeases.leases, key)
							globalBenchmarkLeases.clearIPUsageLocked(key.taskID, key.uniqueCode)
							globalBenchmarkLeases.mu.Unlock()
							log.Printf("[benchmark-lease] task=%d hot container %s idle TTL(%s) expired, closing", taskID, meta.UniqueCode, ttl)
							closeRemote()
							return
						}
						globalBenchmarkLeases.mu.Unlock()
					})
					globalBenchmarkLeases.mu.Unlock()
					log.Printf("[benchmark-lease] task=%d hold hot container %s (TTL=%s)", taskID, meta.UniqueCode, ttl)
					return
				}
				delete(globalBenchmarkLeases.leases, key)
				globalBenchmarkLeases.clearIPUsageLocked(key.taskID, key.uniqueCode)
				shouldClose = true
			}
		}
		globalBenchmarkLeases.mu.Unlock()

		if shouldClose {
			closeRemote()
		}
	}
	baseRelease := release
	release = func() {
		profileRelease()
		baseRelease()
	}
	return budgetCtx, release
}

// prepareProfileRun 在 Worker 真正开始执行意图前完成能力域 Profile 的容器与租约接线：
//  1. 判定生效 Profile：账本 active_profiles 含 cloud/binary 或题名/描述/附件确定性
//     初判为 cloud/binary 时用对应专精 Profile，否则 pentest；
//  2. 按 (taskID, profile) 懒拉起专精工具容器；专精镜像缺失等拉起失败仅记录日志并
//     优雅降级回退 pentest 主容器，绝不阻断解题；
//  3. 记一次 AcquireProfileContainer 活跃引用，返回的 release 负责配对释放；
//  4. 接力意图（continues_from > 0）且主工具容器在跑时做一次 1 秒隧道探活，非空结果块
//     挂到返回的 ctx 上，由 engine 合并进 Worker 的初始任务上下文。
func (s *Server) prepareProfileRun(ctx context.Context, taskID int64, card db.ChallengeCard, chalStateKey string, t *Task, intent *db.Node) (context.Context, func()) {
	noop := func() {}
	if s == nil || s.m == nil || s.m.pg == nil || taskID <= 0 {
		return ctx, noop
	}
	effProfile := ProfilePentest
	var chalState *db.TaskChallengeState
	if st, serr := s.m.pg.GetTaskChallengeState(taskID, chalStateKey); serr == nil && st != nil {
		chalState = st
		for _, p := range st.ActiveProfiles {
			np := strings.ToLower(strings.TrimSpace(p))
			if np == ProfileCloud {
				effProfile = ProfileCloud
				break
			}
			if np == ProfileBinary {
				effProfile = ProfileBinary
			}
		}
	}
	if effProfile == ProfilePentest {
		title, desc := "", ""
		if t != nil {
			title, desc = t.Name, t.Description
		}
		switch inferred := InferChallengeProfile(title, desc, card.Attachments); inferred {
		case ProfileBinary, ProfileCloud:
			effProfile = inferred
		}
	}
	vpnConnID := s.benchmarkVPNConnID(card)
	if name, eerr := s.EnsureBenchmarkWorkerContainerForProfile(ctx, taskID, vpnConnID, effProfile); eerr != nil {
		log.Printf("[profile] task=%d 拉起 %s 工具容器失败，降级回退 pentest 主容器: %v", taskID, effProfile, eerr)
		if effProfile != ProfilePentest {
			effProfile = ProfilePentest
			if _, perr := s.EnsureBenchmarkWorkerContainerForProfile(ctx, taskID, vpnConnID, ProfilePentest); perr != nil {
				log.Printf("[profile] task=%d 回退 pentest 主容器失败: %v", taskID, perr)
			}
		}
	} else if effProfile != ProfilePentest {
		log.Printf("[profile] task=%d 生效 Profile=%s（容器 %s）", taskID, effProfile, name)
	}
	AcquireProfileContainer(taskID, effProfile)
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		ReleaseProfileContainer(taskID, effProfile)
	}
	if block := s.tunnelProbeBlockForRun(ctx, taskID, chalState, intent); block != "" {
		ctx = withTunnelProbeBlock(ctx, block)
	}
	return ctx, release
}

// benchmarkVPNConnID 解析题卡 benchmark 段绑定的 VPN 通道（未显式绑定则按账号兜底）。
func (s *Server) benchmarkVPNConnID(card db.ChallengeCard) int64 {
	if card.Benchmark == nil || s == nil || s.m == nil || s.m.pg == nil {
		return 0
	}
	if id := card.Benchmark.VPNConnectionID; id > 0 {
		return id
	}
	if card.Benchmark.AccountID > 0 {
		if c, err := s.m.pg.VPNConnectionByAccount(card.Benchmark.AccountID); err == nil && c.ID > 0 {
			return c.ID
		}
	}
	return 0
}

// tunnelProbeBlockForRun 在接力意图（continues_from > 0）启动前对账本/payload 中登记的
// 本地转发端口做 1 秒 TCP 探活，返回紧凑提示块（无目标或探活为空返回空串）。
func (s *Server) tunnelProbeBlockForRun(ctx context.Context, taskID int64, st *db.TaskChallengeState, intent *db.Node) string {
	if intent == nil {
		return ""
	}
	var meta struct {
		ContinuesFrom int64 `json:"continues_from"`
	}
	_ = json.Unmarshal(intent.Payload, &meta)
	if meta.ContinuesFrom <= 0 {
		return ""
	}
	container := strings.TrimSpace(s.benchmarkDockerBashConfig(taskID).Container)
	if container == "" {
		return ""
	}
	text := string(intent.Payload)
	if st != nil {
		for _, tn := range st.Tunnels {
			if !tn.Active {
				continue
			}
			text += "\n" + tn.Kind + " " + tn.LocalAddr + " " + tn.Note
		}
	}
	targets := ExtractTunnelTargets(text)
	if len(targets) == 0 {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return ProbeContainerTunnels(probeCtx, container, targets)
}

type tunnelProbeBlockCtxKey struct{}

func withTunnelProbeBlock(ctx context.Context, block string) context.Context {
	if strings.TrimSpace(block) == "" {
		return ctx
	}
	return context.WithValue(ctx, tunnelProbeBlockCtxKey{}, block)
}

func tunnelProbeBlockFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(tunnelProbeBlockCtxKey{}).(string); ok {
		return v
	}
	return ""
}

// intentWithTunnelProbeBlock 返回带接力前隧道探活块的意图副本（不落库）。Worker 的
// renderIntentTask 会原样渲染 payload，因此块会出现在本次启动上下文里。
func intentWithTunnelProbeBlock(intent *db.Node, block string) *db.Node {
	if intent == nil || strings.TrimSpace(block) == "" {
		return intent
	}
	var payload map[string]json.RawMessage
	if len(intent.Payload) > 0 {
		_ = json.Unmarshal(intent.Payload, &payload)
	}
	if payload == nil {
		payload = map[string]json.RawMessage{}
	}
	blockRaw, err := json.Marshal(block)
	if err != nil {
		return intent
	}
	payload["tunnel_probe_block"] = blockRaw
	raw, err := json.Marshal(payload)
	if err != nil {
		return intent
	}
	clone := *intent
	clone.Payload = raw
	return &clone
}

// profileContainerReaperLoop 周期回收空闲的专精 Profile 容器（binary 等非主容器）。
// 2 分钟一轮、空闲 TTL 10 分钟；父 ctx 取消即返回，不遗留 goroutine。
func (s *Server) profileContainerReaperLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if reaped := ReapIdleProfileContainers(ctx, defaultProfileContainerIdleTTL); len(reaped) > 0 {
				log.Printf("[profile-reaper] 回收空闲专精容器: %s", strings.Join(reaped, ", "))
			}
		}
	}
}

// runDeterministicL1Scout 在任务 Docker 工具容器内执行 15 秒确定性横向快扫（HTTP 响应头/标题/端口探活），
// 将结果直接作为 confirmed fact 写入统一情报图，零 LLM Token 消耗，供并发 Worker 即刻查询复用。
func (s *Server) runDeterministicL1Scout(taskID int64, t *Task, intentID int64, uniqueCode string, addrs []string) {
	if t == nil || t.Store == nil || len(addrs) == 0 {
		return
	}
	cfg := s.benchmarkDockerBashConfig(taskID)
	if cfg.Container == "" {
		return
	}
	target := strings.TrimSpace(addrs[0])
	if target == "" {
		return
	}
	probeScript := fmt.Sprintf(`
TARGET=%q
HOST="${TARGET%%:*}"
PORT="${TARGET##*:}"
echo "target=$TARGET"
if [ "$HOST" != "$PORT" ] && [ -n "$PORT" ]; then
  timeout 4 bash -c "echo >/dev/tcp/$HOST/$PORT" 2>/dev/null && echo "tcp_open=$PORT" || echo "tcp_closed=$PORT"
  curl -sS -m 5 -i "http://$TARGET/" 2>/dev/null | head -c 1200 || true
fi
`, target)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	execArgs := []string{"exec"}
	if !cfg.KeepProxy {
		execArgs = append(execArgs, "-e", "HTTP_PROXY=", "-e", "HTTPS_PROXY=", "-e", "ALL_PROXY=")
	}
	execArgs = append(execArgs, cfg.Container, "bash", "-lc", probeScript)
	out, err := runDockerCLI(ctx, execArgs...)
	if err != nil && strings.TrimSpace(out) == "" {
		return
	}
	out = strings.TrimSpace(out)
	if len(out) > 1500 {
		out = out[:1500] + "\n...[truncated]"
	}
	summary := fmt.Sprintf("[L1确定性侦察] %s 入口 %s 横向摸底完成", uniqueCode, strings.Join(addrs, ", "))
	_, _ = t.Store.AddNode(db.KindFact, map[string]any{
		"summary":    summary,
		"detail":     out,
		"confidence": "observed",
		"source":     "L1 deterministic scout",
	}, 0, "confirmed", "probe", []int64{intentID})
}

// ---------- GET /api/tasks/{id}/benchmark/status — 实时战况与已拿 Flag 汇总 ----------

func (s *Server) getTaskBenchmarkStatus(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID := mustParseInt64(task.ID)
	card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
	if err != nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	if card.Benchmark == nil || !card.Benchmark.Enabled {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}

	// 读取当前活跃意图，标注每道题正在由哪个 Worker 攻克。
	activeByCode := map[string]string{}
	if task.Store != nil {
		rows, qerr := s.m.pg.Query(`
			SELECT COALESCE(owner,''), COALESCE(payload->>'summary', payload->>'text', '')
			FROM exploration_nodes
			WHERE exploration_id=$1 AND kind='intent' AND state='running'`, task.Store.ID())
		if qerr == nil {
			for rows.Next() {
				var owner, sum string
				if rows.Scan(&owner, &sum) == nil {
					meta := parseBenchmarkIntentMeta([]byte(sum))
					if meta.UniqueCode != "" && owner != "" {
						activeByCode[meta.UniqueCode] = owner
					}
				}
			}
			rows.Close()
		}
	}

	challenges := []solver.ChallengeStatus{}
	var solvedCount, totalScore, activeContainers, totalFlags, totalCorrectFlags int
	fetchError := ""
	stale := false
	var snapshotAt *time.Time

	baseURL, token := s.benchmarkPlatformCreds(card)
	var rawList []solver.ChallengeStatus
	fetched := false
	switch {
	case baseURL == "" || token == "":
		fetchError = "未配置平台 Base URL 或 Token"
	case benchmarkFetchCoolingDown(taskID):
		fetchError = "平台题单接口暂不可达（冷却中），显示本地快照"
	default:
		code, body, cerr := callBenchmarkPlatformAPI(r.Context(), http.MethodGet, baseURL+"/openapi/v1/challenges", token)
		switch {
		case cerr != nil:
			fetchError = "拉取平台实时进度失败: " + cerr.Error()
			markBenchmarkFetchFailure(taskID)
		case code != http.StatusOK:
			fetchError = fmt.Sprintf("平台进度接口返回 HTTP %d", code)
			markBenchmarkFetchFailure(taskID)
		default:
			if jerr := json.Unmarshal(body, &rawList); jerr != nil {
				fetchError = "平台题单解析失败: " + jerr.Error()
				markBenchmarkFetchFailure(taskID)
			} else {
				fetched = true
				clearBenchmarkFetchFailure(taskID)
				// 只在成功时覆盖快照：失败响应一旦落库，就会把错误响应当成题单存下来。
				if serr := s.m.pg.SetTaskBenchmarkSnapshot(taskID, body, time.Now()); serr != nil {
					log.Printf("[benchmark] task=%d 写入题单快照失败: %v", taskID, serr)
				}
			}
			challenges = rawList
		}
	}

	if !fetched {
		raw, at, serr := s.m.pg.TaskBenchmarkSnapshot(taskID)
		switch {
		case serr != nil:
			log.Printf("[benchmark] task=%d 读取题单快照失败: %v", taskID, serr)
		case len(raw) > 0 && json.Unmarshal(raw, &rawList) == nil && len(rawList) > 0:
			stale = true
			snapshotAt = at
		default:
			rawList = nil
		}
	}

	for i := range rawList {
		c := &rawList[i]
		fc := c.FlagCount
		if fc <= 0 {
			fc = 1
		}
		totalFlags += fc
		totalCorrectFlags += c.CorrectFlagCount
		if c.IsCompleted {
			solvedCount++
			totalScore += c.TotalScore
		}
		if strings.EqualFold(c.ContainerStatus, "running") || len(c.ContainerAddr) > 0 {
			activeContainers++
		}
		if wName, exists := activeByCode[strings.ToLower(c.UniqueCode)]; exists {
			c.ActiveWorker = wName
		}
		// 保留完整 UTF-8 题面（禁止按字节截断产生乱码），前端行内省略并支持悬停/点击查看与复制。
		c.Description = strings.ToValidUTF8(strings.TrimSpace(c.Description), "")
	}
	if rawList != nil {
		challenges = rawList
	}

	pool := s.loadFlagPool(taskID)
	flags := make([]map[string]any, 0, len(pool.Candidates))
	seenFlags := map[string]bool{}
	isManager := s.isChallengeManager(r, taskID)
	for _, f := range pool.Candidates {
		if strings.TrimSpace(f.Candidate) == "" {
			continue
		}
		seenFlags[strings.ToLower(f.Candidate)] = true
		cand := f.Candidate
		if !isManager {
			cand = "[已脱敏]"
		}
		flags = append(flags, map[string]any{
			"candidate": cand,
			"solver_id": f.SolverID,
			"status":    f.Status,
			"found_at":  f.FoundAt,
			"detail":    f.Detail,
		})
	}
	// 若旧任务/历史探索在 record_fact 中记录了已提交成功的 Flag 但尚未进入 flagPool，补齐展示并统一口径。
	if task.Store != nil {
		if factNodes, ferr := task.Store.ListByKind(db.KindFact, 300); ferr == nil {
			for _, fn := range factNodes {
				if fn.State != db.StateFactConfirmed {
					continue
				}
				text := string(fn.Payload)
				low := strings.ToLower(text)
				if !strings.Contains(low, "correct=true") && !strings.Contains(low, "提交通过") && !strings.Contains(low, "提交成功") {
					continue
				}
				for _, m := range fusedFlagCandidateRe.FindAllString(text, 2) {
					if isFusedPlaceholderFlag(m) || seenFlags[strings.ToLower(m)] {
						continue
					}
					seenFlags[strings.ToLower(m)] = true
					cand := m
					if !isManager {
						cand = "[已脱敏]"
					}
					flags = append(flags, map[string]any{
						"candidate": cand,
						"solver_id": fn.Owner,
						"status":    "accepted",
						"found_at":  fn.CreatedAt.UTC().Format(time.RFC3339),
						"detail":    "已提交通过（情报图核验）",
					})
				}
			}
		}
	}

	maxActive := card.Benchmark.MaxActiveChallenges
	if maxActive <= 0 {
		maxActive = 3
	}
	writeJSON(w, 200, map[string]any{
		"enabled":               true,
		"total_challenges":      len(challenges),
		"solved_count":          solvedCount,
		"total_flags":           totalFlags,
		"total_correct_flags":   totalCorrectFlags,
		"total_score":           totalScore,
		"active_containers":     activeContainers,
		"max_active_containers": maxActive,
		"time_limit_minutes":    card.Benchmark.TimeLimitMinutes,
		"challenges":            challenges,
		"flags":                 flags,
		"fetch_error":           fetchError,
		"stale":                 stale,
		"snapshot_at":           snapshotAt,
	})
}

// benchmarkFetchCooldown 记录每个任务最近一次平台题单拉取失败的时间。
// 前端每 15 秒轮询一次，平台持续 409 时不冷却就等于持续撞接口；
// 冷却期内直接回退本地快照，既减压也少噪音。
const benchmarkFetchCooldownWindow = 60 * time.Second

var benchmarkFetchCooldown = struct {
	mu   sync.Mutex
	last map[int64]time.Time
}{last: map[int64]time.Time{}}

func benchmarkFetchCoolingDown(taskID int64) bool {
	benchmarkFetchCooldown.mu.Lock()
	defer benchmarkFetchCooldown.mu.Unlock()
	at, ok := benchmarkFetchCooldown.last[taskID]
	return ok && time.Since(at) < benchmarkFetchCooldownWindow
}

func markBenchmarkFetchFailure(taskID int64) {
	benchmarkFetchCooldown.mu.Lock()
	defer benchmarkFetchCooldown.mu.Unlock()
	benchmarkFetchCooldown.last[taskID] = time.Now()
}

func clearBenchmarkFetchFailure(taskID int64) {
	benchmarkFetchCooldown.mu.Lock()
	defer benchmarkFetchCooldown.mu.Unlock()
	delete(benchmarkFetchCooldown.last, taskID)
}

// ---------- arena 评测批次调度（计划 §3.6） ----------
//
// runtime_kind='arena' 的批次绑定一条平台 attempt：题项环境经 Task 4 的 attempt
// environment 入口起停，批次收敛时走 Task 4 的 close 路径收回 attempt 与平台声明
// 范围。题项通过与否仍由 probe 裁决——平台 submissions verdict 只是外部信号
// （AGENTS.md 硬规则 2 不放宽）：本文件没有任何「按平台 verdict 判通过」的写入。

const (
	arenaEnvTimeout = 30 * time.Second

	// arenaCleanupPendingPrefix 标记「本地撤权未完成」的批次：block_reason 里保存
	// 原定终态与原因（cleanup_pending|<status>|<reason>）。批次留在调度集合里由
	// 下一 tick 重试收回，成功后才落终态——本地授权撤销不是尽力而为。
	arenaCleanupPendingPrefix = "cleanup_pending"
)

// arenaCleanupTerminalStatuses 是允许写进待清理意图的终态白名单：marker 只由收口
// 路径写入，解析时同样按白名单校验，避免把无关或畸形的 block_reason 误当成意图。
var arenaCleanupTerminalStatuses = map[string]bool{
	"canceled": true, "completed": true, "blocked": true, "interrupted": true,
}

// parseArenaCleanupIntent 解析待清理意图；非待清理批次返回 ok=false。
func parseArenaCleanupIntent(marker string) (status, reason string, ok bool) {
	rest, found := strings.CutPrefix(marker, arenaCleanupPendingPrefix+"|")
	if !found {
		return "", "", false
	}
	status, reason, _ = strings.Cut(rest, "|")
	if !arenaCleanupTerminalStatuses[status] {
		return "", "", false
	}
	return status, reason, true
}

// arenaCleanupRecordedError 表示本地撤权失败但待清理意图已落库：调用方可以如实
// 告诉用户「已登记、将自动重试」。未持久化成功时不得这么宣称。
type arenaCleanupRecordedError struct {
	attemptID int64
	cause     error
}

func (e *arenaCleanupRecordedError) Error() string {
	return fmt.Sprintf("收回 attempt #%d 失败: %v（待清理意图已登记，将由调度自动重试）", e.attemptID, e.cause)
}

func (e *arenaCleanupRecordedError) Unwrap() error { return e.cause }

// errArenaIntentSuperseded 表示收口/阻断时发现批次已带更晚登记的意图：本次写入放弃，
// 由下一 tick 按最新意图收口（后登记意图优先）。
var errArenaIntentSuperseded = errors.New("批次已有更晚登记的收口意图，本次写入放弃")

// arenaAttemptWindow 按数据库时钟复核 attempt 的调度窗口：expired 表示窗口已过；
// dispatchable 表示剩余窗口还装得下一次尝试（expires_at 缺失视为装不下）。
func (s *Server) arenaAttemptWindow(attemptID int64, timeoutSeconds int) (expired, dispatchable bool, err error) {
	w, err := s.m.pg.ArenaAttemptWindow(attemptID)
	if err != nil {
		return false, false, err
	}
	if w.Remaining == nil {
		return false, false, nil
	}
	if *w.Remaining <= 0 {
		return true, false, nil
	}
	return false, *w.Remaining >= float64(timeoutSeconds), nil
}

// advanceArenaEvaluation 推进一个 arena 批次：待清理重试 → attempt 状态与窗口校验
// → 续租 → 超时对账 → 按并发补派题项 → 收敛终态。与 CLI 批次的差别只有「题项环境
// 从哪里起」和「批次结束时多收一条平台 attempt」，其余沿用同一套批次状态机。
func (s *Server) advanceArenaEvaluation(batch db.EvaluationBatch) {
	if _, _, ok := parseArenaCleanupIntent(batch.BlockReason); ok {
		// 上一轮本地撤权失败：批次只做清理重试，成功后才落终态。
		s.retryArenaCleanup(batch)
		return
	}
	if batch.ArenaAttemptID == nil || *batch.ArenaAttemptID <= 0 {
		s.blockArenaBatch(batch.ID, "arena_attempt_missing")
		return
	}
	att, err := s.m.pg.GetAttempt(*batch.ArenaAttemptID)
	if err != nil {
		s.blockArenaBatch(batch.ID, "arena_attempt_unavailable")
		return
	}
	if att.Status != db.ArenaAttemptActive {
		// attempt 已关闭（含用户在 attempt 面板手动 close）：环境与平台声明授权都已
		// 收回，继续派题项只会把 worker 打发到不存在的靶场。先结算在途尝试再离开
		// 调度集合，否则题项会永久停在 running（离开后不再有 tick 对账）。
		s.cancelRunningAttempts(batch.ID)
		_ = s.finishArenaBatch(batch, "blocked", "arena_attempt_closed")
		return
	}
	expired, dispatchable, werr := s.arenaAttemptWindow(*batch.ArenaAttemptID, batch.AttemptTimeoutSeconds)
	if werr != nil {
		// 窗口读不到时本轮不派发：宁可晚一轮，也不拿读不到的窗口起环境。
		log.Printf("[arena-eval] 批次 %d 复核 attempt 窗口失败: %s", batch.ID, redactSelfCheckError(werr.Error()))
		return
	}
	if expired {
		// 窗口已过期：停在途尝试并走本地 close/范围收回，不再派题。
		s.cancelRunningAttempts(batch.ID)
		_ = s.finishArenaBatch(batch, "blocked", "arena_attempt_expired")
		return
	}
	if batch.BatchDeadlineAt != nil && time.Now().After(*batch.BatchDeadlineAt) {
		s.cancelRunningAttempts(batch.ID)
		_ = s.finishArenaBatch(batch, "completed", "batch_deadline")
		return
	}
	if ok, cerr := s.m.pg.ClaimEvaluationBatch(batch.ID, s.instanceID, db.DefaultEvaluationLeaseTTL); cerr != nil || !ok {
		return
	}
	running, err := s.m.pg.RunningAttemptsForBatch(batch.ID)
	if err != nil {
		return
	}
	for _, attempt := range running {
		s.reconcileArenaAttempt(attempt)
	}
	running, err = s.m.pg.RunningAttemptsForBatch(batch.ID)
	if err != nil {
		return
	}
	items, err := s.m.pg.ListBatchItems(batch.ID)
	if err != nil {
		return
	}
	pending := 0
	for _, item := range items {
		if item.Status == "pending" {
			pending++
		}
	}
	for dispatchable && len(running) < batch.MaxConcurrency && pending > 0 {
		// 每次派题前都按数据库时钟复核窗口：同一个 tick 内派多题时窗口仍在缩短，
		// 不能沿用 tick 开头的判定。
		expiredNow, fitsNow, werr := s.arenaAttemptWindow(*batch.ArenaAttemptID, batch.AttemptTimeoutSeconds)
		if werr != nil {
			log.Printf("[arena-eval] 批次 %d 派题前复核 attempt 窗口失败: %s", batch.ID, redactSelfCheckError(werr.Error()))
			return
		}
		if expiredNow {
			s.cancelRunningAttempts(batch.ID)
			_ = s.finishArenaBatch(batch, "blocked", "arena_attempt_expired")
			return
		}
		if !fitsNow {
			dispatchable = false
			break
		}
		started, serr := s.startArenaItemAttempt(batch, att)
		if serr != nil {
			log.Printf("[arena-eval] 批次 %d 启动题项失败: %s", batch.ID, redactSelfCheckError(serr.Error()))
			return
		}
		if !started {
			return
		}
		pending--
		running, err = s.m.pg.RunningAttemptsForBatch(batch.ID)
		if err != nil {
			return
		}
	}
	if pending == 0 && len(running) == 0 {
		_ = s.finishArenaBatch(batch, "completed", "")
		return
	}
	if !dispatchable && len(running) == 0 {
		// 剩余窗口装不下一次尝试、也没有在途项：批次不再入调度集合。这里不动
		// attempt 本身——它仍 active，窗口内还可能被别的批次使用，收回留给到期或
		// 用户关闭。
		s.blockArenaBatch(batch.ID, "arena_attempt_window_insufficient")
	}
}

// reconcileArenaAttempt 处理 arena 尝试的超时。arena 题项没有本机 CLI 会话可对账：
// 通过与失败由外部求解端（P7 worker）结算；这里只保证越过时限的尝试不会永久挂着。
// 一旦 P7 挂上了会话，停止进程仍走 CLI 批次的既有路径。
func (s *Server) reconcileArenaAttempt(attempt db.EvaluationAttempt) {
	if attempt.DeadlineAt == nil || time.Now().Before(*attempt.DeadlineAt) {
		return
	}
	if attempt.SessionID != nil {
		s.reconcileAttempt(attempt)
		return
	}
	if won, _ := s.m.pg.FinishEvaluationAttempt(attempt.ID, "timeout", "attempt_timeout"); won {
		_ = s.m.pg.FinishEvaluationItem(attempt.ItemID, "timeout")
	}
}

// startArenaItemAttempt 领取一个待运行题项并起环境：环境起不来时题项按 error 结算，
// 不把「环境没起来」留成一次看起来正常的运行。
func (s *Server) startArenaItemAttempt(batch db.EvaluationBatch, att db.ArenaAttempt) (bool, error) {
	attempt, item, err := s.m.pg.ClaimEvaluationAttemptArena(batch.ID, arenaCleanupPendingPrefix)
	if err != nil {
		if errors.Is(err, db.ErrBatchNotRunnable) {
			return false, nil
		}
		return false, err
	}
	var snap db.EvaluationItemSnapshot
	if err := json.Unmarshal(item.Snapshot, &snap); err != nil {
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "snapshot_corrupt")
		return true, nil
	}
	if err := s.prepareArenaItemEnvironment(att, snap); err != nil {
		log.Printf("[arena-eval] 批次 %d 题项 %q 环境启动失败: %s", batch.ID, item.Name, redactSelfCheckError(err.Error()))
		s.settleEvaluationRun(0, 0, attempt.ID, item.ID, cliRun{}, "", "error", "arena_environment_failed")
		return true, nil
	}
	return true, nil
}

// prepareArenaItemEnvironment 经 Task 4 的 attempt environment 入口启动题项环境，
// 刷新接入端点，并把平台声明地址重新登记到该 attempt 下的任务 scope。登记按
// attempt 行锁串行化且对同一 attempt 幂等；attempt 已关闭时整体失败。
func (s *Server) prepareArenaItemEnvironment(att db.ArenaAttempt, snap db.EvaluationItemSnapshot) error {
	if snap.Arena == nil || strings.TrimSpace(snap.Arena.ChallengeID) == "" {
		return errArenaItemChallengeMissing
	}
	client, _, err := s.arenaClientForAccount(att.AccountID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), arenaEnvTimeout)
	defer cancel()
	if _, err := client.ControlEnvironment(ctx, att.AttemptRef, snap.Arena.ChallengeID, platform.EnvironmentStart); err != nil {
		return err
	}
	hosts := []string{}
	if acc, aerr := client.GetAttemptAccess(ctx, att.AttemptRef); aerr == nil {
		if raw, serr := arenaAccessSnapshot(acc); serr == nil {
			_ = s.m.pg.UpdateAttemptAccess(att.ID, raw)
		}
		hosts = arenaScopeHosts(acc)
		// 环境起来后才有可用端点：这里同时把通道准备一次（幂等复用 attempt
		// 已登记的 sidecar/出口文件），否则派下去的题项没有任何可用工具出口。
		if _, perr := s.prepareArenaNetwork(ctx, att, acc); perr != nil {
			return fmt.Errorf("准备 Arena 网络通道失败: %w", perr)
		}
	}
	taskIDs, terr := s.m.pg.TasksBoundToArenaAttempt(att.ID)
	if terr != nil {
		return terr
	}
	if len(taskIDs) == 0 && snap.SourceTaskID > 0 {
		taskIDs = []int64{snap.SourceTaskID}
	}
	_, err = s.addArenaScopes(taskIDs, att.ID, hosts)
	return err
}

// finishArenaBatch 收口一个 arena 批次：拉平台 report 归一落库 → sealArenaBatch。
// 重复调用幂等：已关闭的 attempt 不再拉 report、不再打平台，结束后重复 close 也不
// 改 closed_at。
func (s *Server) finishArenaBatch(batch db.EvaluationBatch, status, reason string) error {
	if batch.ArenaAttemptID != nil && *batch.ArenaAttemptID > 0 {
		s.collectArenaReport(batch, *batch.ArenaAttemptID)
	}
	return s.sealArenaBatch(batch, status, reason)
}

// retryArenaCleanupPending 是待清理意图的专用恢复路径：意图持久化在批次行上，
// 与调度租约、实例存亡和批次当前状态无关。重启后的新实例、跨实例取消留下的意图
// 都在这里被认领，只重试本地撤权，不恢复派题、不改 marker 里的原定终态。
// 返回本轮已认领的批次 id，供常规调度集合跳过重复处理。
func (s *Server) retryArenaCleanupPending() map[int64]bool {
	handled := map[int64]bool{}
	if s.m == nil || s.m.pg == nil {
		return handled
	}
	batches, err := s.m.pg.ListArenaCleanupPendingBatches(arenaCleanupPendingPrefix)
	if err != nil {
		log.Printf("[arena-eval] 读取待清理批次失败: %s", redactSelfCheckError(err.Error()))
		return handled
	}
	for _, batch := range batches {
		// 认领按快照里的 marker 精确匹配：发现之后若有人登记了更新的意图，
		// 认领失败，下一个 tick 会按最新意图收口，旧意图不会覆盖它。
		claimed, ok, cerr := s.m.pg.ClaimEvaluationBatchCleanup(batch.ID, s.instanceID, batch.BlockReason)
		if cerr != nil {
			log.Printf("[arena-eval] 批次 %d 认领待清理意图失败: %s", batch.ID, redactSelfCheckError(cerr.Error()))
			continue
		}
		if !ok {
			continue
		}
		handled[batch.ID] = true
		batch.BlockReason = claimed
		s.retryArenaCleanup(batch)
	}
	return handled
}

// retryArenaCleanup 只重试一个批次的本地撤权；成功后落 marker 里的原定终态。
func (s *Server) retryArenaCleanup(batch db.EvaluationBatch) {
	status, reason, ok := parseArenaCleanupIntent(batch.BlockReason)
	if !ok {
		return
	}
	if err := s.sealArenaBatch(batch, status, reason); err != nil {
		log.Printf("[arena-eval] 批次 %d 清理重试失败: %s", batch.ID, redactSelfCheckError(err.Error()))
	}
}

// sealArenaBatch 先收回本地授权再落批次终态。本地 CloseAttempt 失败时不宣布终态：
// 把待清理意图持久化进 block_reason，由下一次 tick（含新实例的启动清扫）重试收回，
// 成功后才落终态。平台侧 close 仍是尽力而为（见 closeArenaBatchAttempt）。
//
// 落终态与登记意图都带意图版本条件：batch 快照里的 marker 是本次收口依据，写入时要求
// 它仍未变；快照没有 marker 时则要求期间没有新意图登记且批次仍可收口。任一条件不成立
// 都说明有更晚的意图（或批次已落定），本次写入放弃（errArenaIntentSuperseded），由该
// 意图的路径收口。
func (s *Server) sealArenaBatch(batch db.EvaluationBatch, status, reason string) error {
	if batch.ArenaAttemptID != nil && *batch.ArenaAttemptID > 0 {
		if err := s.closeArenaBatchAttempt(*batch.ArenaAttemptID); err != nil {
			log.Printf("[arena-eval] 批次 %d 收回 attempt #%d 失败，留待重试: %s",
				batch.ID, *batch.ArenaAttemptID, redactSelfCheckError(err.Error()))
			// 重试既有意图时以原 marker 做 CAS，新的用户意图在没有待清理意图时登记：
			// 旧意图的重试不是一次「新登记」，不能覆盖期间后登记的意图。
			marker := arenaCleanupPendingPrefix + "|" + status + "|" + reason
			recorded, merr := s.m.pg.MarkEvaluationBatchCleanupPending(batch.ID, s.instanceID,
				marker, batch.BlockReason, arenaCleanupPendingPrefix)
			if merr != nil {
				return fmt.Errorf("收回 attempt #%d 失败: %w（记录待清理意图失败: %v）",
					*batch.ArenaAttemptID, err, merr)
			}
			if !recorded {
				return fmt.Errorf("%w（收回 attempt #%d 失败: %v）",
					errArenaIntentSuperseded, *batch.ArenaAttemptID, err)
			}
			return &arenaCleanupRecordedError{attemptID: *batch.ArenaAttemptID, cause: err}
		}
	}
	var (
		written bool
		werr    error
	)
	if _, _, isMarker := parseArenaCleanupIntent(batch.BlockReason); isMarker {
		written, werr = s.m.pg.SetEvaluationBatchStatusWithMarker(batch.ID, status, reason, batch.BlockReason)
	} else {
		written, werr = s.m.pg.SetEvaluationBatchStatusIfNoCleanup(batch.ID, status, reason, arenaCleanupPendingPrefix)
	}
	if werr != nil {
		return werr
	}
	if !written {
		return errArenaIntentSuperseded
	}
	return nil
}

// blockArenaBatch 是 arena 批次的阻断写入：批次已带待清理意图时放弃本次阻断，
// 不让陈旧调度者把「待落终态」覆盖成阻断原因；已落定的终态（含意图被消费后的
// canceled）同样不接受陈旧快照改回 blocked。
func (s *Server) blockArenaBatch(batchID int64, reason string) {
	written, err := s.m.pg.SetEvaluationBatchStatusIfNoCleanup(batchID, "blocked", reason, arenaCleanupPendingPrefix)
	if err != nil {
		log.Printf("[arena-eval] 批次 %d 阻断失败: %s", batchID, redactSelfCheckError(err.Error()))
		return
	}
	if !written {
		log.Printf("[arena-eval] 批次 %d 已有待清理意图或已落定终态，本次阻断 %q 放弃", batchID, reason)
	}
}

// closeArenaBatchAttempt 走 Task 4 的 close 路径收回 attempt：平台关闭尽力而为
// （网络错误只告警，不能因此让平台声明地址一直挂着），本地终态与范围收回必须成功。
func (s *Server) closeArenaBatchAttempt(attemptID int64) error {
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil {
		return err
	}
	if att.Status == db.ArenaAttemptActive {
		if client, _, cerr := s.arenaClientForAccount(att.AccountID); cerr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), arenaEnvTimeout)
			if err := client.CloseAttempt(ctx, att.AttemptRef); err != nil {
				log.Printf("[arena-eval] 平台关闭 attempt #%d 失败: %s", attemptID, redactSelfCheckError(err.Error()))
			}
			cancel()
		}
	}
	// 本地撤权与网络通道拆除同走 closeArenaAttemptChain：Task 6 的收口重试
	// 因此也会补拆 sidecar / 凭据文件 / interactive 容器。
	_, err = s.closeArenaAttemptChain(context.Background(), attemptID)
	return err
}

// collectArenaReport 只对仍 active 的 attempt 拉一次 report：关闭后再拉平台会拒绝，
// 重放时也无需重复消耗限频。失败只告警——批次终态不依赖平台成绩。
func (s *Server) collectArenaReport(batch db.EvaluationBatch, attemptID int64) {
	att, err := s.m.pg.GetAttempt(attemptID)
	if err != nil || att.Status != db.ArenaAttemptActive {
		return
	}
	client, _, err := s.arenaClientForAccount(att.AccountID)
	if err != nil {
		log.Printf("[arena-eval] 批次 %d 构造 arena 客户端失败: %s", batch.ID, redactSelfCheckError(err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), arenaEnvTimeout)
	defer cancel()
	rep, err := client.GetAttemptReport(ctx, att.AttemptRef)
	if err != nil {
		log.Printf("[arena-eval] 批次 %d 拉取 attempt report 失败: %s", batch.ID, redactSelfCheckError(err.Error()))
		return
	}
	raw, err := json.Marshal(normalizeArenaAttemptReport(rep))
	if err != nil {
		log.Printf("[arena-eval] 批次 %d report 归一序列化失败: %s", batch.ID, redactSelfCheckError(err.Error()))
		return
	}
	if err := s.m.pg.SetEvaluationArenaReport(batch.ID, raw); err != nil {
		log.Printf("[arena-eval] 批次 %d report 落库失败: %s", batch.ID, redactSelfCheckError(err.Error()))
	}
}
