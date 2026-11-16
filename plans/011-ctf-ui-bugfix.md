# Plan 011: Fix four high-impact CTF page interaction bugs

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat 1d2fb58..HEAD -- web/src/app/\(main\)/ctf/`
> If any in-scope file changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P2
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: bug
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

Four confirmed interaction bugs on the CTF pages cause data loss or dead ends:

1. **One failed background refresh blanks the whole challenge detail page.**
   `load()` is re-run after every probe/flag/dispatch action and its `catch` sets
   `error`; the render gate `if (error) return <error box>` runs before the
   `if (!agg)` check, discarding the already-loaded aggregate. A transient 5xx right
   after a flag submission leaves the user with a bare error and no retry.
2. **The import dialog commits stale previews.** Editing the JSON after
   「解析预览」 does not clear `previews`, so 「确认导入」 writes the earlier parse —
   silently, with a success toast.
3. **The new-challenge dialog silently discards edits after a partial failure.**
   Once `createdId` is set (attachment upload or dispatch failed), repeatedly clicking
   「仅保存」 skips both the create and dispatch branches, then `reset()` + closes. The
   user believes their edits were saved.
4. **The challenge settings panel always submits fallback category/difficulty.**
   A challenge stored with an empty category/difficulty (the list page even has a
   「未分类」 filter) is silently rewritten to `web`/`easy` on any save, including a
   save that only resets the flag.

## Current state

All paths are relative to `web/src/app/(main)/ctf/challenges/`.

**detail/page.tsx**

`load()` (lines 88-117) sets `error` on failure; render gate (lines 292-307):

```tsx
if (error) {
  return (
    <div className="p-6">
      <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
        {error}
      </div>
    </div>
  );
}
if (!agg) {
  return (<div>加载中…</div>);
}
```

Settings panel defaults and save (lines 876-905):

```tsx
const [category, setCategory] = React.useState(challenge.category?.trim() ? challenge.category : "web");
const [difficulty, setDifficulty] = React.useState(challenge.difficulty?.trim() ? challenge.difficulty : "easy");
const [hintBudget, setHintBudget] = React.useState(challenge.hint_budget ?? 5);
const [notes, setNotes] = React.useState(challenge.notes ?? "");
...
await api.updateChallengeCard(taskId, {
  challenge_card: { category, difficulty, hint_budget: hintBudget, notes, verify_mode: ... },
  flag: nextFlag || undefined,
});
```

Backend merge semantics (`server/challenge_card_api.go:79-98`): empty string / zero
means "do not change". So omitting untouched fields is safe.

**import-challenges-dialog.tsx**

Textarea (lines 90-95) only calls `setRaw`; commit (lines 57-72) posts `previews`
unconditionally; commit button is enabled by `previews.length > 0` (line 100).

**new-challenge-dialog.tsx**

`create()` (lines 82-147): `let taskId = createdId;` — when set, the `if (!taskId)`
create branch and the optional dispatch branch are skipped; control falls to
`reset(); setOpen(false); onCreated();` (lines 139-141) with no error. Footer buttons
(lines 333-341) always call `create(false)` / `create(true)`.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Typecheck + lint | `cd web && npm run check` | exit 0 (repo has a known pre-existing biome CRLF baseline; do not reformat unrelated files) |
| Build (optional) | `cd web && NEXT_EXPORT=1 npm run build:static` | exit 0 |

There are no frontend unit tests in this repo; the gate is typecheck plus a manual
browser check when the dev stack is available.

## Scope

**In scope**:
- `web/src/app/(main)/ctf/challenges/detail/page.tsx`
- `web/src/app/(main)/ctf/challenges/import-challenges-dialog.tsx`
- `web/src/app/(main)/ctf/challenges/new-challenge-dialog.tsx`

**Out of scope**:
- Backend behavior (the merge semantics already exist; do not add new API fields).
- `web/src/lib/api.ts`, `types.ts` (no API shape changes).
- The remaining frontend findings (KB/score error states, Enter double-submit,
  missing `?id=` guard, account menu identity) — separate plan candidates listed in
  `plans/README.md`.
- Any restyling or unrelated refactor. Every hunk must trace to this plan.

## Git workflow

- Branch: `advisor/011-ctf-ui-bugfix`
- Commit style: `fix(web): stop blank-page errors and stale CTF dialog state`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Detail page — keep loaded content when a refresh fails

Change the render gate so the full-page error box only applies before the first
successful load:

```tsx
if (!agg && error) {
  return (
    <div className="p-6">
      <div className="rounded-md border border-destructive/40 bg-destructive/10 px-4 py-3 text-destructive text-sm">
        {error}
      </div>
      <Button className="mt-3" size="sm" variant="outline" onClick={() => void load()}>
        重试
      </Button>
    </div>
  );
}
if (!agg) { /* existing loading state */ }
```

Then, inside the main render (immediately after the opening fragment/container, before
the tab content), add an inline banner when `error` is set:

```tsx
{error ? (
  <div className="flex items-center justify-between gap-3 rounded-md border border-destructive/40 bg-destructive/10 px-4 py-2 text-destructive text-sm">
    <span>{error}</span>
    <div className="flex gap-2">
      <Button size="sm" variant="outline" onClick={() => void load()}>重试</Button>
      <Button size="sm" variant="ghost" onClick={() => setError("")}>忽略</Button>
    </div>
  </div>
) : null}
```

Place it where it is always visible regardless of the selected tab (e.g. directly under
the page header, above the tab list). Do not change `load()`'s behavior (it still clears
`error` at the start).

**Verify**: `cd web && npm run check` → exit 0.

### Step 2: Import dialog — invalidate previews on edit

In `import-challenges-dialog.tsx`, change the textarea handler to:

```tsx
onChange={(e) => {
  setRaw(e.target.value);
  setPreviews([]);
  setNotice("");
}}
```

The commit button already requires `previews.length > 0`, so it disables itself until
the user re-runs 「解析预览」. Also add a short hint under the textarea when the user
has typed after a cleared preview: no new state needed — `previews.length === 0` and
`raw.trim() !== ""` is exactly that condition:

```tsx
{previews.length === 0 && raw.trim() !== "" ? (
  <p className="text-muted-foreground text-xs">内容已修改，请重新「解析预览」后再导入。</p>
) : null}
```

Keep `reset()` as is.

**Verify**: `cd web && npm run check` → exit 0.

### Step 3: New-challenge dialog — never close on a skipped save

Make the partially-created state explicit and prevent the silent close:

1. In `create()`, at the very top after the description check, add:

```tsx
if (createdId && !dispatch) {
  setError(`题目已创建（#${createdId}），此弹窗不会再保存字段修改；请到题目详情页编辑，或点击「保存并派发」重试派发`);
  return;
}
```

2. When `createdId` is set, disable the form controls that can no longer be persisted
   and change the notice. Minimal implementation: wrap the form `<div className="grid gap-3">`
   content in a disabled fieldset-like guard is invasive; instead do the two smallest
   changes:
   - the 「仅保存」 button gets `disabled={busy !== "" || createdId !== ""}`;
   - add a visible notice inside the dialog when `createdId` is set:

```tsx
{createdId ? (
  <p className="text-amber-600 text-sm">
    题目已创建（#{createdId}），后续字段修改不会保存；可重试「保存并派发」或关闭后到题目详情页编辑。
  </p>
) : null}
```

Persistence semantics for the dispatch-only retry stay as they are (it does not need
field edits).

**Verify**: `cd web && npm run check` → exit 0.

### Step 4: Settings panel — submit only edited fields

In `detail/page.tsx`'s `ChallengeSettingsPanel`:

1. Add dirty tracking next to the existing state:

```tsx
const [dirty, setDirty] = React.useState({
  category: false, difficulty: false, hintBudget: false, notes: false,
});
```

2. Mark dirty in each input handler:
   - category `onValueChange={(v) => { setCategory(v); setDirty((d) => ({ ...d, category: true })); }}`
   - difficulty `onValueChange` the same with `difficulty`
   - hint budget `onChange` the same with `hintBudget`
   - notes `onChange` the same with `notes`

3. Build the payload from dirty flags in `save()`:

```tsx
const card: Record<string, unknown> = {};
if (dirty.category) card.category = category;
if (dirty.difficulty) card.difficulty = difficulty;
if (dirty.hintBudget) card.hint_budget = hintBudget;
if (dirty.notes) card.notes = notes;
if (agg.mode === "solve") card.verify_mode = verifyMode;
await api.updateChallengeCard(taskId, {
  challenge_card: card,
  flag: nextFlag || undefined,
});
```

4. After a successful save, reset the dirty flags to all false.

The visible fallback (`web`/`easy`) stays as the displayed default; it is simply not
committed unless the user changes the control.

**Verify**: `cd web && npm run check` → exit 0.

### Step 5: Manual browser check (when the dev stack is available)

If `./dev.sh` can run (local PostgreSQL container up), open
`http://localhost:5174/ctf/challenges` and its detail page and verify:

- detail page: force a failed refresh (e.g. stop the backend for a second, click
  「跑探针」) → existing content stays, banner appears, 「重试」 reloads;
- import dialog: 解析预览 → edit the textarea → commit button is disabled and the hint
  appears;
- new-challenge dialog: not easy to force a partial failure without a live target;
  verify the amber notice renders only after `createdId` is set (code inspection is
  acceptable here);
- settings panel: open a challenge with empty category and save without touching the
  selectors → the category stays empty after reload.

If the dev stack is unavailable, say so explicitly in the report — do not claim a
browser check you did not run.

## Test plan

- No frontend test harness exists; the machine gate is `npm run check`.
- Cover the behavior manually per Step 5 where possible.
- No backend changes, so backend tests are not required.

## Done criteria

- [ ] `cd web && npm run check` exits 0
- [ ] `grep -n "if (!agg && error)" web/src/app/\(main\)/ctf/challenges/detail/page.tsx`
      returns the new gate
- [ ] `grep -n "setPreviews(\[\])" web/src/app/\(main\)/ctf/challenges/import-challenges-dialog.tsx`
      shows the textarea invalidation
- [ ] `grep -n "createdId && !dispatch" web/src/app/\(main\)/ctf/challenges/new-challenge-dialog.tsx`
      returns a match
- [ ] `grep -n "dirty.category" web/src/app/\(main\)/ctf/challenges/detail/page.tsx`
      returns matches
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- The detail page's main render is not a single top-level fragment where a banner can
  be placed above the tabs — report the structure instead of forcing a layout change.
- `updateChallengeCard` is called from other components that depend on sending all
  fields (grep `updateChallengeCard(` in `web/src`); this plan only changes the settings
  panel call.
- `npm run check` fails for pre-existing reasons unrelated to your edits — report the
  baseline failure output instead of reformatting the repo.

## Maintenance notes

- The detail page now distinguishes "initial load failed" (full-page error) from
  "refresh failed" (banner). Any new background refresh must go through `load()` so it
  keeps this behavior.
- The import dialog's "parse then commit" contract now depends on clearing previews on
  edit. If previews become editable rows later, hash the raw text and compare before
  commit instead of relying on invalidation.
- Omitting unchanged fields relies on the backend's "zero value = unchanged" merge.
  Do not use this pattern for fields that must be clearable (there are none in this
  panel today).
