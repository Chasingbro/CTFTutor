# Plan 006: Require the owner role for admin and ops API routes

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat 1d2fb58..HEAD -- server/`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1
- **Effort**: M
- **Risk**: MED (coaches may currently use some admin UI; see Maintenance)
- **Depends on**: none (execute after 005 to avoid touching `server.go` in parallel)
- **Category**: security
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

The three-role model (owner/coach/trainee) is enforced on CTF endpoints but **not** on
the administration surface. Every `/api/*` route passes `requireAuth`, which only
proves identity (`server/auth.go:180-210`), so any authenticated trainee can:

- execute arbitrary commands/scripts on the app host through
  `POST /api/tools/custom/test` (`server/customtool.go:143-179`, which calls
  `runCommandTool` / `runScriptTool` with the request body's exec spec),
- install persistent custom tools every agent will call,
- rewrite global settings including `global_proxy`, `web_search_proxy`,
  `python_interpreter` (`server/server.go:3608` `putSettings`),
- rewrite every agent's system prompt and wrap-up prompts (persistent behavioural
  control over all users' agents),
- write arbitrary files under the skills directory,
- register MCP servers and IM notification webhooks (exfiltration channels),
- rewrite the LLM base URL while keeping the stored API key
  (`server/server.go:1355` `setLLM`: "A blank api_key keeps the existing key"),
  sending the owner's key to an attacker-chosen host.

None of `server/customtool.go`, `server/server_mgmt.go`, `server/notify_api.go`,
`server/conversations.go` contains a single `viewerFrom`/`isOwner` reference. Fixing
this at route registration is a one-wrapper change with a table-driven test.

## Current state

Route registration happens in `server.Handler()`. Everything under `/api/` is wrapped
once: `api := cors(s.requireAuth(mux))` (`server/server.go:948-955`), so a viewer is
always present in the request context for these routes.

The role helpers exist already — `server/auth.go:56-72`:

```go
type viewer struct {
	ID   int64
	Role string
}

func (v viewer) isOwner() bool { return v.Role == db.RoleOwner }

func viewerFrom(r *http.Request) (viewer, bool) {
	id, ok := r.Context().Value(ctxUserID).(int64)
	if !ok || id <= 0 {
		return viewer{}, false
	}
	role, _ := r.Context().Value(ctxRole).(string)
	return viewer{ID: id, Role: role}, true
}
```

`server/auth.go:180-210` (`requireAuth`) validates the JWT and injects the viewer; it
has no role check:

```go
claims, ok := parseJWT(tok, s.jwtKey)
if !ok {
	writeErr(w, 401, "token 无效或已过期")
	return
}
// disabled 账号的既有 token 必须立即失效，而不是等 7 天过期。
if s.m != nil && s.m.pg != nil {
	if u, err := s.m.pg.GetUser(claims.UID); err != nil || u == nil || u.Disabled {
		writeErr(w, 401, "账号不存在或已停用")
		return
	}
}
ctx := context.WithValue(r.Context(), ctxUserID, claims.UID)
ctx = context.WithValue(ctx, ctxRole, claims.Role)
```

Routes that must become owner-only (line numbers from `server/server.go` at the time of
writing — verify with grep before editing):

```
679  POST /api/update/apply            s.updateApply
680  POST /api/update/rollback         s.updateRollback
748  POST /api/llm                    s.setLLM
749  POST /api/llm/test               s.testLLM
795  POST /api/gc                     s.gc
806  DELETE /api/llm/records          s.pgDeleteLLMRecords
798  DELETE /api/traffic              s.deleteTraffic
799  DELETE /api/traffic/hosts        s.deleteTrafficHosts
800  DELETE /api/traffic/all          s.deleteAllTraffic
811  PUT /api/settings                s.putSettings
816  POST /api/notify/channels        s.notifyCreateChannel
817  PATCH /api/notify/channels/{id}  s.notifyUpdateChannel
818  DELETE /api/notify/channels/{id} s.notifyDeleteChannel
819  POST /api/notify/channels/{id}/test s.notifyTestChannel
821  POST /api/notify/deliveries/{id}/retry s.notifyRetryDelivery
822  POST /api/settings/web-search/test  s.testWebSearch
846  POST /api/agents                 s.pgCreateAgent
848  PATCH /api/agents/{key}          s.pgUpdateAgent
849  DELETE /api/agents/{key}         s.pgDeleteAgent
850  PUT /api/agents/{key}/config     s.pgSaveAgentConfig
851  PUT /api/agents/{key}/prompt     s.pgSavePrompt
852  POST /api/agents/{key}/prompt/reset s.pgResetPrompt
853  PUT /api/agents/{key}/wrapup     s.pgSaveWrapup
854  POST /api/agents/{key}/wrapup/reset s.pgResetWrapup
855  PUT /api/agents/{key}/wrapup/task-timeout s.pgSaveTaskTimeoutWrapup
856  POST /api/agents/{key}/wrapup/task-timeout/reset s.pgResetTaskTimeoutWrapup
858  POST /api/agents/{key}/triggers  s.pgCreateTrigger
859  PATCH /api/triggers/{id}         s.pgUpdateTrigger
860  DELETE /api/triggers/{id}        s.pgDeleteTrigger
865  PUT /api/agents/{key}/visibility s.pgSetAgentVisibility
868  PUT /api/tools/{key}             s.pgUpdateTool
869  POST /api/tools/custom           s.pgCreateCustomTool
870  POST /api/tools/custom/test      s.pgTestCustomTool       ← host code execution
871  PUT /api/tools/custom/{key}      s.pgUpdateCustomTool
872  DELETE /api/tools/custom/{key}   s.pgDeleteCustomTool
873  POST /api/settings/python/detect s.pgDetectPython
874  POST /api/tools/{key}/reset      s.pgResetTool
877  POST /api/mcp                    s.pgSaveMCP
878  DELETE /api/mcp/{id}             s.pgDeleteMCP
880  POST /api/mcp/{id}/refresh       s.pgRefreshMCP
889  POST /api/skills                 s.fsCreateSkill
890  POST /api/skills/upload          s.fsUploadSkill
891  DELETE /api/skills/{name}        s.fsDeleteSkill
894  PUT /api/skills/{name}/meta      s.fsUpdateSkillMeta
895  POST /api/skills/{name}/dirs     s.fsCreateDir
899  PUT /api/skills/{name}/files/{file...} s.fsWriteFile
900  DELETE /api/skills/{name}/files/{file...} s.fsDeletePath
909  POST /api/llm/profiles           s.pgSaveProfile
910  DELETE /api/llm/profiles/{id}    s.pgDeleteProfile
911  POST /api/llm/profiles/active    s.pgActivateProfile
913  POST /api/llm/retry-policy       s.pgSaveLLMRetryPolicy
915  POST /api/llm/pool/reset         s.pgLLMPoolReset
```

Read-only routes stay open (the UI relies on them for every role):
`GET /api/settings`, `GET /api/llm`, `GET /api/llm/profiles`, `GET /api/llm/retry-policy`,
`GET /api/llm/pool`, `POST /api/llm/models`, `GET /api/agents*`, `GET /api/tools`,
`GET /api/mcp*`, `GET /api/skills*`, `GET /api/notify/*` except the retry action,
`GET /api/update/check`, `GET /api/update/stream`, `GET /api/audit`, `GET /api/commands*`,
`GET /api/traffic*`.

`getLLM` (`server/server.go:1336-1352`) returns `key_set` as a boolean, never the key —
safe to leave open. `pgListProfiles` uses the `api_key`-less column set
(`db/config.go:83-84`), so list/read routes do not leak keys either.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tests | `go test ./server/ -run 'TestAdminRoutesRequireOwner'` | PASS (or SKIP with `测试库隔离` when no test DB) |
| Regression | `go test ./server/ -run 'TestTrainee\|TestOwner\|TestDeleteCheckpointHTTP\|TestCreateChallenge'` | PASS |

DB-backed tests need `ARTEX_PG_DSN` pointing at a database whose name contains `test`
or `e2e`. Never point it at the dev database and never set
`ARTEX_ALLOW_DEV_DB_TESTS=1`.

## Scope

**In scope**:
- `server/auth.go` (add the wrapper only)
- `server/server.go` (route registrations only)
- `server/admin_rbac_test.go` (create)

**Out of scope** (do NOT touch):
- Handler bodies in `server/server_mgmt.go`, `server/customtool.go`,
  `server/notify_api.go` — gating happens at registration; do not add per-handler
  checks in this plan.
- Task-templates, companies/assets, conversations routes — their policy is not
  decided (see Maintenance). Do not gate them here.
- `upstream/artex/` — read-only snapshot.

## Git workflow

- Branch: `advisor/006-owner-gate-admin`
- Commit style: `fix(server): gate admin routes behind the owner role`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Add the owner-only wrapper

In `server/auth.go`, directly below `requireAuth`, add:

```go
// requireOwner 仅允许 owner 角色调用；已认证但非 owner 返回 403。
// 必须挂在 requireAuth 内层使用（路由级别），否则拿不到 viewer。
func (s *Server) requireOwner(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, ok := viewerFrom(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "未授权")
			return
		}
		if !v.isOwner() {
			writeErr(w, http.StatusForbidden, "仅管理员可执行此操作")
			return
		}
		h(w, r)
	}
}
```

**Verify**: `go build ./...` → exit 0

### Step 2: Wrap the routes

Change each registration from `mux.HandleFunc("<method> <path>", s.handler)` to
`mux.HandleFunc("<method> <path>", s.requireOwner(s.handler))` for every route in the
list under "Current state". Keep the same method/path strings and order.

**Verify**: `go build ./...` → exit 0, and
`grep -c 'requireOwner' server/server.go` → at least 50.

### Step 3: Test the gate

Create `server/admin_rbac_test.go`. Use `newCTFTestServer(t)` (owner token available
through the returned `do` closure) and create a real trainee user (role must come from
the DB in the final architecture):

```go
func newRoleToken(t *testing.T, s *Server, username, role string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username: username, DisplayName: username, PassHash: "x", Role: role,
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

Table: for each entry, a trainee token must get **403** and the owner token must get
**anything except 403** (usually 400/409 because the bodies are intentionally minimal).

| Method | Path | Body |
|---|---|---|
| PUT | `/api/settings` | `{}` |
| POST | `/api/tools/custom/test` | `{"kind":"command","exec":{}}` |
| PUT | `/api/agents/worker/prompt` | `{"prompt":"x"}` |
| POST | `/api/agents/worker/prompt/reset` | `{}` |
| POST | `/api/skills` | `{"name":"x","description":"x"}` |
| PUT | `/api/skills/x/files/a.txt` | `{"content":"x"}` |
| POST | `/api/mcp` | `{}` |
| POST | `/api/notify/channels` | `{}` |
| POST | `/api/llm` | `{}` |
| POST | `/api/llm/profiles` | `{}` |
| POST | `/api/update/apply` | `{}` |
| POST | `/api/gc` | `{}` |

Do not include any real command payload in the test bodies — the 403 must happen
before the handler runs, and the test is about the gate, not the executor.

Also assert read routes remain open for the trainee: `GET /api/settings` → 200 and
`GET /api/llm/profiles` → 200.

**Verify**: `go test ./server/ -run 'TestAdminRoutesRequireOwner'` → PASS.

## Test plan

- New test file `server/admin_rbac_test.go`; model after
  `server/challenge_redact_test.go` for server/user/token setup.
- One table-driven test, subtests per route.
- No existing tests should change; if a test exercises an admin route as a non-owner
  (there should be none), report it.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `grep -c 'requireOwner' server/server.go` ≥ 50
- [ ] Every route in the "Current state" list is wrapped
- [ ] `go test ./server/ -run 'TestAdminRoutesRequireOwner'` passes (or SKIPs and the
      report says so)
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- A listed route is intentionally used by the coach role today (check `web/src` usage
  and handler comments); gating it would break a documented workflow — report instead
  of gating.
- `viewerFrom` is unavailable at the point of registration (it is not; registration is
  inside `Handler()`), or a listed route is registered outside `s.Handler()`.
- The test DB is unavailable and you are tempted to use the dev DB.

## Maintenance notes

- Coaches currently share the admin UI pages (system/settings, agents, tools). After
  this lands they will receive 403 from those pages. If instructors are meant to manage
  agents/tools, introduce an explicit `requireManager` role set instead of loosening
  these routes — decide explicitly, do not re-open by default.
- `POST /api/tools/custom/test` executes code on the host by design; keep it owner-only.
  A later feature that lets non-owners author custom tools must add a sandbox/approval
  path first.
- Task-templates, companies/assets and conversations mutations were left ungated
  because their ownership policy is undecided; revisit after the owner column exists
  on conversations (separate finding).
