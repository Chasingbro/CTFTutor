# Plan 005: Enforce task ownership on every task-scoped HTTP handler

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat 1d2fb58..HEAD -- server/ db/`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1
- **Effort**: M
- **Risk**: LOW
- **Depends on**: none
- **Category**: security
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

`AGENTS.md` states the one real risk of the multi-user改造 is horizontal privilege
escalation: "新增 `tasks.owner_id` 后必须逐接口补过滤，漏一个即数据泄漏". Today only
`taskForRequest` and `getTask` enforce ownership. About 20 handlers registered under
`/api/tasks/{id}` (pause/resume, rerun intents, delete, LLM chain, goals, constraints,
assets, coverage, chat, intercept rules, archive) resolve the task directly with
`s.m.Task(...)` and act on it — so any authenticated trainee can pause, re-run, delete,
or re-point another user's task at an attacker-controlled LLM endpoint (full prompt and
data exfiltration). Separately, ~16 handlers accept `?task=<id>` and resolve it with
`s.m.ResolveTask(...)` with no check at all, exposing another user's activity, traffic,
and LLM records.

After this plan, every task-scoped handler returns **404** for a task the caller cannot
access, consistent with the existing anti-enumeration policy. The fix is mechanical and
low-risk: reuse the ownership helper that already exists.

## Current state

The correct helper already exists — reuse it. `server/challenge_api.go:24-37`:

```go
// taskForRequest 取路径里的 task 并做 A6 归属校验；越权与不存在同样 404。
func (s *Server) taskForRequest(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil || !s.canAccessTask(r, id) {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	return task, true
}
```

`server/server.go:1960-1970` (`getTask`) is the model of a handler that *does* check:

```go
t, ok := s.m.Task(r.PathValue("id"))
if !ok {
	writeErr(w, 404, "task not found")
	return
}
// A6：越权访问与不存在同样回 404，避免探测他人任务是否存在。
if id, err := strconv.ParseInt(t.ID, 10, 64); err == nil && !s.canAccessTask(r, id) {
	writeErr(w, 404, "task not found")
	return
}
```

Ownership semantics live in `server/users.go:28-90` (`scopeOwnerIDs`, `canAccessTask`):
owner sees everything; coach sees assigned trainees + self; trainee sees self only.
All routes are registered inside `s.Handler()` and wrapped by
`cors(s.requireAuth(mux))` (`server/server.go:948-955`), so a viewer is always present
for `/api/*` except the exempt `/api/auth/*` and `/api/health`.

### Unprotected path-id sites (`s.m.Task(r.PathValue("id"))`)

Run `grep -rn 's\.m\.Task(r\.PathValue("id"))' server/` — at the time of writing:

- `server/server.go:1163` `control` (pause/resume task)
- `server/server.go:1191` `controlIntent`
- `server/server.go:1243` `rerunIntent`
- `server/server.go:1287` `rerunBlocked`
- `server/server.go:1759` `updateTaskLLMProfiles` (rewrites the task's LLM chain)
- `server/server.go:1986` `taskCoverage`
- `server/server.go:2014` `taskCoverageGraph`
- `server/server.go:2036` `taskAssetRefs`
- `server/goals_api.go:19,35,84,140` (list/add/edit/delete goals)
- `server/constraints_api.go:35,50,89,132` (list/add/edit/delete constraints)
- `server/task_assets.go:25,71,96` (attach/detach/intent-assets)
- `server/side_questions.go:234`
- `server/task_resolution.go:104` (`taskLLMResolutionHandler`; note this one currently
  returns 404/400 for a missing task — keep that behavior)
- `server/intent_intervention.go:39` (`sendWorkerMessage`)

`server/challenge_api.go:26` is inside `taskForRequest` itself — do **not** change it.

Also unprotected but using a different fetch shape:

- `server/server.go:4036` `taskChatStatus` and `server/server.go:4051` `stopChat`
  (`s.m.ResolveTask(r.PathValue("id"))`)
- `server/task_intercept.go:59` `taskInterceptListRules` and the create/update/delete/
  toggle handlers in the same file (they parse the id with `pathInt(r, "id")` and go
  straight to `pg.Assets()`)
- `server/server.go:1141` `setActive` — task id comes from the JSON body (`req.ID`)

### Unprotected `?task=` sites (`s.m.ResolveTask(...)` / raw query)

Run `grep -rn 'ResolveTask(r\.URL\.Query()\.Get("task"))\|ResolveTask(q\.Get("task"))' server/`:

- `server/server.go:2151, 2616, 2741, 2790, 2890, 2985, 3059, 3227, 3326, 3868, 3889, 3907, 4089, 4112`
- `server/server.go:985` (`taskParam` variable) and `server/server.go:2193` (`taskParam`)

Query-string task ids are used to read/delete another task's activity, traffic,
findings, token usage, etc. Raw query readers also exist in `server/commands.go:79`
(`pgTokenByModel`) and `server/commands.go:135` (`pgDeleteLLMRecords`) — they pass the
raw task id string to `pg.TokenByModel` / `pg.DeleteLLMRecords` without any check.

### Batch / body-id sites

- `server/task_control.go:246` `controlTasksBatch` — loops `s.m.Task(parsed.id)` and
  applies pause/resume (`:273-285`).
- `server/task_archives.go:467` `queueTaskArchive` — queues an archive for any task id;
  batch variants at `:513` and `:553`.
- `server/server_mgmt.go:133` `pgDeleteTask` — deletes any task by id.
- `server/task_metadata.go:20` `updateTaskMetadata`, `server/task_categories.go:143`
  `updateTaskCategory` — rename/re-categorize any task.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tests | `go test ./server/ -run 'TestTaskScopeAuthz'` | PASS (or SKIP with `测试库隔离` when no test DB) |
| Regression | `go test ./server/ -run 'TestTrainee\|TestOwner\|TestDeleteCheckpointHTTP'` | PASS |
| Grep path sites | `grep -rn 's\.m\.Task(r\.PathValue("id"))' server/` | only `server/challenge_api.go` (inside `taskForRequest`) |
| Grep path resolve | `grep -rn 'ResolveTask(r\.PathValue("id"))' server/` | no matches |

DB-backed tests need `ARTEX_PG_DSN` pointing at a database whose name contains `test`
or `e2e` (e.g. the local container's `artex_test`). **Never point it at the dev
database and never set `ARTEX_ALLOW_DEV_DB_TESTS=1`** — the test suite claims real
tasks and would take over tasks the user is currently running. If no test DB is
available the tests skip; report that instead of running them on the dev DB.

## Scope

**In scope** (the only files you may modify):
- `server/challenge_api.go` (add helper only)
- `server/server.go`
- `server/goals_api.go`
- `server/constraints_api.go`
- `server/task_assets.go`
- `server/side_questions.go`
- `server/task_resolution.go`
- `server/intent_intervention.go`
- `server/task_intercept.go`
- `server/task_control.go`
- `server/task_archives.go`
- `server/task_metadata.go`
- `server/task_categories.go`
- `server/server_mgmt.go`
- `server/commands.go`
- `server/task_scope_authz_test.go` (create)

**Out of scope** (do NOT touch):
- `server/users.go` — `canAccessTask` semantics are correct; another plan changes role
  freshness.
- Any route behavior change beyond authorization: do not rename fields, do not add
  manager-only checks in this plan (trainees may legitimately operate their own tasks),
  do not touch `challenge_*`/`kb_*` handlers that already call `taskForRequest`.
- `upstream/artex/` — read-only snapshot; never edit.

## Git workflow

- Branch: `advisor/005-task-scope-authz` (or the operator's requested worktree/branch).
- Commit message style — match the repo (conventional commits, imperative):
  `fix(server): enforce task ownership on task-scoped handlers`
- Do NOT push or open a PR unless the operator instructed it.

## Steps

### Step 1: Add the two missing helpers

In `server/challenge_api.go`, directly after `taskForRequest`, add:

```go
// taskFromQuery 解析 ?task= 并做归属校验。参数为空时返回 (nil, true)，
// 保持调用方原有的「无 task 参数 = 全局视角」语义；参数存在但越权时写 404。
func (s *Server) taskFromQuery(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("task"))
	if raw == "" {
		return nil, true
	}
	task := s.m.ResolveTask(raw)
	if task == nil {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil || !s.canAccessTask(r, id) {
		writeErr(w, 404, "任务不存在")
		return nil, false
	}
	return task, true
}

// canAccessTaskParam 校验任意来源的 task id 字符串（query/body）。解析失败按越权处理。
func (s *Server) canAccessTaskParam(r *http.Request, raw string) bool {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return false
	}
	return s.canAccessTask(r, id)
}
```

`strings` and `strconv` are already imported in this file.

**Verify**: `go build ./...` → exit 0

### Step 2: Swap the path-id handlers

For each site listed under "Unprotected path-id sites", replace the direct fetch with
the helper. Shape:

```go
// before
t, ok := s.m.Task(r.PathValue("id"))
if !ok {
	writeErr(w, 404, "task not found")
	return
}
// after
t, ok := s.taskForRequest(w, r)
if !ok {
	return
}
```

Apply to every function in the list, including `sendWorkerMessage`
(`server/intent_intervention.go:39`), `taskLLMResolutionHandler`
(`server/task_resolution.go:104`), the three coverage handlers in `server/server.go`,
and `taskChatStatus`/`stopChat` (`ResolveTask(r.PathValue("id"))` → `taskForRequest`).
For `server/task_intercept.go` handlers (they use `pathInt(r, "id")`), add after the
parse:

```go
if !s.canAccessTask(r, taskID) {
	writeErr(w, 404, "任务不存在")
	return
}
```

For `setActive` (`server/server.go:1141`), after decoding `req.ID`:

```go
if !s.canAccessTaskParam(r, req.ID) {
	writeErr(w, 404, "task not found")
	return
}
```

**Verify**: `grep -rn 's\.m\.Task(r\.PathValue("id"))' server/` → only the occurrence
inside `taskForRequest`; `go build ./...` → exit 0.

### Step 3: Swap the `?task=` handlers

Two shapes:

1. `t := s.m.ResolveTask(r.URL.Query().Get("task"))` →
   `t, ok := s.taskFromQuery(w, r); if !ok { return }`
   (Handlers that already branch on `t == nil` keep that branch — `taskFromQuery`
   returns `(nil, true)` when the parameter is empty.)
2. Raw readers (`commands.go:79`, `commands.go:135`) — after the existing empty-string
   400 check:

```go
if !s.canAccessTaskParam(r, task) {
	writeErr(w, 404, "任务不存在")
	return
}
```

Also handle `server/server.go:985` and `:2193` (they read the param into `taskParam`
before resolving).

**Verify**: `grep -rn 'ResolveTask(r\.URL\.Query()\.Get("task"))\|ResolveTask(q\.Get("task"))' server/` → no matches; `go build ./...` → exit 0.

### Step 4: Batch and body-id handlers

- `controlTasksBatch` (`server/task_control.go:246`): inside the loop, before
  `s.m.Task(parsed.id)`, add
  `if !s.canAccessTaskParam(r, parsed.id) { item.Error = "task not found"; items = append(items, item); continue }`.
- `queueTaskArchive` / batch variants (`server/task_archives.go`): after parsing the
  numeric id, return 404 when `!s.canAccessTask(r, numeric)`. For batch variants,
  drop inaccessible ids with the same "任务不存在" error shape the handler already uses.
- `server_mgmt.go:133` `pgDeleteTask`: after `canonicalTaskID`, add
  `if !s.canAccessTask(r, id) { writeErr(w, 404, "任务不存在"); return }` (note: the
  parsed id is an int64 there).
- `updateTaskMetadata` / `updateTaskCategory`: use `taskForRequest` for the id fetch.

**Verify**: `go build ./...` → exit 0.

### Step 5: Write the regression tests

Create `server/task_scope_authz_test.go`. Follow the existing package patterns:
`newCTFTestServer(t)`, `seedChallenge(t, s, seedOpts{...})`, `doAs(t, s, tok, method, path, body)`
(all in `server/ctf_api_test.go` and `server/challenge_dispatch_test.go`).

Create a real second user so ownership is unambiguous:

```go
func newTraineeToken(t *testing.T, s *Server) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: "t2", DisplayName: "t2", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
```

Note: the seeded task is owned by user id 1 (see `seedChallenge`), so this trainee
(id != 1) must get 404. Cases:

| Request | Expected |
|---|---|
| `POST /api/tasks/{id}/control` `{"action":"pause"}` | 404 |
| `POST /api/tasks/{id}/intents/rerun-blocked` | 404 |
| `PUT /api/tasks/{id}/llm` `{"profile_ids":[]}` | 404 |
| `GET /api/tasks/{id}/goals` | 404 |
| `GET /api/tasks/{id}/constraints` | 404 |
| `GET /api/tasks/{id}/coverage` | 404 |
| `GET /api/tasks/{id}/intercept-rules` | 404 |
| `DELETE /api/tasks/{id}` `{}` | 404 |
| `POST /api/active` `{"id":"<taskID>"}` | 404 |
| `GET /api/exploration/activity?task=<taskID>` | 404 |
| `GET /api/llm/records/by-model?task=<taskID>` | 404 |
| `POST /api/tasks/control/batch` `{"task_ids":["<taskID>"],"action":"pause"}` | 200 with `items[0].error` set |

Also assert the positive path: the owner token gets non-404 on the same requests
(e.g. `GET /api/tasks/{id}/goals` → 200). And assert a trainee can access a task
owned by that trainee: reassign ownership via
`s.m.pg.SetTaskChallengeMeta(id, &card, &mode, &traineeID)` before the call, then
`GET /api/tasks/{id}/goals` → 200.

**Verify**: `go test ./server/ -run 'TestTaskScopeAuthz'` → PASS.

## Test plan

- New file `server/task_scope_authz_test.go` with the table above (one test per
  handler family, or one table-driven test with subtests).
- Structural pattern: `server/challenge_redact_test.go` (`newCTFTestServer` + real
  second user + `doAs`).
- Regression: the existing `TestTrainee*`, `TestOwner*`, and
  `TestDeleteCheckpointHTTP` tests must still pass — they use a trainee token bound
  to user id 1, which `canAccessTask` treats as the owner, so they keep passing.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `grep -rn 's\.m\.Task(r\.PathValue("id"))' server/` returns only the occurrence
      inside `taskForRequest`
- [ ] `grep -rn 'ResolveTask(r\.PathValue("id"))' server/` returns no matches
- [ ] `grep -rn 'ResolveTask(r\.URL\.Query()\.Get("task"))' server/` returns no matches
- [ ] `go test ./server/ -run 'TestTaskScopeAuthz'` passes (or SKIPs with the
      documented test-DB message; then say so in the report)
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- A `?task=` handler turns out to serve data when the parameter is empty (global
  view) — the helper preserves that shape, but if the handler resolves the task in a
  way that cannot return a 404 JSON (e.g. long-lived binary stream), report instead of
  changing its response contract.
- A handler listed here intentionally supports cross-user access for coaches and does
  not go through `canAccessTask` — report the function and the intended policy.
- Any test requires the dev database.
- A step's verification fails twice after a reasonable fix attempt.

## Maintenance notes

- Future task-scoped routes must use `taskForRequest` (path id) or `taskFromQuery`
  (query id). Add this rule to the "改造范围速查" if the team wants it enforced.
- `canAccessTask` currently treats a missing viewer as owner (for tests/internal
  calls). Keep every swapped handler behind `requireAuth`; a new unauthenticated route
  would bypass the check.
- The `?task=` family (activity, traffic, findings, token records) is now checked for
  existence and ownership; a later change that adds a new `?task=` endpoint must do the
  same.
