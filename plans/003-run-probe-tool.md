# Plan 003: Add an in-process `run_probe` tool for solver workers

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving on. If a
> STOP condition occurs, stop and report — do not improvise. When done, update
> the status row for this plan in `plans/README.md`.

> **Drift check (run first)**:
> `git diff --stat 5ea3c38..HEAD -- server/submit_flag.go server/task_llm.go server/challenge_api.go agent/tools.go agent/tools_insert.go agent/worker.go`
> Inspect `git status --porcelain` as well. If the excerpts below no longer
> match, STOP.

## Status

- **Priority**: P1 (security)
- **Effort**: M
- **Risk**: MED — changes what tools the solving agent sees
- **Depends on**: none
- **Category**: security / direction
- **Planned at**: commit `5ea3c38`, 2026-11-13

## Why this matters

In CTF mode the AI solver must prove every flag claim with a deterministic
probe, but the worker has **no probe tool**. The only instruction it gets is to
POST an HTTP endpoint:

```go
return actool.Errorf("CTF 模式下 flag 类结论必须先用探针判定通过（POST /api/tasks/{id}/probes/{probe}/run），不能仅凭模型自述上报"), nil
```

To call that endpoint the solver needs a bearer token, and the recorded
behavior in `.context/PROJECT_STATE.md` is exactly what that leads to: the
solver read the repository's `data/jwt.key` signing key to mint one. The worker
also has the SDK `Bash`/`Read` tools by default, so nothing stops it.

The repository already has the correct pattern: `submit_flag` is a server-side,
in-process tool injected into the worker (`server/submit_flag.go`), which calls
`runCheckpoint` directly. Adding `run_probe` the same way removes the reason to
touch `jwt.key` at all. Credential-file containment (denying Read/Bash on
`data/`) is a separate follow-up; it becomes much easier once the legitimate
path exists.

## Current state

- `agent/tools.go:1244-1250` — the HTTP instruction quoted above.
- `agent/tools_insert.go:643-661` — `WorkerTools()` returns findings/assets/trace
  tools only; no probe tool.
- `agent/worker.go:395-402` — worker base tools include SDK defaults:

```go
base := append(tsx.WorkerTools(), w.extraTools...)
base = append(base, defaultToolsExcept("MultiEdit", "Glob", "Grep")...)
```

- `server/task_llm.go:565-571` — where per-task extra tools are injected:

```go
var extra []actool.CoreTool
if s.shouldSubmitFlagTool(t) {
	extra = append(extra, s.submitFlagTool(t))
}
wk := agent.NewWorker(workerRuntime, "task-router", s.m.dir, tx, window, s.agentMaxTurns("worker"), extra...)
```

- `server/submit_flag.go:16-25` — the gating predicate pattern:

```go
func (s *Server) shouldSubmitFlagTool(task *Task) bool {
	if task == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	card, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(task.ID))
	if err != nil {
		return false
	}
	return mode == challengeModeSolve && card.VerifyMode == verifyModeAuto
}
```

- `server/submit_flag.go:38-95` — the tool construction + handler pattern
  (`wrTool`, `objSchema`, `strParam`, `s.runCheckpoint`, `jsonResult`). Copy it.
- `server/challenge_api.go:186-246` — `runCheckpoint(ctx, task, cp, candidate)`
  already parses the probe, injects `task_scope` for `port_open`, runs
  `probe.Run`, records `probe_results`, and records the verified flag on pass.
  Reuse it; do not reimplement probe execution.
- `server/challenge_api.go:290-296` — the redaction contract: non-managers and
  coach-mode tasks must not see `observed`/`error`.
- `server/challenge_card_api.go:283` — `s.invalidateTaskAgents()` is the
  established way to rebuild per-task tool bundles after a challenge change.
- `probe/probe.go:317-370` — `flag_match` observed is only
  `sha256=<12 chars>… len=<n>`; it never contains the plaintext flag.
- `server/submit_flag_test.go` — the test model to follow
  (`TestSubmitFlagToolRunsAllCheckpoints`, `TestSubmitFlagToolRejectsManualMode`).

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tool tests | `go test ./server/ -run 'TestRunProbeTool'` | all pass |
| Existing submit-flag tests | `go test ./server/ -run 'SubmitFlag'` | all pass |
| Agent package | `go test ./agent/` | pass |
| Server package (isolated DB) | `ARTEX_PG_DSN="postgres://.../artex_test?sslmode=disable" go test ./server/` | `ok` |

## Scope

**In scope**:
- `server/run_probe.go` (create) — predicate + tool.
- `server/task_llm.go` — inject the tool next to `submit_flag`.
- `agent/tools.go` — change the error text at line 1248.
- `agent/promptcatalog.go` — add one sentence to the worker/CTF system prompt
  telling it to call `run_probe` before claiming a flag (only if a CTF worker
  prompt section already exists there; do not invent a new prompt layer).
- `server/run_probe_test.go` (create).
- `AGENTS.md` 实现进度表 — new row or note for the tool.

**Out of scope** (do NOT touch):
- `probe/` execution logic, `runCheckpoint`, `submit_flag` behavior.
- Removing or restricting SDK `Read`/`Bash` tools (follow-up plan).
- Any change to the HTTP `/probes/{probe}/run` endpoint.
- The coach agent’s tool set (`add_hint` / `graph_overview`).

## Git workflow

- Branch: `advisor/003-run-probe-tool`
- Commit example: `feat(ctf): expose in-process run_probe to solver workers`.
- Do NOT push or open a PR unless the operator asked.

## Steps

### Step 1: Add the gating predicate and tool

Create `server/run_probe.go`:

```go
package server

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/artex/db"
)

// shouldRunProbeTool reports whether this task is a CTF task (solve or coach).
// Checked again inside the handler: bundles are cached, task mode may change.
func (s *Server) shouldRunProbeTool(task *Task) bool {
	if task == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	_, mode, _, err := s.m.pg.TaskChallengeMeta(mustParseInt64(task.ID))
	if err != nil {
		return false
	}
	return mode == challengeModeSolve || mode == challengeModeCoach
}

// runProbeTool is the in-process replacement for "curl the probe HTTP API with
// a token". It runs one checkpoint through the deterministic probe engine and
// returns pass/fail only. Never returns the plaintext flag (flag_match observes
// a hash prefix + length).
func (s *Server) runProbeTool(task *Task) actool.CoreTool {
	return wrTool("run_probe",
		"运行本题一个 checkpoint 的确定性探针。提交 flag_match 时把候选值放进 value。只返回是否通过；"+
			"指导模式不回显探针细节。flag 类结论必须先通过本工具，不能只凭自述上报。",
		objSchema(map[string]any{
			"probe_id": strParam("checkpoint id（见题面 checkpoint 列表）"),
			"value":    strParam("可选：flag_match 的候选 flag 明文；其他探针忽略"),
		}, "probe_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if !s.shouldRunProbeTool(task) {
				return actool.Errorf("本题不是 CTF 任务，run_probe 不可用"), nil
			}
			var args struct {
				ProbeID string `json:"probe_id"`
				Value   string `json:"value"`
			}
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			probeID := strings.TrimSpace(args.ProbeID)
			if probeID == "" {
				return actool.Errorf("probe_id 必填"), nil
			}
			taskID := mustParseInt64(task.ID)
			cps, err := s.m.pg.ListCheckpoints(taskID)
			if err != nil {
				return actool.Errorf("读取 checkpoint 失败: " + err.Error()), nil
			}
			var cp *db.Checkpoint
			for i := range cps {
				if cps[i].ID == probeID {
					cp = &cps[i]
					break
				}
			}
			if cp == nil {
				return actool.Errorf("checkpoint 不存在: " + probeID), nil
			}
			run, err := s.runCheckpoint(ctx, task, cp, strings.TrimSpace(args.Value))
			if err != nil {
				return actool.Errorf("探针执行失败: " + err.Error()), nil
			}
			out := map[string]any{
				"probe_id": probeID, "pass": run.Pass, "elapsed_ms": run.ElapsedMs,
			}
			// 与 HTTP 端点保持同一脱敏口径（challenge_api.go:290-296）：
			// 指导模式不回显细节；solve 模式将 observed/error 作为调试线索返回。
			if _, mode, _, _ := s.m.pg.TaskChallengeMeta(taskID); mode == challengeModeCoach {
				out["observed"] = "（指导模式不回显探针细节）"
			} else {
				out["observed"] = run.Observed
				out["error"] = run.Error
			}
			return jsonResult(out)
		})
}
```

Check the helper names (`wrTool`, `objSchema`, `strParam`, `jsonResult`) against
`server/submit_flag.go`; they exist in package `server`. Match the exact
signatures — do not invent.

**Verify**: `go build ./server/` → exit 0.

### Step 2: Inject it into the worker bundle

In `server/task_llm.go`, right after the `submit_flag` block:

```go
if s.shouldRunProbeTool(t) {
	extra = append(extra, s.runProbeTool(t))
}
```

Confirm that mode changes rebuild the bundle. `invalidateTaskAgents()` is
called on challenge card writes (`server/challenge_card_api.go:283`) and on
dispatch; if a mode change path (solve ↔ coach) does not call it, add the call
there and note it in the commit — otherwise a task switched into CTF mode keeps
a bundle without `run_probe` until restart.

**Verify**: `go build ./server/` → exit 0.

### Step 3: Update the solver-facing instruction

Change `agent/tools.go:1248` to point at the tool, not HTTP:

```go
return actool.Errorf("CTF 模式下 flag 类结论必须先用 run_probe 工具判定通过，不能仅凭模型自述上报"), nil
```

If `agent/promptcatalog.go` has an existing CTF worker section, add one line:
"提交 flag 前先调用 run_probe；不要把探针结果里的细节转述成 flag 明文。" Do
not add a new prompt block elsewhere.

**Verify**: `go test ./agent/` → pass; `grep -rn "POST /api/tasks/{id}/probes" agent/`
→ no matches.

### Step 4: Test the tool

Create `server/run_probe_test.go`, modeled on `server/submit_flag_test.go`
(reuse its task/checkpoint fixtures; skip when PG is unavailable):

1. `TestRunProbeToolPassesDeterministicCheckpoint` — a `file_exists` (or
   `output_matches`) checkpoint whose target file exists in the task work dir;
   call the tool via `Call` with `{"probe_id": "<id>"}`; assert `pass: true`.
2. `TestRunProbeToolRejectsForeignCheckpoint` — checkpoint id from another
   task / unknown id → error result mentioning `checkpoint 不存在`.
3. `TestRunProbeToolRejectsNonCTFTask` — pentest-mode task → error
   `run_probe 不可用`.
4. `TestRunProbeToolHidesObservedInCoachMode` — coach task → response contains
   the placeholder string, not `run.Observed`.
5. `TestRunProbeToolRecordsHistory` — after a call, `ListProbeResults` for the
   checkpoint has a new row (this is what makes findings auditable).

Do not test `flag_match` with a real flag value in a committed test; use a
synthetic `expected_sha256` fixture if needed.

**Verify**: `go test ./server/ -run 'TestRunProbeTool' -v` → all pass.

### Step 5: Record the entry point

Add a row/note to the `AGENTS.md` 实现进度表: `run_probe` lives in
`server/run_probe.go`, injected via `server/task_llm.go`, reuses
`runCheckpoint`. One line, no design rationale.

**Verify**: `git diff --stat AGENTS.md` → one line added.

## Test plan

- New tests: the five cases in Step 4.
- Existing suites: `go test ./server/ -run 'SubmitFlag'`,
  `go test ./agent/`, and the full isolated `./server/` package must stay green.
- Manual smoke (optional, requires LLM): run a solve task and confirm the
  activity stream shows a `run_probe` tool call before `report_finding`.

## Done criteria

- [ ] `run_probe` is in the worker bundle for CTF tasks and absent for
      pentest tasks.
- [ ] `grep -rn "POST /api/tasks/{id}/probes" agent/ server/` returns no
      solver-facing instruction.
- [ ] `go test ./server/ -run 'TestRunProbeTool'` exits 0.
- [ ] `go test ./server/ -run 'SubmitFlag'` exits 0.
- [ ] `go test ./agent/` exits 0.
- [ ] `git status --porcelain` shows no files outside the in-scope list.
- [ ] `plans/README.md` status row updated.

## STOP conditions

Stop and report if:
- `runCheckpoint` requires an `http.ResponseWriter` or request-scoped identity
  that the tool handler cannot supply (the excerpt says it takes
  `context.Context`, `*Task`, `*db.Checkpoint`, `string`; verify).
- The probe work dirs (`s.taskProbeDir`, `s.taskWorkDir`) are not the same
  directories the worker writes artifacts into — then `file_exists` would pass
  or fail for the wrong reason; report the mismatch instead of changing probe
  semantics.
- Mode changes do not invalidate the agent bundle and the invalidation point is
  not obvious.
- Any test would need to print or assert on a real flag value.

## Maintenance notes

- The tool deliberately returns `observed` in solve mode. If probe observed
  ever starts including environment data beyond the probe target, align it with
  `server/challenge_redact.go` before shipping.
- Follow-up (separate plan): deny SDK `Read`/`Bash` access to `data/jwt.key`,
  `config.json`, `.env` for worker runs. After this plan the solver no longer
  needs them; the containment change should be judged on its own.
- If `verify_mode=auto` already exposes `submit_flag`, the two tools overlap on
  flag submission. Keep both: `submit_flag` runs all checkpoints and is gated on
  auto mode; `run_probe` runs one checkpoint and is available to every CTF task.