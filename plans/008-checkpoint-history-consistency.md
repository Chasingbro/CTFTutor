# Plan 008: Clear probe history and hit facts when checkpoint definitions change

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
- **Effort**: S/M
- **Risk**: LOW
- **Depends on**: none
- **Category**: bug
- **Planned at**: commit `1d2fb58`, 2026-11-15

## Why this matters

The scoring contract is "deterministic probes decide". Two paths let stale pass state
survive a definition change:

1. **Reflag / re-author checkpoints.** `ReplaceCheckpoints` deletes and re-inserts
   `task_checkpoints` rows but never touches `probe_results`
   (`db/challenges.go:222-252`). The single-checkpoint delete path *does* clear history
   (`server/challenge_api.go:155-158` calls `DeleteProbeResults`), proving the intended
   invariant. After an owner resets a flag, `LatestProbePass` still reports the old
   `flag_match` probe as passed (`db/challenges.go:349-370`), so:
   - the checkpoint badge shows ✓ for a flag nobody submitted under the new hash,
   - CCI's `C` component counts a pass that no longer exists (`computeScoreInput`,
     `server/challenge_api.go:565-568`),
   - the knowledge-pack "all checkpoints passed" gate opens
     (`server/kb_api.go:147`).
2. **Deleted checkpoints leave `fact` nodes.** `recordCheckpointFact` writes a
   `kind=fact` node with `checkpoint_id` (`server/challenge_api.go:300-325`), and
   `checkpointHitOrder` rebuilds hit order from those facts (`:668-692`), feeding
   `coach.Classify` and the writeup. Deleting the definition removes `probe_results`
   but not the fact, so reports keep describing a checkpoint that no longer exists —
   and re-adding the same id is suppressed by `hasCheckpointFact` (`:327-341`), so the
   re-created checkpoint keeps the discarded definition's hit time and ordering.

After this plan, changing a probe definition or removing a checkpoint clears its probe
history and its fact node, while unchanged definitions keep their history.

## Current state

`db/challenges.go:222-252`:

```go
// ReplaceCheckpoints 用给定列表整体替换某题的 checkpoint 定义。
func (d *DB) ReplaceCheckpoints(taskID int64, cps []Checkpoint) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`DELETE FROM task_checkpoints WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	for i, cp := range cps {
		probe := cp.Probe
		if len(probe) == 0 {
			probe = json.RawMessage(`{}`)
		}
		ord := cp.Order
		if ord == 0 {
			ord = i
		}
		weight := cp.Weight
		if weight <= 0 {
			weight = 1
		}
		if _, err := tx.Exec(`
INSERT INTO task_checkpoints(task_id, checkpoint_id, title, weight, concept, probe, ord)
VALUES ($1,$2,$3,$4,$5,$6,$7)`, taskID, cp.ID, cp.Title, weight, cp.Concept, string(probe), ord); err != nil {
			return err
		}
	}
	return tx.Commit()
}
```

`db/challenges.go:264-268` — the existing history cleaner (used by the delete path):

```go
// DeleteProbeResults 清掉单条探针历史。定义删除后旧结果不应再被当作当前状态。
func (d *DB) DeleteProbeResults(taskID int64, probeID string) error {
	_, err := d.Exec(`DELETE FROM probe_results WHERE task_id=$1 AND probe_id=$2`, taskID, probeID)
	return err
}
```

`server/challenge_api.go:140-168` — delete handler (history cleared, fact forgotten):

```go
unlock := s.dispatchLocks.lock(taskID)
defer unlock()
removed, err := s.m.pg.DeleteCheckpoint(taskID, cpID)
...
if err := s.m.pg.DeleteProbeResults(taskID, cpID); err != nil {
	log.Printf("[ctf] 清理 %s 探针历史失败: %v", cpID, err)
}
cps, err := s.m.pg.ListCheckpoints(taskID)
...
if card, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID); err == nil {
	card.CheckpointTotal = len(cps)
	_ = s.m.pg.SetTaskChallengeMeta(taskID, &card, nil, ownerID)
}
```

`server/challenge_card_api.go:241-271` — the reflag path reuses the same ids:

```go
list, err = autoFlagCheckpoint(list, merged.FlagHash)   // rewrites expected_sha256
...
if nextCps != nil {
	if err := s.m.pg.ReplaceCheckpoints(taskID, *nextCps); err != nil {
		writeErr(w, 500, "保存 checkpoint 失败: "+err.Error())
		return
	}
}
```

`server/challenge_api.go:300-341` — fact write + dedupe:

```go
func (s *Server) recordCheckpointFact(task *Task, cp *db.Checkpoint) {
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return
	}
	exists, err := s.hasCheckpointFact(exp, cp.ID)
	if err == nil && exists {
		return
	}
	payload := map[string]any{
		"text": cp.Title, "checkpoint_id": cp.ID, "probe_pass": true,
		"probe_at": time.Now().UTC().Format(time.RFC3339), "weight": cp.Weight,
	}
	...
	if _, err := exp.AddNode(db.KindFact, payload, 0, "confirmed", "probe", nil); err != nil {
		log.Printf("[probe] 写 checkpoint fact 失败: %v", err)
	}
}
```

`server/challenge_api.go:668-692` — `checkpointHitOrder` reads all facts and appends the
`checkpoint_id` of any with `probe_pass: true`.

`db/schema.sql:170-194` — `exploration_nodes` has `kind`, `payload JSONB`, and a
`(kind='fact' AND state IN ...)` constraint; facts are deleted directly by id elsewhere
in `db/exploration.go:582-592`.

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| New tests | `go test ./server/ -run 'TestReflagClearsProbeHistory\|TestDeleteCheckpointForgetsFact'` | PASS (SKIP with `测试库隔离` without a test DB) |
| Regression | `go test ./server/ -run 'TestDeleteCheckpointHTTP\|TestTrainee\|TestOwner'` | PASS |
| DB package | `go test ./db/ -run 'TestReplaceCheckpoints'` | PASS (SKIP without test DB) |

DB-backed tests need `ARTEX_PG_DSN` pointing at a database whose name contains `test`
or `e2e`. Never point it at the dev database and never set
`ARTEX_ALLOW_DEV_DB_TESTS=1`.

## Scope

**In scope**:
- `db/challenges.go` (`ReplaceCheckpoints` only)
- `db/exploration.go` (add one delete method)
- `server/challenge_api.go` (delete handler + a small fact-forgetting helper)
- `server/challenge_card_api.go` (call the helper from both reflag branches)
- `server/checkpoint_history_test.go` (create)

**Out of scope**:
- `ReplaceCheckpoints` callers' semantics: mode freeze, dispatch locks, flag-hash
  validation — do not change.
- `probe_results` schema — history stays append-only per definition; no new columns.
- `recordVerifiedFlag` behavior — clearing `VerifiedFlag` on reflag already happens in
  `mergeChallengeCard` (`server/challenge_card_api.go:221-223`).
- `upstream/artex/` — read-only snapshot.

## Git workflow

- Branch: `advisor/008-checkpoint-history-consistency`
- Commit style: `fix(ctf): clear probe history and facts when checkpoint definitions change`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Diff definitions inside `ReplaceCheckpoints`

In `db/challenges.go`, before the `DELETE FROM task_checkpoints`, load the current
definitions inside the same transaction:

```go
type oldProbe struct{ probe string }
old := map[string]string{}
rows, err := tx.Query(`SELECT checkpoint_id, probe FROM task_checkpoints WHERE task_id=$1`, taskID)
if err != nil {
	return err
}
for rows.Next() {
	var id, probe string
	if err := rows.Scan(&id, &probe); err != nil {
		rows.Close()
		return err
	}
	old[id] = probe
}
if err := rows.Err(); err != nil {
	rows.Close()
	return err
}
rows.Close()
```

After the insert loop, before `tx.Commit()`, delete `probe_results` for checkpoint ids
that were removed or whose definition changed semantically:

```go
newIDs := make(map[string]bool, len(cps))
for _, cp := range cps {
	newIDs[cp.ID] = true
	newProbe := string(cp.Probe)
	if len(cp.Probe) == 0 {
		newProbe = `{}`
	}
	if oldProbe, ok := old[cp.ID]; !ok || !sameProbeJSON(oldProbe, newProbe) {
		if _, err := tx.Exec(`DELETE FROM probe_results WHERE task_id=$1 AND probe_id=$2`, taskID, cp.ID); err != nil {
			return err
		}
	}
}
for id := range old {
	if !newIDs[id] {
		if _, err := tx.Exec(`DELETE FROM probe_results WHERE task_id=$1 AND probe_id=$2`, taskID, id); err != nil {
			return err
		}
	}
}
```

Add the semantic comparison helper in the same file (re-marshalling a parsed probe
changes key order, so raw string equality would over-clear unmodified checkpoints):

```go
// sameProbeJSON 做语义比较：重新序列化会改变键顺序，字节比较会误判成「定义已改」。
func sameProbeJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return a == b
	}
	return reflect.DeepEqual(x, y)
}
```

Add `reflect` to the imports if missing.

**Verify**: `go build ./...` → exit 0.

### Step 2: Add a fact-deletion method to the exploration store

In `db/exploration.go`, next to the other store methods, add:

```go
// DeleteFactsByCheckpoint 删除某 checkpoint 定义关联的 fact 节点。
// 定义删除或变更后，旧的命中记录不应再参与命中顺序与诊断。
func (s *ExplorationStore) DeleteFactsByCheckpoint(checkpointID string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes
WHERE exploration_id=$1 AND kind='fact' AND payload->>'checkpoint_id'=$2`, s.expID, checkpointID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
```

**Verify**: `go build ./...` → exit 0.

### Step 3: Call it from the server

Add a helper in `server/challenge_api.go` near `recordCheckpointFact`:

```go
// forgetCheckpointFacts 清理定义已被删除/改写的 checkpoint 命中事实；失败只记日志，
// 不能让一次清理失败掩盖已经成功的写操作。
func (s *Server) forgetCheckpointFacts(task *Task, ids []string) {
	if task == nil || len(ids) == 0 {
		return
	}
	exp := s.m.pg.Exploration(task.ExpID)
	if exp == nil {
		return
	}
	for _, id := range ids {
		if _, err := exp.DeleteFactsByCheckpoint(id); err != nil {
			log.Printf("[probe] 清理 %s fact 失败: %v", id, err)
		}
	}
}
```

Call sites:

1. `deleteCheckpoint` handler (`server/challenge_api.go:140-168`): after
   `DeleteProbeResults`, add `s.forgetCheckpointFacts(task, []string{cpID})`.
2. `replaceCheckpoints` handler (owner full replace, `server/challenge_api.go:83+`):
   load the old list with `s.m.pg.ListCheckpoints(taskID)` **before**
   `ReplaceCheckpoints`; after it succeeds, compute ids that are missing from the new
   list or whose `Probe` bytes differ, and call `forgetCheckpointFacts`.
3. `setChallengeCard` (`server/challenge_card_api.go`): both branches that set
   `nextCps` (explicit checkpoint list at `:234-247`, flag-only at `:248-263`). Before
   `ReplaceCheckpoints`, load `oldCps := s.m.pg.ListCheckpoints(taskID)`; after it
   succeeds:
   - flag-only branch: forget facts for every checkpoint whose probe type is
     `flag_match` **and** whose `expected_sha256` changed (compare the old list with
     `*nextCps`). In practice this is the first `flag_match` checkpoint.
   - explicit-list branch: forget ids missing from the new list or whose probe bytes
     differ from the old list.

Keep the helper call after the successful `ReplaceCheckpoints` and before writing the
response; do not fail the request when fact cleanup fails (log only).

**Verify**: `go build ./...` → exit 0.

### Step 4: Tests

Create `server/checkpoint_history_test.go`, modeled on
`server/checkpoint_delete_test.go` (`newCTFTestServer`, `seedChallenge`, `writeTestFile`,
`do`).

1. `TestReflagClearsProbeHistory`:

```go
s, do := newCTFTestServer(t)
taskID := seedChallenge(t, s, seedOpts{
	Mode: "solve",
	Card: db.ChallengeCard{Category: "misc", FlagHash: flagSHA256("flag{old}")},
	Checkpoints: []db.Checkpoint{
		{ID: "c1", Title: "file", Weight: 1, Order: 1, Probe: probeJSON(map[string]any{
			"id": "c1", "type": "file_exists", "spec": map[string]any{"path": "answer.txt"},
		})},
		{ID: "flag", Title: "flag", Weight: 1, Order: 2, Probe: probeJSON(map[string]any{
			"id": "flag", "type": "flag_match", "spec": map[string]any{"expected_sha256": flagSHA256("flag{old}")},
		})},
	},
})
_ = writeTestFile(t, s, taskID, "answer.txt", "ok")
// pass c1 and flag via POST /api/tasks/{id}/probes/{cp}/run (flag body {"value":"flag{old}"})
// assert both pass=true
// reflag:
code, _ := do("POST", "/api/tasks/"+taskID+"/challenge-card", map[string]any{"flag": "flag{new}"})
// assert 200
latest, _ := s.m.pg.LatestProbePass(mustParseInt64(taskID))
// assert _, seen := latest["flag"]; seen == false
// assert latest["c1"] == true   ← unchanged definition keeps its history
```

2. `TestDeleteCheckpointForgetsFact`: seed a task with a passing `file_exists`
checkpoint (write the file, run the probe); assert `s.checkpointHitOrder(task)` contains
the id; `DELETE /api/tasks/{id}/checkpoints/{cp}`; assert the id is gone from
`checkpointHitOrder`. Then `POST /api/tasks/{id}/checkpoints` with the same id and run
the probe again; assert the hit order contains the id again (proves `hasCheckpointFact`
no longer suppresses a re-created definition).

**Verify**: `go test ./server/ -run 'TestReflagClearsProbeHistory|TestDeleteCheckpointForgetsFact'`
→ PASS (or SKIP without a test DB; report which).

## Test plan

- New file `server/checkpoint_history_test.go`; pattern from
  `server/checkpoint_delete_test.go` and `server/challenge_redact_test.go`.
- Cover: reflag clears only the changed `flag_match` history; unchanged checkpoint
  history survives; delete removes the fact; re-add produces a fresh fact.
- Regression: existing `TestDeleteCheckpointHTTP` must still pass.

## Done criteria

- [ ] `go build ./...` exits 0
- [ ] `go test ./server/ -run 'TestReflagClearsProbeHistory|TestDeleteCheckpointForgetsFact'`
      passes (SKIP acceptable only with the documented test-DB message)
- [ ] `go test ./server/ -run 'TestDeleteCheckpointHTTP'` passes
- [ ] No files outside the in-scope list are modified (`git status`)
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report back (do not improvise) if:

- `ReplaceCheckpoints` is called somewhere that relies on keeping history across a
  definition rewrite (search all callers: `grep -rn 'ReplaceCheckpoints(' .`). Report
  the caller and the intended policy instead of changing it silently.
- Fact nodes are written by any other code path with a different `checkpoint_id`
  location in the payload (grep `checkpoint_id` in `server/` and `db/`).
- The semantic comparison needs a dependency not already in `go.mod` (it should not —
  `encoding/json` + `reflect` are stdlib).

## Maintenance notes

- `probe_results` is now scoped to the *current* definition of a checkpoint id. Any
  future feature that wants a full audit history must keep an immutable definition
  version alongside each result instead of relying on `checkpoint_id` alone.
- `checkpointHitOrder` still derives hit order from fact nodes; if it is ever changed to
  read `probe_results`, the fact cleanup here becomes redundant but harmless.
- Reflagging clears the flag checkpoint's history but keeps other checkpoints' passes —
  that is intentional (the owner may be fixing a typo in the flag after a learner
  solved the rest).
