# Plan 002: Make the writeup publish gate version-safe

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving on. If a
> STOP condition occurs, stop and report — do not improvise. When done, update
> the status row for this plan in `plans/README.md`.

> **Drift check (run first)**:
> `git diff --stat 5ea3c38..HEAD -- server/kb_api.go server/kb_extract.go server/kb_api_writeup_test.go server/kb_export.go`
> Also inspect `git status --porcelain`: the working tree has uncommitted
> changes. If `kbWriteupPublishIssues` no longer matches the excerpt, STOP.

## Status

- **Priority**: P1
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: correctness / tests
- **Planned at**: commit `5ea3c38`, 2026-11-13

## Why this matters

The v2 writeup publish gate — which enforces that a knowledge pack has a
report, that every step log carries an interpretation and a decision, and that
no field leaks a flag or credential — only runs when the pack's
`prompt_version` is **exactly** `kb-extract-v2`:

```go
if detail == nil || detail.Pack.PromptVersion != kbPromptVersion {
    return nil
}
```

`kbPromptVersion` is the *current* extractor constant. The day it becomes
`kb-extract-v3`, every newly extracted pack silently bypasses the entire
writeup gate while the old v2 packs keep being gated. This is a fail-open
contract: the newest, least-reviewed content would get the weakest checks. The
current hot-state file already flags this as a release risk.

The fix is a fail-closed version predicate: v2 and any later version get the
gate; only the known v1 format is exempt; unparseable versions get the gate.

## Current state

- `server/kb_extract.go:19` — the constant:

```go
kbPromptVersion  = "kb-extract-v2"
```

- `server/kb_api.go:389-394` — the gate entry point:

```go
// kbWriteupPublishIssues 是 v2 知识包的 writeup 闸门：报告必填、日志必须带解读
// 与判断、长度上限、报告与步骤文本脱敏复查。v1 包返回 nil，保持原发布行为。
func kbWriteupPublishIssues(detail *db.KBPackDetail, red *kbRedactor) []string {
	if detail == nil || detail.Pack.PromptVersion != kbPromptVersion {
		return nil
	}
```

- `server/kb_api_writeup_test.go:113-124` — existing v1 exemption test
  (`TestKBPublishIssuesV1Unchanged`, version `"kb-extract-v1"`).
- `server/kb_api_writeup_test.go` — 12 tests total; all construct packs with
  `PromptVersion: kbPromptVersion`, so they keep working after the change.
- `server/kb_export.go:558` — the export renderer does **not** branch on the
  version string; it branches on whether `report.plan` has content
  ("report.plan 有内容时才走这里，保证旧包仍用 v1 模板"). No change needed
  there, but the executor must confirm the comment still holds for v3 packs.
- `server/kb_pack.go:32` — `PromptVersion string` is stored per pack.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Gate tests | `go test ./server/ -run 'TestKBPublishIssues'` | all pass |
| Writeup tests | `go test ./server/ -run 'Writeup'` | all pass |
| Server package | `ARTEX_PG_DSN="postgres://.../artex_test?sslmode=disable" go test ./server/` | `ok` |
| Read-only version audit | `psql "$ARTEX_PG_DSN" -c "SELECT prompt_version, count(*) FROM kb_packs GROUP BY 1"` | lists existing values; no writes |
| Vet | `go vet ./server/` | exit 0 |

Use the operator's existing DSN; never hardcode credentials.

## Scope

**In scope**:
- `server/kb_api.go` — replace the equality check with a helper.
- `server/kb_api_writeup_test.go` — add v3 / unknown-version cases.
- Optionally `server/kb_extract.go` — put the helper next to `kbPromptVersion`
  if that reads better; do not change the constant value.

**Out of scope** (do NOT touch):
- `server/kb_export.go` rendering logic (verify only).
- The `kbPublishIssues` structural checks (steps, nodes, edges).
- Any DB data migration of existing pack versions.
- The v1 test's expectations: v1 packs must stay ungated.

## Git workflow

- Branch: `advisor/002-gate-version`
- Commit message example: `fix(kb): gate writeup for v2 and later packs`.
- Do NOT push or open a PR unless the operator asked.

## Steps

### Step 1: Audit existing versions (read-only)

Before changing the predicate, confirm which version strings exist in the
operator's database so the new rule does not suddenly block a published pack.
Run the read-only query in "Commands you will need" against the **development**
database (the one the UI uses). Expected values are `kb-extract-v1` and
`kb-extract-v2`; if anything else appears, record it and continue — the
fail-closed rule is intentional, but the executor must report the value.

**Verify**: query returns rows or an empty set; no writes.

### Step 2: Add the predicate

In `server/kb_api.go`, immediately above `kbWriteupPublishIssues` (or next to
`kbPromptVersion` in `server/kb_extract.go` — pick one and use it from there):

```go
// kbWriteupGateRequired reports whether a pack's format requires the v2+
// writeup gate. v1 packs predate the writeup fields and stay ungated; every
// later version is gated; an unknown non-empty version is gated (fail-closed)
// so bumping kbPromptVersion can never silently disable the gate.
func kbWriteupGateRequired(version string) bool {
	v := strings.TrimSpace(version)
	if v == "" || v == "kb-extract-v1" {
		return false
	}
	const prefix = "kb-extract-v"
	if strings.HasPrefix(v, prefix) {
		n, err := strconv.Atoi(strings.TrimPrefix(v, prefix))
		if err == nil {
			return n >= 2
		}
	}
	return true
}
```

Required imports already exist in `server/kb_api.go` (`strconv`, `strings` are
used in the same file); if not, add them.

Change the entry point:

```go
func kbWriteupPublishIssues(detail *db.KBPackDetail, red *kbRedactor) []string {
	if detail == nil || !kbWriteupGateRequired(detail.Pack.PromptVersion) {
		return nil
	}
```

Why the empty-string case is exempt: only packs created before version stamping
have no value; they predate the writeup fields. If the read-only audit in Step 1
shows empty strings on packs that *do* have writeup content, STOP and report.

**Verify**: `go vet ./server/` → exit 0; `go test ./server/ -run 'TestKBPublishIssues'` → pass (existing v2 tests unaffected unless they relied on a non-v2 version being exempt; fix only if the test's intent was v1).

### Step 3: Add regression tests

Append to `server/kb_api_writeup_test.go`, modeled on
`TestKBPublishIssuesV1Unchanged` and `TestKBPublishIssuesV2DoesNotCrossJoinLogFindings`:

```go
func TestKBPublishIssuesV3StillGated(t *testing.T) {
	detail := &db.KBPackDetail{
		Pack:  db.KBPack{PromptVersion: "kb-extract-v3"},
		Steps: []db.KBStep{{StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK"}},
	}
	issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true})
	if len(issues) == 0 {
		t.Fatal("v3 pack with empty report must be gated")
	}
}

func TestKBPublishIssuesUnknownVersionFailsClosed(t *testing.T) {
	detail := &db.KBPackDetail{
		Pack:  db.KBPack{PromptVersion: "custom-format"},
		Steps: []db.KBStep{{StepNo: 1, ActivityIDs: []int64{1}, LogFull: "HTTP/1.1 200 OK"}},
	}
	if issues := kbPublishIssues(detail, kbTestRedactor(), map[int64]bool{1: true}); len(issues) == 0 {
		t.Fatal("unknown non-empty version must be gated")
	}
}
```

Keep `TestKBPublishIssuesV1Unchanged` untouched — it is the fail-open boundary
that must not regress.

Note: `kbPublishIssues` merges structural and writeup issues. The step above has
activity evidence and a member-free node set, so the only expected issues are
writeup ones (`report` missing). If the structural gate adds unrelated issues,
assert on the writeup subset by checking that at least one issue mentions
`report` rather than asserting `len(issues) > 0`.

**Verify**: `go test ./server/ -run 'TestKBPublishIssues' -v` → v1, v2, v3,
unknown all pass.

### Step 4: Confirm the rest of the pipeline is version-agnostic

- `grep -rn "PromptVersion != kbPromptVersion\|PromptVersion == kbPromptVersion" --include="*.go" .`
  → no remaining exact-match gates.
- Read `server/kb_export.go:550-580`: the renderer branches on report content,
  not version. Record in the commit message that v3 packs with a report still
  render the v2 template; no code change.

**Verify**: grep returns only the new helper's call site.

## Test plan

- New tests: `TestKBPublishIssuesV3StillGated`,
  `TestKBPublishIssuesUnknownVersionFailsClosed`.
- Existing pattern to follow: `TestKBPublishIssuesV1Unchanged`,
  `TestKBPublishIssuesV2DoesNotCrossJoinLogFindings` (same package, same
  fixtures).
- Also run the whole writeup group:
  `go test ./server/ -run 'Writeup' -v` → all pass.

## Done criteria

- [ ] `kbWriteupGateRequired` exists and is the only version decision in the
      writeup gate.
- [ ] `go test ./server/ -run 'TestKBPublishIssues'` exits 0 with the two new
      tests present.
- [ ] `grep -rn "!= kbPromptVersion" server/` returns no matches.
- [ ] Read-only version audit was run and its values recorded in the commit
      message or the status row.
- [ ] `git status --porcelain` shows no files outside the in-scope list.
- [ ] `plans/README.md` status row updated.

## STOP conditions

Stop and report if:
- The read-only audit shows a version string other than `kb-extract-v1`,
  `kb-extract-v2`, or empty on packs that are already published.
- An empty `prompt_version` pack contains writeup fields (`report`, `log_full`)
  — then empty must be gated too, and the rule needs an operator decision.
- `kbPublishIssues` no longer calls `kbWriteupPublishIssues` (drift).
- A test fixture depends on an arbitrary version string being exempt.

## Maintenance notes

- When bumping `kbPromptVersion` to `kb-extract-v3`, the gate now follows
  automatically; still add a v3-specific test if the v3 schema adds fields.
- If a future format deliberately drops the writeup fields (e.g. a "summary
  only" pack), do not widen the exemption silently: add an explicit
  `kb-extract-vN-summary` case and a test.
- Reviewer focus: the fail-closed branch (`return true` for unknown versions)
  and the untouched v1 exemption.