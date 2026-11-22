# Plan 009: Harden session identity, token transport, and user password/last-owner rules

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
- **Risk**: MED (touches auth and rewrites a test helper used by 7 tests)
- **Depends on**: plans/006-owner-gate-admin.md (both edit `server/auth.go`; run 006 first)
- **Category**: security
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

Four defects weaken the three-role model and password handling:

1. **Role is taken from the JWT claim, not the database.**
   `requireAuth` loads the user row only to check `Disabled`
   (`server/auth.go:199-208`), then puts `claims.Role` into the request context. A
   demoted coach keeps coach powers — including cross-trainee visibility — until the
   7-day token expires.
2. **`?token=` is accepted on every method.** `extractToken`
   (`server/auth.go:168-178`) falls back to the query string "for SSE connections", but
   the same function serves `POST`/`PATCH`/`DELETE`. Tokens leak into proxy access logs,
   browser history, and `Referer`, and a leaked URL is replayable against state-changing
   endpoints for 7 days.
3. **`PATCH /api/users/{id}` lets a user change their own password without the current
   password.** `updateUser` (`server/users.go:265-276`) applies `req.Password`
   unconditionally; `server/auth.go:350-353` (`authChangePassword`) correctly requires
   `old_password`. A stolen 7-day token therefore becomes permanent account takeover.
4. **The last-owner guard checks only the count, not the target.** `guardLastOwner`
   (`server/users.go:289-299`) ignores its `id` argument. In the common single-owner
   deployment it returns 409 for demoting or disabling **any** user — including
   trainees — because `CountOwners()` is already 1. See the callers at
   `server/users.go:240-263`.

Also: `authMe` uses `s.m.pg` directly instead of `s.pg(w)`
(`server/auth.go:453-468`), so a nil manager/store panics instead of returning 503, and
the two self-service routes (`/api/auth/me`, `/api/auth/change-password`) skip the
`Disabled` check that `requireAuth` performs for every other route.

After this plan: role changes take effect on the next request, query-string tokens only
work for SSE `GET`s, self-service password changes require the old password, and the
last-owner guard only blocks changes that would actually remove the last enabled owner.

## Current state

`server/auth.go:168-210`:

```go
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("artex_token"); err == nil && c.Value != "" {
		return c.Value
	}
	return r.URL.Query().Get("token")
}
...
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

`server/users.go:233-299` (owner branch of `updateUser` and the guard):

```go
if req.Role != "" {
	if !db.ValidRole(req.Role) { ... }
	// 最后一个启用的 owner 不允许降级，否则没人能再管理系统。
	if req.Role != db.RoleOwner {
		if err := s.guardLastOwner(id); err != nil {
			writeErr(w, 409, err.Error())
			return
		}
	}
	patch.Role = &req.Role
}
...
if req.Disabled != nil {
	if *req.Disabled {
		if err := s.guardLastOwner(id); err != nil { ... }
	}
	patch.Disabled = req.Disabled
}
...
if req.Password != "" {
	if msg := validatePassword(req.Password); msg != "" { ... }
	hash, err := bcryptHash(req.Password)
	...
	patch.PassHash = &hash
}
...
func (s *Server) guardLastOwner(id int64) error {
	n, err := s.m.pg.CountOwners()
	if err != nil {
		return err
	}
	if n <= 1 {
		return errLastOwner
	}
	return nil
}
```

`server/auth.go:301-370` (`authChangePassword`) — correct old-password check, but no
`Disabled` check. `server/auth.go:453-468` (`authMe`):

```go
u, err := s.m.pg.GetUser(claims.UID)
```

SSE URLs built by the frontend (`web/src/lib/api.ts:192-228` `sseUrl`) — the complete
set of query-token paths:
- `GET /api/logs/stream`
- `GET /api/update/stream`
- `GET /api/exploration/activity/stream`
- `GET /api/side-questions/{id}/events`

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tests | `go test ./server/ -run 'TestRoleFromDB\|TestQueryTokenOnlyForSSE\|TestSelfPasswordChangeRequiresOld\|TestLastOwnerGuard'` | PASS (SKIP without test DB; the token unit test never skips) |
| Regression | `go test ./server/ -run 'TestTrainee\|TestOwner\|TestDeleteCheckpointHTTP'` | PASS |

DB-backed tests need `ARTEX_PG_DSN` pointing at a database whose name contains `test`
or `e2e`. Never point it at the dev database and never set
`ARTEX_ALLOW_DEV_DB_TESTS=1`.

## Scope

**In scope**:
- `server/auth.go`
- `server/users.go`
- `server/challenge_redact_test.go` (rewrite `traineeToken` + its 7 call sites)
- `server/auth_session_test.go` (create)
- `server/challenge_card_api_test.go`, `server/challenge_dispatch_test.go`,
  `server/hint_generate_test.go`, `server/platform_vpn_api_test.go` (additional helper call sites)

### Approved drift reconciliation (2026-11-22)

- Reconciled against `071ef85`; preserve the MCP and connector device exemptions in `requireAuth`.
- Use `CTF_PG_DSN` with a private database whose name contains `_test`.
- `/api/update/stream` no longer exists; query tokens cover only the three remaining SSE GET routes.
- Side-question event paths must contain exactly one nonempty ID segment.
- The trainee helper now has twelve callers across five test files, not seven in one file.
- Plan status remains BLOCKED until the DB-backed tests execute without skips; code review alone is not acceptance.
- No frontend changes, token epoch migration, or transactional last-owner redesign are included.

**Out of scope**:
- Token revocation on password change (needs a schema column/epoch; deferred — see
  Maintenance notes).
- Frontend auth plumbing (`web/src/lib/auth.ts`, `cookie.client.ts`); this plan keeps
  the current localStorage + cookie architecture and only restricts server-side token
  extraction.
- `server/auth.go` route exemption list (`/api/auth/*`, `/api/health`) — unchanged.
- `upstream/artex/` — read-only snapshot.

## Git workflow

- Branch: `advisor/009-auth-session-hardening`
- Commit style: `fix(auth): take role from DB, restrict query tokens, require old password`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Take the role from the freshly loaded user row

In `requireAuth` (`server/auth.go:180-210`), keep the existing DB read and use the row's
role:

```go
role := claims.Role
if s.m != nil && s.m.pg != nil {
	u, err := s.m.pg.GetUser(claims.UID)
	if err != nil || u == nil || u.Disabled {
		writeErr(w, 401, "账号不存在或已停用")
		return
	}
	role = u.Role
}
ctx := context.WithValue(r.Context(), ctxUserID, claims.UID)
ctx = context.WithValue(ctx, ctxRole, role)
```

If `s.m`/`pg` is unavailable, keep the claim as a fallback (test/embedded paths);
production always has the DB.

**Verify**: `go build ./...` → exit 0.

### Step 2: Restrict `?token=` to SSE GETs

Replace `extractToken` and add the path predicate:

```go
// extractToken reads the JWT from Authorization: Bearer header,
// artex_token cookie, or ?token= — the query form only for SSE GETs,
// where EventSource cannot set headers.
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("artex_token"); err == nil && c.Value != "" {
		return c.Value
	}
	if r.Method == http.MethodGet && isSSEPath(r.URL.Path) {
		return r.URL.Query().Get("token")
	}
	return ""
}

func isSSEPath(p string) bool {
	switch p {
	case "/api/logs/stream", "/api/update/stream", "/api/exploration/activity/stream":
		return true
	}
	return strings.HasPrefix(p, "/api/side-questions/") && strings.HasSuffix(p, "/events")
}
```

`net/http` is already imported.

**Verify**: `go build ./...` → exit 0.

### Step 3: Require the old password for self-service password changes

In `server/users.go`, extend the request struct (`userReq`, `:131-140`) with:

```go
OldPassword string `json:"old_password"`
```

In `updateUser`, replace the password block (`:265-276`) with:

```go
if req.Password != "" {
	// 管理员重置他人密码不需要旧密码；任何人改自己的密码必须验旧密码。
	if v.ID == id {
		if req.OldPassword == "" {
			writeErr(w, 403, "修改密码需要提供当前密码")
			return
		}
		target, err := pg.GetUser(id)
		if err != nil || target == nil {
			writeErr(w, 403, "当前密码错误")
			return
		}
		if bcrypt.CompareHashAndPassword([]byte(target.PassHash), []byte(req.OldPassword)) != nil {
			writeErr(w, 403, "当前密码错误")
			return
		}
	} else if !v.isOwner() {
		writeErr(w, 403, "无权修改其他用户")
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcryptHash(req.Password)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	patch.PassHash = &hash
}
```

(`server/users.go` already imports `golang.org/x/crypto/bcrypt`.)

**Verify**: `go build ./...` → exit 0.

### Step 4: Make the last-owner guard target-aware

Replace `guardLastOwner` (`server/users.go:289-299`):

```go
// guardLastOwner 只阻止「移除最后一个启用的 owner」的变更：目标本身不是启用的
// owner 时（例如降级/停用一个学员），永远放行。
func (s *Server) guardLastOwner(id int64) error {
	u, err := s.m.pg.GetUser(id)
	if err != nil {
		return err
	}
	if u == nil || u.Role != db.RoleOwner || u.Disabled {
		return nil
	}
	n, err := s.m.pg.CountOwners()
	if err != nil {
		return err
	}
	if n <= 1 {
		return errLastOwner
	}
	return nil
}
```

Callers stay as they are: they only call the guard when a role change or disable is
requested. (The count-then-update race is pre-existing and bounded by SQL uniqueness of
the owner row; a full transactional fix is out of scope.)

**Verify**: `go build ./...` → exit 0.

### Step 5: Fix `authMe` and the missing `Disabled` checks

In `authMe` (`server/auth.go:453-468`), use the standard store accessor:

```go
pg := s.pg(w)
if pg == nil {
	return
}
u, err := pg.GetUser(claims.UID)
if err != nil {
	writeErr(w, 503, errDataSourceUnavailable)
	return
}
if u == nil || u.Disabled {
	writeErr(w, 401, "账号不存在或已停用")
	return
}
```

In `authChangePassword` (`server/auth.go:301-320`), after `u == nil` add:

```go
if u.Disabled {
	writeErr(w, 401, "账号不存在或已停用")
	return
}
```

**Verify**: `go build ./...` → exit 0.

### Step 6: Rewrite the test helper and its call sites

`server/challenge_redact_test.go:14-23` currently forges a trainee claim for user id 1
(the owner row). With role now coming from the DB, that token would be *owner*. Replace
the helper with a real trainee who owns the seeded task:

```go
func traineeToken(t *testing.T, s *Server, taskID string) string {
	t.Helper()
	u, err := s.m.pg.CreateUser(db.User{
		Username:    "trainee-" + strings.ReplaceAll(t.Name(), "/", "-"),
		DisplayName: "trainee", PassHash: "x", Role: db.RoleTrainee,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := mustParseInt64(taskID)
	card, mode, _, err := s.m.pg.TaskChallengeMeta(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetTaskChallengeMeta(id, &card, &mode, &u.ID); err != nil {
		t.Fatal(err)
	}
	tok, err := signJWTFor(s.jwtKey, u)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
```

Update the 7 call sites to pass the seeded `taskID`:
`TestTraineeCheckpointsHideProbe`, `TestTraineeScoreRedactsFlagHash`,
`TestTraineeRunProbeHidesObserved`, `TestTraineeCannotMutateFiles`,
`TestTraineeCannotAddScope`, `TestTraineeCannotDeleteFile`,
`TestProbeHistoryRedactsForTrainee`. `TestTraineeCannotMutateFiles` and
`TestTraineeCannotDeleteFile` still own the task, so their 403 assertions stay valid
(manager-only file routes).

**Verify**: `go test ./server/ -run 'TestTrainee|TestOwner'` → PASS (SKIP without test
DB).

### Step 7: New tests

Create `server/auth_session_test.go`:

1. `TestQueryTokenOnlyForSSE` (no DB):

```go
r := httptest.NewRequest("GET", "/api/logs/stream?token=abc", nil)
if got := extractToken(r); got != "abc" { ... }
r = httptest.NewRequest("GET", "/api/tasks?token=abc", nil)
if got := extractToken(r); got != "" { ... }
r = httptest.NewRequest("POST", "/api/logs/stream?token=abc", nil)
if got := extractToken(r); got != "" { ... }
r = httptest.NewRequest("GET", "/api/side-questions/7/events?token=abc", nil)
if got := extractToken(r); got != "abc" { ... }
```

2. `TestRoleFromDB` (DB-backed): create a trainee user (id != 1); mint a token via
`signJWTFor(s.jwtKey, &db.User{ID: u.ID, Role: db.RoleOwner})` (stale/forged claim);
call `POST /api/tasks` with a `challenge_card` body (owner/coach only,
`server/server.go:1573-1578`); expect **403**. Also `GET /api/auth/me` must return
`role: "trainee"`.

3. `TestSelfPasswordChangeRequiresOld` (DB-backed): create user with
`bcryptHash("oldpass123")`; token for that user; `PATCH /api/users/{id}`
`{"password":"newpass456"}` → 403; `{"password":"newpass456","old_password":"wrong"}`
→ 403; with `old_password:"oldpass123"` → 200; reload the user and assert
`bcrypt.CompareHashAndPassword` succeeds with `newpass456`.

4. `TestLastOwnerGuard` (DB-backed): with the single owner row, `PATCH /api/users/{id}`
for a *trainee* target `{"role":"trainee"}` → 200 and `{"disabled":true}` → 200;
`PATCH /api/users/1` (the owner) `{"role":"coach"}` → 409.

**Verify**: `go test ./server/ -run 'TestRoleFromDB|TestQueryTokenOnlyForSSE|TestSelfPasswordChangeRequiresOld|TestLastOwnerGuard'`
→ PASS (DB-backed cases may SKIP; report which).

## Test plan

- New file `server/auth_session_test.go`; structural pattern
  `server/challenge_redact_test.go` (`newCTFTestServer`, `doAs`, real users).
- The token test is pure and must pass everywhere.
- Regression: all `TestTrainee*`/`TestOwner*` tests must pass with the rewritten helper.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `grep -n 'r.URL.Query().Get("token")' server/auth.go` appears only inside
      `isSSEPath`-guarded code
- [ ] `grep -n 'ctxRole, claims.Role' server/auth.go` returns no matches
- [ ] `go test ./server/ -run 'TestRoleFromDB|TestQueryTokenOnlyForSSE|TestSelfPasswordChangeRequiresOld|TestLastOwnerGuard'`
      passes (SKIP only with the documented test-DB message)
- [ ] `go test ./server/ -run 'TestTrainee|TestOwner'` passes
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- Changing the role source breaks a documented workflow where a token intentionally
  carries a different role than the DB (none found at commit `1d2fb58`).
- `CreateUser` cannot be called repeatedly with distinct usernames in the test DB
  (unique constraint) — use `t.Name()`-derived names as shown; if collisions persist,
  report.
- A password-reset script or the `/setup` flow depends on `updateUser` accepting a
  password without `old_password` for a *self* change — verify `reset-password.sh`
  exists but is out of scope; report if it calls this HTTP route.

## Execution evidence (2026-11-22)

- Branch `advisor/009-auth-session-hardening`, base `071ef85`; no merge or push.
- `go build ./...` and `go vet ./...`: exit 0.
- Targeted seven new test families plus trainee/owner/checkpoint and additional helper callers:
  `go test -count=1 -json ./server/ -run 'TestQueryTokenOnlyForSSE|TestAuthMeNilStore|TestRoleFromDB|TestSelfPasswordChangeRequiresOld|TestOwnerResetOtherPassword|TestDisabledSelfService|TestLastOwnerGuard|TestTrainee|TestOwner|TestDeleteCheckpointHTTP|TestChallengeCardTraineeForbidden|TestAggregateHidesFlagForTrainee|TestStartTraineeNotFound|TestGenerateHintRequiresDispatch|TestVPNConnectionAPIOwnerOnly'`.
- Explicit unreachable loopback DSN with database `ctftutor_009_test`: top-level 3 PASS / 0 FAIL / 18 SKIP;
  including subtests 75 PASS / 0 FAIL / 20 SKIP, exit 0. The password test parent passes with skipped
  children; only 2 top-level tests (74 including subtests) are pure passes. DB/API verification remains blocked.
- Initial RED reproduced unrestricted query tokens and `/me` nil-store panic; DB assertions never ran.
- Docker API connection failed; no service started, no database created, no credentials read.
- Independent static review found no blocking issue; MCP/device exemptions and ownership 404 remain unchanged.
- `node scripts/check-docs.mjs`, doc-keeper lint and `git diff --check`: exit 0.
  Stale-doc audit skipped architecture (missing covers); no freshness claim is made.
- No UI changes; no browser or image build verification. Resume with a fresh private `_test` DB,
  require zero DB skips, drop only that DB afterward. Status remains BLOCKED, not accepted.

### Database verification follow-up (2026-11-22)

- Verified implementation commit `fbee2ca` without source changes, using a dedicated `postgres:16-alpine`
  container, random loopback port and tmpfs database `artex_test_75fef2714999` via `CTF_PG_DSN`.
  Existing application and database containers were not used or restarted.
- Repeated the exact targeted command above twice against this private database:
  each run produced top-level **21 PASS / 0 FAIL / 0 SKIP**, including subtests
  **108 PASS / 0 FAIL / 0 SKIP**, exit 0. The second run verifies repeat execution.
- `go build ./...` and `go vet ./...` both exit 0 again.
- Dedicated container and tmpfs database removed; container lookup empty, working tree clean afterward.
- Supersedes the earlier BLOCKED outcome: status **done**, pending user acceptance; no merge or push.
- Full server suite, old-baseline DB RED, browser and application image checks were not run;
  targeted DB GREEN does not establish old-baseline RED or deployment acceptance.

### Browser acceptance and merge (2026-11-22)

- Built clean source `b1d167f` through the runtime Dockerfile, including frontend and Go compilation.
  Image `ctftutor:009-acceptance`, ID `sha256:7a3eb2f19bbf7ddff52b13a02c2eb8019f53d9d9b3885b078971194713fb8ee4`,
  entrypoint `/app/start.sh`; isolated app/PG/network/data volumes, no host credentials or business data mounts.
- Real Edge browser displayed version `009-acceptance-b1d167f`, authenticated challenge list and password dialog.
  User manually initialized/logged in and confirmed successful password change. Wrong-password UI result was
  not separately confirmed; its rejection is covered by DB/API tests. Afterward dialog closed, page rendered normally,
  browser error log empty. Existing misleading fixed-ARTEX username text is out of scope.
- User authorized merge after acceptance; clean merge into local master `fb88726` in a separate master worktree.
  Main worktree and its uncommitted changes were untouched; no push, no update/restart of existing service.
- Post-merge `go build ./...`, `go vet ./...`, `node scripts/check-docs.mjs`: exit 0.
  Exact selector: `go test -count=1 -v -json ./server/ -run 'TestQueryTokenOnlyForSSE|TestAuthMeNilStore|TestRoleFromDB|TestSelfPasswordChangeRequiresOld|TestOwnerResetOtherPassword|TestDisabledSelfService|TestLastOwnerGuard|TestTrainee|TestOwner|TestDeleteCheckpointHTTP|TestChallengeCardTraineeForbidden|TestAggregateHidesFlagForTrainee|TestStartTraineeNotFound|TestGenerateHintRequiresDispatch|TestVPNConnectionAPIOwnerOnly|TestAdminRoutesRequireOwner|TestAuth($|[A-Z])|TestValidatePassword'`.
  Fresh private tmpfs PG: **25 PASS / 0 FAIL / 0 SKIP**, **130 PASS** including subtests, exit 0; test container/DB removed.
- Browser acceptance app/PG and dedicated volumes/networks remain available for user inspection;
  they are separate from existing deployment. Full suite and old-baseline DB RED remain unrun.

## Maintenance notes

- Token revocation on password change (bumping a `token_epoch` in the claims) was
  deliberately deferred: it needs a schema column and a migration. With role now read
  from the DB, at least demotions take effect immediately.
- The frontend still stores the token in localStorage and a non-HttpOnly cookie; moving
  to an HttpOnly cookie is a separate, frontend-touching plan.
- Any new SSE endpoint must be added to `isSSEPath`, otherwise its `?token=` auth breaks
  (EventSource cannot set headers).
- The last-owner guard remains a check-then-update; if a future migration introduces
  multiple concurrent admins, wrap the guard and the `UPDATE` in one transaction.
