import {
  detailErrorState,
  detailResultState,
  groupSteps,
  messageBody,
  messageDetailItems,
  messageDetailTargets,
  thinkingLength,
  thinkingMarker,
} from "./transcript-display.ts";
import assert from "node:assert/strict";
import test from "node:test";

const act = (seq, kind = "text", extra = {}) => ({
  seq,
  kind,
  worker: "planner",
  ts: `2026-12-14T00:00:${String(seq).padStart(2, "0")}Z`,
  summary: `s${seq}`,
  ...extra,
});

test("consecutive same-name rounds fold into one run but keep every seq and time", () => {
  const groups = groupSteps(
    [
      act(1, "round", { summary: "新一轮" }),
      act(2, "round", { summary: "新一轮" }),
      act(3, "round", { summary: "新一轮" }),
    ],
    false,
  );
  assert.equal(groups.length, 1);
  assert.equal(groups[0].type, "round");
  assert.equal(groups[0].label, "新一轮");
  assert.deepEqual(
    groups[0].steps.map((s) => s.seq),
    [1, 2, 3],
  );
  assert.deepEqual(
    groups[0].steps.map((s) => s.ts),
    ["2026-12-14T00:00:01Z", "2026-12-14T00:00:02Z", "2026-12-14T00:00:03Z"],
  );
});

test("same-name rounds separated by another row stay independent", () => {
  const groups = groupSteps(
    [
      act(1, "round", { summary: "新一轮" }),
      act(2, "text", { summary: "新一轮" }),
      act(3, "round", { summary: "新一轮" }),
    ],
    false,
  );
  assert.deepEqual(
    groups.map((g) => g.type),
    ["round", "msg", "round"],
  );
});

test("different labels or agents are not folded together", () => {
  const byLabel = groupSteps(
    [act(1, "round", { summary: "侦察" }), act(2, "round", { summary: "利用" }), act(3, "round", { summary: "侦察" })],
    false,
  );
  assert.deepEqual(
    byLabel.map((g) => g.label),
    ["侦察", "利用", "侦察"],
  );

  const byWorker = groupSteps(
    [act(1, "round", { summary: "新一轮" }), act(2, "round", { summary: "新一轮", worker: "work#1" })],
    false,
  );
  assert.equal(byWorker.length, 2);
});

test("tool use and result still bind by id after grouping moved", () => {
  const groups = groupSteps(
    [
      act(1, "tool_use", { tool: "Bash", tool_use_id: "t1" }),
      act(2, "tool_result", { tool: "Bash", tool_use_id: "t1" }),
    ],
    false,
  );
  assert.equal(groups.length, 1);
  assert.equal(groups[0].type, "tool");
  assert.equal(groups[0].use.seq, 1);
  assert.equal(groups[0].result.seq, 2);
});

test("thinking displays only a length marker, never its summary or body", () => {
  const thinking = act(1, "thinking", { summary: "私有摘要文本", detail: "私有推理正文" });
  assert.equal(thinkingLength(thinking), 6);
  assert.equal(thinkingMarker(thinking), "推理 · 6 字符");
  assert.equal(thinkingMarker(act(2, "thinking", { summary: "私有摘要" })), "推理 · 长度未知");

  const body = messageBody([thinking, act(2, "text", { summary: "可见说明" })]);
  assert.ok(body.includes("可见说明"));
  assert.ok(!body.includes("私有"));

  assert.equal(messageBody([thinking]), "推理 · 6 字符");
  assert.ok(!messageBody([thinking]).includes("私有"));
});

test("thinking steps are never detail fetch targets", () => {
  const targets = messageDetailTargets([act(1, "thinking", { detail: "私有" }), act(2, "text")]);
  assert.deepEqual(
    targets.map((s) => s.seq),
    [2],
  );
});

test("thinking detail rows carry length only", () => {
  const items = messageDetailItems([act(1, "thinking", { summary: "摘要", detail: "私有推理正文" })], {});
  assert.deepEqual(items, [{ kind: "thinking", seq: 1, label: "推理", length: 6 }]);
  assert.equal("text" in items[0], false);
});

test("message details report failures per step and keep the loaded sibling", () => {
  const items = messageDetailItems([act(2, "text", { summary: "摘要二" }), act(3, "result", { summary: "摘要三" })], {
    2: detailErrorState(new Error("网络错误")),
    3: detailResultState("完整正文", "摘要三"),
  });
  assert.deepEqual(items[0], {
    kind: "step",
    seq: 2,
    label: "说明",
    state: { status: "failed", message: "详情加载失败" },
  });
  assert.deepEqual(items[1].state, { status: "loaded", text: "完整正文" });
});

test("denied details leave no cached text to show", () => {
  const denied = detailErrorState(Object.assign(new Error("无权限"), { status: 403 }));
  assert.deepEqual(denied, { status: "denied", message: "无权限查看详情" });

  const [item] = messageDetailItems([act(4, "text")], { 4: denied });
  assert.equal(item.state.status, "denied");
  assert.equal("text" in item.state, false);

  assert.equal(detailErrorState(new Error("forbidden")).status, "denied");
  assert.equal(detailErrorState(Object.assign(new Error("boom"), { status: 500 })).status, "failed");
});

test("an empty stored detail is labelled summary-only", () => {
  assert.deepEqual(detailResultState("", "仅摘要"), { status: "summary", text: "仅摘要" });
  assert.deepEqual(detailResultState("正文", "仅摘要"), { status: "loaded", text: "正文" });
});

test("round labels never merge across session boundaries", () => {
  const a = { seq: 1, summary: "same", kind: "round", worker: "mainagent" };
  for (const patch of [{ main_seg: 2 }, { intent_id: "other" }, { source_task_id: "2" }]) {
    assert.equal(groupSteps([a, { ...a, seq: 2, ...patch }], false).length, 2);
  }
});
