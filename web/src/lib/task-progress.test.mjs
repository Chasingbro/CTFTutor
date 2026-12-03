import { blockedEvidenceFromActivities } from "./diagnostic-digest.ts";
import {
  applyBlockedEvidence,
  applyTaskPoll,
  BLOCKED_EVIDENCE_RETRY_MS,
  EMPTY_BLOCKED_EVIDENCE,
  EMPTY_PROGRESS_POLL,
  mergeActiveTask,
  planBlockedEvidence,
  projectProgress,
} from "./task-progress.ts";
import assert from "node:assert/strict";
import test from "node:test";

function task(overrides = {}) {
  return {
    id: "7",
    description: "描述",
    goal: "拿到 flag",
    status: "running",
    created_at: "2026-12-10T00:00:00Z",
    ...overrides,
  };
}

function stats(overrides = {}) {
  return {
    assets: 0,
    engine_mode: "exploring",
    llm_configured: true,
    roe_enabled: false,
    findings_confirmed: 0,
    ...overrides,
  };
}

function intent(id, state, payload = `意图 ${id}`) {
  return {
    id: String(id),
    type: "intent",
    payload,
    priority: 5,
    state,
    origin: "planner",
    ts: "2026-12-10T00:00:00Z",
  };
}

function snap({ task: t = task(), stats: s = stats(), intents = [] } = {}) {
  return { taskId: t.id, task: t, stats: s, intents, fetchedAt: 1000 };
}

function stage(view, key) {
  const found = view.stages.find((item) => item.key === key);
  assert.ok(found, `缺少阶段 ${key}`);
  return found;
}

function okPoll(at, { task: t = task(), stats: s = stats(), intents = [] } = {}) {
  return { taskId: t.id, at, task: t, stats: s, intents };
}

test("阶段节点固定顺序，不随意图状态增减", () => {
  const view = projectProgress(snap());
  assert.deepEqual(
    view.stages.map((item) => item.key),
    ["directive", "planning", "backlog", "execution", "output"],
  );
  const busy = projectProgress(snap({ intents: [intent(1, "running"), intent(2, "blocked"), intent(3, "open")] }));
  assert.deepEqual(
    busy.stages.map((item) => item.key),
    ["directive", "planning", "backlog", "execution", "output"],
  );
});

test("并发执行与卡住分开计数", () => {
  const view = projectProgress(snap({ intents: [intent(1, "running"), intent(2, "running"), intent(3, "blocked")] }));
  const execution = stage(view, "execution");
  assert.equal(execution.state, "active");
  assert.equal(execution.count, 2);
  assert.equal(view.stuck, 1);
});

test("任务终态不被历史 blocked 覆盖", () => {
  for (const status of ["done", "failed", "timeout"]) {
    const view = projectProgress(
      snap({ task: task({ status }), intents: [intent(1, "blocked"), intent(2, "running")] }),
    );
    assert.equal(view.terminal, true, status);
    assert.equal(view.stuck, 0, status);
    assert.deepEqual(view.agents, [], status);
  }
});

test("stalled 只标待核实，不冒充卡住", () => {
  for (const candidate of [
    snap({ task: task({ stalled: true }) }),
    snap({ stats: stats({ engine_mode: "stalled" }) }),
  ]) {
    const view = projectProgress(candidate);
    assert.equal(view.stalled, true);
    assert.equal(view.stuck, 0);
  }
});

test("无结构化证据时规划阶段保持未知", () => {
  const view = projectProgress(snap({ intents: [intent(1, "open"), intent(2, "running")] }));
  assert.equal(stage(view, "planning").state, "unknown");
});

test("规划只在结构化信号明确时标注运行", () => {
  const running = projectProgress(snap(), { planning: { running: true } });
  assert.equal(stage(running, "planning").state, "active");
  const idle = projectProgress(snap(), { planning: { running: false } });
  assert.equal(stage(idle, "planning").state, "idle");
});

test("agents 顺序稳定，与接口返回顺序无关", () => {
  const intents = [
    intent(9, "stopped"),
    intent(3, "blocked"),
    intent(5, "running"),
    intent(1, "running"),
    intent(7, "exhausted"),
    intent(2, "paused"),
  ];
  const forward = projectProgress(snap({ intents })).agents.map((item) => item.intentId);
  const reversed = projectProgress(snap({ intents: [...intents].reverse() })).agents.map((item) => item.intentId);
  assert.deepEqual(forward, ["1", "2", "3", "5", "7", "9"]);
  assert.deepEqual(reversed, forward);
});

test("同一意图状态变化不改变它在列表中的位置", () => {
  const before = projectProgress(
    snap({ intents: [intent(3, "blocked"), intent(1, "running"), intent(2, "paused")] }),
  ).agents.map((item) => item.intentId);
  const after = projectProgress(
    snap({ intents: [intent(3, "running"), intent(1, "blocked"), intent(2, "stopped")] }),
  ).agents.map((item) => item.intentId);
  assert.deepEqual(before, ["1", "2", "3"]);
  assert.deepEqual(after, before);
});

test("只有明确的待审批才算需要人工", () => {
  assert.equal(projectProgress(snap(), { pendingApprovals: 0 }).needsHuman, false);
  assert.equal(projectProgress(snap(), { pendingApprovals: 2 }).needsHuman, true);
  const pausedBlocked = projectProgress(
    snap({ task: task({ paused: true }), intents: [intent(1, "blocked"), intent(2, "paused")] }),
  );
  assert.equal(pausedBlocked.needsHuman, false);
  assert.equal(pausedBlocked.paused, true);
});

test("blocked 意图的原因只写未确认，且不指向虚假日志", () => {
  const view = projectProgress(snap({ intents: [intent(3, "blocked")] }));
  const agent = view.agents[0];
  assert.equal(agent.log, null);
  assert.match(agent.reason, /未确认/);
});

test("paused/stopped/exhausted 如实标注且不计入卡住", () => {
  const view = projectProgress(snap({ intents: [intent(2, "paused"), intent(7, "exhausted"), intent(9, "stopped")] }));
  assert.equal(view.stuck, 0);
  assert.deepEqual(
    view.agents.map((item) => item.state),
    ["paused", "exhausted", "stopped"],
  );
});

test("首次同步失败明确未知且没有快照", () => {
  const state = applyTaskPoll(EMPTY_PROGRESS_POLL, "7", { taskId: "7", at: 100, error: "网络错误" });
  assert.equal(state.snapshot, null);
  assert.equal(state.attemptedTaskId, "7");
  assert.equal(state.health.unknown, true);
  assert.equal(state.health.lastOkAt, null);
  assert.equal(state.health.stale, false);
});

test("任一关键源失败保留整份最后成功快照并标记过期", () => {
  const ok = applyTaskPoll(EMPTY_PROGRESS_POLL, "7", okPoll(100, { intents: [intent(1, "running")] }));
  const failed = applyTaskPoll(ok, "7", { taskId: "7", at: 200, error: "stats 503" });
  assert.equal(failed.snapshot?.fetchedAt, 100);
  assert.equal(failed.snapshot?.intents.length, 1);
  assert.equal(failed.health.stale, true);
  assert.equal(failed.health.unknown, false);
  assert.equal(failed.health.lastOkAt, 100);

  const recovered = applyTaskPoll(failed, "7", okPoll(300, { intents: [] }));
  assert.equal(recovered.snapshot?.fetchedAt, 300);
  assert.equal(recovered.health.stale, false);
  assert.equal(recovered.health.lastOkAt, 300);
});

test("迟到响应与任务切换互不污染", () => {
  const old = applyTaskPoll(EMPTY_PROGRESS_POLL, "7", okPoll(100));
  // 切到任务 8 之后，任务 7 的旧响应才返回：不得写进当前状态。
  const late = applyTaskPoll(old, "8", okPoll(120, { task: task({ id: "7" }) }));
  assert.equal(late.snapshot, null);
  // 切到任务 8 后首次失败只能是未知，不能把任务 7 的快照当过期数据展示。
  const failedAfterSwitch = applyTaskPoll(old, "8", { taskId: "8", at: 140, error: "boom" });
  assert.equal(failedAfterSwitch.snapshot, null);
  assert.equal(failedAfterSwitch.health.unknown, true);
  const fresh = applyTaskPoll(failedAfterSwitch, "8", okPoll(160, { task: task({ id: "8" }) }));
  assert.equal(fresh.snapshot?.taskId, "8");
});

test("stats 只在本任务处于活动态时补全任务字段", () => {
  const merged = mergeActiveTask(task(), stats({ active_task: { id: "7", goals_total: 3, goals_met: 1 } }));
  assert.equal(merged.goals_total, 3);
  assert.equal(merged.goals_met, 1);
  const foreign = mergeActiveTask(task(), stats({ active_task: { id: "9", goals_total: 5, goals_met: 4 } }));
  assert.equal(foreign.goals_total, undefined);
  assert.equal(foreign.goals_met, undefined);
});

function activity(seq, kind, extra = {}) {
  return {
    seq,
    kind,
    worker: "work#2",
    ts: "2026-12-10T00:00:10Z",
    summary: `记录 ${seq}`,
    ...extra,
  };
}

test("有证据的 blocked 显示脱敏原因并指向该错误日志", () => {
  const evidenceRows = [
    activity(21, "result", { is_error: true, summary: "执行出错: 权限被拒绝 Authorization: Bearer abc123" }),
  ];
  const cache = {
    ...EMPTY_BLOCKED_EVIDENCE,
    taskId: "7",
    episodes: { 2: 1 },
    nextEpisode: 2,
    entries: {
      2: { episode: 1, at: 1, status: "ready", evidence: blockedEvidenceFromActivities(evidenceRows) },
    },
  };
  const agent = projectProgress(snap({ intents: [intent(2, "blocked")] }), { blockedEvidence: cache }).agents[0];
  assert.equal(agent.log?.session, "intent:2");
  assert.equal(agent.log?.seq, 21);
  assert.match(agent.reason, /权限被拒绝/);
  assert.doesNotMatch(agent.reason, /abc123/);
});

test("无证据或读取失败的 blocked 只写原因未确认", () => {
  const none = {
    ...EMPTY_BLOCKED_EVIDENCE,
    taskId: "7",
    episodes: { 2: 1 },
    nextEpisode: 2,
    entries: { 2: { episode: 1, at: 1, status: "ready", evidence: blockedEvidenceFromActivities([]) } },
  };
  const missing = projectProgress(snap({ intents: [intent(2, "blocked")] }), { blockedEvidence: none }).agents[0];
  assert.equal(missing.log, null);
  assert.match(missing.reason, /未找到对应日志/);

  const failed = {
    ...EMPTY_BLOCKED_EVIDENCE,
    taskId: "7",
    episodes: { 2: 1 },
    nextEpisode: 2,
    entries: { 2: { episode: 1, at: 1, status: "failed", error: "503" } },
  };
  const broken = projectProgress(snap({ intents: [intent(2, "blocked")] }), { blockedEvidence: failed }).agents[0];
  assert.equal(broken.log, null);
  assert.match(broken.reason, /日志读取失败/);
});

test("exhausted 不写死为预算耗尽", () => {
  const agent = projectProgress(snap({ intents: [intent(7, "exhausted")] })).agents[0];
  assert.match(agent.reason, /已耗尽结束/);
  assert.match(agent.reason, /原因未确认/);
  assert.doesNotMatch(agent.reason, /预算/);
});

test("重跑后重新 blocked 不复用旧错误", () => {
  const blocked = [intent(2, "blocked")];
  let plan = planBlockedEvidence(EMPTY_BLOCKED_EVIDENCE, "7", blocked, 1000, 1000);
  assert.equal(plan.requests.length, 1);
  const firstEpisode = plan.requests[0].episode;
  let cache = applyBlockedEvidence(plan.cache, "7", "2", firstEpisode, 1100, {
    status: "ready",
    evidence: { status: "error-result", seq: 9, ts: "", text: "旧错误" },
  });

  plan = planBlockedEvidence(cache, "7", [intent(2, "open")], 1200, 1200);
  assert.equal(plan.requests.length, 0);
  assert.equal(plan.cache.entries["2"], undefined);

  plan = planBlockedEvidence(plan.cache, "7", blocked, 1300, 1300);
  assert.equal(plan.requests.length, 1);
  assert.notEqual(plan.requests[0].episode, firstEpisode);
  const agent = projectProgress(snap({ intents: blocked }), { blockedEvidence: plan.cache }).agents[0];
  assert.equal(agent.log, null);
  assert.match(agent.reason, /未找到对应日志/);

  cache = applyBlockedEvidence(plan.cache, "7", "2", firstEpisode, 1400, {
    status: "ready",
    evidence: { status: "error-result", seq: 9, ts: "", text: "旧错误" },
  });
  assert.equal(cache.entries["2"], undefined);
});

test("任务切换与继承意图不共享卡点证据", () => {
  const plan = planBlockedEvidence(EMPTY_BLOCKED_EVIDENCE, "7", [intent(2, "blocked")], 1000, 1000);
  const episode = plan.requests[0].episode;
  const other = applyBlockedEvidence(plan.cache, "8", "2", episode, 1100, {
    status: "ready",
    evidence: { status: "error-result", seq: 4, ts: "", text: "别的任务" },
  });
  assert.equal(other.entries["2"], undefined);
  const inherited = planBlockedEvidence(
    EMPTY_BLOCKED_EVIDENCE,
    "7",
    [{ ...intent(2, "blocked"), inherited: true }],
    1000,
    1000,
  );
  assert.equal(inherited.requests.length, 0);
});

test("读取失败后会重试，不永久拿旧结论", () => {
  const blocked = [intent(2, "blocked")];
  const plan = planBlockedEvidence(EMPTY_BLOCKED_EVIDENCE, "7", blocked, 1000, 1000);
  const episode = plan.requests[0].episode;
  const failed = applyBlockedEvidence(plan.cache, "7", "2", episode, 1000, { status: "failed", error: "boom" });
  assert.equal(
    planBlockedEvidence(failed, "7", blocked, 1000 + BLOCKED_EVIDENCE_RETRY_MS - 1, 1000).requests.length,
    0,
  );
  assert.equal(planBlockedEvidence(failed, "7", blocked, 1000 + BLOCKED_EVIDENCE_RETRY_MS, 1000).requests.length, 1);
});

test("同一快照内复用证据，新同步必须重取该意图最新的 result", () => {
  const blocked = [intent(2, "blocked")];
  const plan = planBlockedEvidence(EMPTY_BLOCKED_EVIDENCE, "7", blocked, 1000, 1000);
  const episode = plan.requests[0].episode;
  const cache = applyBlockedEvidence(plan.cache, "7", "2", episode, 1050, {
    status: "ready",
    evidence: { status: "error-result", seq: 9, ts: "", text: "第一次失败" },
  });
  // 快照没有前进：证据仍对应当前快照，不重复请求。
  assert.equal(planBlockedEvidence(cache, "7", blocked, 1100, 1000).requests.length, 0);
  // 快照前进（下一次轮询）：状态仍是 blocked 也要重取，不能无限沿用旧证据。
  const next = planBlockedEvidence(cache, "7", blocked, 6000, 6000);
  assert.equal(next.requests.length, 1);
  assert.equal(next.requests[0].episode, episode);
});

test("两次轮询间 open→blocked：新结果替换旧证据，不拿近邻记录补", () => {
  const blocked = [intent(2, "blocked")];
  let plan = planBlockedEvidence(EMPTY_BLOCKED_EVIDENCE, "7", blocked, 1000, 1000);
  let cache = applyBlockedEvidence(plan.cache, "7", "2", plan.requests[0].episode, 1010, {
    status: "ready",
    evidence: { status: "error-result", seq: 9, ts: "", text: "旧错误" },
  });
  assert.equal(projectProgress(snap({ intents: blocked }), { blockedEvidence: cache }).agents[0].log?.seq, 9);

  // 两次轮询都读到 blocked，episode 不变；新一次同步必须重取该意图自己的最新 result。
  plan = planBlockedEvidence(cache, "7", blocked, 6000, 6000);
  assert.equal(plan.requests.length, 1);
  cache = applyBlockedEvidence(plan.cache, "7", "2", plan.requests[0].episode, 6010, {
    status: "ready",
    evidence: { status: "no-error-result" },
  });
  const current = projectProgress(snap({ intents: blocked }), { blockedEvidence: cache }).agents[0];
  assert.equal(current.log, null);
  assert.match(current.reason, /未找到对应日志/);
});
