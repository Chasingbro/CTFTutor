// Package gateway 包装出站平台调用：限流/熔断与 platform_runs 记录。
// 依赖以窄接口注入，不 import server。
package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/platform/ctf2"
)

var ErrCircuitOpen = errors.New("平台熔断中，请稍后重试")

type RunRecord struct {
	AccountID    int64
	Operation    string
	RequestSHA   string
	HTTPStatus   int
	ErrorCode    string
	Retryable    bool
	RetryAfterMs int
	ElapsedMs    int
}

type Recorder interface {
	RecordRun(context.Context, RunRecord)
}

// StatusError 让非 ctf2 平台的适配器错误（如 agenthub.APIError）也能进入
// 调用流水与熔断统计，避免为每个平台复制一套网关。
type StatusError interface {
	error
	HTTPStatus() int
	ErrCode() string
	IsRetryable() bool
	RetryAfterMs() int
}

type circuit struct {
	fails    int
	openedAt time.Time
}

// Gateway 每账号独立熔断：连续 3 次 5xx 后冷却 60 秒（半开允许一次探测）。
type Gateway struct {
	rec Recorder
	now func() time.Time
	mu  sync.Mutex
	cs  map[int64]*circuit
}

func New(rec Recorder, now func() time.Time) *Gateway {
	if now == nil {
		now = time.Now
	}
	return &Gateway{rec: rec, now: now, cs: map[int64]*circuit{}}
}

func (g *Gateway) Do(ctx context.Context, accountID int64, op string, fn func() error) error {
	g.mu.Lock()
	c := g.cs[accountID]
	if c == nil {
		c = &circuit{}
		g.cs[accountID] = c
	}
	open := c.fails >= 3 && g.now().Sub(c.openedAt) < 60*time.Second
	g.mu.Unlock()
	if open {
		return ErrCircuitOpen
	}

	start := g.now()
	err := fn()
	rec := RunRecord{AccountID: accountID, Operation: op, ElapsedMs: int(g.now().Sub(start) / time.Millisecond)}
	status5xx := false
	var ae *ctf2.APIError
	if errors.As(err, &ae) {
		rec.HTTPStatus, rec.ErrorCode, rec.Retryable, rec.RetryAfterMs = ae.HTTPStatus, ae.Code, ae.Retryable, ae.RetryAfterMs
		status5xx = ae.HTTPStatus >= 500
	} else if err != nil {
		var se StatusError
		if errors.As(err, &se) {
			rec.HTTPStatus, rec.ErrorCode, rec.Retryable, rec.RetryAfterMs = se.HTTPStatus(), se.ErrCode(), se.IsRetryable(), se.RetryAfterMs()
			status5xx = se.HTTPStatus() >= 500
		} else {
			rec.ErrorCode = "transport_error"
		}
	}
	g.rec.RecordRun(ctx, rec)

	g.mu.Lock()
	defer g.mu.Unlock()
	if status5xx {
		c.fails++
		c.openedAt = g.now()
	} else if err == nil {
		c.fails = 0
	}
	return err
}
