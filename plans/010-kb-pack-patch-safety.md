# Plan 010: Stop KB pack PATCH from erasing fields and half-applying edits

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat a2a093b..HEAD -- server/kb_api.go db/kb_pack.go server/kb_pack_patch_test.go`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P2
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: bug
- **Planned at**: commit `a2a093b`, 2026-11-21 (reconciled; originally `1d2fb58`, 2026-11-15)
- **Reconciled 2026-11-21**: the two in-scope files changed since `1d2fb58`, but the
  three cited regions were re-read at `a2a093b` and match verbatim
  (`kbPatchReq` at `server/kb_api.go:55-60`, `patchKBPack` at `:513-562`,
  `UpdateKBPackContent` at `db/kb_pack.go:508-542`). The only other
  `UpdateKBPackContent` callers are `server/kb_api.go:544` and
  `db/kb_pack_test.go:180`, both passing non-empty title/summary — the
  empty-means-unchanged change is safe. Route confirmed at
  `server/users.go:477`; test harness `newCTFTestServer` at
  `server/ctf_api_test.go:21`; `Manager.CreateTask` signature at
  `server/manager.go:881`.

## Why this matters

`PATCH /api/kb/packs/{pack}` is the review-page save endpoint. Its request struct uses
plain `string` fields for `title` and `summary` (`server/kb_api.go:55-60`), and the DB
update writes both values unconditionally (`db/kb_pack.go:515-516`). Consequences:

- A client that sends only `steps` (or only a node edit) silently wipes the pack title
  and summary — an owner reviewing a knowledge pack can lose its name and abstract
  without any error.
- The `node` payload is validated **after** `UpdateKBPackContent` commits
  (`server/kb_api.go:544-559`), so a request with valid steps and an invalid node
  rewrites the steps, then returns 400. The reviewer sees an error and has no way to
  know the step edits were applied.

Fix: validate the whole request before writing, and treat empty `title`/`summary` as
"unchanged" — the same merge semantics the challenge-card API already uses
(`server/challenge_card_api.go:76-78`: "零值代表「本次不改」").

## Current state

`server/kb_api.go:55-60`:

```go
type kbPatchReq struct {
	Title   string        `json:"title"`
	Summary string        `json:"summary"`
	Steps   []kbStepPatch `json:"steps"`
	Node    *kbNodePatch  `json:"node"`
}
```

`server/kb_api.go:513-562` (`patchKBPack`, abbreviated):

```go
func (s *Server) patchKBPack(w http.ResponseWriter, r *http.Request) {
	pack, ok := s.kbPackForManager(w, r)
	if !ok {
		return
	}
	var req kbPatchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { ... }
	var steps []db.KBStepInput
	if req.Steps != nil { ... }
	if err := s.m.pg.UpdateKBPackContent(pack.ID, req.Title, req.Summary, steps); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if req.Node != nil {
		if req.Node.ID == "" {
			writeErr(w, 400, "node.id 必填")   // ← after the commit above
			return
		}
		if len(req.Node.Teaching) == 0 {
			req.Node.Teaching = json.RawMessage(`{}`)
		}
		if err := s.m.pg.UpdateDraftKBNode(req.Node.ID, req.Node.Name, req.Node.Aliases, req.Node.Teaching); err != nil { ... }
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
```

`db/kb_pack.go:508-521`:

```go
// UpdateKBPackContent 保存审阅页对摘要与步骤的编辑（只允许 review 状态）。
func (d *DB) UpdateKBPackContent(packID int64, title, summary string, steps []KBStepInput) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.Exec(`UPDATE kb_packs SET title=$2, summary=$3, updated_at=now()
WHERE id=$1 AND status IN ('review','draft')`, packID, title, summary)
	...
```

The pack row (and its `Title`/`Summary`) is already loaded by `kbPackForManager`
(`server/kb_api.go:82+`) and is available as `pack` in the handler.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tests | `go test ./server/ -run 'TestKBPatchPreservesFields\|TestKBPatchValidatesBeforeWrite'` | PASS (SKIP with `测试库隔离` without a test DB) |
| Regression | `go test ./server/ -run 'TestKBPublish\|TestKBStepInput'` | PASS |
| DB package | `go test ./db/` | PASS (fresh test DB; SKIP without one) |

DB-backed tests need `CTF_PG_DSN` (the repo renamed `ARTEX_*` to `CTF_*`; there is no
compatibility alias) pointing at a database whose name contains `test` or `e2e`.
Never point it at the dev database. Prefix each DB-backed command like
`CTF_PG_DSN=postgres://... go test ./server/ -run ...`; without it the suite
reports `测试库隔离` and SKIPs — SKIP is not PASS.

## Scope

**In scope**:
- `server/kb_api.go`
- `db/kb_pack.go` (`UpdateKBPackContent` only)
- `server/kb_pack_patch_test.go` (create)

**Out of scope**:
- `reviewKBPack` / publish gate logic — unchanged.
- `kbStepInputFromPatch` field-preservation behavior — unchanged.
- Adding pointer fields for "clear title" semantics; empty means unchanged in this API
  (document it in the handler comment).
- `upstream/artex/` — read-only snapshot.

## Git workflow

- Branch: `advisor/010-kb-pack-patch-safety`
- Commit style: `fix(kb): preserve pack fields and validate before writing on PATCH`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Preserve fields in the SQL update

In `db/kb_pack.go`, change `UpdateKBPackContent`'s first statement to:

```go
res, err := tx.Exec(`UPDATE kb_packs
SET title=COALESCE(NULLIF($2,''), title),
    summary=COALESCE(NULLIF($3,''), summary),
    updated_at=now()
WHERE id=$1 AND status IN ('review','draft')`, packID, title, summary)
```

Empty string now means "leave unchanged". Add a one-line comment above the method:
`// 空 title/summary 表示本次不改（与 challenge-card 的合并语义一致）。`

**Verify**: `go build ./...` → exit 0.

### Step 2: Validate the node before any write

In `server/kb_api.go` `patchKBPack`, move the node validation to the top, immediately
after decoding the request:

```go
if req.Node != nil {
	if strings.TrimSpace(req.Node.ID) == "" {
		writeErr(w, 400, "node.id 必填")
		return
	}
	if len(req.Node.Teaching) == 0 {
		req.Node.Teaching = json.RawMessage(`{}`)
	}
}
```

Then keep `UpdateKBPackContent` where it is and delete the now-duplicated validation
block before `UpdateDraftKBNode`. The remaining call:

```go
if req.Node != nil {
	if err := s.m.pg.UpdateDraftKBNode(req.Node.ID, req.Node.Name, req.Node.Aliases, req.Node.Teaching); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
}
```

**Verify**: `go build ./...` → exit 0.

### Step 3: Tests

Create `server/kb_pack_patch_test.go` using `newCTFTestServer(t)` (owner token comes
with the `do` closure; see `server/ctf_api_test.go:21`). Create a pack in `review`
status directly (signatures verified at `a2a093b`):

```go
task, err := s.m.CreateTask("kb test", "goal", nil, 0, 0) // creates a task + exploration
if err != nil {
    t.Fatal(err)
}
taskID, err := strconv.ParseInt(task.ID, 10, 64)
if err != nil {
    t.Fatal(err)
}
var expID int64
if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, taskID).Scan(&expID); err != nil {
    t.Fatal(err)
}
pack, err := s.m.pg.CreateKBPack(taskID, expID, "m", "v1")
if err != nil {
    t.Fatal(err)
}
if err := s.m.pg.UpdateKBPackContent(pack.ID, "原标题", "原摘要", nil); err != nil {
    t.Fatal(err)
}
if _, err := s.m.pg.Exec(`UPDATE kb_packs SET status='review' WHERE id=$1`, pack.ID); err != nil {
    t.Fatal(err)
}
```

Then:

1. `TestKBPatchPreservesFields` — `PATCH /api/kb/packs/{id}` with `{}` → 200; re-read
   with `s.m.pg.GetKBPackDetail(pack.ID)` and assert `Title == "原标题"` and
   `Summary == "原摘要"`. Then PATCH `{"title":"新标题"}` → 200; assert title changed
   and summary still `"原摘要"`.
2. `TestKBPatchValidatesBeforeWrite` — PATCH
   `{"title":"不该写入","steps":[{"step_no":1,"title":"s1"}],"node":{"id":""}}` → 400;
   re-read and assert `Title == "原标题"` and the step count did not change (use the
   `detail.Steps` length captured before the request).

Follow `server/kb_api_writeup_test.go` for step-field shapes if the decoder needs more
than `step_no`/`title` (it merges with the old step when one exists; with no old steps,
verify `kbStepInputFromPatch` accepts a minimal payload — if it rejects, add the
required fields to the test payload rather than changing the handler).

Route registration: `PATCH /api/kb/packs/{pack}` → `server/users.go:477` (verified
at `a2a093b`).

**Verify**: `go test ./server/ -run 'TestKBPatch'` → PASS (or SKIP without a test DB;
state which).

## Test plan

- New file `server/kb_pack_patch_test.go`; pattern: `newCTFTestServer` + direct
  `db.CreateKBPack`/`UpdateKBPackContent`/`Exec` for fixture setup, `do` for HTTP.
- Cover: empty PATCH is a no-op; partial title update preserves summary; invalid node
  returns 400 **without** changing title or steps.
- Regression: publish-gate tests (`TestKBPublish*`) and
  `TestKBStepInputFromPatchPreservesWriteupFields` must stay green.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `grep -n "COALESCE(NULLIF" db/kb_pack.go` shows the title/summary update
- [ ] `go test ./server/ -run 'TestKBPatch'` passes (SKIP only with the documented
      test-DB message)
- [ ] `go test ./server/ -run 'TestKBPublish\|TestKBStepInput'` passes
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- `UpdateKBPackContent` has other callers that rely on empty strings clearing the
  fields (`grep -rn 'UpdateKBPackContent' .`) — report the caller instead of changing
  semantics globally.
- `kbPackForManager` already performs a body-merge that makes this fix redundant
  (it does not at commit `a2a093b`).
- The minimal step payload is rejected by `kbStepInputFromPatch` in a way that requires
  changing handler validation — report; do not loosen validation to make the test pass.

## Maintenance notes

- Empty string now means "unchanged" for title/summary. If the UI ever needs to clear a
  summary, it must send an explicit marker (e.g. a `clear_summary` flag), not `""`.
- The handler still performs two separate writes (content, then node). If atomicity
  across both becomes important, merge them into one DB transaction — validate-first
  already removes the user-visible half-applied error case.
- The review page currently sends all fields on save; after this change sending only
  dirty fields is safe.
