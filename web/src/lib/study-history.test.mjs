import {
  boardKey,
  boardSummaries,
  comparison,
  metrics,
  percent,
  resolveBoard,
  scopeRows,
  timeline,
} from "./study-history.mjs";
import assert from "node:assert/strict";
import test from "node:test";

function record(day, initial = false) {
  const at = (h) => new Date(Date.UTC(2026, 0, day, h)).toISOString();
  const row = { code: "demo-1", known: true, solved: true, final: true, records: 1, included: true, known_ms: 60000 };
  const frame = { at: at(3), source: "platform", competition: "", digest: "set", rows: [row] };
  return {
    task: String(day),
    settings: { board: "board v1", scope: "full" },
    created: at(1),
    frozen_at: at(4),
    frame,
    baseline: { ...frame, at: at(2), rows: [{ ...row, solved: initial }] },
  };
}
test("new, repeated and existing results require distinct evidence", () => {
  const a = record(1),
    b = record(2),
    c = record(3, true);
  assert.deepEqual(
    timeline([b, a, c])[0].map((e) => e.attribution),
    ["历史已解决", "再次解决", "首次解决"],
  );
});
test("missing baseline or missing explicit flag keeps attribution unknown", () => {
  const a = record(1),
    b = record(2);
  a.baseline = null;
  b.baseline.rows[0].known = false;
  assert.deepEqual(
    timeline([a, b])[0].map((e) => e.attribution),
    ["归因未知", "归因未知"],
  );
});
test("explicit names span platforms while versions and unbound sources stay separate", () => {
  const a = record(1),
    b = record(2);
  b.frame.source = "other";
  b.frame.competition = "another";
  b.settings.board = " BOARD  V1 ";
  b.baseline.source = b.frame.source;
  b.baseline.competition = b.frame.competition;
  assert.equal(timeline([a, b]).length, 1);
  assert.equal(timeline([a, b])[0][0].attribution, "再次解决");
  assert.ok(comparison(a, b).includes("来源不同"));
  a.settings.board = b.settings.board = "";
  assert.notEqual(boardKey(a), boardKey(b));
  b.frame.competition = "";
  assert.notEqual(boardKey(a), boardKey(b));
  a.settings.board = "board v1";
  b.frame.source = "platform";
  b.settings.board = "board v2";
  assert.notEqual(boardKey(a), boardKey(b));
  a.settings.board = "candidate:set";
  b.settings.board = "";
  assert.notEqual(boardKey(a), boardKey(b));
  a.settings.board = "";
  assert.equal(timeline([a, b]).length, 2);
  a.frame.competition = b.frame.competition = "same";
  assert.notEqual(boardKey(a), boardKey(b));
  assert.equal(timeline([a, b])[0][0].attribution, "归因未知");
  a.frame.source = b.frame.source = "";
  assert.notEqual(boardKey(a), boardKey(b));
});
test("coverage, denominator and distribution use distinct sources", () => {
  const rows = Array.from({ length: 63 }, (_, i) => ({
    solved: i < 21,
    final: i < 21,
    included: i < 11,
    known_ms: i * 60000,
  }));
  const m = metrics(rows);
  assert.equal(percent(m.solved, m.total), "33.3%");
  assert.equal(percent(m.solved, m.final), "100.0%");
  assert.equal(percent(m.final, m.total), "33.3%");
  assert.equal(percent(0, 0), "—");
  assert.deepEqual(m.distribution, [5, 6, 0, 0, 0]);
  assert.equal(m.mean, 300000);
  assert.equal(metrics([]).mean, null);
});
test("unknown scope and stale selections never silently enter comparisons", () => {
  const a = record(1),
    b = record(2);
  assert.deepEqual(comparison(a, b), []);
  b.settings.scope = "unknown";
  assert.equal(scopeRows(b), null);
  assert.ok(comparison(a, b).includes("统计范围未知"));
  b.settings.scope = "subset";
  b.settings.codes = ["absent"];
  assert.equal(scopeRows(b), null);
  b.settings.codes = ["demo-1"];
  assert.equal(scopeRows(b).length, 1);
  b.baseline.rows[0].solved = true;
  assert.ok(comparison(a, b).includes("起始成绩不同"));
  b.baseline.at = b.frame.at;
  assert.equal(timeline([a, b])[0][0].attribution, "归因未知");
});

test("board summary counts distinct codes including partial sets and empty tasks", () => {
  const a = record(1),
    b = record(2),
    c = record(3);
  b.frame.source = "other";
  b.frame.rows = [
    { code: "DEMO-1", solved: false },
    { code: "demo-2", solved: true },
    { code: "", solved: true },
  ];
  c.frame.rows = [];
  assert.deepEqual(boardSummaries([a, b, c]), [{ key: boardKey(a), name: "board v1", tasks: 3, total: 2, solved: 2 }]);
  c.settings.board = " ";
  assert.equal(boardSummaries([c]).length, 0);
});

test("board field distinguishes new names, existing names and blank input", () => {
  const names = ["TSecBench v1"];
  assert.deepEqual(resolveBoard("  tsecbench   V1 ", names), { name: names[0], existing: true });
  assert.deepEqual(resolveBoard("TSecBench v2", names), { name: "TSecBench v2", existing: false });
  assert.deepEqual(resolveBoard("  ", names), { name: "", existing: false });
});
