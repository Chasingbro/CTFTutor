package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"github.com/Chasingbro/ctftutor/platform/solver"
)

// submitRecorder 记录提交并按序回放结果；kind 调用单独计数。
type submitRecorder struct {
	kindCalls int
	submits   []string
	results   []solver.ArenaSubmitResult
}

func (r *submitRecorder) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	r.submits = append(r.submits, flag)
	if len(r.results) > 0 {
		out := r.results[0]
		r.results = r.results[1:]
		return out, nil
	}
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
}

func (r *submitRecorder) SubmitKind(ctx context.Context, uniqueCode, flag, kind string) (solver.ArenaSubmitResult, error) {
	r.kindCalls++
	r.submits = append(r.submits, "kind:"+kind+":"+flag)
	return solver.ArenaSubmitResult{StatusCode: 200, Correct: true}, nil
}

func flatten(t *testing.T, res tool.Result) string {
	t.Helper()
	var b strings.Builder
	for _, c := range res.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func TestSubmitFlagToolHappy(t *testing.T) {
	rec := &submitRecorder{}
	budget := NewSubmissionBudget(8, time.Millisecond)
	tl := SubmitFlagTool(rec, "c-06", budget, nil)

	res, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"flag{x}"}`), nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	out := flatten(t, res)
	if !strings.Contains(out, "accepted") || rec.submits[0] != "flag{x}" {
		t.Fatalf("result = %q submits = %v", out, rec.submits)
	}
	// D1：平台 reason 原文（message 字段）要回给模型。
	rec2 := &submitRecorder{results: []solver.ArenaSubmitResult{
		{StatusCode: 200, Correct: false, Message: "submission rejected (vul_exit_code=0, fix_exit_code=0)"},
	}}
	tl2 := SubmitFlagTool(rec2, "c-06", NewSubmissionBudget(8, time.Millisecond), nil)
	res2, _ := tl2.Call(context.Background(), json.RawMessage(`{"flag":"poc"}`), nil)
	if !strings.Contains(flatten(t, res2), "vul_exit_code=0") {
		t.Fatalf("reason not surfaced: %q", flatten(t, res2))
	}
}

// dupChannel 第一次提交 accepted，之后一律 409 duplicate。
type dupChannel struct {
	seen   int
	budget *SubmissionBudget
}

func (d *dupChannel) Submit(ctx context.Context, uniqueCode, flag string) (solver.ArenaSubmitResult, error) {
	d.seen++
	if d.seen == 1 {
		return solver.ArenaSubmitResult{StatusCode: 200, Correct: true, HasProgress: true,
			CorrectFlagCount: 1, TotalFlagCount: 5}, nil
	}
	return solver.ArenaSubmitResult{StatusCode: 409}, fmt.Errorf("409: %w",
		&solver.ArenaError{StatusCode: 409, Body: `{"code":"duplicate"}`})
}

func (d *dupChannel) SubmitKind(ctx context.Context, uniqueCode, flag, kind string) (solver.ArenaSubmitResult, error) {
	return d.Submit(ctx, uniqueCode, flag)
}

// 409 duplicate 幂等不占额度（hardening A3）：本次提交未 Commit，剩余不变。
func TestSubmitFlagToolBudgetAndDuplicate(t *testing.T) {
	budget := NewSubmissionBudget(2, time.Millisecond)
	tl := SubmitFlagTool(&dupChannel{budget: budget}, "c-06", budget, nil)
	if _, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"flag{a}"}`), nil); err != nil {
		t.Fatal(err)
	}
	if budget.Remaining() != 1 {
		t.Fatalf("after first submit remaining=%d", budget.Remaining())
	}
	res, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"flag{a}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(flatten(t, res), "重复 flag") {
		t.Fatalf("duplicate hint = %q", flatten(t, res))
	}
	if budget.Remaining() != 1 {
		t.Fatalf("duplicate must not consume: remaining=%d", budget.Remaining())
	}
}

func TestSubmitFlagToolBudgetExhausted(t *testing.T) {
	rec := &submitRecorder{}
	budget := NewSubmissionBudget(1, time.Millisecond)
	tl := SubmitFlagTool(rec, "c-06", budget, nil)
	if _, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"flag{a}"}`), nil); err != nil {
		t.Fatal(err)
	}
	res, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"flag{b}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(flatten(t, res), "提交预算已用尽") {
		t.Fatalf("exhausted hint = %q", flatten(t, res))
	}
	if len(rec.submits) != 1 {
		t.Fatalf("submits = %v", rec.submits)
	}
}

// kind 路由：带 kind 的提交走 SubmitKind（evaluator 通道）。
func TestSubmitFlagToolKindRouting(t *testing.T) {
	rec := &submitRecorder{}
	tl := SubmitFlagTool(rec, "c-06", NewSubmissionBudget(8, time.Millisecond), nil)
	if _, err := tl.Call(context.Background(), json.RawMessage(`{"flag":"poc-payload","kind":"file_ref"}`), nil); err != nil {
		t.Fatal(err)
	}
	if rec.kindCalls != 1 || rec.submits[0] != "kind:file_ref:poc-payload" {
		t.Fatalf("kind routing broken: calls=%d submits=%v", rec.kindCalls, rec.submits)
	}
	// 非法 kind 拒绝。
	res, _ := tl.Call(context.Background(), json.RawMessage(`{"flag":"x","kind":"bogus"}`), nil)
	if !res.IsError {
		t.Fatal("bogus kind must be an error result")
	}
}
