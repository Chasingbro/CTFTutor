# Plan 016: Add CTF run-discipline clauses and a bounded critic for repeated failures

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Drift check (run first)**: `git diff --stat a2a093b..HEAD -- agent/ server/server.go docs/architecture.md`
> On any in-scope change, compare the "Current state" excerpts against the
> live code; a mismatch is a STOP condition.

## Status

- **Priority**: P2
- **Effort**: M (prompt part is S; split into two commits)
- **Risk**: MED
- **Depends on**: none
- **Category**: direction
- **Planned at**: commit `a2a093b`, 2026-11-21

## Why this matters

Today a worker that hits the same wall three times keeps retrying: the only
"stuck" detection is post-hoc (`coach.Classify` runs after the run, on the
trace, and is used for diagnosis/CCI — it cannot intervene). Two cheap
disciplines close most of that gap without touching judgement:
(1) prompt-level止损 clauses (do not poll a dead upstream, stop enumerating
when there is no oracle signal, never swallow errors), and (2) a bounded
"critic" that, after three consecutive execution failures, injects one
falsification reminder and blocks the next blind retry. Citation: P3Y's
`agent/critic.go` and `agent/ctf_flow.go`; only the bounded part is ported —
savepoint/rewind/plateau-fork are explicitly out of scope.

## Current state

- Worker prompt assembly: `agent/worker.go:422-424`
  ```go
  sysBody := workerSystem(w.proxyAddr, w.proxyCACert, w.workDir, runDir)
  if w.wantConstraints() {
      sysBody += constraintBlock(ts)
  }
  ```
  `w.ctfMode` already exists and is used to gate probe evidence
  (`agent/worker.go:386-388`); `w.dryRun()` exists (`:403`).
- Built-in worker body: `agent/worker.go:249` `workerDefaultTmpl` is
  **DB-editable** (`agent.PromptOverride`, wired at `server/server.go:266`),
  so do not put mandatory discipline inside it. Append a separate block.
- Existing artifact rule: `agent/worker.go:286-288` `workerArtifactSpec`
  already forces intermediate files into the per-intent run dir — do not
  duplicate it.
- Hooks: `agent/worker.go:497-499`
  ```go
  if hooks != nil { // typed-nil guard: only set when concrete
      opts.Hooks = hooks
  }
  ```
  `hooks` is `harness.HookRunner` (interface at
  `third_party/norma/harness/query.go:170-173`):
  ```go
  PreToolUse(ctx, name string, input []byte) (block bool, message string, updated []byte)
  PostToolUse(ctx, name string, input, result []byte, isErr bool)
  Stop(ctx, messages []llm.Message) (prevent bool, blockingErrors []string, message string)
  ```
- Emission pattern for a synthetic activity row:
  `emit func(db.Activity)` parameter of `Worker.execute`
  (`agent/worker.go:368-380`); rows may leave `NodeID` nil.
- Settings: `db.GetBool(key, def)` exists (`db/settings.go:46-51`). Server
  wiring precedent: `server/server.go:263-290` sets `agent.PromptOverride`,
  `agent.WrapupOverride`, `agent.WrapupMaxTurnsOverride` inside
  `if m.pg != nil { ... }`.
- Progress tools in this repo are `record_fact`, `insert_assets`,
  `report_finding` (`agent/tools.go:1318-1367`, `agent/worker.go:257-259`);
  the in-process probe tool is named `run_probe` (`server/run_probe.go:30`).
- Default tools available to workers: `Read/Write/Edit/LS/Bash/Sleep` minus
  `MultiEdit/Glob/Grep` (`agent/worker.go:399-401`).

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| Vet | `go vet ./agent/ ./server/` | exit 0 |
| Tests | `go test ./agent/ -run 'TestCritic\|TestCTFDiscipline' -count=1` | PASS |
| Docs gate | `node scripts/check-docs.mjs` | exit 0 |

## Scope

**In scope**:
- `agent/worker.go` (append block; wrap hooks)
- `agent/critic.go` (create)
- `agent/critic_test.go` (create)
- `server/server.go` (wire the enable flag)
- `docs/architecture.md` (one capability-table row)

**Out of scope** (do NOT touch):
- `coach/` — post-hoc diagnosis stays as is; this plan must not change CCI.
- `agent/dryrun.go`, coach-mode behaviour — the critic must never fire in
  dry-run.
- `server/hint_gate.go`, `server/hint_generate.go` — no hint interaction.
- `executor/`, `cmd/ctftutor-executor/`, `connector/`, `agenthub/` — external
  agents are governed by their own clients; this critic is **built-in worker
  only**.
- Savepoint / rewind / deadend / plateau-fork / branch workspaces — explicitly
  not ported.

## Git workflow

- Branch: `advisor/016-run-discipline-critic-lite`
- Two commits: `feat(agent): add CTF run discipline prompt block` then
  `feat(agent): add bounded critic for repeated failures`
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Append the discipline block (CTF mode only)

In `agent/worker.go`, add a constant near `workerArtifactSpec`:

```go
// ctfWorkerDiscipline 是 CTF 模式追加的止损纪律。放在代码里而不是可编辑模板，
// 保证 DB 覆盖 prompt 后仍然存在。
const ctfWorkerDiscipline = `

**止损纪律（CTF 模式）**：
- 上游坏掉不要干等：同一端口/服务连续 3 次出现 502 / Connection refused / 超时，禁止继续 sleep 轮询；记录一条事实说明不可达，然后换方向或结束本意图。
- 枚举脚本必须早停：单批候选不超过 150；若前 50–100 个请求的状态码与响应长度完全一致（没有可区分的信号），立即停止并判定该枚举方向无效，不要跑满上千次。
- 不要吞异常继续猜：探测脚本必须保留真实状态码与错误输出；禁止静默 except 后盲猜。
- 本地自测不要伪造 flag：验证读写/shell 能力时不要写入 flag{...} 形式的占位串，使用无花括号哨兵（如 __LOCAL_OK__）；泄露地址按十六进制整数打印。
- 关键试探 3–5 步内持续没有新反馈时，先写回结论再决定是否换路，不要无依据地重复同一动作。`
```

In `execute`, right after `sysBody := workerSystem(...)`:

```go
if w.ctfMode {
    sysBody += ctfWorkerDiscipline
}
```

**Verify**: `go build ./...` exit 0; `go vet ./agent/` exit 0.

### Step 2: Implement the bounded critic

Create `agent/critic.go`. Required shape (names may be adjusted, behaviour
must not):

```go
type criticHooks struct {
    inner harness.HookRunner
    advisor func(ctx context.Context, dossier string) (string, error)
    emit func(db.Activity)

    mu            sync.Mutex
    failures      []criticSample
    pending       string
    critiques     int
}

type criticSample struct{ Tool, Input, Output string }

func newCriticHooks(inner harness.HookRunner, prov llm.Provider, emit func(db.Activity), taskID, intentID int64) *criticHooks
```

Rules to implement exactly:
1. Monitored tools: `Bash`, `Write`, `Edit` only. `run_probe` and
   read-only tools must not count.
2. A call is a failure when `isErr` is true **or** the result text contains
   one of: `Traceback (most recent call last)`, `Segmentation fault`,
   `stack smashing detected`, `Connection refused`, `502 Bad Gateway`,
   `Operation timed out`, `EOFError`, `BrokenPipeError`. Truncate stored
   output to 520 runes.
3. Success of `record_fact` / `insert_assets` / `report_finding` (or
   `run_probe` returning no error) resets `failures` and `pending`.
4. On the 3rd consecutive failure: build a dossier of the last ≤3 samples,
   call `advisor` with a 20s timeout, fall back to a deterministic Chinese
   reminder when the advisor errors or returns empty, store it in `pending`,
   increment `critiques`, and emit:
   ```go
   emit(db.Activity{Worker: "critic", Kind: "critic",
       Summary: fmt.Sprintf("Critic 触发第 %d 次反向证伪", n), Detail: text})
   ```
   Stop after `critiques >= 2` in one run.
5. `PreToolUse`: if the tool is in the pivot allowlist
   (`record_fact`, `insert_assets`, `report_finding`, `run_probe`,
   `graph_overview`), never block and keep `pending`. Otherwise, if `pending`
   is non-empty, consume it once and return
   `(true, "【Critic 反向证伪提醒】\n"+pending, nil)`.
   Always delegate to `inner` first when non-nil.
6. `PostToolUse`: delegate to `inner` first when non-nil, then apply rule 2/3.
7. `Stop`: delegate to `inner`; if it prevents, return that; otherwise if
   `pending` is non-empty (or a trigger just happened), return
   `(false, []string{reminder}, "")` so the agent continues once. Otherwise
   return the inner result unchanged.
8. The advisor prompt must be short and forbid encouragement: ask for
   (a) the most likely false premise, (b) one minimal falsification
   experiment, (c) whether to abandon the current path. Max 700 tokens,
   `Thinking: "disabled"`, temperature 0.

Wire the enable flag at the bottom of `agent/critic.go`:

```go
// CriticEnabled 由 server 按设置注入；nil 表示关闭。
var CriticEnabled func() bool
```

### Step 3: Wrap hooks in the worker

In `agent/worker.go`, before the existing typed-nil guard:

```go
if hooks != nil && w.ctfMode && !w.dryRun() && CriticEnabled != nil && CriticEnabled() {
    hooks = newCriticHooks(hooks, w.prov, emit, taskID, intent.ID)
}
```

Do not wrap when `hooks == nil`. Keep the existing
`if hooks != nil { opts.Hooks = hooks }` line unchanged after this.

**Verify**: `go build ./...` exit 0; `go vet ./agent/` exit 0.

### Step 4: Wire the setting

In `server/server.go`, inside the existing `if m.pg != nil { ... }` block that
sets `agent.PromptOverride` (around `:263-290`), add:

```go
agent.CriticEnabled = func() bool { return m.pg.GetBool("ctf_critic_enabled", true) }
```

Default ON. Operators can disable with one settings row.

**Verify**: `go build ./...` exit 0; `go vet ./server/` exit 0;
`grep -n "ctf_critic_enabled" server/server.go` → one match.

### Step 5: Docs

Add one row to the capability table in `docs/architecture.md`
(“能力 → 落点对照”), e.g.:

```markdown
| CTF 运行纪律与反向证伪 | `agent/critic.go`、`agent/worker.go` | 仅内置 worker / solve 模式；3 次连续失败触发一次提醒；设置键 `ctf_critic_enabled` 默认开，单次运行最多 2 次 |
```

**Verify**: `node scripts/check-docs.mjs` exit 0.

## Test plan

New `agent/critic_test.go`, injecting a stub advisor (no LLM, no DB):

1. `TestCriticIgnoresReadFailures` — three failing `Read` calls do not
   trigger.
2. `TestCriticTriggersOnThirdFailure` — two `Bash` failures no trigger; third
   triggers once; dossier contains earlier commands.
3. `TestCriticBlocksNextBlindRetryOnce` — after trigger, `PreToolUse("Bash")`
   returns block with the reminder; the next call is allowed.
4. `TestCriticAllowsPivotTools` — with a pending reminder, `record_fact` and
   `run_probe` are not blocked and the reminder survives.
5. `TestCriticResetsOnProgress` — success of `record_fact` clears the streak.
6. `TestCriticCapsAtTwo` — six consecutive failures produce exactly 2
   reminders.
7. `TestCriticStopInjectsPending` — pending reminder is delivered via `Stop`
   when the agent tries to end without another tool call.
8. `TestCTFDisciplineBlockContent` — `ctfWorkerDiscipline` contains the 502 /
   150-candidate / no-fake-flag phrases (guards accidental deletion).

Follow the existing `agent/*_test.go` style; use `t.Context()` and a plain
stub advisor. Do not instantiate a provider.

**Verify**: `go test ./agent/ -run 'TestCritic|TestCTFDiscipline' -count=1`
→ PASS, 8 tests.

## Done criteria

- [ ] `go build ./...`, `go vet ./agent/ ./server/` exit 0
- [ ] 8 critic/discipline tests pass
- [ ] Critic never fires when `w.dryRun()` is true or `w.ctfMode` is false
      (covered by construction; add one explicit test if cheap)
- [ ] No change under `coach/`, `probe/`, `server/hint_*`
- [ ] `node scripts/check-docs.mjs` exit 0
- [ ] `plans/README.md` status row updated

## STOP conditions

Stop and report if:

- `Worker.execute` no longer has `w.ctfMode`, `w.dryRun()`, or a `hooks`
  parameter (signature drifted).
- `w.prov` is not an `llm.Provider` (or the field is named differently) —
  report the actual type instead of casting.
- `harness.HookRunner` method signatures differ from the excerpt above
  (including parameter order or return shape).
- Wrapping `hooks` triggers a harness panic in existing tests (typed-nil
  interface) — report it; do not add `recover` to hide it.
- `emit` is nil in the call path you wrap (then emit nothing and note it).

## Maintenance notes

- This is a **behaviour-shaping** feature, not a judge: it must never mark a
  goal met, never submit a flag, and never change probe results.
- The critic adds at most 2 extra LLM calls per worker run; if cost becomes a
  concern, lower the cap or disable via `ctf_critic_enabled` rather than
  removing the prompt clauses.
- External CLI agents are unaffected by design; their equivalent controls
  belong to the client prompt / connector configuration, not this hook.
- If `record_fact`/`insert_assets`/`report_finding` are renamed, update both
  the reset list and the pivot allowlist — a stale allowlist means the critic
  blocks the very tool that records progress.
