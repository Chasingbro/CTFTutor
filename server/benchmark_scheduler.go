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

var tsecCodePattern = regexp.MustCompile(`(?i)\b([a-z][0-9]?-[0-9]{2})\b`)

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
	mu     sync.Mutex
	leases map[benchmarkLeaseKey]*benchmarkLeaseEntry
}

var globalBenchmarkLeases = &benchmarkLeaseManager{
	leases: map[benchmarkLeaseKey]*benchmarkLeaseEntry{},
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
	globalBenchmarkLeases.mu.Lock()
	entry := globalBenchmarkLeases.leases[key]
	firstAcquire := false
	if entry == nil {
		entry = &benchmarkLeaseEntry{}
		globalBenchmarkLeases.leases[key] = entry
		firstAcquire = true
	}
	entry.refcount++
	globalBenchmarkLeases.mu.Unlock()

	if firstAcquire {
		startURL := fmt.Sprintf("%s/openapi/v1/challenges/start?unique_code=%s", baseURL, url.QueryEscape(meta.UniqueCode))
		code, body, serr := callBenchmarkPlatformAPI(ctx, http.MethodPost, startURL, token)
		if serr == nil && code == http.StatusOK {
			var parsed struct {
				ContainerAddr []string `json:"container_addr"`
			}
			_ = json.Unmarshal(body, &parsed)
			if len(parsed.ContainerAddr) > 0 {
				globalBenchmarkLeases.mu.Lock()
				entry.addrs = parsed.ContainerAddr
				globalBenchmarkLeases.mu.Unlock()
				// 后台执行 15 秒确定性 L1 横向快扫（容器内原生走 tun0），结果写入统一情报图。
				go s.runDeterministicL1Scout(taskID, t, intent.ID, meta.UniqueCode, parsed.ContainerAddr)
			}
		} else if serr != nil {
			log.Printf("[benchmark-lease] task=%d start %s failed: %v", taskID, meta.UniqueCode, serr)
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
	var solvedCount, totalScore, activeContainers int
	fetchError := ""

	baseURL, token := s.benchmarkPlatformCreds(card)
	if baseURL != "" && token != "" {
		code, body, cerr := callBenchmarkPlatformAPI(r.Context(), http.MethodGet, baseURL+"/openapi/v1/challenges", token)
		if cerr != nil {
			fetchError = "拉取平台实时进度失败: " + cerr.Error()
		} else if code != http.StatusOK {
			fetchError = fmt.Sprintf("平台进度接口返回 HTTP %d", code)
		} else {
			var rawList []benchmarkChallengeStatus
			if jerr := json.Unmarshal(body, &rawList); jerr == nil {
				for i := range rawList {
					c := &rawList[i]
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
					// 列表里不传冗长题面，减轻前端传输负担。
					if len(c.Description) > 120 {
						c.Description = c.Description[:120] + "…"
					}
				}
				challenges = rawList
			}
		}
	}

	pool := s.loadFlagPool(taskID)
	flags := make([]map[string]any, 0, len(pool.Candidates))
	isManager := s.isChallengeManager(r, taskID)
	for _, f := range pool.Candidates {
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

	maxActive := card.Benchmark.MaxActiveChallenges
	if maxActive <= 0 {
		maxActive = 3
	}
	writeJSON(w, 200, map[string]any{
		"enabled":               true,
		"total_challenges":      len(challenges),
		"solved_count":          solvedCount,
		"total_score":           totalScore,
		"active_containers":     activeContainers,
		"max_active_containers": maxActive,
		"time_limit_minutes":    card.Benchmark.TimeLimitMinutes,
		"challenges":            challenges,
		"flags":                 flags,
		"fetch_error":           fetchError,
	})
}
