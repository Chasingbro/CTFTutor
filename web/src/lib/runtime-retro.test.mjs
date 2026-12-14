import {
  adoptionResetsVerification,
  adoptionStateLabel,
  batchLimitError,
  bulkStatusLabel,
  bulkSummaryText,
  collectReportIds,
  coverageNotice,
  eligibilityReasonLabel,
  eligibilityReasonMessage,
  evidenceCategoryLabel,
  evidenceKey,
  evidencePointLabel,
  evidenceStateLabel,
  isStaleRetroRequest,
  judgeProposalDecision,
  judgeRejectedFieldsNotice,
  judgeShouldPoll,
  judgeStatusLabel,
  kbProposalKindLabel,
  normalizeRuntimeRetroCoverage,
  partitionEligible,
  proposalDecisionLabel,
  RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE,
  RUNTIME_RETRO_JUDGE_POLL_INTERVAL_MS,
  strategyKeyLabel,
  strategyValueLabel,
  summarizeBulkResults,
  verificationStateLabel,
} from "./runtime-retro.ts";
import { recommendationPatchError } from "./runtime-retro-controllers.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("eligibility reasons map paused/terminal to actionable copy and keep blockers explicit", () => {
  assert.equal(eligibilityReasonLabel("paused"), "已暂停");
  assert.equal(eligibilityReasonLabel("terminal"), "已结束");
  assert.equal(eligibilityReasonLabel("running"), "运行中");
  assert.equal(eligibilityReasonLabel("not_found"), "未找到");
  assert.equal(eligibilityReasonLabel("surprise"), "未知原因");

  assert.match(eligibilityReasonMessage("paused"), /暂停/);
  assert.match(eligibilityReasonMessage("terminal"), /结束/);
  assert.match(eligibilityReasonMessage("running"), /运行中/);
  assert.match(eligibilityReasonMessage("not_found"), /不存在/);
});

test("partitionEligible keeps task ids as decimal strings and preserves blocked reasons", () => {
  const { eligibleTaskIds, blocked } = partitionEligible([
    { task_id: 12, eligible: true, reason: "paused" },
    { task_id: "9", eligible: false, reason: "running" },
    { task_id: 7, eligible: true, reason: "terminal" },
  ]);
  assert.deepEqual(eligibleTaskIds, ["12", "7"]);
  assert.deepEqual(
    blocked.map((item) => [String(item.task_id), item.reason]),
    [["9", "running"]],
  );
});

test("batch limit accepts 1-25 tasks and rejects empty or oversized selections", () => {
  assert.equal(batchLimitError([]), "至少选择一道题目");
  assert.equal(batchLimitError(["1"]), "");
  assert.equal(batchLimitError(Array.from({ length: 25 }, (_, i) => String(i + 1))), "");
  assert.match(batchLimitError(Array.from({ length: 26 }, (_, i) => String(i + 1))), /25/);
});

test("bulk results summarize partial success without rolling back other tasks", () => {
  const results = [
    { task_id: "1", status: "created", report_id: "101" },
    { task_id: "2", status: "existing", report_id: "102" },
    { task_id: "3", status: "ineligible" },
    { task_id: "4", status: "not_found" },
    { task_id: "5", status: "failed" },
  ];
  const summary = summarizeBulkResults(results);
  assert.deepEqual(summary, { total: 5, created: 1, existing: 1, skipped: 2, failed: 1 });
  assert.match(bulkSummaryText(results), /创建 1/);
  assert.match(bulkSummaryText(results), /失败 1/);
  assert.deepEqual(collectReportIds(results), ["101", "102"]);

  assert.equal(bulkStatusLabel("created"), "已创建");
  assert.equal(bulkStatusLabel("existing"), "已存在");
  assert.equal(bulkStatusLabel("ineligible"), "资格不足");
  assert.equal(bulkStatusLabel("not_found"), "未找到");
  assert.equal(bulkStatusLabel("failed"), "失败（可重试）");
});

test("recommendation PATCH updates exactly one state and requires adoption before verification", () => {
  const pending = {
    key: "risk-1",
    title: "t",
    action: "a",
    verification: "v",
    adoption_state: "pending",
    verification_state: "unverified",
  };
  assert.match(recommendationPatchError(pending, {}), /一项/);
  assert.match(
    recommendationPatchError(pending, { adoption_state: "adopted", verification_state: "verified" }),
    /一项/,
  );
  assert.match(recommendationPatchError(pending, { verification_state: "verified" }), /采纳/);
  assert.equal(recommendationPatchError(pending, { adoption_state: "adopted" }), "");
  assert.match(recommendationPatchError(pending, { adoption_state: "bogus" }), /采纳状态/);
  assert.match(recommendationPatchError(pending, { verification_state: "bogus" }), /验证状态/);

  const adopted = { ...pending, adoption_state: "adopted" };
  assert.equal(recommendationPatchError(adopted, { verification_state: "verified" }), "");
  assert.equal(recommendationPatchError(adopted, { verification_state: "failed" }), "");
  assert.equal(recommendationPatchError(adopted, { adoption_state: "rejected" }), "");
});

test("adoption and verification are displayed as separate states", () => {
  assert.equal(adoptionStateLabel("pending"), "待采纳");
  assert.equal(adoptionStateLabel("adopted"), "已采纳");
  assert.equal(adoptionStateLabel("rejected"), "已驳回");
  assert.equal(verificationStateLabel("unverified"), "未验证");
  assert.equal(verificationStateLabel("verified"), "验证通过");
  assert.equal(verificationStateLabel("failed"), "验证失败");
  assert.equal(adoptionResetsVerification("rejected"), true);
  assert.equal(adoptionResetsVerification("pending"), true);
  assert.equal(adoptionResetsVerification("adopted"), false);
  assert.equal(evidenceStateLabel("available"), "有证据条目");
  assert.equal(evidenceStateLabel("insufficient"), "证据不足");
});

test("stale responses are dropped after the active request or task changes", () => {
  assert.equal(isStaleRetroRequest(1, 2), true);
  assert.equal(isStaleRetroRequest(2, 2), false);
});

test("evidence identity prefers evidence_id and never turns a missing event into a point", () => {
  const withEvent = { event_id: "12", category: "tool_error", count: 2 };
  assert.equal(evidencePointLabel(withEvent), "事件 #12");
  assert.equal(evidenceKey(withEvent, 0), "event-12");
  assert.equal(evidenceCategoryLabel(withEvent), "tool_error");

  const noRawEvent = { event_id: null, evidence_id: "cat-7", category: "tool_error", count: 3 };
  assert.equal(evidencePointLabel(noRawEvent), "无原始事件");
  assert.equal(evidenceKey(noRawEvent, 0), "evidence-cat-7");
  assert.match(evidenceCategoryLabel(noRawEvent), /分类 #cat-7/);

  const legacy = { category: "runtime_warning", count: 1 };
  assert.equal(evidencePointLabel(legacy), "无原始事件");
  assert.equal(evidenceKey(legacy, 2), "category-runtime_warning-2");
  assert.match(RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE, /最近观察窗口/);
  assert.match(RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE, /不是历史累计/);
});

test("coverage missing or unrecognized is unknown, and complete only means the window was not truncated", () => {
  assert.equal(normalizeRuntimeRetroCoverage(undefined), "unknown");
  assert.equal(normalizeRuntimeRetroCoverage(null), "unknown");
  assert.equal(normalizeRuntimeRetroCoverage("surprise"), "unknown");
  assert.equal(normalizeRuntimeRetroCoverage("partial"), "partial");
  assert.equal(normalizeRuntimeRetroCoverage("complete"), "complete");

  const unknown = coverageNotice("unknown");
  assert.equal(unknown.tone, "warning");
  assert.equal(unknown.text, "覆盖未知；以下仅为历史观测，不能据此判断当前任务");

  const partial = coverageNotice("partial");
  assert.equal(partial.tone, "warning");
  assert.match(partial.text, /有界窗口/);
  assert.match(partial.text, /不完整/);

  const complete = coverageNotice("complete");
  assert.equal(complete.tone, "info");
  assert.match(complete.text, /未截断/);
  assert.match(complete.text, /不代表/);
  assert.match(complete.text, /全部历史/);
});

test("judge polling only runs while queued or running", () => {
  assert.equal(judgeShouldPoll("queued"), true);
  assert.equal(judgeShouldPoll("running"), true);
  assert.equal(judgeShouldPoll("done"), false);
  assert.equal(judgeShouldPoll("failed"), false);
  assert.equal(judgeShouldPoll("none"), false);
  assert.equal(judgeShouldPoll("surprise"), false);
  assert.equal(RUNTIME_RETRO_JUDGE_POLL_INTERVAL_MS, 3000);
});

test("judge status and proposal labels never invent meaning for unknown values", () => {
  assert.equal(judgeStatusLabel("none"), "未启动");
  assert.equal(judgeStatusLabel("queued"), "排队中");
  assert.equal(judgeStatusLabel("running"), "生成中");
  assert.equal(judgeStatusLabel("done"), "已完成");
  assert.equal(judgeStatusLabel("failed"), "生成失败");
  assert.match(judgeStatusLabel("weird"), /未知状态（weird）/);
  assert.match(judgeStatusLabel(""), /未知/);

  assert.equal(proposalDecisionLabel("adopted"), "已采纳");
  assert.equal(proposalDecisionLabel("ignored"), "已忽略");
  assert.match(proposalDecisionLabel("pending"), /未知状态（pending）/);

  assert.equal(kbProposalKindLabel("technique"), "技巧");
  assert.equal(kbProposalKindLabel("heuristic"), "启发式");
  assert.equal(kbProposalKindLabel("future-kind"), "future-kind");
});

test("strategy proposals render keys and values readably, including booleans and numbers", () => {
  assert.equal(strategyKeyLabel("attitude_strategy"), "出题顺序策略");
  assert.equal(strategyKeyLabel("scout_first"), "先侦察");
  assert.equal(strategyKeyLabel("unknown_key"), "unknown_key");
  assert.equal(strategyValueLabel("hard_first"), "先难后易");
  assert.equal(strategyValueLabel("remote_offline"), "远程离线");
  assert.equal(strategyValueLabel(true), "开启");
  assert.equal(strategyValueLabel(false), "关闭");
  assert.equal(strategyValueLabel(2), "2");
  assert.equal(strategyValueLabel("future_value"), "future_value");
});

test("judgeProposalDecision returns null until the server records a decision", () => {
  assert.equal(judgeProposalDecision(undefined, "kb-1"), null);
  assert.equal(judgeProposalDecision({ status: "done" }, "kb-1"), null);
  const judge = {
    status: "done",
    decisions: { "kb-1": { state: "adopted", at: "2026-12-14T03:01:00Z", result: { kind: "kb", node_id: "judge-12-1" } } },
  };
  assert.equal(judgeProposalDecision(judge, "kb-1").state, "adopted");
  assert.equal(judgeProposalDecision(judge, "kb-2"), null);
});

test("rejected fields produce one explicit notice only when the list is non-empty", () => {
  assert.equal(judgeRejectedFieldsNotice(undefined), "");
  assert.equal(judgeRejectedFieldsNotice([]), "");
  assert.equal(judgeRejectedFieldsNotice(["posture"]), "模型输出了被拒绝的键（posture），已丢弃。");
  assert.match(judgeRejectedFieldsNotice(["posture", "max_continuations"]), /posture、max_continuations/);
});
