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
	TaskID          string  `json:"task_id"`
	Name            string  `json:"name"`
	Status          string  `json:"status"`
	Mode            string  `json:"mode"`
	CategoryName    string  `json:"category_name,omitempty"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	TotalTokens     int64   `json:"total_tokens"`
	CacheHitPct     float64 `json:"cache_hit_pct"`
	SharePct        float64 `json:"share_pct"`
}

// ctfTokenDailyPoint is one day in the 7-day trend bar chart.
type ctfTokenDailyPoint struct {
	Day             string `json:"day"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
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

	writeJSON(w, 200, resp)
}
