import {
  countRetroDecisionStates,
  parseRetroQuery,
  planRetroRunRows,
  projectRetroFrozenSkillUsage,
  projectRetroSkillCatalog,
  projectRetroSkillUsage,
  retroDecisionLabel,
  retroEvidenceHref,
  retroEvidenceRefLabel,
  retroHref,
  retroRunStatusLabel,
  retroSelectionPayload,
  retroSelectionWithoutDecision,
  retroSourceLabel,
} from "./task-retro.ts";
import assert from "node:assert/strict";
import test from "node:test";

function run(id, endedAt, status = "succeeded") {
  return { id, task_id: 7, status, started_at: "2026-12-01T00:00:00Z", ended_at: endedAt };
}

function runsResponse(taskId, runs, defaultRunId) {
  return { task_id: taskId, default_run_id: defaultRunId, runs };
}

test("查询参数只保留合法的任务与运行引用", () => {
  const q = parseRetroQuery({ tasks: " 9, 7,,7,x,-1 ", runs: "7:12,9:31,7:y,5:44", report: "5" });
  assert.deepEqual(q.taskIds, [7, 9]);
  // 5:44 的任务不在本次选择里，不能借 URL 注入别的任务。
  assert.deepEqual(q.runChoices, { 7: 12, 9: 31 });
  assert.equal(q.reportId, 5);
});

test("报告 id 缺失或非法时不编造回查目标", () => {
  assert.equal(parseRetroQuery({ report: "0" }).reportId, null);
  assert.equal(parseRetroQuery({ report: "abc" }).reportId, null);
  assert.equal(parseRetroQuery({ report: null }).reportId, null);
  assert.equal(parseRetroQuery({}).reportId, null);
});

test("复盘链接按任务升序、可稳定重载", () => {
  const href = retroHref({ taskIds: [9, 7], runChoices: { 7: 12 }, reportId: 5 });
  assert.ok(href.startsWith("/function/tasks/retro?"));
  const params = new URLSearchParams(href.slice(href.indexOf("?") + 1));
  assert.equal(params.get("tasks"), "7,9");
  assert.equal(params.get("runs"), "7:12");
  assert.equal(params.get("report"), "5");
  assert.equal(retroHref({ taskIds: [9, 7], runChoices: { 7: 12 }, reportId: 5 }), href);
  assert.equal(retroHref({}), "/function/tasks/retro");
});

test("默认取最新已结束运行，显式选择历史运行时不覆盖", () => {
  const responses = { 7: runsResponse(7, [run(12, "2026-12-02T00:00:00Z"), run(11, "2026-12-01T00:00:00Z")], 12) };
  const byDefault = planRetroRunRows([7], responses, {}, {});
  assert.equal(byDefault[0].chosenRunId, 12);
  assert.equal(byDefault[0].defaultRunId, 12);
  assert.equal(byDefault[0].explicit, false);
  assert.equal(byDefault[0].missing, false);

  const explicit = planRetroRunRows([7], responses, {}, { 7: 11 });
  assert.equal(explicit[0].chosenRunId, 11);
  assert.equal(explicit[0].explicit, true);
});

test("历史选择指向不属于该任务的运行时退回最新，不伪造选择", () => {
  const responses = { 7: runsResponse(7, [run(12, "2026-12-02T00:00:00Z"), run(11, "2026-12-01T00:00:00Z")], 12) };
  const rows = planRetroRunRows([7], responses, {}, { 7: 99 });
  assert.equal(rows[0].chosenRunId, 12);
  assert.equal(rows[0].explicit, false);
});

test("没有合格历史列为缺证据，读取失败单独标记", () => {
  const rows = planRetroRunRows([7, 9], { 7: runsResponse(7, [], null) }, { 9: "读取运行失败" }, {});
  const missing = rows.find((row) => row.taskId === 7);
  assert.equal(missing.missing, true);
  assert.equal(missing.chosenRunId, null);
  assert.equal(missing.error, "");

  const failed = rows.find((row) => row.taskId === 9);
  assert.equal(failed.missing, false);
  assert.equal(failed.chosenRunId, null);
  assert.equal(failed.error, "读取运行失败");

  const pending = planRetroRunRows([11], {}, {}, {})[0];
  assert.equal(pending.loading, true);
  assert.equal(pending.missing, false);
});

test("缺证据条目仍提交（run_id null），读取失败条目不提交也不拖住其他项", () => {
  const rows = planRetroRunRows(
    [7, 9, 11],
    {
      7: runsResponse(7, [run(12, "2026-12-02T00:00:00Z")], 12),
      9: runsResponse(9, [], null),
    },
    { 11: "读取运行失败" },
    {},
  );
  const payload = retroSelectionPayload(rows);
  assert.deepEqual(payload.selections, [
    { task_id: 7, run_id: 12 },
    { task_id: 9, run_id: null },
  ]);
  assert.deepEqual(payload.missing, [9]);
  assert.deepEqual(payload.failed, [11]);
});

test("三态标签与来源状态标签", () => {
  assert.equal(retroDecisionLabel("reverify"), "建议复验");
  assert.equal(retroDecisionLabel("need_evidence"), "先补证据");
  assert.equal(retroDecisionLabel("no_rerun"), "无需重跑");
  // 未知状态不改写成已确认结论。
  assert.equal(retroDecisionLabel("what"), "未知状态：what");
  assert.equal(retroDecisionLabel(""), "状态缺失");

  assert.equal(retroSourceLabel("ok"), "来源可用");
  assert.equal(retroSourceLabel("missing"), "缺证据");
  assert.equal(retroSourceLabel("changed"), "来源已变更（冻结快照不变）");
  assert.equal(retroSourceLabel("unavailable"), "来源不可用");
  assert.equal(retroSourceLabel("other"), "未知来源状态：other");

  assert.equal(retroRunStatusLabel("succeeded"), "成功");
  assert.equal(retroRunStatusLabel("failed"), "失败");
  assert.equal(retroRunStatusLabel("canceled"), "已取消");
  assert.equal(retroRunStatusLabel("queued"), "queued");
});

test("证据引用同时指向原任务与运行上下文", () => {
  const ref = { task_id: 7, run_id: 12, check_id: "links.v1" };
  assert.equal(retroEvidenceRefLabel(ref), "任务 #7 · 运行 #12 · 检查项 links.v1");
  assert.equal(retroEvidenceHref(ref, 5), "/function/tasks/detail?id=7&report=5");
  assert.equal(retroEvidenceHref(ref, null), "/function/tasks/detail?id=7");
});

test("决策计数按三态汇总", () => {
  const counts = countRetroDecisionStates([
    { task_id: 7, state: "reverify" },
    { task_id: 8, state: "reverify" },
    { task_id: 9, state: "no_rerun" },
  ]);
  assert.deepEqual(counts, { reverify: 2, needEvidence: 0, noRerun: 1 });
});

test("有选择但没有决策条目的任务单独列出，不当成无需重跑", () => {
  const report = {
    selections: [
      { task_id: 7, run_id: 12, source_state: "ok" },
      { task_id: 9, run_id: null, source_state: "missing" },
    ],
    decisions: [{ task_id: 7, run_id: 12, state: "no_rerun" }],
  };
  assert.deepEqual(retroSelectionWithoutDecision(report), [9]);
});

test("未观测不显示假零，完整观测才允许零调用结论", () => {
  const unobserved = projectRetroSkillUsage({
    selected_runs: 2,
    complete_runs: 0,
    partial_runs: 0,
    unobserved_runs: 2,
    state: "unobserved",
    successes: 0,
    failures: 0,
    hit_tasks: 0,
    skills: [],
  });
  assert.equal(unobserved.state, "unobserved");
  assert.deepEqual(unobserved.metrics, []);
  assert.equal(unobserved.zeroIsFact, false);
  assert.match(unobserved.note, /未观测/);

  const complete = projectRetroSkillUsage({
    selected_runs: 1,
    complete_runs: 1,
    partial_runs: 0,
    unobserved_runs: 0,
    state: "complete",
    successes: 0,
    failures: 0,
    hit_tasks: 0,
    skills: [],
  });
  assert.equal(complete.state, "complete");
  assert.equal(complete.zeroIsFact, true);
  assert.deepEqual(
    complete.metrics.map((row) => `${row.label}=${row.value}`),
    ["选中运行=1", "完整观测运行=1", "成功调用=0", "失败调用=0", "命中任务=0"],
  );
});

test("部分观测只显示已观测到的数字并标注缺覆盖", () => {
  const view = projectRetroSkillUsage({
    selected_runs: 3,
    complete_runs: 1,
    partial_runs: 1,
    unobserved_runs: 1,
    state: "partial",
    successes: 2,
    failures: 1,
    hit_tasks: 1,
    effectiveness: "观察到调用，效果未验证",
    skills: [{ skill_id: "doc-qa", skill_revision: "abc", successes: 2, failures: 1, hit_tasks: 1 }],
  });
  assert.equal(view.state, "partial");
  assert.equal(view.zeroIsFact, false);
  assert.match(view.note, /部分观测/);
  assert.equal(view.effectiveness, "观察到调用，效果未验证");
  assert.deepEqual(
    view.metrics.map((row) => `${row.label}=${row.value}`),
    ["选中运行=3", "完整观测运行=1", "部分观测运行=1", "未观测运行=1", "成功调用=2", "失败调用=1", "命中任务=1"],
  );
  assert.deepEqual(view.skills, [{ skillId: "doc-qa", skillRevision: "abc", successes: 2, failures: 1, hitTasks: 1 }]);
});

test("统计接口不可用时不借用零值", () => {
  const view = projectRetroSkillUsage(null);
  assert.equal(view.state, "unavailable");
  assert.deepEqual(view.metrics, []);
  assert.equal(view.zeroIsFact, false);
});

test("报告冻结的调用统计按技能版本汇总，保留观测覆盖口径", () => {
  const view = projectRetroFrozenSkillUsage({
    selected_runs: 2,
    complete_runs: 1,
    partial_runs: 0,
    unobserved_runs: 1,
    state: "partial",
    successes: 2,
    failures: 1,
    hit_tasks: 1,
    effectiveness: "观察到调用，效果未验证",
    skills: [
      { skill_id: "doc-qa", skill_revision: "rev-1", successes: 1, failures: 0, hit_tasks: 1 },
      { skill_id: "doc-qa", skill_revision: "rev-2", successes: 1, failures: 1, hit_tasks: 1 },
    ],
  });
  assert.equal(view.kind, "frozen");
  assert.equal(view.state, "partial");
  assert.equal(view.zeroIsFact, false);
  assert.match(view.note, /冻结/);
  assert.deepEqual(
    view.metrics.map((row) => `${row.label}=${row.value}`),
    ["选中运行=2", "完整观测运行=1", "部分观测运行=0", "未观测运行=1", "成功调用=2", "失败调用=1", "命中任务=1"],
  );
  // 同一技能两个装载版本不能并成一行：界面按版本展示批量汇总。
  assert.deepEqual(
    view.skills.map((skill) => `${skill.skillId}@${skill.skillRevision}`),
    ["doc-qa@rev-1", "doc-qa@rev-2"],
  );
});

test("旧版报告的数组快照单独标注，不冒充已冻结统计", () => {
  const view = projectRetroFrozenSkillUsage([]);
  assert.equal(view.kind, "legacy");
  assert.deepEqual(view.metrics, []);
  assert.deepEqual(view.skills, []);
  assert.equal(view.zeroIsFact, false);
  assert.match(view.note, /旧版/);
  assert.match(view.label, /旧版/);
});

test("没有选中运行的新报告显示无运行状态，不显示零调用", () => {
  const view = projectRetroFrozenSkillUsage({
    state: "no_runs",
    selected_runs: 0,
    skills: [],
    note: "本报告没有选中任何运行",
  });
  assert.equal(view.kind, "no_runs");
  assert.deepEqual(view.metrics, []);
  assert.deepEqual(view.skills, []);
  assert.equal(view.zeroIsFact, false);
  assert.match(view.note, /没有选中/);
});

test("冻结统计不可解析时标为不可用，不借用零值", () => {
  for (const raw of [null, undefined, "[]", 3, { state: "partial" }, { state: "complete", skills: {} }]) {
    const view = projectRetroFrozenSkillUsage(raw);
    assert.equal(view.kind, "unavailable");
    assert.deepEqual(view.metrics, []);
    assert.deepEqual(view.skills, []);
    assert.equal(view.zeroIsFact, false);
  }
});

test("技能目录只有明确纳入范围时才展示条目", () => {
  assert.deepEqual(projectRetroSkillCatalog(undefined), {
    kind: "unavailable",
    entries: [],
    reason: "技能目录接口不可用",
  });
  const empty = projectRetroSkillCatalog({ available: false, skills: [] });
  assert.equal(empty.kind, "empty");
  assert.match(empty.reason, /未纳入范围/);
  const available = projectRetroSkillCatalog({
    available: true,
    skills: [{ skill_id: "doc-qa", name: "文档质检", revision: "abc" }],
  });
  assert.equal(available.kind, "available");
  assert.deepEqual(available.entries, [{ skillId: "doc-qa", name: "文档质检", description: "", revision: "abc" }]);
});
