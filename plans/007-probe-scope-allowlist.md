# Plan 007: Make the probe scope allowlist correct and fail-closed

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
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: bug
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

`AGENTS.md` states the ScopeGuard contract: probes must not bypass
`probe.AllowedTarget`, and an empty whitelist must only allow loopback — it must not
degrade to "allow everything". Two defects break that contract for `port_open` probes:

1. **`ip`-kind task_scope rows never reach the allowlist.** `AddAgentScope` stores an
   IP target in the row's `Net` field (`db/task_scope.go:193-207`), but the probe path
   reads `row.Value` for `kind == "ip"` (`server/challenge_api.go:209-210`), which is
   always empty for such rows. A remote target registered the normal way — either
   `POST /api/tasks/{id}/scope {"kind":"ip",...}` or dispatch with
   `target_authorized=true`, which also writes `kind=ip` (`server/challenge_dispatch.go:72-75`)
   — therefore passes the dispatch gate (`taskScopeAllowValues` reads all three fields,
   `server/challenge_card.go:224-238`) but fails every `port_open` checkpoint with
   "不在授权范围". Hostname targets work, which hides the bug in smoke tests.
2. **Scope injection silently preserves an author-supplied allowlist on error.**
   Injection into `p.Spec["scope"]` only happens when `Assets()` is non-nil and
   `ListTaskScope` succeeds (`if serr == nil`). Otherwise a checkpoint definition can
   carry its own `scope` array in its probe JSON, and `probe.AllowedTarget` will honour
   it — the per-task check disappears exactly when the DB is unhealthy.

The identical `row.Value` mistake also exists in the traffic guard
(`server/challenge_api.go:762-763`), so `ip`-scope hosts are wrongly blocked there.

## Current state

`db/task_scope.go:193-207` — bare IPs are normalised into `Net`:

```go
case "ip", "cidr":
	v := value
	if !strings.Contains(v, "/") {
		v = ipToHostCIDR(stripHostPort(v))
		ts.Kind = "ip"
	} else {
		ts.Kind = "cidr"
	}
	if v == "" {
		return ts, fmt.Errorf("无效 ip/cidr: %s", value)
	}
	if _, _, err := net.ParseCIDR(v); err != nil {
		return ts, fmt.Errorf("无效 ip/cidr: %s", value)
	}
	ts.Net = v
```

`server/challenge_api.go:197-216` — probe-side injection (`runCheckpoint`):

```go
// 范围白名单注入：port_open 的目标必须命中本任务 task_scope。
if p.Type == probe.TypePortOpen {
	if as := s.m.Assets(); as != nil {
		scope, serr := as.ListTaskScope(taskID)
		if serr == nil {
			allowed := make([]any, 0, len(scope))
			for _, row := range scope {
				switch row.Kind {
				case "cidr":
					allowed = append(allowed, row.Net)
				case "root_domain", "subdomain":
					allowed = append(allowed, row.Domain)
				case "ip":
					allowed = append(allowed, row.Value)   // BUG: ip rows store Net
				}
			}
			p.Spec["scope"] = allowed
		}
	}
}
```

`server/challenge_api.go:756-765` — same `row.Value` mistake in `hostAllowedForCTF`.

`server/challenge_card.go:224-238` — the *correct* mapping already exists; the probe
path should reuse it:

```go
func taskScopeAllowValues(rows []db.TaskScope) []string {
	out := make([]string, 0, len(rows)*2)
	for _, row := range rows {
		if row.Domain != "" {
			out = append(out, row.Domain)
		}
		if row.Net != "" {
			out = append(out, row.Net)
		}
		if row.Value != "" {
			out = append(out, row.Value)
		}
	}
	return out
}
```

`probe.AllowedTarget` (`probe/probe.go:407-449`) is the pure-function kernel: it allows
loopback unconditionally and matches the allowlist exactly/subdomain/CIDR. Empty allow
⇒ loopback only, which is the fail-closed behaviour we want.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New unit tests | `go test ./server/ -run 'TestProbeScope'` | PASS (no DB needed for the pure helper tests) |
| Probe package regression | `go test ./probe/` | PASS |
| Server CTF regression | `go test ./server/ -run 'TestCreateChallenge\|TestDeleteCheckpointHTTP'` | PASS (SKIP if no test DB) |

The DB-backed test (`TestProbeScopeRejectsAuthoredScope`) needs `ARTEX_PG_DSN`
pointing at a database whose name contains `test` or `e2e`. Never point it at the dev
database and never set `ARTEX_ALLOW_DEV_DB_TESTS=1`.

## Scope

**In scope**:
- `server/challenge_api.go`
- `server/challenge_card.go` (only if you need to export/reuse the helper)
- `server/probe_scope_test.go` (create)

**Out of scope**:
- `probe/` — `AllowedTarget` is correct; do not change its semantics.
- `traffic/` — the tunneled-host bypass and the global-union guard are a separate
  finding (see `plans/README.md`); do not redesign the traffic guard here.
- `db/task_scope.go` — the storage shape is correct; the readers are wrong.
- `upstream/artex/` — read-only snapshot.

## Git workflow

- Branch: `advisor/007-probe-scope-allowlist`
- Commit style: `fix(ctf): map ip scope to net and fail closed on probe scope`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Add the shared mapping helpers

In `server/challenge_api.go`, next to `runCheckpoint`, add:

```go
// probeScopeAllow 把 task_scope 行投影为 AllowedTarget 的 allow 列表。
// 复用 taskScopeAllowValues，避免各消费点各读一个字段（ip 行存的是 Net）。
func probeScopeAllow(rows []db.TaskScope) []any {
	vals := taskScopeAllowValues(rows)
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

// setProbeScope 总是覆盖 spec["scope"]：读取失败时写入空列表（只允许回环），
// 防止 checkpoint 定义里自带的 scope 在数据库故障时接管授权判定。
func (s *Server) setProbeScope(spec map[string]any, taskID int64) {
	var rows []db.TaskScope
	var err error
	if as := s.m.Assets(); as != nil {
		rows, err = as.ListTaskScope(taskID)
	} else {
		err = errors.New("asset store 未启用")
	}
	if err != nil {
		log.Printf("[probe] 读取 task_scope 失败，按空白名单收紧: %v", err)
		spec["scope"] = []any{}
		return
	}
	spec["scope"] = probeScopeAllow(rows)
}
```

`errors` and `log` are already imported in `server/challenge_api.go`; verify before
adding imports.

**Verify**: `go build ./...` → exit 0

### Step 2: Use it in `runCheckpoint`

Replace the whole `if p.Type == probe.TypePortOpen { ... }` block (quoted above) with:

```go
// 范围白名单注入：port_open 的目标必须命中本任务 task_scope。
// 无论读取成功与否都必须覆盖 spec["scope"]，否则定义自带的 scope 会绕过授权。
if p.Type == probe.TypePortOpen {
	s.setProbeScope(p.Spec, taskID)
}
```

**Verify**: `go build ./...` → exit 0

### Step 3: Fix the traffic guard mapping

In `hostAllowedForCTF` (`server/challenge_api.go:736-771`), replace the inner switch:

```go
for _, row := range rows {
	switch row.Kind {
	case "cidr":
		allow = append(allow, row.Net)
	case "root_domain", "subdomain":
		allow = append(allow, row.Domain)
	case "ip":
		allow = append(allow, row.Value)
	}
}
```

with:

```go
allow = append(allow, taskScopeAllowValues(rows)...)
```

Do **not** change the fail-open `return true` on `ListTasks` error in this plan.

**Verify**: `go build ./...` → exit 0; `grep -n 'row.Value' server/challenge_api.go` → no
matches.

### Step 4: Tests

Create `server/probe_scope_test.go`:

1. `TestProbeScopeAllowMapsIPNet` — pure helper test (no DB):

```go
rows := []db.TaskScope{
	{Kind: "ip", Net: "203.0.113.7/32"},
	{Kind: "cidr", Net: "10.0.0.0/24"},
	{Kind: "subdomain", Domain: "target.example"},
	{Kind: "keyword", Value: "kw"},
}
got := probeScopeAllow(rows)
// assert each of "203.0.113.7/32", "10.0.0.0/24", "target.example", "kw" is present
```

2. `TestProbeScopeFailsClosedOnReadError` — build a spec that already contains
`scope: []any{"evil.example"}`, call `s.setProbeScope(spec, taskID)` with an asset store
that errors (or `s.m` whose `Assets()` is nil), and assert `spec["scope"]` is an empty
`[]any`. If constructing an erroring store is hard, test via a `*Server` whose
`m` has no assets and assert the empty list.

3. `TestProbeScopeRejectsAuthoredScope` (DB-backed, uses `newCTFTestServer` and
`seedChallenge`): seed a solve task with a `port_open` checkpoint whose probe JSON
contains `"spec":{"host":"8.8.8.8","port":80,"scope":["8.8.8.8"]}` and **no**
task_scope rows; run `POST /api/tasks/{id}/probes/{cp}/run` as owner; expect HTTP 200
with `error` containing `不在授权范围` and `pass=false`. This proves the authored scope
was overwritten by the empty allowlist before `AllowedTarget` ran (no network dial
happens on this path).

**Verify**: `go test ./server/ -run 'TestProbeScope'` → PASS (test 3 may SKIP without a
test DB; say so in the report).

## Test plan

- New file `server/probe_scope_test.go`; structural pattern for the DB-backed case:
  `server/challenge_redact_test.go` (`newCTFTestServer`, `seedChallenge`, `do`).
- Keep the pure tests DB-free so they run everywhere.
- Regression: `go test ./probe/` must stay green.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `grep -n 'row.Value' server/challenge_api.go` returns no matches
- [ ] `go test ./server/ -run 'TestProbeScope'` passes (SKIP acceptable only for the
      DB-backed case, and stated in the report)
- [ ] `go test ./probe/` passes
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- `taskScopeAllowValues` is not in the same package as `runCheckpoint` (it is, both
  `package server`), or has changed signature since commit `1d2fb58`.
- A probe type other than `port_open` turns out to consume `spec["scope"]` — then
  mapping changes must be reviewed per type.
- The authored-scope test unexpectedly dials the network in your environment (it must
  be rejected before `net.Dialer`); stop and report.

## Maintenance notes

- `taskScopeAllowValues` is now the single mapping point for task_scope rows. New
  consumers (new probe types, traffic guard extensions) must use it instead of reading
  individual fields.
- `setProbeScope` deliberately overwrites an author-supplied `scope`. If a future
  feature needs per-checkpoint allowlists, it must intersect with task_scope, never
  replace it.
- `hostAllowedForCTF` still fails open when `ListTasks` errors and still unions scopes
  across all CTF tasks; that is a separate, larger finding (traffic guard redesign).
