# Plan 015: Make knowledge search cover recognition signals and pitfalls

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat a2a093b..HEAD -- server/kb_api.go web/src/app/\(main\)/ctf/knowledge/page.tsx`
> On any in-scope change, compare the "Current state" excerpts against the
> live code; a mismatch is a STOP condition.

## Status

- **Priority**: P2
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none
- **Category**: direction
- **Planned at**: commit `a2a093b`, 2026-11-21

## Why this matters

Knowledge nodes carry the field that actually distinguishes a "pitfall"
(`teaching.pitfalls`, plus `recognition`, `procedure`, `tools`), but search
only looks at id, name, aliases and definition. A learner who remembers
"那个 302 之后 cookie 乱了的问题" cannot find the node, even though the
pitfall text says exactly that. This is the cheapest half of "make reviewed
knowledge reusable": no prompt injection, no new table, no hint-ladder risk —
just make the existing search read the fields the extractor already
populates.

## Current state

- `server/kb_api.go:701-753` — `kbSearch` loads published nodes and matches:
  ```go
  switch {
  case strings.Contains(strings.ToLower(n.ID), q): reason = "id"
  case strings.Contains(lowerName, q):            reason = "名称"
  default: /* aliases → "别名" */
  }
  if reason == "" {
      if def := strings.ToLower(db.ParseKBTeaching(n.Teaching).Definition); ... {
          reason = "定义"
      }
  }
  ```
  Cap is 20 results; empty `q` returns 400; unauthenticated returns 401.
- `db/kb_teaching.go:18-26` — the fields available on every node:
  ```go
  type KBTeaching struct {
      Definition  string
      Recognition []string
      Procedure   []string
      Tools       []string
      Pitfalls    []string
      Examples    []KBTeachingExample
      Confidence  float64
  }
  ```
- `web/src/app/(main)/ctf/knowledge/page.tsx:175` — the UI already renders the
  matched field: `命中 {h.reason}`. No new UI is required for new reason
  values to appear.
- `web/src/lib/api.ts:1500-1504` — `kbSearch(q, category?)` contract is
  unchanged by this plan.
- Visibility note: `kbSearch` calls `ListPublishedKBNodes(category)`; only
  published nodes are returned, which matches what trainees may see on the
  node detail page. Do not add draft/review nodes to this endpoint.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| Vet | `go vet ./server/` | exit 0 |
| Tests | `go test ./server/ -run TestKBSearchReason -count=1` | PASS (pure test, no DB) |
| Frontend lint | `npm --prefix web run check` | exit 0 (only if the optional UI hint is added) |
| Typecheck | `node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false` | exit 0 |

## Scope

**In scope**:
- `server/kb_api.go`
- `server/kb_search_test.go` (create)
- Optional, one line only: `web/src/app/(main)/ctf/knowledge/page.tsx` search
  placeholder/hint text listing searchable fields.

**Out of scope**:
- `db/kb_teaching.go` validation rules (field limits must not change).
- `server/kb_extract.go` (extraction prompts unchanged).
- Any injection of search results into agent prompts — that is a separate,
  gated decision (hint-leak risk) and is NOT part of this plan.
- `server/review_api.go`, score/coach logic.

## Git workflow

- Branch: `advisor/015-kb-search-recognition-pitfalls`
- Commit style: `feat(kb): search recognition signals and pitfalls`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Extract the matcher into a pure function

In `server/kb_api.go`, add (near `kbSearch`):

```go
// kbSearchReason 返回节点与查询的命中字段名；无命中返回空串。
// 顺序即优先级：标识类字段先于教学正文。
func kbSearchReason(n db.KBNode, q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return ""
	}
	if strings.Contains(strings.ToLower(n.ID), q) {
		return "id"
	}
	if strings.Contains(strings.ToLower(n.Name), q) {
		return "名称"
	}
	for _, a := range n.Aliases {
		if strings.Contains(strings.ToLower(a), q) {
			return "别名"
		}
	}
	t := db.ParseKBTeaching(n.Teaching)
	if strings.Contains(strings.ToLower(t.Definition), q) {
		return "定义"
	}
	if kbAnyContains(t.Recognition, q) {
		return "识别信号"
	}
	if kbAnyContains(t.Procedure, q) {
		return "操作步骤"
	}
	if kbAnyContains(t.Pitfalls, q) {
		return "常见坑"
	}
	if kbAnyContains(t.Tools, q) {
		return "工具"
	}
	return ""
}

func kbAnyContains(items []string, q string) bool {
	for _, s := range items {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}
```

Then rewrite the loop body in `kbSearch` to:

```go
reason := kbSearchReason(n, q)
if reason == "" {
	continue
}
```

Keep the 401/400 behaviour, the `category` filter, the 20-result cap, and the
`{"nodes":[...]}` response shape exactly as they are.

**Verify**: `go build ./...` exit 0; `go vet ./server/` exit 0.

### Step 2: (Optional) one-line UI hint

In `web/src/app/(main)/ctf/knowledge/page.tsx`, extend the search box
placeholder or helper text to say the query also matches 识别信号 / 常见坑.
Touch nothing else on that page.

**Verify**: `npm --prefix web run check` exit 0; `tsc --noEmit` exit 0.

## Test plan

New `server/kb_search_test.go` — pure table-driven test, no DB:

```go
func TestKBSearchReason(t *testing.T)
```

Cases (build `db.KBNode` with `Teaching` set from
`json.Marshal(db.KBTeaching{...})`):
1. id match → `"id"`; name match → `"名称"`; alias match → `"别名"`.
2. definition match → `"定义"`.
3. only `Recognition` contains the term → `"识别信号"`.
4. only `Procedure` contains the term → `"操作步骤"`.
5. only `Pitfalls` contains the term → `"常见坑"`.
6. only `Tools` contains the term → `"工具"`.
7. uppercase query matches lowercase content (case-insensitive).
8. non-matching query → `""`.
9. priority: a term appearing in both name and pitfalls returns `"名称"`.
10. empty/whitespace query → `""`.

**Verify**: `go test ./server/ -run TestKBSearchReason -count=1` → PASS.

## Done criteria

- [ ] `go build ./...` and `go vet ./server/` exit 0
- [ ] `TestKBSearchReason` passes (10 cases above)
- [ ] `kbSearch` still returns 401 unauthenticated and 400 on empty `q`
      (existing tests, if any, still pass; otherwise add two handler-level
      assertions only if the harness already exists)
- [ ] Only published nodes are searched (`ListPublishedKBNodes` call unchanged)
- [ ] No prompt/injection code added
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report if:

- `db.ParseKBTeaching` no longer exists or has a different signature.
- The search page renders `h.reason` from a different field name (the "命中"
  label moved) — report the current shape instead of guessing.
- You find an existing `kbSearchReason`/similar helper; extend it instead of
  adding a duplicate, and say so.

## Maintenance notes

- When new `KBTeaching` fields are added, add them here deliberately; broad
  "search everything" helpers tend to start matching evidence IDs and noise.
- This endpoint is student-visible (published only). Never add draft fields or
  evidence snippets that were redacted elsewhere.
- If recall quality becomes a concern, add hit-ranking later (recognition and
  pitfalls above definition); do not add embeddings or Bayesian scoring in
  this plan.
