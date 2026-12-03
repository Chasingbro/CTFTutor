import {
  findLogRecord,
  logFocusResponseApplies,
  recordBelongsToSession,
  resolveLogFocus,
  sessionIdForKey,
} from "./task-log-focus.ts";
import assert from "node:assert/strict";
import test from "node:test";

function activity(seq, extra = {}) {
  return {
    seq,
    worker: "work#2",
    ts: "2026-12-10T00:00:00Z",
    kind: "result",
    summary: `记录 ${seq}`,
    intent_id: "2",
    ...extra,
  };
}

test("日志会话 key 映射到会话列表 id", () => {
  assert.equal(sessionIdForKey("main:0"), "s-main-0");
  assert.equal(sessionIdForKey("main:3"), "s-main-3");
  assert.equal(sessionIdForKey("plan"), "s-planner");
  assert.equal(sessionIdForKey("system"), "s-system");
  assert.equal(sessionIdForKey("intent:12"), "12");
  assert.equal(sessionIdForKey("unknown"), null);
});

test("按会话与 seq 精确匹配，不回退近邻", () => {
  const rows = [activity(5), activity(7)];
  assert.equal(findLogRecord(rows, "intent:2", 7)?.seq, 7);
  assert.equal(findLogRecord(rows, "intent:2", 6), undefined);
  assert.equal(findLogRecord(rows, "intent:3", 7), undefined);
  assert.equal(findLogRecord([activity(7, { worker: "mainagent", intent_id: undefined })], "main:0", 7)?.seq, 7);
  assert.equal(
    findLogRecord([activity(7, { worker: "mainagent", intent_id: undefined, main_seg: 2 })], "main:0", 7),
    undefined,
  );
});

test("会话归属校验拒绝跨会话记录", () => {
  assert.equal(recordBelongsToSession(activity(1), "intent:2"), true);
  assert.equal(recordBelongsToSession(activity(1), "intent:3"), false);
  assert.equal(recordBelongsToSession(activity(1, { worker: "planner", intent_id: undefined }), "plan"), true);
  assert.equal(recordBelongsToSession(activity(1, { worker: "planner", intent_id: undefined }), "intent:2"), false);
  assert.equal(recordBelongsToSession(activity(1, { worker: "system", intent_id: undefined }), "system"), true);
});

test("历史不足时请求更早页，耗尽后明确未找到", () => {
  const page = { items: [activity(5)], hasMore: true, earliestSeq: 5, latestRefreshed: true };
  assert.deepEqual(resolveLogFocus("intent:2", 3, page), { status: "need-older", before: 5 });

  const exhausted = { items: [activity(5)], hasMore: false, earliestSeq: 5, latestRefreshed: true };
  const missing = resolveLogFocus("intent:2", 3, exhausted);
  assert.equal(missing.status, "missing");
  assert.match(missing.message, /未找到对应日志/);

  const found = resolveLogFocus("intent:2", 5, {
    items: [activity(5)],
    hasMore: true,
    earliestSeq: 5,
    latestRefreshed: true,
  });
  assert.equal(found.status, "loaded");
  assert.equal(found.record.seq, 5);
});

test("目标新于已载入最新记录时先刷新 latest，不立刻判未找到", () => {
  const stale = { items: [activity(5)], hasMore: true, earliestSeq: 5, latestRefreshed: false };
  assert.deepEqual(resolveLogFocus("intent:2", 9, stale), { status: "need-latest" });

  // 刷新过 latest 仍没有这条：明确未找到，不退回更早页或近邻记录。
  const refreshed = { ...stale, latestRefreshed: true };
  const missing = resolveLogFocus("intent:2", 9, refreshed);
  assert.equal(missing.status, "missing");
  assert.match(missing.message, /未找到对应日志/);

  // 刷新后新记录已进入 latest 页：正常定位。
  const caught = { items: [activity(5), activity(9)], hasMore: true, earliestSeq: 5, latestRefreshed: true };
  const found = resolveLogFocus("intent:2", 9, caught);
  assert.equal(found.status, "loaded");
  assert.equal(found.record.seq, 9);
});

test("刷新后目标仍早于缓存下界才继续翻更早页", () => {
  const refreshed = { items: [activity(5)], hasMore: true, earliestSeq: 5, latestRefreshed: true };
  assert.deepEqual(resolveLogFocus("intent:2", 3, refreshed), { status: "need-older", before: 5 });
});

test("空缓存先刷新 latest 一次，之后明确未找到", () => {
  const empty = { items: [], hasMore: false, earliestSeq: 0, latestRefreshed: false };
  assert.deepEqual(resolveLogFocus("intent:2", 7, empty), { status: "need-latest" });
  assert.equal(resolveLogFocus("intent:2", 7, { ...empty, latestRefreshed: true }).status, "missing");
});

test("已载入的目标不触发 latest 刷新", () => {
  const page = { items: [activity(5), activity(7)], hasMore: true, earliestSeq: 5, latestRefreshed: false };
  assert.equal(resolveLogFocus("intent:2", 7, page).status, "loaded");
});

test("旧定位请求的响应不落到新定位上", () => {
  const current = { taskId: "7", requestId: 2 };
  assert.equal(logFocusResponseApplies(current, { taskId: "7", requestId: 2 }), true);
  assert.equal(logFocusResponseApplies(current, { taskId: "7", requestId: 1 }), false);
  assert.equal(logFocusResponseApplies(current, { taskId: "8", requestId: 2 }), false);
  assert.equal(logFocusResponseApplies(current, null), false);
});
