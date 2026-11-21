# Plan 014: Let reviewers edit the full knowledge-pack report and gate-blocking step fields

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat a2a093b..HEAD -- server/kb_api.go db/kb_pack.go db/kb_writeup.go web/src/app/\(main\)/ctf/knowledge/review/page.tsx web/src/lib/api.ts`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1
- **Effort**: M
- **Risk**: MED
- **Depends on**: `plans/010-kb-pack-patch-safety.md` (must land first — see Step 1)
- **Category**: direction
- **Planned at**: commit `a2a093b`, 2026-11-21

## Why this matters

The knowledge pack already stores a full structured writeup
(`goal/environment/prerequisites/plan/decisions/pitfalls/conclusion/reuse`)
plus per-step `goal/command/log_findings/decision`, and the publish gate
re-validates it. But the review UI only saves the pack **title and summary**,
so a reviewer cannot fix a wrong conclusion, a missing decision rationale, or
a paraphrased log line — the only outcomes are publish-as-is or reject-and-
regenerate. This plan closes the "generate → correct → publish" loop without
touching the existing generation pipeline or the publish gate.

## Current state

- Report model: `db/kb_writeup.go:28-37`
  ```go
  type KBPackReport struct {
      Goal, Conclusion string
      Environment, Prerequisites, Plan, Reuse []string
      Decisions []KBPackDecision   // {StepNo, Signal, Judgement, Choice}
      Pitfalls  []KBPackPitfall    // {Symptom, Cause, Fix}
  }
  ```
  Validation: `db.ValidateKBPackReport` at `db/kb_writeup.go:103-115`
  (goal/plan/conclusion are mandatory).
- Storage: `db/kb_pack.go` `KBPack.Report json.RawMessage` (`:30`); the
  handler already loads it via `GetKBPackDetail` (used at
  `server/kb_api.go:526`).
- PATCH request today (`server/kb_api.go:26-60`) has **no report field**:
  ```go
  type kbPatchReq struct {
      Title, Summary string
      Steps []kbStepPatch
      Node  *kbNodePatch
  }
  ```
  `kbStepPatch` already accepts `goal/command/log_full/log_findings/decision/
  folded` as pointers (`:40-45`).
- Handler `patchKBPack` (`server/kb_api.go:513-562`) writes title/summary and
  steps first, then validates `node.id` **after** the commit — the known
  half-apply bug tracked by `plans/010-kb-pack-patch-safety.md` (still TODO in
  `plans/README.md` at the time of writing).
- DB write: `db/kb_pack.go:508-542` `UpdateKBPackContent` does
  `UPDATE kb_packs SET title=$2, summary=$3 ... WHERE id=$1 AND status IN
  ('review','draft')` unconditionally, then deletes/reinserts all steps.
- Review UI: `web/src/app/(main)/ctf/knowledge/review/page.tsx:175-189`
  ```ts
  const save = async () => {
    await api.patchKBPack(packId, { title, summary });
    ...
  };
  ```
  The report is rendered read-only at `:281` (`<ReportOverview .../>`); steps
  render read-only via `StepReviewItem` (`:43-140`).
- API client: `web/src/lib/api.ts:1477-1484` — `patchKBPack` body currently
  accepts `title/summary/steps/node`.
- Publish gate: `server/kb_api.go:409-...` `kbWriteupPublishIssues` (report
  required + lengths + per-step log/decision rules). **Do not weaken it.**

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| Vet | `go vet ./server/ ./db/` | exit 0 |
| Server tests | `CTF_PG_DSN=... go test ./server/ -run TestKBPatch -count=1` | PASS |
| DB tests | `CTF_PG_DSN=... go test ./db/ -run TestKBPackContent -count=1` | PASS |
| Frontend lint | `npm --prefix web run check` | exit 0 |
| Typecheck | `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false` | exit 0 |

`CTF_PG_DSN` must point at an independent `test`/`e2e` database. SKIP is not
PASS; record it as SKIPPED.

## Scope

**In scope**:
- `server/kb_api.go`
- `db/kb_pack.go`
- `web/src/app/(main)/ctf/knowledge/review/page.tsx`
- `web/src/lib/api.ts`
- `web/src/components/ctf/kb-report-editor.tsx` (create)
- New tests: `server/kb_pack_patch_test.go` (or extend the existing
  `server/kb_pack_*_test.go` if one exists)

**Out of scope** (do NOT touch):
- `server/kb_extract.go` — generation/prompts stay unchanged.
- `server/kb_api.go` `kbPublishIssues` / `kbWriteupPublishIssues` — the gate
  must keep rejecting invalid reports; this plan only adds a way to fix them.
- `db/kb_pack.go` `SaveKBPackExtraction` and version allocation.
- `plans/010-*.md` — do not delete it; update its status row instead.
- `web/src/app/(main)/ctf/knowledge/page.tsx` — search page is a different
  plan (015).

## Git workflow

- Branch: `advisor/014-kb-wp-editing-workbench`
- Commit style: `feat(kb): editable pack report and atomic review saves`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Land the PATCH safety fix (plans/010) if it is still TODO

If `plans/README.md` still shows 010 as TODO, execute 010's steps first in
this same branch (it touches the same two Go files). Then mark 010 DONE with
one line: `folded into 014`.

If 010 is already DONE, skip this step; do not re-apply it.

**Verify**: `git diff a2a093b..HEAD -- db/kb_pack.go server/kb_api.go | head`
shows the preserve-fields/validate-before-write change; `go build ./...` exit 0.

### Step 2: Add the patch DTO and DB method

In `db/kb_pack.go`, add:

```go
// KBPackContentPatch 是审阅页的原子编辑载荷；nil 字段表示“本次不改”。
type KBPackContentPatch struct {
	Title             *string
	Summary           *string
	Report            *json.RawMessage
	Steps             []KBStepInput
	ExpectedUpdatedAt *time.Time
}

// UpdateKBPackContentV2 原子保存标题/摘要/报告/步骤；ExpectedUpdatedAt 非空时
// 做乐观并发检查。返回新的 updated_at。
func (d *DB) UpdateKBPackContentV2(packID int64, p KBPackContentPatch) (time.Time, error)
```

SQL shape (single transaction; one statement for the pack row, then the same
delete/reinsert step loop the current method uses):

```sql
UPDATE kb_packs
SET title = COALESCE($2, title),
    summary = COALESCE($3, summary),
    report = COALESCE($4, report),
    updated_at = now()
WHERE id=$1 AND status IN ('review','draft')
  AND ($5::timestamptz IS NULL OR updated_at = $5)
RETURNING updated_at
```

`RowsAffected()==0` must return a sentinel error
`ErrKBPackConflict` (exported in `db`, defined next to the method) so the
handler can answer 409 with a "请刷新后重试" message.

Keep `UpdateKBPackContent` in place (other callers/tests may use it) and have
it delegate, or leave it untouched and add the V2 method alongside. Do not
change `SaveKBPackExtraction`.

**Verify**: `go build ./...` → exit 0; `go vet ./db/` → exit 0.

### Step 3: Extend the request struct and handler

In `server/kb_api.go`:

1. Extend `kbPatchReq` with:
   ```go
   Report *json.RawMessage `json:"report"`
   ExpectedUpdatedAt *string `json:"expected_updated_at"` // RFC3339
   ```
2. Change `kbPatchReq.Title`/`Summary` to `*string` **only if** 010 did not
   already do so; otherwise keep 010's approach (empty = unchanged). The
   semantics must stay: omitted = unchanged.
3. Validate **before** any write:
   - If `Report != nil`: parse with `db.ParseKBPackReport`, run
     `db.ValidateKBPackReport(report, len(req.Steps))` (use the existing step
     count from `GetKBPackDetail` when `Steps == nil`), and on failure return
     `422 {"error":"报告校验未通过","issues":[...]}`.
   - If the pack's `PromptVersion` is v1 (`!kbWriteupGateRequired(pack.PromptVersion)`),
     reject report edits with `409 "该知识包为 v1 模板，不支持整篇报告编辑"`.
4. Build `db.KBPackContentPatch` and call `UpdateKBPackContentV2`.
   Map `db.ErrKBPackConflict` → `409 "知识包已被其他人修改，请刷新后重试"`.
5. Response: `200 {"ok":true,"updated_at":"<RFC3339>"}`.

**Verify**: `go build ./...` exit 0; `go vet ./server/` exit 0;
`grep -n "UpdateKBPackContentV2" server/kb_api.go` → one match.

### Step 4: Frontend — editable report + step fields

1. `web/src/lib/api.ts`: extend `patchKBPack` body with
   `report?: unknown; expected_updated_at?: string`, and extend the pack type
   used by the review page with `report` (it already returns it; only the type
   is missing) and `updated_at`.
2. Create `web/src/components/ctf/kb-report-editor.tsx`:
   - Props: `value` (report object) and `onChange`.
   - Fields: goal (textarea), conclusion (textarea), environment /
     prerequisites / plan / reuse (one item per line textareas),
     decisions (rows of `step_no / signal / judgement / choice` with add/remove),
     pitfalls (rows of `symptom / cause / fix` with add/remove).
   - Keep it a controlled, dependency-free component (no new npm packages).
3. In `review/page.tsx`:
   - Hold `report` state initialized from `detail.pack.report` (normalize
     missing arrays to `[]`).
   - Replace the read-only `<ReportOverview .../>` block with the editor when
     `pack.status` is `review` or `draft`; keep `ReportOverview` for
     published/archived packs.
   - Extend `StepReviewItem` with inputs for `goal`, `decision`, `folded`, and
     each `log_findings[i].meaning` (these are the fields the publish gate
     checks). Keep everything else read-only.
   - On save send `{title, summary, report, steps, expected_updated_at: pack.updated_at}`;
     after success, reload and surface `updated_at`.
   - Render the 409 conflict message as an actionable banner with a "刷新"
     button that re-fetches the pack and discards local edits only after the
     user clicks it.
4. Do not change the publish/reject buttons or their payloads.

**Verify**: `npm --prefix web run check` exit 0;
`node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false`
exit 0.

## Test plan

DB-backed (`server/kb_pack_patch_test.go`), modeled on
`db/kb_pack_test.go:134` (existing round-trip pattern):
1. Patch with only `report` leaves title/summary/steps unchanged.
2. Patch with only `steps` leaves report unchanged.
3. Invalid report (empty goal) → 422, and **no** partial write occurred.
4. `expected_updated_at` mismatch → 409 `ErrKBPackConflict`, no write.
5. v1 pack + report edit → 409.
6. Unchanged-field semantics: omitted title stays; explicit update applies.

Pure tests (no DB) if the handler is refactored into a small
`validatePatch(req, pack)` helper: report-required vs v1 rules.

Frontend: no automated UI test exists in this repo; record a manual checklist
in the plan status row: open a review pack, edit one pitfall + one step
decision, save, reload, confirm persistence; attempt save from two tabs and
confirm the second gets the conflict banner.

**Verify**: `go test ./server/ -run TestKBPatch -count=1` → PASS;
`go test ./db/ -run TestKBPackContent -count=1` → PASS.

## Done criteria

- [ ] 010 is DONE (either previously or folded in) and its row says so
- [ ] `go build ./...` and `go vet ./server/ ./db/` exit 0
- [ ] New server tests pass with an independent test DB (record counts in the
      status row; SKIP is reported as SKIPPED)
- [ ] `npm --prefix web run check` and `tsc --noEmit` exit 0
- [ ] Publish gate untouched: `git diff a2a093b..HEAD -- server/kb_api.go`
      shows no change inside `kbPublishIssues` / `kbWriteupPublishIssues`
- [ ] `plans/README.md` status row updated (including the manual UI result)

## STOP conditions

Stop and report back if:

- `plans/010-*.md` is already partially applied (handler validates node before
  write but fields are not preserved, or vice versa) — do not merge two
  half-states; report the exact state.
- `kb_packs` has no `report` column in the live DB (check
  `db/schema.sql` and `SELECT column_name FROM information_schema.columns
  WHERE table_name='kb_packs'`), or `GetKBPack` does not select it.
- The review page's step type (`CtfKBStep`) does not include `goal`,
  `decision`, `folded`, or `log_findings` — the UI plan assumes all four
  exist; report which are missing instead of inventing fields.
- `ValidateKBPackReport` requires fields the extractor does not populate for
  v2 packs (i.e. editing an untouched v2 pack would always fail) — that is a
  gate/extractor mismatch, not something this plan should paper over.

## Maintenance notes

- The publish gate is the single source of truth for "is this pack good
  enough"; any new editable field must be added to both the DTO and the gate,
  or reviewers will be able to save content that can never publish.
- `ExpectedUpdatedAt` is opt-in for backward compatibility; the review page
  must always send it. A future API client that omits it silently loses
  conflict protection — keep that in review.
- Deferred: step reordering / add / delete, rich text, diff view against the
  generated draft, and server-side change history. Do not implement them here.
