import assert from "node:assert/strict";
import test from "node:test";
import { auditActivity, summarizeAudit } from "./task-system-audit.ts";

const row = { seq: 1, ts: "2026-12-11T12:00:00Z", worker: "work#1", intent_id: "8", kind: "tool_result", tool: "Bash", is_error: true, summary: "Command timed out after 5s", detail: "private output" };

test("audit projects tool failures without copying tool input or output", () => {
  const projected = auditActivity(row);
  assert.equal(projected.summary, "本地工具超时");
  assert.equal(projected.detail, undefined);
  assert.equal(projected.intent_id, "8");
  assert.equal(auditActivity({ ...row, is_error: false }), undefined);
});

test("audit separates approval events and recorded budget limits from normal stops", () => {
  assert.equal(auditActivity({ ...row, kind: "intercept_request" }).summary, "工具调用已拦截（待审批）");
  assert.equal(auditActivity({ ...row, kind: "result", is_error: false, summary: "达到步数上限(MaxTurns)" }).summary, "运行预算耗尽");
  assert.equal(auditActivity({ ...row, kind: "result", summary: "人工停止" }), undefined);
  assert.equal(auditActivity({ ...row, kind: "result", summary: "（运行被中断：用户暂停；停在工具执行阶段，未完成）" }), undefined);
  assert.equal(auditActivity({ ...row, kind: "result", is_error: false, summary: "（达到运行预算上限(max_turns)，已收尾写回事实；本次无文字总结）" }).summary, "运行预算耗尽");
});

test("audit groups repeated failures per session and ignores duplicate sequence numbers", () => {
  const events = [auditActivity(row), auditActivity(row), auditActivity({ ...row, seq: 3 }), auditActivity({ ...row, seq: 4, intent_id: "9" })];
  assert.deepEqual(summarizeAudit(events).map(({ event, count }) => [event.seq, count]), [[3, 2], [4, 1]]);
});

test("audit separates platform governance blocks from hook steering, and flags exit errors", () => {
  const block = auditActivity({ ...row, summary: "【CTFTutor 平台管控·非目标防御】此调用被平台拦截。原因：禁止执行此工具。此操作被禁止。" });
  assert.equal(block.summary, "工具执行错误"); // block reached the summary without the "Blocked by hook:" envelope
  assert.equal(
    auditActivity({ ...row, summary: "Blocked by hook: 【CTFTutor 平台管控·非目标防御】此调用被平台拦截。" }).summary,
    "权限拦截（平台管控）",
  );
  assert.equal(auditActivity({ ...row, summary: "Blocked by hook: 【停滞自反思】检测到你在原地重复相似操作" }).summary, "策略拦截（hook 纠偏）");
  assert.equal(auditActivity({ ...row, summary: "Exit error: exit status 1\nsome output" }).summary, "工具异常退出");
  assert.equal(auditActivity({ ...row, summary: "exit status 7" }).summary, "工具异常退出");
  assert.equal(auditActivity({ ...row, summary: "tool execution interrupted" }).summary, "工具执行被中断");
});

test("audit keeps only actionable system rows and drops benign notices", () => {
  const sys = { ...row, worker: "system", intent_id: undefined, kind: "text", is_error: false };
  assert.equal(auditActivity({ ...sys, summary: "已记录无人评测候选 flag（非阻塞，继续求解其余题目）" }), undefined);
  assert.equal(auditActivity({ ...sys, summary: "已排队：当前没有可运行的 LLM 配置，配置恢复后自动开始" }), undefined);
  assert.equal(auditActivity({ ...sys, kind: "system", summary: "任务还原完成，但部分关联已降级" }).summary, "系统告警");
  assert.equal(auditActivity({ ...sys, is_error: true, summary: "任务结束时未能收尾" }).summary, "运行错误");
});

test("completion blocks are caught whether emitted by system or planner", () => {
  const reason = "候选 flag 待人工平台验证，暂不能标记完成";
  // engine.go:1149 goalless finalize -> worker=system, kind=text, no is_error
  assert.equal(auditActivity({ ...row, worker: "system", kind: "text", is_error: false, summary: reason }).summary, "完成性阻塞");
  // engine.go:1198 planner goal-met gate -> worker=planner, kind=text, no is_error
  assert.equal(auditActivity({ ...row, worker: "planner", kind: "text", is_error: false, summary: reason }).summary, "完成性阻塞");
  assert.equal(auditActivity({ ...row, worker: "planner", kind: "text", summary: "checkpoint 尚未全部通过，任务不能标记完成" }).summary, "完成性阻塞");
  assert.equal(auditActivity({ ...row, worker: "planner", kind: "text", is_error: false, summary: "规划完成" }), undefined);
});

test("synthetic sensitive failure projects to a category without leaking commands, tokens, or flags", () => {
  const sensitive = {
    ...row,
    seq: 9001,
    summary: "Command timed out after 2m0s.",
    detail: "curl -H 'Authorization: Bearer sk-SECRET' http://10.0.0.5/admin --data 'pass=hunter2' => flag{fake_leak}",
    metadata: { llm_transition: { mode: "automatic" } },
    input_tokens: 12,
  };
  const projected = auditActivity(sensitive);
  assert.equal(projected.summary, "本地工具超时");
  assert.equal(projected.detail, undefined);
  const blob = JSON.stringify(projected);
  for (const forbidden of ["SECRET", "hunter2", "flag{", "curl", "Bearer", "10.0.0.5"]) {
    assert.ok(!blob.includes(forbidden), `leaked: ${forbidden}`);
  }
});

test("history and live duplicates collapse to one row and a rebuild yields the same summary", () => {
  const hist = [auditActivity({ ...row, seq: 9001 }), auditActivity({ ...row, seq: 9002 })];
  const live = [auditActivity({ ...row, seq: 9001 }), auditActivity({ ...row, seq: 9003 })];
  assert.deepEqual(summarizeAudit([...hist, ...live]).map(({ event, count }) => [event.seq, count]), [[9003, 3]]);
  assert.deepEqual(summarizeAudit([...live, ...hist]).map(({ event, count }) => [event.seq, count]), [[9003, 3]]);
  assert.equal(summarizeAudit([auditActivity({ ...row, seq: 9101, intent_id: "9" }), auditActivity({ ...row, seq: 9102 })]).length, 2);
});

test("a full history rebuild (fresh load) reproduces the same summary and source fields", () => {
  // Turn 1 live tail: a few frames arrive; then the user refreshes and history is
  // reloaded from scratch. Both must summarize to an identical, fully-projected result.
  const rawLive = [
    { ...row, seq: 7001, summary: "Command timed out after 5s", detail: "private run output" },
    { ...row, seq: 7002, summary: "Exit error: exit status 1\nsecret", intent_id: "9" },
  ];
  const liveSummary = summarizeAudit(rawLive.map(auditActivity));
  // A rebuild pulls the persisted rows again (same identity, raw payloads); the
  // projection must strip detail again and the aggregate must match field-for-field.
  const rawHistory = [
    { ...row, seq: 7001, summary: "Command timed out after 5s", detail: "private run output" },
    { ...row, seq: 7002, summary: "Exit error: exit status 1\nsecret", intent_id: "9" },
  ];
  const rebuiltSummary = summarizeAudit(rawHistory.map(auditActivity));
  assert.deepEqual(rebuiltSummary, liveSummary);
  // The rebuilt event carries the locating identity and category, not raw text.
  const rebuilt = rebuiltSummary.map(({ event }) => event);
  assert.deepEqual(rebuilt.map((e) => [e.seq, e.summary, e.intent_id]), [
    [7001, "本地工具超时", "8"],
    [7002, "工具异常退出", "9"],
  ]);
  for (const e of rebuilt) {
    assert.equal(e.detail, undefined);
    assert.ok(!JSON.stringify(e).includes("private run output"));
    assert.ok(!JSON.stringify(e).includes("secret"));
  }
});
