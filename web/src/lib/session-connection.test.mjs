import { accountFrame, highestSeq, sessionConnectionPhase, sessionConnectionView } from "./session-connection.ts";
import assert from "node:assert/strict";
import test from "node:test";

const frame = (seq, summary = String(seq)) => ({
  seq,
  kind: "tool_use",
  worker: "work#1",
  ts: "2026-12-14T04:00:00Z",
  summary,
});

test("connection phases advance from history to subscribe, connect and reconnect", () => {
  const base = { historyLoaded: false, subscribed: false, open: false, everOpened: false };
  assert.equal(sessionConnectionPhase(base), "history-loading");
  assert.equal(sessionConnectionPhase({ ...base, historyError: "boom" }), "history-error");
  assert.equal(sessionConnectionPhase({ ...base, historyLoaded: true }), "subscribing");
  assert.equal(sessionConnectionPhase({ ...base, historyLoaded: true, subscribed: true }), "connecting");
  assert.equal(
    sessionConnectionPhase({ ...base, historyLoaded: true, subscribed: true, open: true, everOpened: true }),
    "connected",
  );
  assert.equal(
    sessionConnectionPhase({ ...base, historyLoaded: true, subscribed: true, everOpened: true }),
    "reconnecting",
  );
});

test("connected stays normal without recent activity; activity is a separate fact", () => {
  const connected = sessionConnectionView("connected");
  assert.equal(connected.label, "已连接");
  assert.equal(connected.live, true);
  // No activity argument exists: connected never depends on a 5s activity window.
  assert.match(connected.hint, /无新记录不代表断线/);

  // Paused task + healthy connection can both hold; the view only reports the link.
  assert.equal(sessionConnectionView("reconnecting").tone, "warning");
  assert.equal(sessionConnectionView("history-error").tone, "danger");
  assert.equal(sessionConnectionView("history-loading").tone, "muted");
});

test("same-seq replay does not add unread, distinct seq keeps counting", () => {
  let state = { unread: 0, lastSeq: -1 };
  const next = (seq) => {
    const result = accountFrame({ key: "intent:1", activeKey: "main:0", ...state, incomingSeq: seq });
    state = { unread: result.unread, lastSeq: result.lastSeq };
    return result.isNew;
  };

  assert.equal(next(101), true);
  assert.equal(next(102), true);
  assert.equal(state.unread, 2);

  // Disconnect then replay the same frames: nothing changes.
  assert.equal(next(101), false);
  assert.equal(next(102), false);
  assert.deepEqual(state, { unread: 2, lastSeq: 102 });

  // A seq beyond the watermark is a distinct new record and still counts.
  const replay = accountFrame({
    key: "intent:1",
    activeKey: "main:0",
    unread: state.unread,
    lastSeq: state.lastSeq,
    incomingSeq: 105,
  });
  assert.equal(replay.isNew, true);
  assert.equal(replay.unread, 3);
});

test("the active session stays at zero unread even for new frames", () => {
  const result = accountFrame({
    key: "plan",
    activeKey: "plan",
    unread: 7,
    lastSeq: 10,
    incomingSeq: 11,
  });
  assert.deepEqual(result, { isNew: true, unread: 0, lastSeq: 11 });
});

test("three independent same-summary records stay distinct; a full replay adds none", () => {
  // Same label, different seq → three records, each counted once.
  const frames = [frame(41, "工具执行错误"), frame(42, "工具执行错误"), frame(43, "工具执行错误")];
  let state = { unread: 0, lastSeq: -1 };
  for (const item of frames) {
    const next = accountFrame({ key: "intent:3", activeKey: "main:0", ...state, incomingSeq: item.seq });
    assert.equal(next.isNew, true);
    state = { unread: next.unread, lastSeq: next.lastSeq };
  }
  assert.equal(state.unread, 3);

  // Disconnect + replay the whole window: no row/unread is added again.
  for (const item of frames) {
    const next = accountFrame({ key: "intent:3", activeKey: "main:0", ...state, incomingSeq: item.seq });
    assert.equal(next.isNew, false);
    state = { unread: next.unread, lastSeq: next.lastSeq };
  }
  assert.deepEqual(state, { unread: 3, lastSeq: 43 });
});

test("highestSeq arms replay detection from an ascending history page", () => {
  assert.equal(highestSeq([]), -1);
  assert.equal(highestSeq([frame(3), frame(4), frame(7)]), 7);
  // A live frame at or below the loaded watermark is a replay, not new.
  const watermark = highestSeq([frame(3), frame(7)]);
  assert.equal(
    accountFrame({ key: "plan", activeKey: "worker", unread: 1, lastSeq: watermark, incomingSeq: 7 }).isNew,
    false,
  );
  assert.equal(
    accountFrame({ key: "plan", activeKey: "worker", unread: 1, lastSeq: watermark, incomingSeq: 8 }).isNew,
    true,
  );
});

test("late 102 after 103 counts once without lowering watermark", () => {
  const frame = { key: "plan", activeKey: "main", lastSeq: 103, incomingSeq: 102, unread: 1 };
  const late = accountFrame({ ...frame, seen: false });
  assert.deepEqual(late, { isNew: true, unread: 2, lastSeq: 103 });
  assert.equal(accountFrame({ ...frame, ...late, seen: true }).unread, 2);
});
