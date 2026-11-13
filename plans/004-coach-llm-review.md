# Plan 004: Connect the coach LLM review channel for `TypeUnknown`

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving on. If a
> STOP condition occurs, stop and report — do not improvise. When done, update
> the status row for this plan in `plans/README.md`.

> **Drift check (run first)**:
> `git diff --stat 5ea3c38..HEAD -- coach/ server/report_api.go server/challenge_api.go server/users.go server/hint_generate.go web/src/app/(main)/ctf/challenges/detail/page.tsx web/src/lib/api.ts web/src/lib/types.ts`
> The working tree has uncommitted changes to the detail page and api.ts; read
> the live code before editing and STOP on a mismatch.

## Status

- **Priority**: P2
- **Effort**: M
- **Risk**: MED — adds an LLM call to a user-facing path; must not affect scores
- **Depends on**: none (best after 001/002)
- **Category**: direction / feature
- **Planned at**: commit `5ea3c38`, 2026-11-13

## Why this matters

The bottleneck classifier is rule-first by design, and four of five outcomes
carry concrete advice. The fifth is a dead end:

```go
d.Type = TypeUnknown
d.Evidence = []Evidence{{Seq: lastSeq(trace), Reason: "四类规则均未命中，需 LLM 复核措辞"}}
```

Both `README.md` ("卡点诊断的 LLM 复核通道尚未接入") and the project hot state
list this as an open item. Today the UI shows `unknown · 待复核` with the advice
"交 LLM 复核措辞，必须引用轨迹行号" and offers no way to get that review.

This plan adds a **separate, opt-in review call**: the deterministic diagnosis
stays untouched, the LLM only rewrites the unknown case, and its output must
cite an existing activity id. Review output is returned to the UI and never
enters CCI, matching the plan's "LLM 只复核措辞" rule.

## Current state

- `coach/coach.go:86-93` — the result shape:

```go
type Diagnosis struct {
	Type     BottleneckType `json:"type"`
	Label    string         `json:"label"`
	Advice   string         `json:"advice"`
	Evidence []Evidence     `json:"evidence"`
	// Remaining 是还差的 checkpoint id 列表。
	Remaining []string `json:"remaining"`
}
```

- `coach/coach.go:160-164` — the fallback branch (quoted above).
- `server/report_api.go:184-214` — `diagnoseTask` builds the trace, card and
  calls `coach.Classify`; it does not expose the trace it built.
- `server/challenge_api.go:659-665` — the deterministic endpoint:

```go
func (s *Server) taskDiagnosis(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, map[string]any{"diagnosis": s.diagnoseTask(task)})
}
```

- `server/users.go:453` — route registration:
  `mux.HandleFunc("GET /api/tasks/{id}/diagnosis", s.taskDiagnosis)`.
- `server/hint_generate.go:295-320` — the established LLM call pattern:
  `rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "coach"}`, a
  `context.WithTimeout(...)`, `rt.Complete(ctx, llm.CompletionRequest{...})`,
  and `hintLLMStatus(err)` for HTTP error mapping.
- `web/src/app/(main)/ctf/challenges/detail/page.tsx:549-554` — where the
  diagnosis is rendered today.
- `web/src/lib/api.ts:1366-1367` — `taskDiagnosis` client pattern.
- `web/src/lib/types.ts` — `CtfDiagnosis` type used by the page.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Parser unit tests | `go test ./server/ -run 'TestDiagnosisReview'` | all pass |
| Coach package | `go test ./coach/` | pass |
| Server package (isolated DB) | `ARTEX_PG_DSN="postgres://.../artex_test?sslmode=disable" go test ./server/` | `ok` |
| Frontend typecheck + lint | `cd web && npm run check` | exit 0 |
| Static export (optional) | `cd web && NEXT_EXPORT=1 npm run build:static` | exit 0 |

## Scope

**In scope**:
- `server/diagnosis_review.go` (create) — parser/validator + handler.
- `server/report_api.go` — extract the trace/card construction from
  `diagnoseTask` into helpers so the review handler can validate citations
  against the same trace.
- `server/users.go` — register `POST /api/tasks/{id}/diagnosis/review`.
- `server/diagnosis_review_test.go` (create).
- `web/src/lib/api.ts`, `web/src/lib/types.ts`,
  `web/src/app/(main)/ctf/challenges/detail/page.tsx` — button + display.
- `README.md` 当前状态 — remove the "LLM 复核通道尚未接入" bullet once landed;
  `.context/PROJECT_STATE.md` — add one line under 已完成.

**Out of scope** (do NOT touch):
- `coach/coach.go` classification rules and the `Unknown` outcome itself.
- `score/` and any CCI input — LLM review must never be read by scoring.
- The hint ladder / hint generation flow.
- Persisting review output into a new table (return it ephemerally; a table can
  be added later if the operator wants history).

## Git workflow

- Branch: `advisor/004-diagnosis-review`
- Commit example: `feat(coach): add opt-in LLM review for unknown bottlenecks`.
- Do NOT push or open a PR unless the operator asked.

## Steps

### Step 1: Expose the trace and card used for diagnosis

In `server/report_api.go`, extract two helpers from `diagnoseTask` without
changing behavior:

```go
func (s *Server) coachTrace(task *Task) []coach.Activity
func (s *Server) coachCard(task *Task, trace []coach.Activity) coach.Card
```

`diagnoseTask` becomes:

```go
func (s *Server) diagnoseTask(task *Task) coach.Diagnosis {
	trace := s.coachTrace(task)
	return coach.Classify(trace, s.coachCard(task, trace))
}
```

Preserve the existing trace filters (`Kind == "tool_use" || "tool_result"`),
material detection, hit order, checkpoint list and category lookup exactly.

**Verify**: `go test ./server/ -run 'Diagnosis|Report'` → pass (no behavior
change).

### Step 2: Add the pure parser/validator

Create `server/diagnosis_review.go`:

```go
type diagnosisReviewOutput struct {
	Type        string `json:"type"`
	Advice      string `json:"advice"`
	CitationSeq int64  `json:"citation_seq"`
}

var flagShape = regexp.MustCompile(`(?i)\b(flag|ctf|[a-z0-9]+ctf)\{[^}\n]{1,200}\}`)

// parseDiagnosisReview validates an LLM review against the same trace the rules
// saw. It never invents evidence: the citation must be an existing activity id.
func parseDiagnosisReview(raw string, trace []coach.Activity) (coach.Diagnosis, error) {
	var out diagnosisReviewOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &out); err != nil {
		return coach.Diagnosis{}, fmt.Errorf("复核输出不是 JSON: %w", err)
	}
	switch coach.BottleneckType(strings.ToUpper(strings.TrimSpace(out.Type))) {
	case coach.TypeT, coach.TypeK, coach.TypeR, coach.TypeX:
	default:
		return coach.Diagnosis{}, fmt.Errorf("复核类型必须是 T/K/R/X")
	}
	advice := strings.TrimSpace(out.Advice)
	if advice == "" || utf8.RuneCountInString(advice) > 200 {
		return coach.Diagnosis{}, fmt.Errorf("复核建议为空或超过 200 字")
	}
	if flagShape.MatchString(advice) {
		return coach.Diagnosis{}, fmt.Errorf("复核建议包含 flag 形态字符串")
	}
	for _, a := range trace {
		if a.Seq == out.CitationSeq {
			t := coach.BottleneckType(strings.ToUpper(strings.TrimSpace(out.Type)))
			return coach.Diagnosis{
				Type:   t,
				Label:  t.Label(),
				Advice: advice,
				Evidence: []coach.Evidence{{
					Seq:    out.CitationSeq,
					Reason: "LLM 复核依据",
				}},
			}, nil
		}
	}
	return coach.Diagnosis{}, fmt.Errorf("citation_seq %d 不在轨迹中", out.CitationSeq)
}
```

Adjust imports (`encoding/json`, `fmt`, `regexp`, `strings`, `unicode/utf8`,
`coach`). Keep the function package-private; tests live in package `server`.

**Verify**: `go build ./server/` → exit 0.

### Step 3: Add the endpoint

Register in `server/users.go` next to the existing diagnosis route:

```go
mux.HandleFunc("POST /api/tasks/{id}/diagnosis/review", s.taskDiagnosisReview)
```

Handler:

1. `task, ok := s.taskForRequest(w, r)` — same authorization as the GET.
2. `base := s.diagnoseTask(task)`; if `base.Type != coach.TypeUnknown`, respond
   `409 {"error":"当前卡点已由规则判定，无需 LLM 复核","diagnosis": base}`.
3. Build a compact trace text: one line per activity,
   `#<id> <tool> <summary>` + `[error]` marker when `IsError`; cap at 80 lines.
4. `rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "coach"}`;
   `ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)`.
5. System prompt: "你是 CTF 教练。只输出一个 JSON 对象：
   `{"type":"T|K|R|X","advice":"不超过 200 字的中文建议","citation_seq":<轨迹编号>}`。
   禁止输出 flag 或任何 flag 形态字符串；citation_seq 必须来自给定轨迹。"
6. User prompt: the compact trace plus the rule fallback reason.
7. Parse with `parseDiagnosisReview(raw, trace)`; on failure return
   `502 {"error":"复核输出不可用"}` and log only `len(raw)` and the parse error
   (never the raw text, which could echo a flag).
8. Success: `200 {"reviewed": true, "diagnosis": review, "base": base}`.

Reuse `hintLLMStatus(err)` for provider failures so 502/503 stay consistent.
Do not persist anything.

**Verify**: `go build ./server/` → exit 0.

### Step 4: Backend tests

Create `server/diagnosis_review_test.go` with table-driven parser tests (no DB,
no LLM):

1. valid T/K/R/X output with an existing `citation_seq` → diagnosis returned,
   label matches.
2. `citation_seq` not in trace → error.
3. type `unknown` or `Z` → error.
4. advice empty / > 200 runes → error.
5. advice containing `flag{...}` → error.
6. non-JSON (markdown fence, prose) → error.

Optional handler test: call `taskDiagnosisReview` with a task whose rules yield
a classified (non-unknown) result and assert 409; skip if constructing such a
fixture needs a full LLM/runtime.

**Verify**: `go test ./server/ -run 'TestDiagnosisReview' -v` → all pass.

### Step 5: Minimal UI

- `web/src/lib/types.ts`: no new type needed if the response reuses
  `CtfDiagnosis`; if adding `reviewed`, make it optional.
- `web/src/lib/api.ts`, next to `taskDiagnosis`:

```ts
reviewDiagnosis: (taskId: string) =>
  post<{ reviewed: boolean; diagnosis: CtfDiagnosis; base: CtfDiagnosis }>(
    `/tasks/${taskId}/diagnosis/review`,
  ).then((r) => r.diagnosis),
```

(Use the existing `post` helper; match its actual signature.)

- `detail/page.tsx` around the diagnosis line (549-554): when
  `diag.type === "unknown"`, render a small button "LLM 复核"; on click call
  `api.reviewDiagnosis(taskId)`, store the result in a new state, and render the
  returned label/advice with `（依据轨迹第 N 行）`. Handle 409/502 by showing the
  server's error text. Do not auto-call on page load — it costs an LLM request.

**Verify**: `cd web && npm run check` → exit 0.

### Step 6: Update the docs that claim this is missing

- `README.md` 当前状态: remove the LLM-review bullet (leave the shortest-path
  bullet).
- `.context/PROJECT_STATE.md`: one line under 已完成 — endpoint path, validation
  rules (citation must exist, output never enters CCI).

**Verify**: `grep -rn "LLM 复核通道" README.md .context/PROJECT_STATE.md` →
no "尚未接入" claim remains.

## Test plan

- New: `server/diagnosis_review_test.go` (six parser cases; optional 409 test).
- Pattern: table-driven unit tests as in `coach/coach_test.go`; handler auth
  patterns as in `server/submit_flag_test.go`.
- Frontend: `npm run check`; manual browser smoke on a task whose diagnosis is
  `unknown` (button appears, returns advice with a line number, 409 path shows
  an error when rules already classified).

## Done criteria

- [ ] `POST /api/tasks/{id}/diagnosis/review` returns 409 for classified
      diagnoses and validates citations for unknown ones.
- [ ] `go test ./server/ -run 'TestDiagnosisReview'` exits 0.
- [ ] `go test ./coach/` exits 0.
- [ ] `cd web && npm run check` exits 0.
- [ ] Review output is not written to any table and is not read by `score/`.
- [ ] Docs no longer claim the channel is missing.
- [ ] `git status --porcelain` shows no files outside the in-scope list.
- [ ] `plans/README.md` status row updated.

## STOP conditions

Stop and report if:
- `taskLLMRuntime` cannot be constructed without an active LLM profile in a way
  that would make the endpoint error before the guard (then move the 409 guard
  first and report the sequencing).
- The detail page's diagnosis block has moved or is rendered from a shared
  component (the working tree already changes this page).
- A reviewer decides the review should be persisted — that changes the data
  model and is out of scope.
- The LLM response cannot be made to return bare JSON reliably; do not add
  multi-turn retries without operator approval.

## Maintenance notes

- CCI does not read this endpoint; keep it that way. If review output later
  feeds recommendations, it must be labeled as LLM-derived and excluded from
  scoring.
- The prompt embeds trace summaries; if activity summaries ever include flag
  plaintext, redact before sending — `server/challenge_redact.go` is the
  reference for what trainees may see.
- If unknown diagnoses become rare, the button simply stops appearing; no
  cleanup needed.