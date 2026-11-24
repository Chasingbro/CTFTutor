import {
  canDispatch,
  environmentStatusLabel,
  filterByIntent,
  filterByWorker,
  mergeTimeline,
  normalizeSolveRunState,
  PLANNER_SLOT,
} from "./solve-run-state.ts";
import assert from "node:assert/strict";
import test from "node:test";

// 与 server/collaborative_run_api.go 的 solveRunState 响应同形：session/run/environment/
// assignments/events 五段，字段全部来自 allowlist 投影。
function fixture(overrides = {}) {
  return {
    session: {
      id: 41,
      task_id: 7,
      status: "open",
      runtime_kind: "builtin_worker",
      created_at: "2026-11-23T10:00:00Z",
    },
    run: {
      session_id: 41,
      strategy: "planner_worker",
      worker_limit: 2,
      budget: { max_requests: 40, max_tokens: 200000, max_output_tokens: 20000 },
      planning_owner: "executor:3",
      planning_epoch: 2,
      planning_expires_at: "2026-11-23T10:05:00Z",
      planner: { profile_id: 11, format: "openai", model: "planner-model" },
      worker: { profile_id: 12, format: "anthropic", model: "worker-model" },
    },
    environment: { id: 9, backend: "container", state: "running", cleanup_evidence_ref: "" },
    assignments: [
      { intent_id: 501, slot: 0, generation: 1, state: "running", control_seq: 0, expiry: "2026-11-23T10:06:00Z" },
    ],
    events: [
      {
        seq: 3,
        role: "worker",
        slot: 0,
        intent_id: 501,
        model: "worker-model",
        status: "settled",
        attempt: 1,
        created_at: "2026-11-23T10:03:00Z",
      },
      {
        seq: 1,
        role: "planner",
        slot: -1,
        model: "planner-model",
        status: "settled",
        attempt: 1,
        created_at: "2026-11-23T10:01:00Z",
      },
      {
        seq: 2,
        role: "planner",
        slot: -1,
        model: "planner-model",
        status: "failed",
        attempt: 2,
        created_at: "2026-11-23T10:02:00Z",
      },
    ],
    ...overrides,
  };
}

test("归一化保留双角色快照、预算、领取与交错时间线", () => {
  const state = normalizeSolveRunState(fixture());
  assert.equal(state.session?.status, "open");
  const run = state.run;
  assert.ok(run);
  assert.equal(run.strategy, "planner_worker");
  assert.equal(run.worker_limit, 2);
  assert.equal(run.planner.model, "planner-model");
  assert.equal(run.worker.model, "worker-model");
  assert.equal(run.budget.max_requests, 40);
  assert.equal(run.planning_expires_at, "2026-11-23T10:05:00Z");
  assert.equal(state.environment?.state, "running");
  assert.deepEqual(
    state.assignments.map((item) => [item.intent_id, item.slot, item.state]),
    [[501, 0, "running"]],
  );
  // 服务端顺序被打乱时仍按 seq 升序，徽标字段原样保留。
  assert.deepEqual(
    state.events.map((event) => event.seq),
    [1, 2, 3],
  );
  assert.deepEqual(
    state.events.map((event) => [event.role, event.slot, event.intent_id, event.model]),
    [
      ["planner", PLANNER_SLOT, 0, "planner-model"],
      ["planner", PLANNER_SLOT, 0, "planner-model"],
      ["worker", 0, 501, "worker-model"],
    ],
  );
});

test("direct_cli 宿主运行没有环境行与领取", () => {
  const state = normalizeSolveRunState({
    session: { id: 12, status: "done" },
    run: { strategy: "direct_cli", worker_limit: 0 },
  });
  assert.equal(state.environment, null);
  assert.deepEqual(state.assignments, []);
  assert.deepEqual(state.events, []);
  const run = state.run;
  assert.ok(run);
  assert.equal(run.worker_limit, 0);
  assert.equal(run.planner.model, "");
});

test("空值、非对象与缺字段的投影不抛错", () => {
  for (const raw of [null, undefined, "oops", 42, [], {}]) {
    const state = normalizeSolveRunState(raw);
    assert.equal(state.session, null);
    assert.equal(state.run, null);
    assert.equal(state.environment, null);
    assert.deepEqual(state.assignments, []);
    assert.deepEqual(state.events, []);
  }
});

test("集合外的角色/领取状态被丢弃，环境未知状态兜底为 unknown", () => {
  const state = normalizeSolveRunState(
    fixture({
      environment: { id: 9, backend: "linux_vm", state: "draining" },
      assignments: [
        { intent_id: 501, slot: 0, generation: 1, state: "paused", control_seq: 0 },
        { intent_id: 502, slot: 1, generation: 3, state: "stopping", control_seq: 4 },
      ],
      events: [
        { seq: 1, role: "critic", slot: -1, status: "settled", attempt: 1 },
        { seq: 2, role: "worker", slot: 1, intent_id: 502, status: "settled", attempt: 1 },
        { seq: 0, role: "worker", slot: 1, intent_id: 502, status: "settled", attempt: 1 },
      ],
    }),
  );
  assert.equal(state.environment?.state, "unknown");
  assert.deepEqual(
    state.assignments.map((item) => [item.intent_id, item.state]),
    [[502, "stopping"]],
  );
  assert.deepEqual(
    state.events.map((event) => [event.seq, event.role]),
    [[2, "worker"]],
  );
});

test("mergeTimeline 交错排序并在轮询重叠时按 seq 去重", () => {
  const state = normalizeSolveRunState(fixture());
  const older = state.events[1];
  const newer = { ...older, status: "unsettled_released" };
  const merged = mergeTimeline([...state.events, older, newer]);
  assert.deepEqual(
    merged.map((event) => event.seq),
    [1, 2, 3],
  );
  // 后到的同 seq 行覆盖先到的，时间线不会重复计数。
  assert.equal(merged[1].status, "unsettled_released");
  // 入参不被就地修改。
  assert.equal(state.events.length, 3);
  assert.equal(state.events[1].status, "failed");
  assert.deepEqual(mergeTimeline([]), []);
});

test("filterByWorker 只留该槽位，planner 轮次不混入 worker 视图", () => {
  const state = normalizeSolveRunState(fixture());
  assert.deepEqual(
    filterByWorker(state.events, 0).map((event) => event.seq),
    [3],
  );
  assert.deepEqual(
    filterByWorker(state.events, PLANNER_SLOT).map((event) => event.seq),
    [1, 2],
  );
  assert.deepEqual(filterByWorker(state.events, 1), []);
});

test("filterByIntent 只留该意图的回合", () => {
  const state = normalizeSolveRunState(
    fixture({
      events: [
        { seq: 4, role: "worker", slot: 0, intent_id: 501, status: "settled", attempt: 1 },
        { seq: 5, role: "worker", slot: 1, intent_id: 502, status: "settled", attempt: 1 },
        { seq: 6, role: "worker", slot: 1, intent_id: 501, status: "failed", attempt: 2 },
      ],
    }),
  );
  assert.deepEqual(
    filterByIntent(state.events, 501).map((event) => event.seq),
    [4, 6],
  );
  assert.deepEqual(
    filterByIntent(state.events, 502).map((event) => event.seq),
    [5],
  );
});

test("环境状态文案覆盖全部状态与空值", () => {
  assert.equal(environmentStatusLabel("preparing"), "准备中");
  assert.equal(environmentStatusLabel("starting"), "启动中");
  assert.equal(environmentStatusLabel("running"), "运行中");
  assert.equal(environmentStatusLabel("stopping"), "停止中");
  assert.equal(environmentStatusLabel("closed"), "已清理");
  assert.equal(environmentStatusLabel("blocked"), "受阻");
  assert.equal(environmentStatusLabel("cleanup_failed"), "清理失败，需管理员处理");
  assert.equal(environmentStatusLabel("unknown"), "未知状态");
  assert.equal(environmentStatusLabel(null), "无环境");
  assert.equal(environmentStatusLabel(undefined), "无环境");
});

test("canDispatch 终态且环境 closed 才恢复，cleanup_failed 一律阻断", () => {
  for (const status of ["done", "failed", "timeout"]) {
    assert.equal(canDispatch("closed", status), true);
  }
  // 环境 closed 但任务还在跑：派题会被任务锁拒绝，面板不放行。
  for (const status of ["created", "queued", "running", "paused"]) {
    assert.equal(canDispatch("closed", status), false);
  }
  // 未收尾的环境状态都不能再派。
  for (const state of ["preparing", "starting", "running", "stopping", "blocked", "unknown"]) {
    assert.equal(canDispatch(state, "done"), false);
  }
  for (const status of ["created", "running", "done"]) {
    assert.equal(canDispatch("cleanup_failed", status), false);
  }
  // 没有环境行：尚未派题或 direct_cli 宿主运行，按任务是否活跃判断。
  assert.equal(canDispatch(null, "created"), true);
  assert.equal(canDispatch(undefined, "done"), true);
  assert.equal(canDispatch("", "timeout"), true);
  assert.equal(canDispatch(null, "running"), false);
  assert.equal(canDispatch(undefined, "paused"), false);
});
