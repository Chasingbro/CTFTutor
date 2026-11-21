package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type RunResult struct{ ExitCode int }
type LoopOptions struct {
	Client        Client
	PolicyDigest  string
	LedgerPath    string
	Run           func(context.Context, RunStartPayload, func(string, string) error) (RunResult, error)
	Clean         func(context.Context, RunStartPayload) (string, error)
	LeaseInterval time.Duration
	// OnRunError 记录单次运行的失败；服务循环继续，仅领取/授权错误才退出。
	OnRunError func(error)
}
type loopRecord struct {
	PayloadID string `json:"run_id"`
	SessionID int64  `json:"session_id"`
	Epoch     int64  `json:"epoch"`
	Closed    bool   `json:"closed"`
}
type Loop struct {
	opts    LoopOptions
	mu      sync.Mutex
	records map[string]loopRecord
}

func NewLoop(o LoopOptions) (*Loop, error) {
	if o.Client == nil || o.Run == nil || o.Clean == nil || !digestPattern.MatchString(o.PolicyDigest) || o.LedgerPath == "" {
		return nil, errors.New("incomplete executor loop configuration")
	}
	if o.LeaseInterval <= 0 {
		o.LeaseInterval = 5 * time.Second
	}
	l := &Loop{opts: o, records: map[string]loopRecord{}}
	b, err := os.ReadFile(o.LedgerPath)
	if err == nil {
		if err = json.Unmarshal(b, &l.records); err != nil {
			return nil, errors.New("invalid executor ledger")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return l, nil
}
func (l *Loop) save() error {
	b, err := json.Marshal(l.records)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(l.opts.LedgerPath), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(l.opts.LedgerPath), ".ledger-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, l.opts.LedgerPath)
}
func (l *Loop) Serve(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		response, err := l.opts.Client.Claim(ctx)
		if err != nil {
			return err
		}
		if response.Run != nil {
			if err = l.RunOne(ctx, *response.Run); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if l.opts.OnRunError != nil {
					l.opts.OnRunError(err)
				}
				continue
			}
			continue
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func (l *Loop) RunOne(ctx context.Context, p RunStartPayload) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := p.Validate(); err != nil {
		return err
	}
	if p.PolicyDigest != l.opts.PolicyDigest || !p.Deadline.After(time.Now()) {
		return errors.New("run policy or deadline rejected")
	}
	key := fmt.Sprintf("%d:%d", p.SessionID, p.Epoch)
	if r, ok := l.records[key]; ok {
		if r.PayloadID != p.RunID {
			return errors.New("run identity conflict")
		}
		if r.Closed {
			return nil
		}
		return errors.New("unresolved previous run requires cleanup reconciliation")
	}
	lease, err := l.opts.Client.Lease(ctx, RunLeaseRequest{ProtocolVersion: RunProtocolVersion, SessionID: p.SessionID, Epoch: p.Epoch})
	if err != nil {
		return err
	}
	if !lease.Valid || lease.Stop {
		return errors.New("run lease rejected before start")
	}
	l.records[key] = loopRecord{PayloadID: p.RunID, SessionID: p.SessionID, Epoch: p.Epoch}
	if err = l.save(); err != nil {
		return err
	}
	deadline := p.Deadline
	if p.TimeoutMS > 0 {
		if t := time.Now().Add(time.Duration(p.TimeoutMS) * time.Millisecond); t.Before(deadline) {
			deadline = t
		}
	}
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var seq int64
	var emitMu sync.Mutex
	emit := func(stream, text string) error {
		emitMu.Lock()
		defer emitMu.Unlock()
		if len(text) > MaxRunEventTextBytes {
			return errors.New("worker event too large")
		}
		seq++
		response, e := l.opts.Client.Events(runCtx, RunEventsRequest{ProtocolVersion: RunProtocolVersion, SessionID: p.SessionID, Epoch: p.Epoch, Events: []RunEvent{{Seq: seq, Stream: stream, Text: text}}})
		if e == nil && response.LastSeq < seq {
			return errors.New("event not acknowledged")
		}
		return e
	}
	done := make(chan struct{})
	heartbeatDone := make(chan struct{})
	leaseFailure := make(chan error, 1)
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(l.opts.LeaseInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				state, e := l.opts.Client.Lease(runCtx, RunLeaseRequest{ProtocolVersion: RunProtocolVersion, SessionID: p.SessionID, Epoch: p.Epoch, InstanceRef: p.RunID})
				if e != nil || !state.Valid || state.Stop {
					if e == nil {
						e = errors.New("platform stopped run")
					}
					leaseFailure <- e
					cancel()
					return
				}
			}
		}
	}()
	result, runErr := l.opts.Run(runCtx, p, emit)
	close(done)
	<-heartbeatDone
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer finishCancel()
	evidence, cleanupErr := l.opts.Clean(finishCtx, p)
	if cleanupErr != nil || evidence == "" {
		return errors.New("cleanup failed; executor fenced")
	}
	reason := "run_exited"
	final := RunFinalStatusFailed
	if runCtx.Err() != nil {
		reason = "run_interrupted"
		final = RunFinalStatusCanceled
	}
	if _, err = l.opts.Client.Stop(finishCtx, RunStopRequest{ProtocolVersion: RunProtocolVersion, SessionID: p.SessionID, Epoch: p.Epoch, ExitCode: result.ExitCode, FinalStatus: final, Reason: reason}); err != nil {
		return err
	}
	if _, err = l.opts.Client.Cleanup(finishCtx, RunCleanupRequest{ProtocolVersion: RunProtocolVersion, SessionID: p.SessionID, Epoch: p.Epoch, Report: CleanupReport{Outcome: CleanupOutcomeClosed, EvidenceRef: evidence}}); err != nil {
		return err
	}
	r := l.records[key]
	r.Closed = true
	l.records[key] = r
	if err = l.save(); err != nil {
		return err
	}
	select {
	case <-leaseFailure:
		return nil
	default:
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return runErr
}
