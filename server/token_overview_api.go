package server

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// ctfTokenTopTask is one row in the Top-N token-consuming CTF tasks list.
type ctfTokenTopTask struct {
	TaskID           string  `json:"task_id"`
	Name             string  `json:"name"`
	Status           string  `json:"status"`
	Mode             string  `json:"mode"`
	TaskKind         string  `json:"task_kind"` // "single" | "benchmark"
	CategoryName     string  `json:"category_name,omitempty"`
	SolvedChallenges int     `json:"solved_challenges"`
	TotalChallenges  int     `json:"total_challenges"`
	FlagsSolved      int     `json:"flags_solved"`
	FlagsTotal       int     `json:"flags_total"`
	SolveDurationSec int64   `json:"solve_duration_sec,omitempty"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CacheHitPct      float64 `json:"cache_hit_pct"`
	SharePct         float64 `json:"share_pct"`
}

// ctfTokenDailyPoint is one day in the 7-day trend bar chart.
type ctfTokenDailyPoint struct {
	Day             string `json:"day"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	SolvedCount     int    `json:"solved_count"`
	FlagsCount      int    `json:"flags_count"`
}

// ctfSolveSummary aggregates deterministic solve & flag outcomes split by task kind
// (single-challenge tasks vs multi-challenge benchmark runs).
type ctfSolveSummary struct {
	SingleTotal               int     `json:"single_total"`
	SingleSolved              int     `json:"single_solved"`
	SingleCompletionPct       float64 `json:"single_completion_pct"`
	SingleFlagsSolved         int     `json:"single_flags_solved"`
	SingleAvgSolveSec         int64   `json:"single_avg_solve_sec"`
	BenchmarkRuns             int     `json:"benchmark_runs"`
	BenchmarkSolvedChallenges int     `json:"benchmark_solved_challenges"`
	BenchmarkTotalChallenges  int     `json:"benchmark_total_challenges"`
	BenchmarkFlagsSolved      int     `json:"benchmark_flags_solved"`
	BenchmarkFlagsTotal       int     `json:"benchmark_flags_total"`
}

// ctfTokenOverviewResponse is returned by GET /api/ctf/tokens/overview.
type ctfTokenOverviewResponse struct {
	TotalInputTokens      int64                `json:"total_input_tokens"`
	TotalOutputTokens     int64                `json:"total_output_tokens"`
	TotalCacheReadTokens  int64                `json:"total_cache_read_tokens"`
	TotalCacheWriteTokens int64                `json:"total_cache_write_tokens"`
	TotalTokens           int64                `json:"total_tokens"`
	UncachedInputTokens   int64                `json:"uncached_input_tokens"`
	CacheHitPct           float64              `json:"cache_hit_pct"`
	RunCount              int64                `json:"run_count"`
	TodayInputTokens      int64                `json:"today_input_tokens"`
	TodayOutputTokens     int64                `json:"today_output_tokens"`
	TodayCacheReadTokens  int64                `json:"today_cache_read_tokens"`
	TodayTotalTokens      int64                `json:"today_total_tokens"`
	RunningTasksTokens    int64                `json:"running_tasks_tokens"`
	TaskCountWithUsage    int64                `json:"task_count_with_usage"`
	AvgTokensPerTask      int64                `json:"avg_tokens_per_task"`
	SolveSummary          ctfSolveSummary      `json:"solve_summary"`
	TopTasks              []ctfTokenTopTask    `json:"top_tasks"`
	Daily                 []ctfTokenDailyPoint `json:"daily"`
}

func calcPct(part, total int64) float64 {
	if total <= 0 || part <= 0 {
		return 0
	}
	v := float64(part) * 100.0 / float64(total)
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

// overviewTaskStatus 与列表/详情页同源取状态：优先用内存句柄——只有引擎真的在跑才算
// running。DB 的 status 列只在终态与显式置位时写，普通启动路径不会把任务推进 running，
// 直接读它会把真在跑的任务显示成「已创建」，也会把引擎早已停掉的任务显示成「运行中」。
// 内存里没有该任务时按 DB 生命周期列兜底。
func (s *Server) overviewTaskStatus(id, dbStatus string, paused, queued bool) string {
	if s.m != nil {
		if t, ok := s.m.Task(id); ok && t != nil {
			return s.resolvedTaskStatus(t)
		}
	}
	switch {
	case isTerminalStatus(dbStatus):
		return dbStatus
	case queued:
		return "queued"
	case paused:
		return "paused"
	default:
		return "created"
	}
}

// runningTaskIDs 返回当前真正在跑的任务 id（与列表页 running 判定同一口径）。
func (s *Server) runningTaskIDs() []int64 {
	ids := []int64{}
	if s.m == nil {
		return ids
	}
	for _, t := range s.m.List() {
		if s.resolvedTaskStatus(t) != "running" {
			continue
		}
		if n, err := strconv.ParseInt(t.ID, 10, 64); err == nil {
			ids = append(ids, n)
		}
	}
	return ids
}

// ctfTokenOverview aggregates token consumption across accessible CTF tasks
// (mode IN ('solve','coach'), deleted_at IS NULL) using canonical activity
// kind='result' rows (no double-counting). Scoped by scopeOwnerIDs.
func (s *Server) ctfTokenOverview(w http.ResponseWriter, r *http.Request) {
	resp := ctfTokenOverviewResponse{
		TopTasks: []ctfTokenTopTask{},
		Daily:    []ctfTokenDailyPoint{},
	}
	if s.m == nil || s.m.pg == nil {
		writeJSON(w, 200, resp)
		return
	}

	ownerIDs, unrestricted := s.scopeOwnerIDs(r)
	if !unrestricted && len(ownerIDs) == 0 {
		writeJSON(w, 200, resp)
		return
	}

	ownerClause := ""
	var args []any
	if !unrestricted {
		placeholders := make([]string, len(ownerIDs))
		for i, id := range ownerIDs {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
			args = append(args, id)
		}
		ownerClause = fmt.Sprintf(" AND t.owner_id IN (%s)", strings.Join(placeholders, ","))
	}

	// 「运行中占用」与列表页同口径：engine 真的在跑才算，不能用 t.status='running'。
	summaryArgs := append(append([]any{}, args...), s.runningTaskIDs())
	runningArg := fmt.Sprintf("$%d::bigint[]", len(summaryArgs))

	// 1. Aggregate totals + 24h window + running task share.
	summarySQL := `
		SELECT
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.cache_read_tokens), 0),
			COALESCE(SUM(a.cache_write_tokens), 0),
			COUNT(a.id),
			COALESCE(SUM(CASE WHEN a.created_at >= NOW() - INTERVAL '24 hours' THEN a.input_tokens ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.created_at >= NOW() - INTERVAL '24 hours' THEN a.output_tokens ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.created_at >= NOW() - INTERVAL '24 hours' THEN a.cache_read_tokens ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN t.id = ANY(` + runningArg + `) THEN a.input_tokens + a.output_tokens ELSE 0 END), 0),
			COUNT(DISTINCT CASE WHEN (a.input_tokens + a.output_tokens) > 0 THEN t.id END)
		FROM tasks t
		JOIN activity a ON a.exploration_id = t.exploration_id AND a.kind = 'result'
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')` + ownerClause

	if err := s.m.pg.QueryRow(summarySQL, summaryArgs...).Scan(
		&resp.TotalInputTokens,
		&resp.TotalOutputTokens,
		&resp.TotalCacheReadTokens,
		&resp.TotalCacheWriteTokens,
		&resp.RunCount,
		&resp.TodayInputTokens,
		&resp.TodayOutputTokens,
		&resp.TodayCacheReadTokens,
		&resp.RunningTasksTokens,
		&resp.TaskCountWithUsage,
	); err != nil {
		writeErr(w, 500, "token overview summary query failed: "+err.Error())
		return
	}

	resp.TotalTokens = resp.TotalInputTokens + resp.TotalOutputTokens
	resp.TodayTotalTokens = resp.TodayInputTokens + resp.TodayOutputTokens
	if resp.TotalInputTokens > resp.TotalCacheReadTokens {
		resp.UncachedInputTokens = resp.TotalInputTokens - resp.TotalCacheReadTokens
	}
	resp.CacheHitPct = calcPct(resp.TotalCacheReadTokens, resp.TotalInputTokens)
	if resp.TaskCountWithUsage > 0 {
		resp.AvgTokensPerTask = resp.TotalTokens / resp.TaskCountWithUsage
	}

	// 1b. Dual-track solve & flag summary (single-challenge vs multi-challenge benchmark).
	solveSQL := `
		WITH cs AS (
			SELECT
				task_id,
				COUNT(*)::int AS total_chals,
				COUNT(*) FILTER (WHERE phase = 'completed')::int AS solved_chals,
				COALESCE(SUM(flags_solved), 0)::int AS state_flags_solved,
				COALESCE(SUM(flags_total), 0)::int AS state_flags_total
			FROM task_challenge_state
			GROUP BY task_id
		),
		ff AS (
			SELECT
				task_id,
				COUNT(*)::int AS finding_flags
			FROM findings
			WHERE LOWER(vulnclass) LIKE '%flag%'
			  AND status NOT IN ('false_positive', 'ignored', 'duplicate')
			GROUP BY task_id
		)
		SELECT
			t.id::text,
			CASE WHEN COALESCE(t.challenge_card->'benchmark'->>'enabled', 'false') = 'true' THEN 'benchmark' ELSE 'single' END AS task_kind,
			t.status,
			t.paused,
			t.queued,
			COALESCE(cs.solved_chals, 0),
			COALESCE(cs.total_chals, 0),
			GREATEST(COALESCE(cs.state_flags_solved, 0), COALESCE(ff.finding_flags, 0)),
			COALESCE(cs.state_flags_total, 0),
			CASE WHEN t.completed_at IS NOT NULL AND t.completed_at > t.created_at
				THEN EXTRACT(EPOCH FROM (t.completed_at - t.created_at))::bigint
				ELSE 0 END
		FROM tasks t
		LEFT JOIN cs ON cs.task_id = t.id
		LEFT JOIN ff ON ff.task_id = t.id
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')` + ownerClause

	type taskSolveInfo struct {
		kind             string
		solvedChallenges int
		totalChallenges  int
		flagsSolved      int
		flagsTotal       int
		durationSec      int64
	}
	solveByTask := map[string]taskSolveInfo{}
	var singleDurSum int64
	var singleDurCnt int64
	if rows, err := s.m.pg.Query(solveSQL, args...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var tid, kind, dbStatus string
			var paused, queued bool
			var sChals, tChals, fSolved, fTotal int
			var durSec int64
			if rows.Scan(&tid, &kind, &dbStatus, &paused, &queued, &sChals, &tChals, &fSolved, &fTotal, &durSec) != nil {
				continue
			}
			st := s.overviewTaskStatus(tid, dbStatus, paused, queued)
			if kind == "benchmark" {
				resp.SolveSummary.BenchmarkRuns++
				resp.SolveSummary.BenchmarkSolvedChallenges += sChals
				resp.SolveSummary.BenchmarkTotalChallenges += tChals
				resp.SolveSummary.BenchmarkFlagsSolved += fSolved
				resp.SolveSummary.BenchmarkFlagsTotal += fTotal
			} else {
				resp.SolveSummary.SingleTotal++
				solved := st == "done" || fSolved > 0
				if solved {
					resp.SolveSummary.SingleSolved++
					sChals = 1
					if durSec > 0 {
						singleDurSum += durSec
						singleDurCnt++
					}
				}
				tChals = 1
				resp.SolveSummary.SingleFlagsSolved += fSolved
			}
			solveByTask[tid] = taskSolveInfo{
				kind:             kind,
				solvedChallenges: sChals,
				totalChallenges:  tChals,
				flagsSolved:      fSolved,
				flagsTotal:       fTotal,
				durationSec:      durSec,
			}
		}
	}
	resp.SolveSummary.SingleCompletionPct = calcPct(int64(resp.SolveSummary.SingleSolved), int64(resp.SolveSummary.SingleTotal))
	if singleDurCnt > 0 {
		resp.SolveSummary.SingleAvgSolveSec = singleDurSum / singleDurCnt
	}

	// 2. Top-5 token-consuming CTF tasks.
	topSQL := `
		SELECT
			t.id::text,
			COALESCE(NULLIF(t.name, ''), '#' || t.id::text),
			t.status,
			t.paused,
			t.queued,
			t.mode,
			COALESCE(tc.name, ''),
			COALESCE(SUM(a.input_tokens), 0) AS in_tok,
			COALESCE(SUM(a.output_tokens), 0) AS out_tok,
			COALESCE(SUM(a.cache_read_tokens), 0) AS cache_tok
		FROM tasks t
		JOIN activity a ON a.exploration_id = t.exploration_id AND a.kind = 'result'
		LEFT JOIN task_categories tc ON tc.id = t.category_id
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')` + ownerClause + `
		GROUP BY t.id, t.name, t.status, t.mode, tc.name
		HAVING COALESCE(SUM(a.input_tokens + a.output_tokens), 0) > 0
		ORDER BY COALESCE(SUM(a.input_tokens + a.output_tokens), 0) DESC
		LIMIT 5`

	if rows, err := s.m.pg.Query(topSQL, args...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var item ctfTokenTopTask
			var dbStatus string
			var paused, queued bool
			if scanErr := rows.Scan(
				&item.TaskID,
				&item.Name,
				&dbStatus,
				&paused,
				&queued,
				&item.Mode,
				&item.CategoryName,
				&item.InputTokens,
				&item.OutputTokens,
				&item.CacheReadTokens,
			); scanErr == nil {
				item.Status = s.overviewTaskStatus(item.TaskID, dbStatus, paused, queued)
				item.TotalTokens = item.InputTokens + item.OutputTokens
				item.CacheHitPct = calcPct(item.CacheReadTokens, item.InputTokens)
				item.SharePct = calcPct(item.TotalTokens, resp.TotalTokens)
				if si, ok := solveByTask[item.TaskID]; ok {
					item.TaskKind = si.kind
					item.SolvedChallenges = si.solvedChallenges
					item.TotalChallenges = si.totalChallenges
					item.FlagsSolved = si.flagsSolved
					item.FlagsTotal = si.flagsTotal
					item.SolveDurationSec = si.durationSec
				} else {
					item.TaskKind = "single"
				}
				resp.TopTasks = append(resp.TopTasks, item)
			}
		}
	}

	// 3. Last 7 days daily breakdown (UTC) for sparkline.
	dailySQL := `
		SELECT
			TO_CHAR(DATE_TRUNC('day', a.created_at AT TIME ZONE 'UTC'), 'MM-DD') AS day,
			COALESCE(SUM(a.input_tokens), 0),
			COALESCE(SUM(a.output_tokens), 0),
			COALESCE(SUM(a.cache_read_tokens), 0)
		FROM tasks t
		JOIN activity a ON a.exploration_id = t.exploration_id AND a.kind = 'result'
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')
		  AND a.created_at >= NOW() - INTERVAL '7 days'` + ownerClause + `
		GROUP BY DATE_TRUNC('day', a.created_at AT TIME ZONE 'UTC')
		ORDER BY DATE_TRUNC('day', a.created_at AT TIME ZONE 'UTC')`

	if rows, err := s.m.pg.Query(dailySQL, args...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var pt ctfTokenDailyPoint
			if scanErr := rows.Scan(&pt.Day, &pt.InputTokens, &pt.OutputTokens, &pt.CacheReadTokens); scanErr == nil {
				pt.TotalTokens = pt.InputTokens + pt.OutputTokens
				resp.Daily = append(resp.Daily, pt)
			}
		}
	}

	// 3b. Daily solved tasks & verified flags (UTC) for hover tooltips.
	dailySolved := map[string]int{}
	dailyFlags := map[string]int{}
	dailySolvedSQL := `
		SELECT
			TO_CHAR(DATE_TRUNC('day', t.completed_at AT TIME ZONE 'UTC'), 'MM-DD') AS day,
			COUNT(*)::int
		FROM tasks t
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')
		  AND t.status = 'done'
		  AND t.completed_at >= NOW() - INTERVAL '7 days'` + ownerClause + `
		GROUP BY DATE_TRUNC('day', t.completed_at AT TIME ZONE 'UTC')`
	if rows, err := s.m.pg.Query(dailySolvedSQL, args...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var day string
			var cnt int
			if rows.Scan(&day, &cnt) == nil {
				dailySolved[day] = cnt
			}
		}
	}
	dailyFlagsSQL := `
		SELECT
			TO_CHAR(DATE_TRUNC('day', f.created_at AT TIME ZONE 'UTC'), 'MM-DD') AS day,
			COUNT(*)::int
		FROM findings f
		JOIN tasks t ON t.id = f.task_id
		WHERE t.deleted_at IS NULL
		  AND t.mode IN ('solve', 'coach')
		  AND LOWER(f.vulnclass) LIKE '%flag%'
		  AND f.status NOT IN ('false_positive', 'ignored', 'duplicate')
		  AND f.created_at >= NOW() - INTERVAL '7 days'` + ownerClause + `
		GROUP BY DATE_TRUNC('day', f.created_at AT TIME ZONE 'UTC')`
	if rows, err := s.m.pg.Query(dailyFlagsSQL, args...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var day string
			var cnt int
			if rows.Scan(&day, &cnt) == nil {
				dailyFlags[day] = cnt
			}
		}
	}
	for i := range resp.Daily {
		resp.Daily[i].SolvedCount = dailySolved[resp.Daily[i].Day]
		resp.Daily[i].FlagsCount = dailyFlags[resp.Daily[i].Day]
	}

	writeJSON(w, 200, resp)
}
