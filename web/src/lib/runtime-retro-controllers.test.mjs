import {
  createBatchController,
  createReportController,
  createTaskRetroController,
  failedTaskIds,
  JUDGE_BUSY_KEY,
  mergeBulkResults,
  proposalBusyKey,
} from "./runtime-retro-controllers.ts";
import assert from "node:assert/strict";
import test from "node:test";

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function recommendation(overrides = {}) {
  return {
    key: "risk-1",
    title: "t",
    action: "a",
    verification: "v",
    adoption_state: "pending",
    verification_state: "unverified",
    ...overrides,
  };
}

function report(id, overrides = {}) {
  return {
    id: String(id),
    task_id: "1",
    created_at: "2026-12-12T00:00:00Z",
    evidence_state: "available",
    task_status: "paused",
    evidence: [],
    recommendations: [recommendation()],
    ...overrides,
  };
}

test("report patch returning after switching reports is discarded without reload, error, or busy", async () => {
  const gets = [];
  const patches = [];
  const api = {
    getReport(id) {
      const request = deferred();
      gets.push({ id, request });
      return request.promise;
    },
    patchRecommendation(id, key, patch) {
      const request = deferred();
      patches.push({ id, key, patch, request });
      return request.promise;
    },
  };
  const controller = createReportController(api, () => undefined);

  controller.select("1");
  gets[0].request.resolve(report("1"));
  await flush();
  assert.equal(controller.getSnapshot().report.id, "1");

  const pendingPatch = controller.updateRecommendation(recommendation(), { adoption_state: "adopted" });
  assert.equal(controller.getSnapshot().busyKey, "risk-1");

  controller.select("2");
  gets[1].request.resolve(report("2"));
  await flush();
  assert.equal(controller.getSnapshot().reportId, "2");

  patches[0].request.resolve({ ok: true });
  await pendingPatch;
  await flush();

  assert.equal(gets.length, 2, "must not reload the old report after patch resolves");
  assert.equal(controller.getSnapshot().reportId, "2");
  assert.equal(controller.getSnapshot().report.id, "2");
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().actionError, "");
});

test("report patch rejection after switching reports does not write an old error or busy", async () => {
  const gets = [];
  const patches = [];
  const api = {
    getReport(id) {
      const request = deferred();
      gets.push({ id, request });
      return request.promise;
    },
    patchRecommendation(id, key, patch) {
      const request = deferred();
      patches.push({ id, key, patch, request });
      return request.promise;
    },
  };
  const controller = createReportController(api, () => undefined);

  controller.select("1");
  gets[0].request.resolve(report("1"));
  await flush();
  const pendingPatch = controller.updateRecommendation(recommendation(), { adoption_state: "adopted" });

  controller.select("2");
  gets[1].request.resolve(report("2"));
  await flush();

  patches[0].request.reject(new Error("old report failed"));
  await pendingPatch;
  await flush();

  assert.equal(controller.getSnapshot().reportId, "2");
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().actionError, "");
});

test("report patch on the current report reloads the same report and clears busy", async () => {
  const gets = [];
  const patches = [];
  const api = {
    getReport(id) {
      const request = deferred();
      gets.push({ id, request });
      return request.promise;
    },
    patchRecommendation(id, key, patch) {
      const request = deferred();
      patches.push({ id, key, patch, request });
      return request.promise;
    },
  };
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  gets[0].request.resolve(report("7"));
  await flush();
  const invalid = controller.updateRecommendation(recommendation(), { verification_state: "verified" });
  await invalid;
  assert.equal(patches.length, 0, "verification before adoption is rejected locally");

  const accepted = controller.updateRecommendation(recommendation(), { adoption_state: "adopted" });
  patches[0].request.resolve({ ok: true });
  await flush();
  assert.deepEqual(
    gets.map((call) => call.id),
    ["7", "7"],
  );

  gets[1].request.resolve(report("7", { recommendations: [recommendation({ adoption_state: "adopted" })] }));
  await accepted;
  await flush();
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().report.recommendations[0].adoption_state, "adopted");
});

test("closing the batch dialog invalidates in-flight previews", async () => {
  const checks = [];
  const api = {
    eligibility(taskId) {
      const request = deferred();
      checks.push({ taskId, request });
      return request.promise;
    },
    create() {
      throw new Error("must not create");
    },
  };
  const controller = createBatchController(api, () => undefined);

  controller.start(["1"]);
  assert.equal(controller.getSnapshot().previewing, true);
  controller.close();
  checks[0].request.resolve({ task_id: "1", eligible: true, reason: "paused" });
  await flush();

  assert.deepEqual(controller.getSnapshot().previews, {});
  assert.equal(controller.getSnapshot().previewing, false);
});

test("changing the task set invalidates pending preview and create responses", async () => {
  const checks = [];
  const creates = [];
  const api = {
    eligibility(taskId) {
      const request = deferred();
      checks.push({ taskId, request });
      return request.promise;
    },
    create(taskIds) {
      const request = deferred();
      creates.push({ taskIds, request });
      return request.promise;
    },
  };
  const controller = createBatchController(api, () => undefined);

  controller.start(["1"]);
  checks[0].request.resolve({ task_id: "1", eligible: true, reason: "paused" });
  await flush();

  const pendingCreate = controller.create();
  assert.deepEqual(creates[0].taskIds, ["1"]);

  controller.start(["2"]);
  creates[0].request.resolve({
    results: [{ task_id: "1", status: "created", report_id: "11" }],
  });
  await pendingCreate;
  await flush();

  assert.deepEqual(controller.getSnapshot().results, []);
  assert.equal(controller.getSnapshot().creating, false);
  assert.equal(controller.getSnapshot().error, "");
  assert.deepEqual(controller.getSnapshot().taskIds, ["2"]);
});

test("partial failure keeps successes and retry only rechecks and resubmits failed ids after confirmation", async () => {
  const checks = [];
  const creates = [];
  const api = {
    eligibility(taskId) {
      const request = deferred();
      checks.push({ taskId, request });
      return request.promise;
    },
    create(taskIds) {
      const request = deferred();
      creates.push({ taskIds, request });
      return request.promise;
    },
  };
  const controller = createBatchController(api, () => undefined);

  controller.start(["1", "2"]);
  checks[0].request.resolve({ task_id: "1", eligible: true, reason: "paused" });
  checks[1].request.resolve({ task_id: "2", eligible: true, reason: "terminal" });
  await flush();

  const first = controller.create();
  creates[0].request.resolve({
    results: [
      { task_id: "1", status: "created", report_id: "11" },
      { task_id: "2", status: "failed" },
    ],
  });
  await first;
  await flush();
  assert.deepEqual(failedTaskIds(controller.getSnapshot().results), ["2"]);

  void controller.prepareRetry();
  await flush();
  assert.equal(checks.length, 3, "retry must recheck eligibility");
  assert.equal(checks[2].taskId, "2");
  checks[2].request.resolve({ task_id: "2", eligible: true, reason: "terminal" });
  await flush();
  assert.equal(controller.getSnapshot().retryArmed, true);

  const retry = controller.retry();
  assert.deepEqual(creates[1].taskIds, ["2"], "successful task 1 must not be resubmitted");
  creates[1].request.resolve({
    results: [{ task_id: "2", status: "created", report_id: "22" }],
  });
  await retry;
  await flush();

  const merged = Object.fromEntries(controller.getSnapshot().results.map((item) => [item.task_id, item.status]));
  assert.deepEqual(merged, { 1: "created", 2: "created" });
  assert.deepEqual(failedTaskIds(controller.getSnapshot().results), []);
});

test("retry is not submitted before explicit confirmation and a create error keeps prior successes", async () => {
  const checks = [];
  const creates = [];
  const api = {
    eligibility(taskId) {
      const request = deferred();
      checks.push({ taskId, request });
      return request.promise;
    },
    create(taskIds) {
      const request = deferred();
      creates.push({ taskIds, request });
      return request.promise;
    },
  };
  const controller = createBatchController(api, () => undefined);

  controller.start(["1", "2"]);
  checks[0].request.resolve({ task_id: "1", eligible: true, reason: "paused" });
  checks[1].request.resolve({ task_id: "2", eligible: true, reason: "paused" });
  await flush();
  const first = controller.create();
  creates[0].request.resolve({
    results: [
      { task_id: "1", status: "failed" },
      { task_id: "2", status: "created", report_id: "22" },
    ],
  });
  await first;
  await flush();

  void controller.retry();
  assert.equal(creates.length, 1, "retry must wait for rechecked eligibility and confirmation");

  void controller.prepareRetry();
  await flush();
  checks[2].request.resolve({ task_id: "1", eligible: true, reason: "paused" });
  await flush();
  assert.equal(controller.getSnapshot().retryArmed, true);

  const retry = controller.retry();
  creates[1].request.reject(new Error("network down"));
  await retry;
  await flush();

  assert.deepEqual(controller.getSnapshot().results, [
    { task_id: "1", status: "failed" },
    { task_id: "2", status: "created", report_id: "22" },
  ]);
  assert.deepEqual(failedTaskIds(controller.getSnapshot().results), ["1"]);
  assert.match(controller.getSnapshot().error, /network down/);
  assert.equal(controller.getSnapshot().creating, false);
});

test("mergeBulkResults replaces retried ids and preserves earlier successes", () => {
  const merged = mergeBulkResults(
    [
      { task_id: "1", status: "created", report_id: "11" },
      { task_id: "2", status: "failed" },
    ],
    [{ task_id: "2", status: "existing", report_id: "22" }],
  );
  assert.deepEqual(merged, [
    { task_id: "1", status: "created", report_id: "11" },
    { task_id: "2", status: "existing", report_id: "22" },
  ]);
});

function taskHarness() {
  const api = {
    eligibilityCalls: [],
    listCalls: [],
    createCalls: [],
    eligibility(taskId) {
      const request = deferred();
      api.eligibilityCalls.push({ taskId, request });
      return request.promise;
    },
    listReports() {
      const request = deferred();
      api.listCalls.push(request);
      return request.promise;
    },
    create(taskIds) {
      const request = deferred();
      api.createCalls.push({ taskIds, request });
      return request.promise;
    },
  };
  return api;
}

const TASK_SUMMARY = { id: "11", task_id: "5", created_at: "2026-12-12T00:00:00Z", evidence_state: "available" };

test("task attempt clears prior success, marks missing response unconfirmed, and only GETs on refresh", async () => {
  const api = taskHarness();
  const controller = createTaskRetroController(api, () => undefined);

  controller.selectTask("5");
  api.eligibilityCalls[0].request.resolve({ task_id: "5", eligible: true, reason: "paused" });
  api.listCalls[0].resolve({ reports: [TASK_SUMMARY] });
  await flush();
  assert.equal(controller.getSnapshot().selectedId, "11");

  controller.beginConfirm();
  assert.equal(controller.getSnapshot().attempt.kind, "idle");
  const first = controller.confirmCreate();
  api.createCalls[0].request.resolve({
    results: [{ task_id: "5", status: "created", report_id: "12" }],
  });
  await flush();
  assert.equal(api.listCalls.length, 2, "success refreshes the report list");
  api.listCalls[1].resolve({
    reports: [{ ...TASK_SUMMARY, id: "12" }, TASK_SUMMARY],
  });
  await first;
  await flush();
  assert.equal(controller.getSnapshot().attempt.kind, "result");
  assert.equal(controller.getSnapshot().attempt.result.status, "created");
  assert.equal(controller.getSnapshot().selectedId, "12");

  controller.beginConfirm();
  assert.equal(controller.getSnapshot().attempt.kind, "idle", "new attempt drops the previous result prompt");
  const second = controller.confirmCreate();
  api.createCalls[1].request.reject(new Error("network lost"));
  await second;
  await flush();
  assert.equal(controller.getSnapshot().attempt.kind, "unconfirmed");
  assert.match(controller.getSnapshot().attempt.message, /network lost/);
  assert.equal(controller.getSnapshot().selectedId, "12");
  assert.equal(controller.getSnapshot().reports.length, 2, "history stays visible");

  const createCount = api.createCalls.length;
  const refresh = controller.refreshReports();
  assert.equal(api.listCalls.length, 3);
  api.listCalls[2].resolve({ reports: [{ ...TASK_SUMMARY, id: "12" }, TASK_SUMMARY] });
  await refresh;
  assert.equal(api.createCalls.length, createCount, "refresh is GET only");
  assert.equal(controller.getSnapshot().attempt.kind, "unconfirmed", "refresh does not fabricate success");

  controller.beginConfirm();
  assert.equal(api.createCalls.length, createCount, "resend waits for explicit confirmation");
  const third = controller.confirmCreate();
  assert.equal(api.createCalls.length, createCount + 1);
  api.createCalls[2].request.resolve({
    results: [{ task_id: "5", status: "existing", report_id: "12" }],
  });
  await flush();
  api.listCalls[3].resolve({ reports: [{ ...TASK_SUMMARY, id: "12" }, TASK_SUMMARY] });
  await third;
  await flush();
  assert.equal(controller.getSnapshot().attempt.kind, "result");
  assert.equal(controller.getSnapshot().attempt.result.status, "existing");
});

test("task switching discards the old create response and attempt state", async () => {
  const api = taskHarness();
  const controller = createTaskRetroController(api, () => undefined);

  controller.selectTask("5");
  api.eligibilityCalls[0].request.resolve({ task_id: "5", eligible: true, reason: "paused" });
  api.listCalls[0].resolve({ reports: [TASK_SUMMARY] });
  await flush();
  controller.beginConfirm();
  const pending = controller.confirmCreate();

  controller.selectTask("6");
  api.eligibilityCalls[1].request.resolve({ task_id: "6", eligible: true, reason: "paused" });
  api.listCalls[1].resolve({ reports: [] });
  api.createCalls[0].request.resolve({
    results: [{ task_id: "5", status: "created", report_id: "12" }],
  });
  await pending;
  await flush();

  assert.equal(controller.getSnapshot().taskId, "6");
  assert.equal(controller.getSnapshot().attempt.kind, "idle");
  assert.deepEqual(controller.getSnapshot().reports, []);
  assert.equal(controller.getSnapshot().selectedId, "");
});

test("double clicking confirm submits once per confirmed attempt", async () => {
  const api = taskHarness();
  const controller = createTaskRetroController(api, () => undefined);

  controller.selectTask("5");
  api.eligibilityCalls[0].request.resolve({ task_id: "5", eligible: true, reason: "paused" });
  api.listCalls[0].resolve({ reports: [] });
  await flush();
  controller.beginConfirm();
  const first = controller.confirmCreate();
  const second = controller.confirmCreate();
  assert.equal(api.createCalls.length, 1, "submitting attempt ignores duplicate clicks");

  api.createCalls[0].request.resolve({ results: [{ task_id: "5", status: "created", report_id: "12" }] });
  await flush();
  api.listCalls[1].resolve({ reports: [{ ...TASK_SUMMARY, id: "12" }] });
  await first;
  await second;
  await flush();
  assert.equal(controller.getSnapshot().attempt.kind, "result");
});

test("older list readback cannot overwrite a newer list request for the same task", async () => {
  const api = taskHarness();
  const controller = createTaskRetroController(api, () => undefined);

  controller.selectTask("5");
  api.eligibilityCalls[0].request.resolve({ task_id: "5", eligible: true, reason: "paused" });
  api.listCalls[0].resolve({ reports: [TASK_SUMMARY] });
  await flush();

  controller.beginConfirm();
  const first = controller.confirmCreate();
  api.createCalls[0].request.resolve({ results: [{ task_id: "5", status: "created", report_id: "12" }] });
  await flush();
  assert.equal(api.listCalls.length, 2, "first success starts its list readback");

  controller.beginConfirm();
  const second = controller.confirmCreate();
  api.createCalls[1].request.resolve({ results: [{ task_id: "5", status: "created", report_id: "13" }] });
  await flush();
  assert.equal(api.listCalls.length, 3, "second success starts a newer list readback");

  api.listCalls[2].resolve({
    reports: [
      { ...TASK_SUMMARY, id: "13" },
      { ...TASK_SUMMARY, id: "12" },
    ],
  });
  await second;
  await flush();
  assert.deepEqual(
    controller.getSnapshot().reports.map((item) => item.id),
    ["13", "12"],
  );

  api.listCalls[1].resolve({ reports: [{ ...TASK_SUMMARY, id: "12" }] });
  await first;
  await flush();
  assert.deepEqual(
    controller.getSnapshot().reports.map((item) => item.id),
    ["13", "12"],
    "older readback must not overwrite the latest list",
  );
  assert.equal(controller.getSnapshot().selectedId, "13");

  const staleRefresh = controller.refreshReports();
  assert.equal(api.listCalls.length, 4);
  controller.beginConfirm();
  const third = controller.confirmCreate();
  api.createCalls[2].request.resolve({ results: [{ task_id: "5", status: "existing", report_id: "13" }] });
  await flush();
  assert.equal(api.listCalls.length, 5, "newer readback starts while refresh is pending");
  api.listCalls[4].resolve({
    reports: [
      { ...TASK_SUMMARY, id: "13" },
      { ...TASK_SUMMARY, id: "12" },
    ],
  });
  await third;
  await flush();

  api.listCalls[3].reject(new Error("stale refresh failed"));
  await staleRefresh;
  await flush();
  assert.deepEqual(
    controller.getSnapshot().reports.map((item) => item.id),
    ["13", "12"],
    "stale refresh failure must not overwrite the newest list",
  );
  assert.equal(controller.getSnapshot().error, "");
  assert.equal(controller.getSnapshot().refreshing, false);
});

// ---- Judge（P3-3）：启动异步分析 + 提案采纳/忽略 ----

const JUDGE_PAYLOAD = {
  model: "deepseek-chat",
  generated_at: "2026-12-14T03:00:00Z",
  evidence_bytes: 12345,
  root_causes: [{ id: "rc-1", summary: "s", detail: "d", evidence: ["intent:12", "tool:nmap"] }],
  kb_proposals: [{ id: "kb-1", name: "n", category: "web", kind: "technique", content: "c" }],
  skill_proposals: [{ id: "skill-1", skill_name: "sk", section: "第二步", patch: "p", patch_summary: "ps" }],
  strategy_proposals: [{ id: "strategy-1", key: "attitude_strategy", value: "hard_first", reason: "r" }],
  rejected_fields: ["posture"],
};

function judgedReport(id, judge = {}) {
  return report(id, {
    judge: { status: "none", error: "", updated_at: null, payload: null, decisions: {}, ...judge },
  });
}

function judgeHarness() {
  const api = {
    gets: [],
    patches: [],
    starts: [],
    adopts: [],
    ignores: [],
    getReport(id) {
      const request = deferred();
      api.gets.push({ id, request });
      return request.promise;
    },
    patchRecommendation(id, key, patch) {
      const request = deferred();
      api.patches.push({ id, key, patch, request });
      return request.promise;
    },
    startJudge(id) {
      const request = deferred();
      api.starts.push({ id, request });
      return request.promise;
    },
    adoptProposal(id, proposalId) {
      const request = deferred();
      api.adopts.push({ id, proposalId, request });
      return request.promise;
    },
    ignoreProposal(id, proposalId) {
      const request = deferred();
      api.ignores.push({ id, proposalId, request });
      return request.promise;
    },
  };
  return api;
}

function statusError(message, status) {
  const error = new Error(message);
  error.status = status;
  return error;
}

test("judge start posts once, then rereads the report and keeps the queued status", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7"));
  await flush();
  assert.equal(controller.getSnapshot().judging, false);

  const pending = controller.startJudge();
  assert.equal(api.starts.length, 1);
  assert.equal(api.starts[0].id, "7");
  assert.equal(controller.getSnapshot().busyKey, JUDGE_BUSY_KEY);
  assert.equal(controller.getSnapshot().judging, true);

  await controller.startJudge();
  assert.equal(api.starts.length, 1, "double click while the start is in flight must not resubmit");

  api.starts[0].request.resolve({ ok: true, judge_status: "queued" });
  await flush();
  assert.equal(api.gets.length, 2, "a successful start rereads the same report");

  api.gets[1].request.resolve(judgedReport("7", { status: "queued" }));
  await pending;
  await flush();

  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judging, false);
  assert.equal(controller.getSnapshot().judgeError, "");
  assert.equal(controller.getSnapshot().report.judge.status, "queued");
});

test("judge start is not resubmitted while queued or running and reports why", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7", { status: "running" }));
  await flush();

  await controller.startJudge();
  assert.equal(api.starts.length, 0, "a running judge must not be started again");
  assert.match(controller.getSnapshot().judgeError, /已在运行/);
  assert.equal(controller.getSnapshot().busyKey, "");
});

test("judge start conflicts (409) and missing LLM (503) surface the server message without reloading", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7"));
  await flush();

  const conflict = controller.startJudge();
  api.starts[0].request.reject(statusError("该复盘已在运行", 409));
  await conflict;
  await flush();
  assert.match(controller.getSnapshot().judgeError, /已在运行/);
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judging, false);
  assert.equal(api.gets.length, 1, "a rejected start must not trigger a reload");

  const unavailable = controller.startJudge();
  api.starts[1].request.reject(statusError("未配置可用 LLM", 503));
  await unavailable;
  await flush();
  assert.match(controller.getSnapshot().judgeError, /未配置可用 LLM/);
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judging, false);
  assert.equal(api.gets.length, 1);
});

test("adopting a proposal posts once, rereads the report, and shows the recorded decision", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7", { status: "done", payload: JUDGE_PAYLOAD }));
  await flush();

  const pending = controller.adoptProposal("kb-1");
  assert.equal(api.adopts.length, 1);
  assert.equal(api.adopts[0].proposalId, "kb-1");
  assert.equal(controller.getSnapshot().busyKey, proposalBusyKey("kb-1"));
  assert.notEqual(proposalBusyKey("kb-1"), JUDGE_BUSY_KEY);

  const decision = { state: "adopted", at: "2026-12-14T03:01:00Z", result: { kind: "kb", node_id: "judge-12-1", status: "draft" } };
  api.adopts[0].request.resolve({ ok: true, decision });
  await flush();
  assert.equal(api.gets.length, 2, "a successful decision rereads the whole report");

  api.gets[1].request.resolve(
    judgedReport("7", { status: "done", payload: JUDGE_PAYLOAD, decisions: { "kb-1": decision } }),
  );
  await pending;
  await flush();

  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judgeError, "");
  assert.equal(controller.getSnapshot().report.judge.decisions["kb-1"].state, "adopted");
});

test("ignoring a proposal records the ignored decision on the reread report", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7", { status: "done", payload: JUDGE_PAYLOAD }));
  await flush();

  const pending = controller.ignoreProposal("skill-1");
  assert.equal(api.ignores.length, 1);
  assert.equal(api.ignores[0].proposalId, "skill-1");
  assert.equal(controller.getSnapshot().busyKey, proposalBusyKey("skill-1"));

  const decision = { state: "ignored", at: "2026-12-14T03:02:00Z" };
  api.ignores[0].request.resolve({ ok: true, decision });
  await flush();
  api.gets[1].request.resolve(
    judgedReport("7", { status: "done", payload: JUDGE_PAYLOAD, decisions: { "skill-1": decision } }),
  );
  await pending;
  await flush();

  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().report.judge.decisions["skill-1"].state, "ignored");
});

test("a duplicate decision rejected by the server (409) surfaces the error and clears busy", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7", { status: "done", payload: JUDGE_PAYLOAD }));
  await flush();

  const pending = controller.adoptProposal("strategy-1");
  api.adopts[0].request.reject(statusError("该提案已处理", 409));
  await pending;
  await flush();

  assert.match(controller.getSnapshot().judgeError, /已处理/);
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judging, false);
  assert.equal(api.gets.length, 1, "a rejected decision must not trigger a reload");
  assert.deepEqual(controller.getSnapshot().report.judge.decisions, {});
});

test("a proposal already decided on the server is not submitted again", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(
    judgedReport("7", {
      status: "done",
      payload: JUDGE_PAYLOAD,
      decisions: { "kb-1": { state: "ignored", at: "2026-12-14T03:02:00Z" } },
    }),
  );
  await flush();

  await controller.adoptProposal("kb-1");
  assert.equal(api.adopts.length, 0, "already decided proposals stay read-only");
  assert.match(controller.getSnapshot().judgeError, /已处理/);
  assert.match(controller.getSnapshot().judgeError, /已忽略/);
  assert.equal(controller.getSnapshot().busyKey, "");
});

test("judge responses landing after switching reports are discarded without reload, busy, or error", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7"));
  await flush();

  const pending = controller.startJudge();
  controller.select("8");
  api.gets[1].request.resolve(judgedReport("8"));
  await flush();

  api.starts[0].request.resolve({ ok: true, judge_status: "queued" });
  await pending;
  await flush();

  assert.equal(api.gets.length, 2, "must not reread the old report after the start resolves");
  assert.equal(controller.getSnapshot().reportId, "8");
  assert.equal(controller.getSnapshot().report.id, "8");
  assert.equal(controller.getSnapshot().busyKey, "");
  assert.equal(controller.getSnapshot().judging, false);
  assert.equal(controller.getSnapshot().judgeError, "");
});

test("an in-flight judge start blocks the recommendation patch instead of sharing its busy key", async () => {
  const api = judgeHarness();
  const controller = createReportController(api, () => undefined);

  controller.select("7");
  api.gets[0].request.resolve(judgedReport("7"));
  await flush();

  const pending = controller.startJudge();
  await controller.updateRecommendation(recommendation(), { adoption_state: "adopted" });
  assert.equal(api.patches.length, 0, "one busy key serializes judge and recommendation actions");

  api.starts[0].request.resolve({ ok: true, judge_status: "queued" });
  await flush();
  api.gets[1].request.resolve(judgedReport("7", { status: "queued" }));
  await pending;
  await flush();
  assert.equal(controller.getSnapshot().busyKey, "");
});
