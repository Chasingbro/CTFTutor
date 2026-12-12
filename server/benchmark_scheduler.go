package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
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

type benchmarkLeaseKey struct {
	taskID     int64
	uniqueCode string
}

type benchmarkLeaseEntry struct {
	refcount int
	addrs    []string
	reconRan bool
}

type benchmarkLeaseManager struct {
	mu               sync.Mutex
	leases           map[benchmarkLeaseKey]*benchmarkLeaseEntry
	effectiveCap     map[int64]int                       // taskID -> learned platform container hard cap (default min(config,3))
	ipUsage          map[int64]map[string]map[string]string // taskID -> ip -> uniqueCode -> addr
	zeroYieldStreaks map[benchmarkLeaseKey]int           // consecutive exhausted intents with 0 new facts/findings
}

var globalBenchmarkLeases = &benchmarkLeaseManager{
	leases:           map[benchmarkLeaseKey]*benchmarkLeaseEntry{},
	effectiveCap:     map[int64]int{},
	ipUsage:          map[int64]map[string]map[string]string{},
	zeroYieldStreaks: map[benchmarkLeaseKey]int{},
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

// callBenchmarkPlatformAPI 直接调用平台 API（禁用本机代理劫持），用于确定性 start/close/list。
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
	budget := benchmarkBudgetForDifficulty(meta.Difficulty)
	budgetCtx := agent.WithRunBudget(ctx, budget)

	if meta.UniqueCode == "" {
		return budgetCtx, noop
	}

	baseURL, token := s.benchmarkPlatformCreds(card)
	if baseURL == "" || token == "" {
		return budgetCtx, noop
	}

	key := benchmarkLeaseKey{taskID: taskID, uniqueCode: meta.UniqueCode}
	configuredCap := card.Benchmark.MaxActiveChallenges
	if configuredCap <= 0 {
		configuredCap = 3
	}
	// 槽位互斥排队：若本任务活跃租约已达平台真实上限，先有序等待（最多 45s），避免盲目 start 撞额或互关别人容器。
	waitDeadline := time.Now().Add(45 * time.Second)
	var entry *benchmarkLeaseEntry
	firstAcquire := false
	for {
		globalBenchmarkLeases.mu.Lock()
		if cur := globalBenchmarkLeases.leases[key]; cur != nil {
			entry = cur
			entry.refcount++
			globalBenchmarkLeases.mu.Unlock()
			break
		}
		capN := globalBenchmarkLeases.capForTaskLocked(taskID, configuredCap)
		if globalBenchmarkLeases.activeCountLocked(taskID) < capN || time.Now().After(waitDeadline) || ctx.Err() != nil {
			entry = &benchmarkLeaseEntry{refcount: 1}
			globalBenchmarkLeases.leases[key] = entry
			firstAcquire = true
			globalBenchmarkLeases.mu.Unlock()
			break
		}
		globalBenchmarkLeases.mu.Unlock()
		select {
		case <-ctx.Done():
			return budgetCtx, noop
		case <-time.After(2 * time.Second):
		}
	}

	if firstAcquire {
		startURL := fmt.Sprintf("%s/openapi/v1/challenges/start?unique_code=%s", baseURL, url.QueryEscape(meta.UniqueCode))
		code, body, serr := callBenchmarkPlatformAPI(ctx, http.MethodPost, startURL, token)
		if serr == nil && code == http.StatusOK {
			var parsed struct {
				ContainerAddr []string `json:"container_addr"`
			}
			_ = json.Unmarshal(body, &parsed)
			if len(parsed.ContainerAddr) > 0 {
				var collisionPeers []string
				globalBenchmarkLeases.mu.Lock()
				entry.addrs = parsed.ContainerAddr
				if globalBenchmarkLeases.ipUsage[taskID] == nil {
					globalBenchmarkLeases.ipUsage[taskID] = map[string]map[string]string{}
				}
				for _, addr := range parsed.ContainerAddr {
					ip := extractHostFromAddr(addr)
					if ip == "" {
						continue
					}
					if globalBenchmarkLeases.ipUsage[taskID][ip] == nil {
						globalBenchmarkLeases.ipUsage[taskID][ip] = map[string]string{}
					}
					for otherCode, otherAddr := range globalBenchmarkLeases.ipUsage[taskID][ip] {
						if otherCode != meta.UniqueCode {
							collisionPeers = append(collisionPeers, fmt.Sprintf("%s(%s)", otherCode, otherAddr))
						}
					}
					globalBenchmarkLeases.ipUsage[taskID][ip][meta.UniqueCode] = addr
				}
				globalBenchmarkLeases.mu.Unlock()

				// BUG-5 同 IP 多题复用告警：写入本题目局部黑板，防端口/目标混淆。
				if len(collisionPeers) > 0 && t.Store != nil {
					_, _ = t.Store.AddNode(db.KindFact, map[string]any{
						"summary":       fmt.Sprintf("⚠️ 同 IP 多题复用告警：%s 目标地址为 %s，同 IP 上存在其他题 %s，请严格只访问本题端口，切勿混淆或关闭其他题容器！", meta.UniqueCode, strings.Join(parsed.ContainerAddr, ", "), strings.Join(collisionPeers, ", ")),
						"challenge_key": "chal:" + meta.UniqueCode,
						"confidence":    "observed",
					}, 9, db.StateFactConfirmed, "scheduler", nil)
				}
				// 后台执行 15 秒确定性 L1 横向快扫（容器内原生走 tun0），结果写入统一情报图。
				go s.runDeterministicL1Scout(taskID, t, intent.ID, meta.UniqueCode, parsed.ContainerAddr)
			}
		} else {
			// 自动探测平台真实硬上限（如 max active challenge instances reached (3)）并永久降 Cap！
			if m := maxActiveCapRe.FindStringSubmatch(string(body)); len(m) > 1 {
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

	released := false
	release := func() {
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
				delete(globalBenchmarkLeases.leases, key)
				shouldClose = true
			}
		}
		globalBenchmarkLeases.mu.Unlock()

		if shouldClose {
			closeURL := fmt.Sprintf("%s/openapi/v1/challenges/close?unique_code=%s", baseURL, url.QueryEscape(meta.UniqueCode))
			closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			code, _, cerr := callBenchmarkPlatformAPI(closeCtx, http.MethodPost, closeURL, token)
			if cerr != nil {
				log.Printf("[benchmark-lease] task=%d close %s failed: %v", taskID, meta.UniqueCode, cerr)
			} else {
				log.Printf("[benchmark-lease] task=%d auto-closed %s (HTTP %d)", taskID, meta.UniqueCode, code)
			}
		}
	}
	return budgetCtx, release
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
	out, err := runDockerCLI(ctx, "exec",
		"-e", "HTTP_PROXY=", "-e", "HTTPS_PROXY=", "-e", "ALL_PROXY=",
		cfg.Container, "bash", "-lc", probeScript)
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

type benchmarkChallengeStatus struct {
	UniqueCode       string   `json:"unique_code"`
	Description      string   `json:"description,omitempty"`
	Difficulty       string   `json:"difficulty,omitempty"`
	TotalScore       int      `json:"total_score"`
	FlagCount        int      `json:"flag_count"`
	CorrectFlagCount int      `json:"correct_flag_count"`
	IsCompleted      bool     `json:"is_completed"`
	ContainerStatus  string   `json:"container_status,omitempty"`
	ContainerAddr    []string `json:"container_addr,omitempty"`
	ActiveWorker     string   `json:"active_worker,omitempty"`
}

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

	challenges := []benchmarkChallengeStatus{}
	var solvedCount, totalScore, activeContainers, totalFlags, totalCorrectFlags int
	fetchError := ""
	stale := false
	var snapshotAt *time.Time

	baseURL, token := s.benchmarkPlatformCreds(card)
	var rawList []benchmarkChallengeStatus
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
