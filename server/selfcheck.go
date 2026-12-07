package server

import (
	"regexp"
	"sort"
	"sync"
	"time"
)

type selfCheckKind string

const (
	selfCheckInterval   selfCheckKind = "interval"
	selfCheckResident   selfCheckKind = "resident"
	selfCheckOneShot    selfCheckKind = "oneshot"
	selfCheckDependency selfCheckKind = "dependency"
	selfCheckOnDemand   selfCheckKind = "ondemand"
)

type selfCheckStatus string

const (
	selfCheckStarting      selfCheckStatus = "starting"
	selfCheckOK            selfCheckStatus = "ok"
	selfCheckStale         selfCheckStatus = "stale"
	selfCheckError         selfCheckStatus = "error"
	selfCheckCompleted     selfCheckStatus = "completed"
	selfCheckDisabled      selfCheckStatus = "disabled"
	selfCheckNotStarted    selfCheckStatus = "not_started"
	selfCheckNotConfigured selfCheckStatus = "not_configured"
	selfCheckDegraded      selfCheckStatus = "degraded"
)

type selfCheckSpec struct {
	Key      string
	Label    string
	Kind     selfCheckKind
	Interval time.Duration
}

type selfCheckService struct {
	Key             string          `json:"key"`
	Label           string          `json:"label"`
	Kind            selfCheckKind   `json:"kind"`
	Status          selfCheckStatus `json:"status"`
	IntervalSeconds int64           `json:"interval_seconds,omitempty"`
	StartedAt       string          `json:"started_at,omitempty"`
	LastBeat        string          `json:"last_beat,omitempty"`
	// LastError 是「当前是否仍在错」的活动错误；Beat 成功后清空。
	LastError string `json:"last_error,omitempty"`
	// LastFailure / LastFailureAt / FailureCount 是历史失败，Beat 不清空：
	// 循环恢复正常后仍需解释「刚才为什么没心跳」。FailureCount 不带 omitempty：
	// 0 也是事实（一次没失败过），省略会让前端无法区分「0 次」与「该字段不存在」。
	LastFailure   string `json:"last_failure,omitempty"`
	LastFailureAt string `json:"last_failure_at,omitempty"`
	FailureCount  int64  `json:"failure_count"`
	Detail        string `json:"detail,omitempty"`
}

type selfCheckRecord struct {
	spec          selfCheckSpec
	startedAt     time.Time
	lastBeat      time.Time
	lastError     string
	lastFailure   string
	lastFailureAt time.Time
	failureCount  int64
	detail        string
	started       bool
	finished      bool
	disabled      bool
	degraded      bool
}

type selfCheckRegistry struct {
	mu       sync.RWMutex
	now      func() time.Time
	services map[string]*selfCheckRecord
}

func newSelfCheckRegistry() *selfCheckRegistry {
	return &selfCheckRegistry{now: time.Now, services: map[string]*selfCheckRecord{}}
}

func (r *selfCheckRegistry) Register(spec selfCheckSpec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.services[spec.Key] = &selfCheckRecord{spec: spec, startedAt: now, lastBeat: now}
}

func (r *selfCheckRegistry) Beat(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.lastBeat = r.now()
		rec.lastError = ""
		rec.degraded = false
		rec.started = true
	}
}

func (r *selfCheckRegistry) Fail(key string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil && err != nil {
		now := r.now()
		msg := truncateSelfCheck(redactSelfCheckError(err.Error()), 500)
		rec.lastError = msg
		rec.lastBeat = now
		rec.lastFailure = msg
		rec.lastFailureAt = now
		rec.failureCount++
		rec.started = true
	}
}

func (r *selfCheckRegistry) Degrade(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.degraded = true
		rec.detail = truncateSelfCheck(redactSelfCheckError(detail), 500)
		rec.lastBeat = r.now()
		rec.started = true
	}
}

func (r *selfCheckRegistry) Complete(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.finished = true
		rec.detail = truncateSelfCheck(redactSelfCheckError(detail), 500)
		rec.lastBeat = r.now()
		rec.started = true
	}
}

func (r *selfCheckRegistry) Disable(key, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec := r.services[key]; rec != nil {
		rec.disabled = true
		rec.detail = truncateSelfCheck(redactSelfCheckError(detail), 500)
	}
}

func (r *selfCheckRegistry) Snapshot() []selfCheckService {
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := r.now()
	out := make([]selfCheckService, 0, len(r.services))
	for key, rec := range r.services {
		status := selfCheckOK
		switch {
		case rec.disabled:
			status = selfCheckDisabled
		case rec.finished && rec.lastError != "":
			status = selfCheckError
		case rec.finished:
			status = selfCheckCompleted
		case rec.lastError != "":
			status = selfCheckError
		case rec.degraded:
			status = selfCheckDegraded
		case rec.spec.Kind == selfCheckInterval && now.Sub(rec.lastBeat) > 3*rec.spec.Interval:
			status = selfCheckStale
		case !rec.started:
			status = selfCheckStarting
		}
		svc := selfCheckService{
			Key: key, Label: rec.spec.Label, Kind: rec.spec.Kind, Status: status,
			LastError: rec.lastError, Detail: rec.detail,
			LastFailure: rec.lastFailure, FailureCount: rec.failureCount,
			StartedAt: rec.startedAt.Format(time.RFC3339),
			LastBeat:  rec.lastBeat.Format(time.RFC3339),
		}
		if !rec.lastFailureAt.IsZero() {
			svc.LastFailureAt = rec.lastFailureAt.Format(time.RFC3339)
		}
		if rec.spec.Interval > 0 {
			svc.IntervalSeconds = int64(rec.spec.Interval / time.Second)
		}
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func truncateSelfCheck(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

var (
	// URL userinfo 整段遮蔽：没有 `:口令` 的写法（如 postgres://postgres@host/db）
	// 同样会把用户名带进错误文本，用户名本身也是部署信息。
	selfCheckURLUserinfo = regexp.MustCompile(`(?i)(://)[^/\s]+@`)
	// 基础键值遮蔽：`api_key=xxx`、`api_key: xxx`、`api_key xxx`（=/:/空白分隔）。
	selfCheckKeySecret = regexp.MustCompile(`(?i)\b(api[_-]?key|token|secret|pass(?:word|wd|phrase)?|pwd|username|user)\b(\s*(?:[:=]\s*|\s+))[^\s,;]+`)
	// 引号形式：`"api_key": "xxx"` 或 `'api_key': 'xxx'`（JSON/日志风格，含单引号包裹）。
	selfCheckQuotedKeySecret = regexp.MustCompile(`(?i)(["'])(api[_-]?key|token|secret|pass(?:word|wd|phrase)?|pwd|username|user)(["'])\s*:\s*(["'])([^"']*)(["'])`)
	selfCheckBearer          = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/-]{8,}`)
	selfCheckTokenPrefix     = regexp.MustCompile(`\b(sk|ghp|gho|ghu|ghs|github_pat)[_-][A-Za-z0-9_-]{8,}`)
)

func redactSelfCheckError(s string) string {
	s = selfCheckURLUserinfo.ReplaceAllString(s, "$1****@")
	s = selfCheckQuotedKeySecret.ReplaceAllString(s, `$1$2$3: $4****$6`)
	s = selfCheckKeySecret.ReplaceAllString(s, "$1$2****")
	s = selfCheckBearer.ReplaceAllString(s, "$1****")
	s = selfCheckTokenPrefix.ReplaceAllString(s, "****")
	return s
}
