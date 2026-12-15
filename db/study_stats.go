package db

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// No free-form node payload, challenge text or answer is read into the API.
type StudyCounts struct {
	Running  int    `json:"running"`
	NoRun    int    `json:"no_run"`
	Awaiting int    `json:"awaiting"`
	Total    int    `json:"total"`
	Final    int    `json:"final"`
	Solved   int    `json:"solved"`
	Partial  int    `json:"partial"`
	Timed    int    `json:"timed"`
	Average  *int64 `json:"average_ms"`
	Median   *int64 `json:"median_ms"`
	samples  []int64
}
type StudyCategory struct {
	Category string      `json:"category"`
	Current  StudyCounts `json:"current"`
	History  StudyCounts `json:"history"`
}
type StudyStats struct {
	Start      *time.Time      `json:"start"`
	Snapshot   *time.Time      `json:"snapshot"`
	Current    StudyCounts     `json:"current"`
	Categories []StudyCategory `json:"categories"`
	Unmapped   int             `json:"unmapped"`
}
type studyItem struct {
	Code      string `json:"code"`
	Category  string `json:"category"`
	Completed *bool  `json:"completed"`
	Correct   int    `json:"correct"`
}
type studyWorker struct {
	Running bool   `json:"running"`
	Key     string `json:"key"`
	Millis  *int64 `json:"ms"`
}
type studyOutcome struct {
	active, observed       bool
	category               string
	solved, final, partial bool
	millis                 *int64
}

func (c *StudyCounts) add(o studyOutcome) {
	c.Total++
	if o.final {
		c.Final++
	} else if o.active {
		c.Running++
	} else if o.observed || o.partial {
		c.Awaiting++
	} else {
		c.NoRun++
	}
	if o.partial {
		c.Partial++
	}
	if o.solved {
		c.Solved++
		if o.millis != nil {
			c.samples = append(c.samples, *o.millis)
		}
	}
}
func (c *StudyCounts) finish() {
	n := len(c.samples)
	c.Timed = n
	if n == 0 {
		return
	}
	sort.Slice(c.samples, func(i, j int) bool { return c.samples[i] < c.samples[j] })
	var sum int64
	for _, v := range c.samples {
		sum += v
	}
	avg := sum / int64(n)
	med := (c.samples[(n-1)/2] + c.samples[n/2]) / 2
	c.Average = &avg
	c.Median = &med
}
func studyKey(key string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.ToLower(NormalizeChallengeKey(key, "")), "chal:"))
}

// Individual running intervals add, including overlaps. Any missing interval
// invalidates that question's sample. No allocation by title or worker number.
func studyOutcomes(items []studyItem, workers []studyWorker, finalSnapshot bool, single bool) (map[string]studyOutcome, int) {
	out := map[string]studyOutcome{}
	bad := map[string]bool{}
	missing := 0
	for _, item := range items {
		k := studyKey(item.Code)
		if k == "" {
			missing++
			continue
		}
		if _, ok := out[k]; ok {
			bad[k] = true
			continue
		}
		category := strings.ToLower(strings.TrimSpace(item.Category))
		if category == "" || len(category) > 64 {
			category = "未分类"
		}
		solved := item.Completed != nil && *item.Completed
		out[k] = studyOutcome{category: category, solved: solved, final: solved || (item.Completed != nil && finalSnapshot), partial: !solved && item.Correct > 0}
	}
	for k := range bad {
		delete(out, k)
		missing++
	}
	incomplete := map[string]bool{}
	for _, worker := range workers {
		k := studyKey(worker.Key)
		if k == "" && single && len(out) == 1 {
			for id := range out {
				k = id
			}
		}
		o, ok := out[k]
		if !ok {
			missing++
			continue
		}
		o.observed = true
		o.active = o.active || worker.Running
		out[k] = o
		if worker.Millis == nil || *worker.Millis < 0 {
			incomplete[k] = true
			continue
		}
		if o.millis == nil {
			o.millis = new(int64)
		}
		*o.millis += *worker.Millis
		out[k] = o
	}
	for k, o := range out {
		if incomplete[k] || missing > 0 {
			o.millis = nil
			out[k] = o
		}
	}
	return out, missing
}

func (d *DB) ReadStudyStats(ctx context.Context, taskID, owner int64) (*StudyStats, error) {
	rows, err := d.QueryContext(ctx, `
 WITH target AS (
 SELECT id,first_run_at FROM tasks WHERE id=$1 AND deleted_at IS NULL AND COALESCE(NULLIF(owner_id,0),1)=$2
 )
 SELECT t.id=target.id, target.first_run_at,t.benchmark_snapshot_at,
 COALESCE(t.status IN ('done','failed','timeout') AND t.benchmark_snapshot_at>=t.completed_at,false),
 t.challenge_card->>'category', COALESCE(t.challenge_card#>>'{arena,unique_code}',''),
 COALESCE(t.challenge_card->>'verified_flag','')<>'',
 (SELECT COALESCE(jsonb_agg(jsonb_build_object('code',c->>'unique_code','category',c->>'category',
 'completed',CASE WHEN jsonb_typeof(c->'is_completed')='boolean' THEN c->'is_completed' END,
 'correct',CASE WHEN jsonb_typeof(c->'correct_flag_count')='number' THEN c->'correct_flag_count' END)), '[]')
 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(t.benchmark_snapshot)='array' THEN t.benchmark_snapshot ELSE '[]' END) c),
 (SELECT COALESCE(jsonb_agg(jsonb_build_object('key',n.payload->>'challenge_key','running',n.state='running',
 'ms',CASE WHEN n.study_has_run AND n.study_run_since IS NULL AND n.state<>'running' THEN n.study_run_ms END)), '[]')
 FROM exploration_nodes n WHERE n.exploration_id=t.exploration_id AND n.kind='intent'
 AND n.study_has_run IS DISTINCT FROM false)
 FROM target JOIN tasks t ON COALESCE(NULLIF(t.owner_id,0),1)=$2 AND t.deleted_at IS NULL
 WHERE t.id=target.id OR (t.completed_at>=target.first_run_at-interval '90 days'
 AND t.completed_at<target.first_run_at AND t.status IN ('done','failed','timeout')
 AND (t.benchmark_snapshot_at IS NULL OR t.benchmark_snapshot_at<target.first_run_at))
 ORDER BY (t.id=target.id) DESC,t.completed_at DESC,t.id DESC`, taskID, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats *StudyStats
	groups := map[string]*StudyCategory{}
	seen := map[string]bool{}
	for rows.Next() {
		var current, terminal, solved bool
		var start, snapshot *time.Time
		var category *string
		var code string
		var a, b []byte
		if err := rows.Scan(&current, &start, &snapshot, &terminal, &category, &code, &solved, &a, &b); err != nil {
			return nil, err
		}
		var items []studyItem
		var workers []studyWorker
		if err := json.Unmarshal(a, &items); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &workers); err != nil {
			return nil, err
		}
		single := len(items) == 0
		if single && (code != "" || category != nil || solved) {
			if code == "" {
				if !current {
					continue
				}
				code = "local-task"
			}
			item := studyItem{Code: code}
			if category != nil {
				item.Category = *category
			}
			if solved {
				item.Completed = &solved
			}
			items = append(items, item)
		}
		outcomes, missing := studyOutcomes(items, workers, terminal, single)
		if current {
			stats = &StudyStats{Start: start, Snapshot: snapshot, Unmapped: missing, Categories: []StudyCategory{}}
			for _, item := range items {
				seen[studyKey(item.Code)] = true
			}
		}
		for k, o := range outcomes {
			if !current && (seen[k] || !o.final) {
				continue
			}
			seen[k] = true
			group := groups[o.category]
			if current {
				if group == nil {
					group = &StudyCategory{Category: o.category}
					groups[o.category] = group
				}
				group.Current.add(o)
				stats.Current.add(o)
			} else if group != nil && o.category != "未分类" {
				group.History.add(o)
			}
		}
	}
	if err := rows.Err(); err != nil || stats == nil {
		return nil, err
	}
	stats.Current.finish()
	for _, g := range groups {
		g.Current.finish()
		g.History.finish()
		stats.Categories = append(stats.Categories, *g)
	}
	sort.Slice(stats.Categories, func(i, j int) bool { return stats.Categories[i].Category < stats.Categories[j].Category })
	return stats, nil
}
