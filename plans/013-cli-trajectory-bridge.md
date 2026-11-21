# Plan 013: Bridge external CLI tool calls into the task activity stream

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat a2a093b..HEAD -- db/ server/kb_api.go server/kb_extract.go`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1
- **Effort**: M
- **Risk**: MED
- **Depends on**: none
- **Category**: direction
- **Planned at**: commit `a2a093b`, 2026-11-21

## Why this matters

Knowledge-pack (and therefore writeup) generation is gated on having an
`activity` trail. Tasks solved by an external CLI agent (Claude, pi, Windows
connector, isolated runner) write their tool calls into
`agent_session_turns` instead, and nothing bridges the two tables. Result:
a task that was actually solved shows `409 没有可提取的解题轨迹` and can
never produce a knowledge pack or writeup. This plan adds a one-way,
idempotent, read-only projection of already-redacted CLI tool inputs into the
task's `activity` stream, so every downstream consumer (extraction, publish
gate, evidence check, coach diagnosis) keeps working against one source of
truth instead of learning a second evidence table.

## Current state

- `server/kb_extract.go:923` — extraction reads only the activity table:
  ```go
  rows, err := s.m.pg.TaskActivityFull(task.ExpID, 2000)
  ```
  and fails the pack at `:929-931` when it is empty (`"没有可提取的解题轨迹"`).
- `server/kb_api.go:157-165` — the generate endpoint refuses before creating a
  pack:
  ```go
  actN, err := s.m.pg.CountActivities(task.ExpID)
  ...
  if actN == 0 {
      writeErr(w, 409, "没有可提取的解题轨迹")
      return
  }
  ```
- `db/activity_full.go:26-34` — `TaskActivityFull` selects from `activity
  WHERE exploration_id=$1`, including `metadata->>'input'` as `Input`.
- `db/schema.sql:298-315` — `activity` columns: `exploration_id, node_id,
  worker, kind, tool, tool_use_id, is_error, summary, detail, metadata,
  ... created_at`; `:322-324` has non-unique indexes on
  `(exploration_id, node_id, id)`, `(exploration_id, id)`,
  `(exploration_id, tool_use_id, id)`.
- `db/schema.sql:2249-2258` — external turns:
  ```sql
  CREATE TABLE IF NOT EXISTS agent_session_turns (
      id BIGSERIAL PRIMARY KEY, session_id BIGINT NOT NULL, role TEXT NOT NULL,
      content TEXT NOT NULL DEFAULT '', tool_events JSONB NOT NULL DEFAULT '[]',
      elapsed_ms INT NOT NULL DEFAULT 0, created_at TIMESTAMPTZ NOT NULL DEFAULT now());
  ```
- `db/agenthub.go:469-477` — turns are written by `InsertAgentTurn`; the
  `tool_events` JSON is an array of `{name,input,output}` objects
  (`agenthub/adapter.go:43-47`).
- `server/agenthub_dispatch.go:760-784` — CLI stdout is parsed into turns;
  **every CLI/connector/isolated run uses `kind='cli'`**
  (`server/agenthub_dispatch.go:863`, `server/agenthub_connector_runs.go:119`).
- `server/agenthub_dispatch.go:404-421` — **critical constraint**:
  `redactToolEvents` replaces submit_flag/probe inputs wholesale, redacts all
  other inputs, and **clears `Output`** (`ev.Output = ""`). Therefore a bridge
  can recover *commands* but not tool outputs. That is why this plan derives
  `tool_use` rows only and marks them `output_collected=false`.
- `db/exploration.go:1204-1217` — `AppendActivity` is the existing insert
  pattern (single-row, no conflict handling). This plan adds a separate
  bulk-insert helper instead of changing `AppendActivity`.
- `server/kb_extract.go:179-184` — the trace renderer only emits rows whose
  `kind` is `tool_use | tool_result | message`, so derived rows must use
  `tool_use`.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| Vet | `go vet ./db/ ./server/` | exit 0 |
| DB tests | `CTF_PG_DSN=... go test ./db/ -run TestImportCLITurns -count=1` | PASS |
| Server tests | `CTF_PG_DSN=... go test ./server/ -run TestKBPackCLIBridge -count=1` | PASS |

`CTF_PG_DSN` must point at an independent DB whose name contains `test` or
`e2e` (see `AGENTS.md`). Never point it at the dev DB. A run that reports
`SKIP` does **not** count as passing; record it as SKIPPED and say why.

## Scope

**In scope**:
- `db/schema.sql` (one new partial unique index only)
- `db/cli_bridge.go` (create)
- `db/cli_bridge_test.go` (create)
- `server/kb_api.go` (call the bridge before counting activities)
- `server/kb_api_test.go` or a new `server/kb_cli_bridge_test.go` (create)

**Out of scope** (do NOT touch):
- `server/agenthub_dispatch.go` — do not start storing tool outputs; that is a
  separate data-retention/security decision, explicitly deferred.
- `server/agenthub_spawn.go`, `connector/`, `executor/`, `cmd/ctftutor-executor/`
  — unrelated runtime paths, and the working tree may contain uncommitted
  changes there from a concurrent session.
- `db/exploration.go` `AppendActivity` — leave existing semantics untouched.
- `probe/`, `score/`, `coach/` logic — do not change judgement or diagnosis.

## Git workflow

- Branch: `advisor/013-cli-trajectory-bridge`
- Commit style (match repo): `feat(kb): bridge external CLI tool calls into activity`
- Do NOT push or open a PR unless the operator instructed it.

## Steps

### Step 1: Add the idempotency index

In `db/schema.sql`, immediately after the existing activity indexes
(`idx_act_tool_call`, around line 324), add:

```sql
-- 外部 CLI 轨迹投影的幂等键：同一 exploration 下同一 (session,turn,event) 只落一行。
CREATE UNIQUE INDEX IF NOT EXISTS uq_act_cli_bridge
    ON activity(exploration_id, tool_use_id)
    WHERE tool_use_id IS NOT NULL AND tool_use_id LIKE 'cli:%';
```

This file is re-run on every startup (idempotent migration), so
`IF NOT EXISTS` is mandatory.

**Verify**: `grep -n "uq_act_cli_bridge" db/schema.sql` → one match;
`go build ./...` → exit 0.

### Step 2: Add the bulk import helper

Create `db/cli_bridge.go`:

```go
package db

import "context"

// ImportCLITurnsToActivity projects already-redacted CLI tool inputs into the
// task's activity stream. Outputs are deliberately NOT projected: they are
// discarded at ingestion time (server/agenthub_dispatch.go redactToolEvents).
// Idempotent via uq_act_cli_bridge. Returns the number of newly inserted rows.
func (d *DB) ImportCLITurnsToActivity(ctx context.Context, expID, taskID int64) (int, error) {
	if expID <= 0 || taskID <= 0 {
		return 0, nil
	}
	res, err := d.ExecContext(ctx, `
INSERT INTO activity(exploration_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, created_at)
SELECT $1,
       'cli:' || COALESCE(NULLIF(s.runtime_kind,''),'unknown'),
       'tool_use',
       e.t->>'name',
       'cli:' || s.id || ':' || turn.id || ':' || e.ord,
       false,
       '外部 CLI 工具调用（输出未采集）',
       COALESCE(e.t->>'input',''),
       jsonb_build_object('input', COALESCE(e.t->>'input',''), 'cli_bridge', true,
                          'session_id', s.id, 'turn_id', turn.id,
                          'runtime', COALESCE(s.runtime_kind,''), 'output_collected', false),
       turn.created_at
FROM agent_sessions s
JOIN agent_session_turns turn ON turn.session_id = s.id
CROSS JOIN LATERAL jsonb_array_elements(turn.tool_events) WITH ORDINALITY AS e(t, ord)
WHERE s.task_id = $2
  AND s.kind = 'cli'
  AND COALESCE(e.t->>'name','') <> ''
  AND COALESCE(e.t->>'name','') <> 'progress'
ORDER BY s.id, turn.id, e.ord
LIMIT 2000
ON CONFLICT (exploration_id, tool_use_id)
    WHERE tool_use_id IS NOT NULL AND tool_use_id LIKE 'cli:%'
    DO NOTHING`, expID, taskID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
```

Notes the executor must preserve:
- `metadata->>'input'` is what `TaskActivityFull` maps to `Input`, and
  `kbCommandFromJSON` (`server/kb_extract.go:306-318`) already understands
  `{"command": "..."}` payloads — do not reshape the JSON.
- `progress` events are one-line phase notes, not tool calls; filtering them
  keeps the extraction trace clean.
- Do not copy `turn.content` into `detail`; only the tool input belongs there.

**Verify**: `go build ./...` → exit 0; `go vet ./db/` → exit 0.

### Step 3: Call the bridge before the activity-count gate

In `server/kb_api.go` `generateKBPack`, after the `mode` check
(`:129-132`) and **before** `CountActivities` (`:157`), insert:

```go
if n, berr := s.m.pg.ImportCLITurnsToActivity(r.Context(), task.ExpID, req.TaskID); berr != nil {
	log.Printf("[kb] 任务 %d 外部 CLI 轨迹导入失败: %v", req.TaskID, berr)
} else if n > 0 {
	log.Printf("[kb] 任务 %d 导入外部 CLI 工具调用 %d 条", req.TaskID, n)
}
```

Log-and-continue is intentional: built-in tasks must not regress if the bridge
fails. `log` is already imported in this package.

**Verify**: `go build ./...` → exit 0; `go vet ./server/` → exit 0;
`grep -n "ImportCLITurnsToActivity" server/kb_api.go` → one match.

## Test plan

Follow the existing DB-test pattern (`db/*_test.go` that call `db.DSN()` and
`t.Skip` when unavailable; see `db/agenthub_test.go` for session/turn setup).

New `db/cli_bridge_test.go`:
1. `TestImportCLITurnsToActivityIdempotent`
   - Create a user/task with an exploration, one `agent_sessions` row
     (`kind='cli'`, `runtime_kind='claude'`, `task_id=<task>`), and one turn
     whose `tool_events` is
     `[{"name":"Bash","input":"{\"command\":\"ls\"}"},{"name":"Read","input":"{\"file_path\":\"a\"}"}]`.
   - Run the helper twice; assert the second call returns `0` and total
     `activity` rows with `tool_use_id LIKE 'cli:%'` stay at 2.
   - Assert one row has `worker='cli:claude'`, `kind='tool_use'`, `tool='Bash'`,
     `metadata->>'input'` containing `ls`, `metadata->>'output_collected'` = `false`.
2. `TestImportCLITurnsToActivitySkipsNonCLI`
   - Same fixture but `kind='chat'`; assert 0 rows imported.

New `server/kb_cli_bridge_test.go`:
3. `TestKBPackCLIBridgeUnblocksActivityGate` (DB-backed): fixture with no
   activity, one CLI turn; call the handler path or, if the handler needs HTTP
   scaffolding, call `ImportCLITurnsToActivity` then `CountActivities` and
   assert count > 0. Use the lightest existing server-test harness; do not
   build a new HTTP test rig for this.

**Verify**: `go test ./db/ -run TestImportCLITurns -count=1` → PASS;
`go test ./server/ -run TestKBPackCLIBridge -count=1` → PASS.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `go vet ./db/ ./server/` exits 0
- [ ] Both new tests exist; with an independent test DB they PASS, and the log
      in `plans/README.md` records the actual PASS/SKIP counts
- [ ] `git status` shows only in-scope files modified
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back if:

- `agent_session_turns.tool_events` is not a JSON array of objects with a
  `name` field (the excerpt above no longer holds).
- CLI/connector/isolated runs do not all use `kind='cli'` — if another kind
  also writes turns with tool events, do not guess; report the kinds found and
  stop.
- The unique index conflicts with an existing constraint on
  `(exploration_id, tool_use_id)`.
- The handler's `task` object does not expose `ExpID` (i.e. the code at
  `server/kb_api.go:115-118` changed).

## Maintenance notes

- New consumers must treat `worker` values starting with `cli:` as
  "commands only, no captured output". If output capture is ever added,
  bump `output_collected` to true and extend this plan's projection rather
  than adding a second path.
- `coach.Classify` will now see CLI rows for external tasks. Its
  `consecutiveParamErrors` heuristic matches tool names like `Bash`; expect
  diagnosis output to become meaningful for CLI tasks, and re-check its tests
  if diagnosis labels start drifting.
- The task execution view will show derived rows. If that is undesirable,
  filter on `metadata->>'cli_bridge' = 'true'` in the UI — do not delete rows.
- Deferred: redacted output capture, session-level ordering UI, backfill for
  runs that happened before this lands (the bridge is idempotent, so merely
  running a new extraction backfills them).
