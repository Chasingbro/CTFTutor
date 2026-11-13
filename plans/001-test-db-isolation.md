# Plan 001: Guard tests against the development database

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving on. If a
> STOP condition occurs, stop and report — do not improvise. When done, update
> the status row for this plan in `plans/README.md`.

> **Drift check (run first)**:
> `git diff --stat 5ea3c38..HEAD -- db/ server/ agent/ evidence/ llmrec/ README.md AGENTS.md`
> The working tree also contains uncommitted changes. Run `git status --porcelain`
> and compare the excerpted code below with the live files before editing; on a
> mismatch, STOP.

## Status

- **Priority**: P1
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: tests / dx
- **Planned at**: commit `5ea3c38`, 2026-11-13

## Why this matters

`db.DSN()` falls back to `config.json`, which on this machine points at the
**development** database. Every Go test package resolves its DSN through that
same function, so `go test ./server/` (with no `ARTEX_PG_DSN`) silently runs
against real user data. This has already caused real damage: on 2026-11-12 a
test run emptied `llm_profiles`, and the test Manager has claimed a live task
(2740). Test residue (packs 2/3, test companies) is also exported into
`obsidian-note/`.

The fix is a fail-closed test-only DSN helper: tests may only connect to a
database whose name contains `test` (e.g. `artex_test`, `artex_test_t9`) or
`e2e` (e.g. `artex_e2e`), unless the operator explicitly opts out. Production
code paths (`db.DSN`, `db.Open`) are untouched.

## Current state

- `db/db.go:90-94` — the only DSN indirection tests use:

```go
// DSN resolves the PostgreSQL connection string and reports where it came from.
// Precedence: env ARTEX_PG_DSN > config file (config.json). There is no
// built-in default — it errors if neither source is configured.
func DSN() (dsn, source string, err error) {
	return config.PostgresDSN()
}
```

- `config/config.go:135-148` — `PostgresDSN()` returns the `config.json`
  database when `ARTEX_PG_DSN` is unset. That file exists in this repo and
  points at the dev database. **Do not read or print its contents** (it
  contains a password); reference the path only.
- `db/testmain_test.go:17` — `dsn, _, err := DSN()`; on error it runs the suite
  anyway, so DB tests skip individually.
- `server/testmain_test.go:16` — `dsn, _, err := db.DSN()`, then `db.Open(dsn)`
  (runs schema migration) and inserts the `ARTEX` owner row.
- `agent/testmain_test.go:16` — same pattern.
- Test call sites that also open the DB directly (all already `t.Skip` when the
  DSN is unavailable, so changing the helper is safe):
  - `db/db_test.go:58`
  - `server/assembly_test.go:29`
  - `server/finding_retests_test.go:39`
  - `server/intercept_detail_test.go:16`
  - `server/intercept_filter_test.go:14`
  - `server/tools_wire_test.go:25`
  - `agent/capture_approval_test.go:20`
  - `agent/insert_assets_test.go:15`
  - `agent/review_context_test.go:20`
- `evidence/testmain_test.go:14-20` and `llmrec/llmrec_test.go:86-90` read
  `ARTEX_PG_DSN` from the environment directly. They are safe-ish (env only), but
  apply the same guard so an operator pointing the env at the dev DB is still
  stopped.
- Existing convention: DB-backed tests skip when PG is unreachable
  (`t.Skipf("postgres unavailable ...")`). Keep that behavior; only the reason
  for skipping changes.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Unit tests (no DB) | `go test ./db/ -run 'TestTestDSN'` | exit 0, 3+ subtests pass |
| Guard check (no env) | `go test ./db/ -v 2>&1 \| grep -F "测试库隔离"` | at least one skip line with the guard message; no DB mutation |
| DB suite (isolated) | `ARTEX_PG_DSN="postgres://.../artex_test?sslmode=disable" go test ./db/` | `ok  .../db` |
| Server suite (isolated) | same env prefix, `go test ./server/` | `ok  .../server` |
| Typecheck frontend (unaffected sanity) | `cd web && npm run check` | exit 0 |

On Windows use Git Bash. Never hardcode a password in commands or plans; use
the operator's existing DSN.

## Scope

**In scope**:
- `db/testdsn.go` (create) — the guarded helper.
- `db/testdsn_test.go` (create) — unit tests for the helper.
- `db/testmain_test.go`, `server/testmain_test.go`, `agent/testmain_test.go`
- All test call sites listed above (replace `DSN()` with the guarded helper).
- `evidence/testmain_test.go`, `llmrec/llmrec_test.go`
- `README.md` (test section) and the 验证命令 paragraph in `AGENTS.md` — one
  sentence each: tests require an isolated `*test*` / `*e2e*` database.

**Out of scope** (do NOT touch):
- `config/config.go`, `db/db.go` — production DSN resolution must not change.
- `db/ctf_schema_test.go` helpers that already receive a `dsn` argument.
- Any cleanup of the dev database itself (deleting residual packs/users).
- Any change to how tests behave when PG is reachable and correctly isolated.

## Git workflow

- Branch: `advisor/001-test-db-isolation`
- One commit per logical step; message style matches the repo
  (`fix(kb): ...`, `feat(web): ...`, `docs: ...`), e.g.
  `test(db): refuse non-test database in test helpers`.
- Do NOT push or open a PR unless the operator asked.

## Steps

### Step 1: Add the guarded helper

Create `db/testdsn.go` (regular file, package `db`, so other packages' tests can
import it):

```go
package db

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// TestDSN resolves the DSN exactly like DSN, then refuses any database whose
// name does not look like a test database. Test suites must never run against
// the development database: the manager claims real tasks and several tests
// clean up rows by predicate.
func TestDSN() (string, error) {
	dsn, _, err := DSN()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(os.Getenv("ARTEX_ALLOW_DEV_DB_TESTS")) == "1" {
		return dsn, nil
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("测试库隔离：无法解析 DSN: %w", err)
	}
	name := strings.ToLower(strings.TrimPrefix(u.Path, "/"))
	if name == "" || (!strings.Contains(name, "test") && !strings.Contains(name, "e2e")) {
		return "", fmt.Errorf("测试库隔离：当前数据库是 %q；测试只允许库名含 test 或 e2e（如 artex_test），或设置 ARTEX_ALLOW_DEV_DB_TESTS=1 强制放行", name)
	}
	return dsn, nil
}
```

Notes:
- The error text must contain `测试库隔离`; the verification greps for it.
- Do not log the DSN itself (it contains credentials). Log only the database
  name, as above.

**Verify**: `go build ./db/` → exit 0.

### Step 2: Switch test entry points to the guarded helper

For each site below, replace the DSN resolution with `db.TestDSN()` (inside
package `db`, call it as `TestDSN()`). Keep the existing skip-on-error control
flow; append the error to skip messages where a message exists.

- `db/testmain_test.go:17` — `dsn, err := TestDSN()`; `if err != nil { os.Exit(m.Run()) }`.
- `server/testmain_test.go:16`, `agent/testmain_test.go:16` — same, via `db.TestDSN()`.
- `db/db_test.go:58`
- `server/assembly_test.go:29`
- `server/finding_retests_test.go:39`
- `server/intercept_detail_test.go:16`
- `server/intercept_filter_test.go:14`
- `server/tools_wire_test.go:25`
- `agent/capture_approval_test.go:20`
- `agent/insert_assets_test.go:15`
- `agent/review_context_test.go:20`

Pattern for each (names vary):

```go
dsn, err := db.TestDSN()
if err != nil {
	t.Skipf("test database not isolated (%v) — skipping", err)
}
```

**Verify**: `grep -rn "db.DSN()\|[^.]DSN()" --include="*_test.go" db/ server/ agent/`
→ only `TestDSN()` calls remain (plus any test that intentionally exercises
`DSN` itself).

### Step 3: Guard the env-only packages

In `evidence/testmain_test.go`, replace the `os.Getenv("ARTEX_PG_DSN") == ""`
guard with: skip the whole package when `ARTEX_PG_DSN` is empty **and** when the
DB name fails the same test/e2e check. Reuse `db.TestDSN()` if the env is set
(`db.TestDSN` already prefers the env var).

In `llmrec/llmrec_test.go:86-90`, replace the raw env read with `db.TestDSN()`
and keep the `t.Skip` on error.

**Verify**: `go vet ./evidence/ ./llmrec/` → exit 0.

### Step 4: Unit-test the guard

Create `db/testdsn_test.go`:

```go
package db

import (
	"os"
	"strings"
	"testing"
)

func TestTestDSN(t *testing.T) {
	t.Run("rejects development database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex?sslmode=disable")
		_, err := TestDSN()
		if err == nil || !strings.Contains(err.Error(), "测试库隔离") {
			t.Fatalf("want isolation error, got %v", err)
		}
	})
	t.Run("allows test database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex_test?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want ok, got %v", err)
		}
	})
	t.Run("allows e2e database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex_e2e?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want ok, got %v", err)
		}
	})
	t.Run("override allows development database", func(t *testing.T) {
		t.Setenv("ARTEX_ALLOW_DEV_DB_TESTS", "1")
		t.Setenv("ARTEX_PG_DSN", "postgres://u:p@127.0.0.1:5433/artex?sslmode=disable")
		if _, err := TestDSN(); err != nil {
			t.Fatalf("want override ok, got %v", err)
		}
	})
}
```

These DSNs are placeholders and never connect. Also remove the now-unused
`os` import from the file if it becomes unused.

**Verify**: `go test ./db/ -run TestTestDSN -v` → 4 subtests pass.

### Step 5: Update the documented test contract

- `README.md` "测试" section: add one sentence — tests only run against a
  database whose name contains `test`/`e2e`; set `ARTEX_PG_DSN` to it.
- `AGENTS.md` 验证命令 paragraph: same sentence, one line.

Do not duplicate the rationale; one sentence each.

**Verify**: `git diff --stat README.md AGENTS.md` → only those files, few lines.

## Test plan

- New: `db/testdsn_test.go` (4 cases above).
- Existing suites must still pass against an isolated database:
  `ARTEX_PG_DSN="postgres://.../artex_test?sslmode=disable" go test ./db/ ./server/ ./agent/`
  (run packages one at a time if the shared test DB is dirty; see the repository
  note about per-package runs).
- Explicit negative check: with no env, `go test ./db/ -v 2>&1 | grep -F "测试库隔离"`
  must show skip lines rather than a green suite that touched dev data.

## Done criteria

- [ ] `go test ./db/ -run TestTestDSN` exits 0 with 4 subtests.
- [ ] `grep -rn "db.DSN()" --include="*_test.go" db/ server/ agent/ evidence/ llmrec/`
      returns no matches (or only a deliberate `DSN` unit test).
- [ ] With no `ARTEX_PG_DSN`, `go test ./db/ -v` skips DB tests and prints the
      isolation message.
- [ ] With an isolated DSN, `go test ./db/` and `go test ./server/` both pass.
- [ ] `git status --porcelain` shows no files outside the in-scope list.
- [ ] `plans/README.md` status row updated.

## STOP conditions

Stop and report if:
- A test at one of the listed sites intentionally runs against a non-test DB
  (the excerpt does not match, or there is a comment explaining it needs real
  data).
- Some package's tests do not skip on DSN error and would fail instead.
- The live `db/testmain_test.go` / `server/testmain_test.go` no longer matches
  the excerpts (drift).
- You find test setup that cannot be expressed as `db.TestDSN()` without
  changing production code.

## Maintenance notes

- When adding a new DB-backed test package, call `db.TestDSN()` in its TestMain
  — never `db.DSN()`.
- If the team ever runs tests in CI, set `ARTEX_PG_DSN` to a service container
  database whose name contains `test`.
- Follow-up (not in this plan): clean the residual test packs/nodes/companies
  from the development database, then re-run the export.