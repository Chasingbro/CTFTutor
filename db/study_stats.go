package db

import (
	"context"
	"encoding/json"
	"regexp"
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

// StudyTiming counts intent records, not distinct workers. A nil duration
// indicates no measured interval. A genuine zero is preserved.
type StudyTiming struct {
	Records  int    `json:"records"`
	Measured int    `json:"measured"`
	KnownMS  *int64 `json:"known_ms"`
}

func (t *StudyTiming) add(w studyWorker) {
	t.Records++
	if w.Running || w.Millis == nil || *w.Millis < 0 {
		return
	}
	t.Measured++
	if t.KnownMS == nil {
		t.KnownMS = new(int64)
	}
	*t.KnownMS += *w.Millis
}

type StudyDetail struct {
	Position int    `json:"position"`
	Code     string `json:"code"`
	Category string `json:"category"`
	Solved   bool   `json:"solved"`
	Known    bool   `json:"known"`
	Final    bool   `json:"final"`
	Partial  bool   `json:"partial"`
	Running  bool   `json:"running"`
	Included bool   `json:"included"`
	StudyTiming
}

type studyGaps struct {
	invalid    int
	unassigned StudyTiming
}

type StudyStats struct {
	Details      []StudyDetail   `json:"details"`
	Unassigned   StudyTiming     `json:"unassigned"`
	InvalidItems int             `json:"invalid_items"`
	TotalTiming  StudyTiming     `json:"total_timing"`
	Start        *time.Time      `json:"start"`
	Snapshot     *time.Time      `json:"snapshot"`
	Current      StudyCounts     `json:"current"`
	Categories   []StudyCategory `json:"categories"`
	Unmapped     int             `json:"unmapped"`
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
	active, known          bool
	position               int
	code                   string
	timing                 StudyTiming
	category               string
	solved, final, partial bool
}

func (o studyOutcome) included() bool {
	return o.solved && o.timing.Records > 0 && o.timing.Measured == o.timing.Records
}

func (c *StudyCounts) add(o studyOutcome) {
	c.Total++
	if o.final {
		c.Final++
	} else if o.active {
		c.Running++
	} else if o.timing.Records > 0 || o.partial {
		c.Awaiting++
	} else {
		c.NoRun++
	}
	if o.partial {
		c.Partial++
	}
	if o.solved {
		c.Solved++
		if o.included() {
			c.samples = append(c.samples, *o.timing.KnownMS)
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

// Only display short public question identifiers. Free text stays out of the response.
var studyCodePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// Individual running intervals add, including overlaps. Any missing interval
// invalidates that question's sample. No allocation by title or worker number.
func studyOutcomes(items []studyItem, workers []studyWorker, finalSnapshot bool, single bool) (map[string]studyOutcome, studyGaps) {
	out := map[string]studyOutcome{}
	bad := map[string]bool{}
	var gaps studyGaps
	for i, item := range items {
		k := studyKey(item.Code)
		if k == "" {
			gaps.invalid++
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
		code := strings.TrimSpace(item.Code)
		if !studyCodePattern.MatchString(code) || code == "local-task" {
			code = ""
		}
		out[k] = studyOutcome{known: item.Completed != nil, position: i + 1, code: code, category: category, solved: solved,
			final: solved || (item.Completed != nil && finalSnapshot), partial: !solved && item.Correct > 0}
	}
	for k := range bad {
		delete(out, k)
		gaps.invalid++
	}
	for _, worker := range workers {
		k := studyKey(worker.Key)
		if k == "" && single && len(out) == 1 {
			for id := range out {
				k = id
			}
		}
		o, ok := out[k]
		if !ok {
			gaps.unassigned.add(worker)
			continue
		}
		o.timing.add(worker)
		o.active = o.active || worker.Running
		out[k] = o
	}
	return out, gaps
}

const studyProjection = ` COALESCE(t.status IN ('done','failed','timeout') AND t.benchmark_snapshot_at>=t.completed_at,false),
 t.challenge_card->>'category', COALESCE(t.challenge_card#>>'{arena,unique_code}',''),
 COALESCE(t.challenge_card->>'verified_flag','')<>'',
 (SELECT COALESCE(jsonb_agg(jsonb_build_object('code',c->>'unique_code','category',c->>'category',
 'completed',CASE WHEN jsonb_typeof(c->'is_completed')='boolean' THEN c->'is_completed' END,
 'correct',CASE WHEN jsonb_typeof(c->'correct_flag_count')='number' THEN c->'correct_flag_count' END)), '[]')
 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(t.benchmark_snapshot)='array' THEN t.benchmark_snapshot ELSE '[]' END) c),
 (SELECT COALESCE(jsonb_agg(jsonb_build_object('key',n.payload->>'challenge_key','running',n.state='running',
 'ms',CASE WHEN n.study_has_run AND n.study_run_since IS NULL AND n.state<>'running' THEN n.study_run_ms END)), '[]')
 FROM exploration_nodes n WHERE n.exploration_id=t.exploration_id AND n.kind='intent'
 AND n.study_has_run IS DISTINCT FROM false)`

func (d *DB) ReadStudyStats(ctx context.Context, taskID, owner int64) (*StudyStats, error) {
	rows, err := d.QueryContext(ctx, `
 WITH target AS (
 SELECT id,first_run_at FROM tasks WHERE id=$1 AND deleted_at IS NULL AND COALESCE(NULLIF(owner_id,0),1)=$2
 )
 SELECT t.id=target.id, target.first_run_at,t.benchmark_snapshot_at,
`+studyProjection+`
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
		items, workers, single, err := decodeStudyProjection(a, b, category, code, solved, current)
		if err != nil {
			return nil, err
		}
		outcomes, gaps := studyOutcomes(items, workers, terminal, single)
		if current {
			stats = &StudyStats{Start: start, Snapshot: snapshot, Unmapped: gaps.invalid + gaps.unassigned.Records,
				InvalidItems: gaps.invalid, Unassigned: gaps.unassigned, Categories: []StudyCategory{}, Details: []StudyDetail{}}
			for _, w := range workers {
				stats.TotalTiming.add(w)
			}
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
				stats.Details = append(stats.Details, o.detail())
			} else if group != nil && o.category != "未分类" {
				group.History.add(o)
			}
		}
	}
	if err := rows.Err(); err != nil || stats == nil {
		return nil, err
	}
	sort.Slice(stats.Details, func(i, j int) bool { return stats.Details[i].Position < stats.Details[j].Position })
	stats.Current.finish()
	for _, g := range groups {
		g.Current.finish()
		g.History.finish()
		stats.Categories = append(stats.Categories, *g)
	}
	sort.Slice(stats.Categories, func(i, j int) bool { return stats.Categories[i].Category < stats.Categories[j].Category })
	return stats, nil
}

func decodeStudyProjection(a, b []byte, category *string, code string, solved, current bool) ([]studyItem, []studyWorker, bool, error) {
	var items []studyItem
	var workers []studyWorker
	if err := json.Unmarshal(a, &items); err != nil {
		return nil, nil, false, err
	}
	if err := json.Unmarshal(b, &workers); err != nil {
		return nil, nil, false, err
	}
	single := len(items) == 0
	if len(items) == 1 && items[0].Category == "" && category != nil && studyKey(code) != "" && studyKey(items[0].Code) == studyKey(code) {
		items[0].Category = *category
	}
	if single && (code != "" || category != nil || solved) {
		if code == "" {
			if !current {
				return nil, nil, false, nil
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

	return items, workers, single, nil
}

func (o studyOutcome) detail() StudyDetail {
	return StudyDetail{Position: o.position, Code: o.code, Category: o.category,
		Known: o.known, Solved: o.solved, Final: o.final, Partial: o.partial, Running: o.active, Included: o.included(), StudyTiming: o.timing}
}
