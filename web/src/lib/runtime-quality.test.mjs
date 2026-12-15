import { assessLifecycle, buildRuntimeQuality } from "./runtime-quality.mjs";
import assert from "node:assert/strict";
import test from "node:test";

const at = (seq) => `2026-12-01T00:00:${String(seq).padStart(2, "0")}Z`;

const result = (seq, isError, extra = {}) => ({
  task_id: "task-a",
  session_id: "session-a",
  seq,
  ts: at(seq),
  kind: "result",
  is_error: isError,
  ...extra,
});

// A：非错×4、错误、非错、错误×7、非错、错误×2。
function fixtureA() {
  const flags = [false, false, false, false, true, false, true, true, true, true, true, true, true, false, true, true];
  return flags.map((isError, index) => result(index + 1, isError));
}

// B：16 条结果中仅 1 条错误。
function fixtureB() {
  return Array.from({ length: 16 }, (_, index) => result(index + 1, index === 7));
}

function assertConserved(output) {
  const { total, non_error, error, canceled, unknown } = output.results;
  assert.equal(non_error + error + canceled + unknown, total);
}

test("S1 夹具 A 的结果分布、最长连续错误与连续段可复算", () => {
  const output = buildRuntimeQuality(fixtureA(), { coverage: "complete" });
  assert.equal(output.version, 1);
  assert.equal(output.scope, "session");
  assert.equal(output.coverage, "complete");
  assert.deepEqual(output.results, { total: 16, non_error: 6, error: 10, canceled: 0, unknown: 0 });
  assert.equal(output.longest_error_streak, 7);
  assert.deepEqual(output.error_streaks, [
    { session_id: "session-a", start_seq: 5, end_seq: 5, count: 1 },
    { session_id: "session-a", start_seq: 7, end_seq: 13, count: 7 },
    { session_id: "session-a", start_seq: 15, end_seq: 16, count: 2 },
  ]);
  assert.equal(output.classified_errors, null);
  assert.equal(output.distinct, 16);
  assert.equal(output.duplicates, 0);
  assert.equal(output.conflicts, 0);
  assert.equal(output.invalid, 0);
  assert.deepEqual(output.limitations, ["reason_missing", "transport_not_recorded"]);
  assert.equal(output.interval_ms.length, 15);
  assert.ok(output.interval_ms.every((ms) => ms === 1000));
  assertConserved(output);
});

test("S1 夹具 B 只有一个错误结果", () => {
  const output = buildRuntimeQuality(fixtureB(), { coverage: "complete" });
  assert.deepEqual(output.results, { total: 16, non_error: 15, error: 1, canceled: 0, unknown: 0 });
  assert.equal(output.longest_error_streak, 1);
  assert.deepEqual(output.error_streaks, [{ session_id: "session-a", start_seq: 8, end_seq: 8, count: 1 }]);
  assert.equal(output.classified_errors, null);
  assert.deepEqual(output.limitations, ["reason_missing", "transport_not_recorded"]);
  assertConserved(output);
});

test("S1 跨任务相同序号不合并", () => {
  const output = buildRuntimeQuality([
    result(1, true),
    result(1, true, { task_id: "task-b", session_id: "session-b" }),
  ]);
  assert.equal(output.distinct, 2);
  assert.deepEqual(output.results, { total: 2, non_error: 0, error: 2, canceled: 0, unknown: 0 });
  assert.equal(output.longest_error_streak, 1);
  assert.deepEqual(output.error_streaks, [
    { session_id: "session-a", start_seq: 1, end_seq: 1, count: 1 },
    { session_id: "session-b", start_seq: 1, end_seq: 1, count: 1 },
  ]);
});

test("S1 相同 seq 重放和乱序不改变统计", () => {
  const ordered = fixtureA();
  const replayed = [...ordered, ordered[4], ordered[4], ordered[8]];
  const deduped = buildRuntimeQuality(replayed);
  assert.equal(deduped.duplicates, 3);
  assert.equal(deduped.distinct, 16);
  assert.deepEqual(deduped.results, { total: 16, non_error: 6, error: 10, canceled: 0, unknown: 0 });
  assert.equal(deduped.longest_error_streak, 7);

  const shuffled = buildRuntimeQuality([...ordered].reverse(), { coverage: "complete" });
  assert.deepEqual(shuffled.results, deduped.results);
  assert.deepEqual(shuffled.error_streaks, deduped.error_streaks);
  assert.deepEqual(shuffled.interval_ms, deduped.interval_ms);
  assert.equal(shuffled.longest_error_streak, 7);
});

test("S1 同键冲突归未知并单列，不按最后写入覆盖", () => {
  const output = buildRuntimeQuality([result(1, true), result(1, false)]);
  assert.equal(output.distinct, 1);
  assert.equal(output.duplicates, 0);
  assert.equal(output.conflicts, 1);
  assert.deepEqual(output.results, { total: 1, non_error: 0, error: 0, canceled: 0, unknown: 1 });
  assert.equal(output.longest_error_streak, 0);
  assert.deepEqual(output.error_streaks, []);
  assert.ok(output.limitations.includes("identity_conflict"));
  assertConserved(output);
});

test("S1 缺身份事件计入缺口且不参与精确统计", () => {
  const output = buildRuntimeQuality([
    { session_id: "session-a", seq: 1, kind: "result", is_error: true },
    { task_id: "task-a", kind: "result", is_error: true },
    { task_id: "task-a", seq: "2", kind: "result", is_error: true },
    result(3, true),
  ]);
  assert.equal(output.invalid, 3);
  assert.equal(output.distinct, 1);
  assert.deepEqual(output.results, { total: 1, non_error: 0, error: 1, canceled: 0, unknown: 0 });
  assert.ok(output.limitations.includes("identity_missing"));
  assertConserved(output);
});

test("S1 取消优先于错误，互相矛盾的取消标记归未知", () => {
  const output = buildRuntimeQuality([
    result(1, true),
    result(2, false, { canceled: true }),
    result(3, true, { reason: "canceled" }),
    result(4, false, { canceled: false, reason: "canceled" }),
  ]);
  assert.deepEqual(output.results, { total: 4, non_error: 0, error: 1, canceled: 2, unknown: 1 });
  assert.equal(output.longest_error_streak, 1);
  assert.deepEqual(output.error_streaks, [{ session_id: "session-a", start_seq: 1, end_seq: 1, count: 1 }]);
  assertConserved(output);
});

test("S1 取消事件终止连续错误段", () => {
  const output = buildRuntimeQuality([result(1, true), result(2, true, { canceled: true }), result(3, true)]);
  assert.deepEqual(output.error_streaks, [
    { session_id: "session-a", start_seq: 1, end_seq: 1, count: 1 },
    { session_id: "session-a", start_seq: 3, end_seq: 3, count: 1 },
  ]);
});

test("S1 非结果事件不打断连续错误段", () => {
  const output = buildRuntimeQuality([
    result(1, true),
    { task_id: "task-a", session_id: "session-a", seq: 2, ts: at(2), kind: "thinking" },
    result(3, true),
    { task_id: "task-a", session_id: "session-a", seq: 4, ts: at(4), kind: "tool_use" },
    result(5, true),
  ]);
  assert.deepEqual(output.results, { total: 3, non_error: 0, error: 3, canceled: 0, unknown: 0 });
  assert.equal(output.longest_error_streak, 3);
  assert.deepEqual(output.error_streaks, [{ session_id: "session-a", start_seq: 1, end_seq: 5, count: 3 }]);
});

test("S1 明确记录缺口终止连续段", () => {
  const output = buildRuntimeQuality([
    result(1, true),
    { task_id: "task-a", session_id: "session-a", seq: 2, ts: at(2), kind: "thinking", gap_before: true },
    result(3, true),
    result(4, true),
  ]);
  assert.equal(output.longest_error_streak, 2);
  assert.deepEqual(output.error_streaks, [
    { session_id: "session-a", start_seq: 1, end_seq: 1, count: 1 },
    { session_id: "session-a", start_seq: 3, end_seq: 4, count: 2 },
  ]);
  assert.ok(output.limitations.includes("record_gap"));
});

test("S1 跨会话不折叠连续错误段", () => {
  const output = buildRuntimeQuality([result(1, true), result(2, true, { session_id: "session-b" }), result(3, true)]);
  assert.equal(output.longest_error_streak, 1);
  assert.deepEqual(output.error_streaks, [
    { session_id: "session-a", start_seq: 1, end_seq: 1, count: 1 },
    { session_id: "session-b", start_seq: 2, end_seq: 2, count: 1 },
    { session_id: "session-a", start_seq: 3, end_seq: 3, count: 1 },
  ]);
});

test("S1 间隔按毫秒计算，缺口/倒序/缺时间留空", () => {
  const output = buildRuntimeQuality([
    result(1, true, { ts: "2026-12-01T00:00:00Z" }),
    result(2, true, { ts: "2026-12-01T00:03:00Z" }),
    result(3, true, { ts: "" }),
    result(4, true, { ts: "2026-12-01T00:10:00Z" }),
  ]);
  assert.deepEqual(output.interval_ms, [180000]);
});

test("S1 相邻 round 与结果事件也进入描述性间隔", () => {
  const output = buildRuntimeQuality([
    result(1, true, { ts: "2026-12-01T00:00:00Z" }),
    { task_id: "task-a", session_id: "session-a", seq: 2, ts: "2026-12-01T00:00:10Z", kind: "round" },
    result(3, true, { ts: "2026-12-01T00:03:00Z" }),
  ]);
  assert.deepEqual(output.interval_ms, [10000, 170000]);
});

test("S1 倒序时间不产生负间隔", () => {
  const output = buildRuntimeQuality([
    result(1, true, { ts: "2026-12-01T00:10:00Z" }),
    result(2, true, { ts: "2026-12-01T00:09:00Z" }),
    result(3, true, { ts: "2026-12-01T00:11:00Z" }),
  ]);
  assert.deepEqual(output.interval_ms, [120000]);
  assert.ok(output.interval_ms.every((ms) => ms > 0));
});

test("S1 缺口两侧与跨会话不计算间隔", () => {
  const gap = buildRuntimeQuality([
    result(1, true, { ts: "2026-12-01T00:00:00Z" }),
    result(2, true, { ts: "2026-12-01T00:03:00Z", gap_before: true }),
  ]);
  assert.deepEqual(gap.interval_ms, []);

  const crossSession = buildRuntimeQuality([
    result(1, true, { ts: "2026-12-01T00:00:00Z" }),
    result(2, true, { ts: "2026-12-01T00:03:00Z", session_id: "session-b" }),
  ]);
  assert.deepEqual(crossSession.interval_ms, []);
});

test("S1 只按白名单原因码归因错误", () => {
  const explicit = buildRuntimeQuality([
    result(1, true, { reason: "timeout" }),
    result(2, true, { reason: "output_incomplete" }),
  ]);
  assert.equal(explicit.results.error, 2);
  assert.equal(explicit.classified_errors, 2);
  assert.deepEqual(explicit.limitations, ["transport_not_recorded"]);

  const unknownCause = buildRuntimeQuality([result(1, true, { reason: "unknown" })]);
  assert.equal(unknownCause.classified_errors, 0);
  assert.ok(unknownCause.limitations.includes("reason_missing"));

  const absent = buildRuntimeQuality([result(1, true)]);
  assert.equal(absent.classified_errors, null);
  assert.ok(absent.limitations.includes("reason_missing"));

  const inferred = buildRuntimeQuality([result(1, true, { reason: "timeout_after_180s" })]);
  assert.equal(inferred.classified_errors, null);
  assert.ok(inferred.limitations.includes("reason_missing"));
});

test("S1 选项只接受白名单值", () => {
  const accepted = buildRuntimeQuality([], {
    scope: "attempt",
    coverage: "partial",
    lifecycle: "consistent",
    message_integrity: { measured: 3, total: 4 },
  });
  assert.equal(accepted.scope, "attempt");
  assert.equal(accepted.coverage, "partial");
  assert.equal(accepted.lifecycle, "consistent");
  assert.deepEqual(accepted.message_integrity, { measured: 3, total: 4 });
  assert.deepEqual(accepted.limitations, ["window_incomplete", "transport_not_recorded"]);

  const rejected = buildRuntimeQuality([], {
    scope: "bogus",
    coverage: "bogus",
    lifecycle: "bogus",
    message_integrity: -1,
  });
  assert.equal(rejected.scope, "session");
  assert.equal(rejected.coverage, "unknown");
  assert.equal(rejected.lifecycle, "insufficient");
  assert.equal(rejected.message_integrity, null);
});

test("S1 未提供事件时零值与缺口可区分", () => {
  const output = buildRuntimeQuality(null);
  assert.equal(output.results.total, 0);
  assert.equal(output.classified_errors, 0);
  assert.equal(output.longest_error_streak, 0);
  assert.deepEqual(output.error_streaks, []);
  assert.deepEqual(output.interval_ms, []);
  assert.ok(output.limitations.includes("events_missing"));
  assertConserved(output);
});

const LIFECYCLE_STATES = ["consistent", "inconsistent", "insufficient", "not_applicable"];
const LIFECYCLE_REASONS = new Set([
  "inputs_missing",
  "not_required",
  "requirement_unknown",
  "history_incomplete",
  "time_unparseable",
  "end_before_start",
  "first_run_missing",
  "completed_at_missing",
  "run_unknown",
  "status_missing",
]);

function lifecycle(extra = {}) {
  return {
    status: "created",
    paused: false,
    first_run_at: null,
    completed_at: null,
    requires_start: true,
    requires_end: true,
    has_run: false,
    history_complete: true,
    ...extra,
  };
}

function assertLifecycle(output) {
  assert.ok(LIFECYCLE_STATES.includes(output.state), output.state);
  assert.ok(Array.isArray(output.reasons));
  assert.deepEqual(Object.keys(output).sort(), ["reasons", "state"]);
  for (const reason of output.reasons) assert.ok(LIFECYCLE_REASONS.has(reason), reason);
}

test("S2 输入缺失与不适用分开表达", () => {
  const missing = assessLifecycle(null);
  assert.deepEqual(missing, { state: "insufficient", reasons: ["inputs_missing"] });
  assertLifecycle(missing);

  const notRequired = assessLifecycle(lifecycle({ requires_start: false, requires_end: false }));
  assert.deepEqual(notRequired, { state: "not_applicable", reasons: ["not_required"] });
  assertLifecycle(notRequired);
});

test("S2 必填声明缺失时证据不足", () => {
  const output = assessLifecycle({
    status: "created",
    paused: false,
    has_run: false,
    history_complete: true,
  });
  assert.deepEqual(output, { state: "insufficient", reasons: ["requirement_unknown"] });
  assertLifecycle(output);
});

test("S2 从未开始、准备中、运行中与暂停均可区分", () => {
  const neverStarted = assessLifecycle(lifecycle());
  assert.deepEqual(neverStarted, { state: "consistent", reasons: [] });
  assertLifecycle(neverStarted);

  const preparing = assessLifecycle(lifecycle({ status: "created", paused: false }));
  assert.deepEqual(preparing, { state: "consistent", reasons: [] });

  const running = assessLifecycle(
    lifecycle({ status: "running", has_run: true, first_run_at: "2026-12-01T00:00:00Z" }),
  );
  assert.deepEqual(running, { state: "consistent", reasons: [] });

  const paused = assessLifecycle(
    lifecycle({ status: "created", paused: true, has_run: true, first_run_at: "2026-12-01T00:00:00Z" }),
  );
  assert.deepEqual(paused, { state: "consistent", reasons: [] });
  assert.ok(!("paused" in paused));
});

test("S2 正常结束与结束早于开始", () => {
  const completed = assessLifecycle(
    lifecycle({
      status: "completed",
      has_run: true,
      first_run_at: "2026-12-01T00:00:00Z",
      completed_at: "2026-12-01T01:00:00Z",
    }),
  );
  assert.deepEqual(completed, { state: "consistent", reasons: [] });

  const reversed = assessLifecycle(
    lifecycle({
      status: "completed",
      has_run: true,
      first_run_at: "2026-12-01T01:00:00Z",
      completed_at: "2026-12-01T00:00:00Z",
    }),
  );
  assert.deepEqual(reversed, { state: "inconsistent", reasons: ["end_before_start"] });
  assertLifecycle(reversed);
});

test("S2 必填且记录齐全时缺结束时间才是矛盾", () => {
  const missingEnd = assessLifecycle(
    lifecycle({ status: "completed", has_run: true, first_run_at: "2026-12-01T00:00:00Z" }),
  );
  assert.deepEqual(missingEnd, { state: "inconsistent", reasons: ["completed_at_missing"] });
  assertLifecycle(missingEnd);

  const missingStart = assessLifecycle(lifecycle({ status: "running", has_run: true }));
  assert.deepEqual(missingStart, { state: "inconsistent", reasons: ["first_run_missing"] });
  assertLifecycle(missingStart);
});

test("S2 历史模式缺字段、缺时间与缺状态归证据不足", () => {
  const historical = assessLifecycle(
    lifecycle({
      status: "completed",
      has_run: true,
      first_run_at: "2026-12-01T00:00:00Z",
      completed_at: "2026-12-01T01:00:00Z",
      history_complete: false,
    }),
  );
  assert.deepEqual(historical, { state: "insufficient", reasons: ["history_incomplete"] });

  const unparseable = assessLifecycle(
    lifecycle({
      status: "completed",
      has_run: true,
      first_run_at: "not-a-date",
      completed_at: "2026-12-01T01:00:00Z",
    }),
  );
  assert.deepEqual(unparseable, { state: "insufficient", reasons: ["time_unparseable"] });

  const missingStatus = assessLifecycle(
    lifecycle({
      status: undefined,
      has_run: true,
      first_run_at: "2026-12-01T00:00:00Z",
      completed_at: "2026-12-01T01:00:00Z",
    }),
  );
  assert.deepEqual(missingStatus, { state: "insufficient", reasons: ["status_missing"] });
});

test("S2 运行证据未知与明确的矛盾分开处理", () => {
  const unknownRun = assessLifecycle(
    lifecycle({ status: "running", has_run: undefined, first_run_at: "2026-12-01T00:00:00Z" }),
  );
  assert.deepEqual(unknownRun, { state: "insufficient", reasons: ["run_unknown"] });

  const conflictWins = assessLifecycle(
    lifecycle({
      status: "completed",
      has_run: true,
      first_run_at: "2026-12-01T01:00:00Z",
      completed_at: "2026-12-01T00:00:00Z",
      history_complete: false,
    }),
  );
  assert.deepEqual(conflictWins, { state: "inconsistent", reasons: ["end_before_start"] });
});

test("S2 不需要的边界字段不制造矛盾，未知字段不外泄", () => {
  const startOnly = assessLifecycle(
    lifecycle({
      status: "completed",
      requires_end: false,
      has_run: true,
      first_run_at: "2026-12-01T00:00:00Z",
    }),
  );
  assert.deepEqual(startOnly, { state: "consistent", reasons: [] });

  const endOnly = assessLifecycle(
    lifecycle({
      status: "completed",
      requires_start: false,
      has_run: true,
      completed_at: "2026-12-01T01:00:00Z",
    }),
  );
  assert.deepEqual(endOnly, { state: "consistent", reasons: [] });

  const extraFields = assessLifecycle(lifecycle({ secret: "must-not-leak", reason: "timeout" }));
  assert.deepEqual(extraFields, { state: "consistent", reasons: [] });
  assertLifecycle(extraFields);
});

test("S2 暂停与缺失首次运行时间不推断已运行 0 秒", () => {
  const output = assessLifecycle(
    lifecycle({ status: "created", paused: true, has_run: true, first_run_at: null, history_complete: false }),
  );
  assert.deepEqual(output, { state: "insufficient", reasons: ["history_incomplete"] });
  assert.ok(!("duration_ms" in output));
});

test("S2 暂停标记不覆盖原始状态的终止判断", () => {
  const output = assessLifecycle(
    lifecycle({
      status: "completed",
      paused: true,
      has_run: true,
      first_run_at: "2026-12-01T00:00:00Z",
    }),
  );
  assert.deepEqual(output, { state: "inconsistent", reasons: ["completed_at_missing"] });
});
