import {
  buildFlagDecisionBody,
  canSubmitFlagDecision,
  describeFlagReviewError,
  describeWriteupLoadError,
  flagReviewStateLabel,
  isPendingFlagReview,
  writeupCopyHint,
} from "./task-flag-review.ts";
import assert from "node:assert/strict";
import test from "node:test";

function review(state) {
  return {
    id: 3,
    state,
    candidate: "flag{abc}",
    source: "probe",
    feedback: "",
    created_at: "2026-12-05T00:00:00Z",
  };
}

test("只有 pending 的复核允许回填", () => {
  assert.equal(isPendingFlagReview(review("pending")), true);
  assert.equal(isPendingFlagReview(review("accepted")), false);
  assert.equal(isPendingFlagReview(review("rejected")), false);
  // 没有复核记录时不能凭空值渲染成待处理。
  assert.equal(isPendingFlagReview(undefined), false);
});

test("打回必须填反馈，通过不需要", () => {
  assert.equal(canSubmitFlagDecision("rejected", "   "), false);
  assert.equal(canSubmitFlagDecision("rejected", "flag 大小写不对"), true);
  assert.equal(canSubmitFlagDecision("accepted", ""), true);
});

test("非法输入不生成提交体，避免空反馈冒充一次打回", () => {
  assert.equal(buildFlagDecisionBody("rejected", "  \n "), null);
  assert.deepEqual(buildFlagDecisionBody("accepted", "  平台已验证 "), {
    decision: "accepted",
    feedback: "平台已验证",
  });
  assert.deepEqual(buildFlagDecisionBody("rejected", " 链子没打通 "), { decision: "rejected", feedback: "链子没打通" });
});

test("409 只提示刷新，不返回可写入的 state", () => {
  const err = Object.assign(new Error("review already handled"), { status: 409 });
  const info = describeFlagReviewError(err);
  assert.equal(info.conflict, true);
  assert.equal(info.status, 409);
  assert.match(info.message, /刷新/);
  assert.equal("state" in info, false);
});

test("非 409 失败保留服务端原文", () => {
  const info = describeFlagReviewError(Object.assign(new Error("network down"), { status: 500 }));
  assert.equal(info.conflict, false);
  assert.equal(info.message, "network down");
});

test("Writeup 不可用时停止轮询并保留服务器原因", () => {
  const info = describeWriteupLoadError(Object.assign(new Error("历史任务不生成报告"), { status: 409 }));
  assert.equal(info.unavailable, true);
  assert.match(info.message, /历史任务不生成报告/);
  assert.doesNotMatch(info.message, /渗透测试/);
});

test("Writeup 临时请求失败仍允许轮询", () => {
  assert.equal(describeWriteupLoadError(new Error("network down")).unavailable, false);
});

test("复制按钮只在正文含候选 flag 时才标「含flag」", () => {
  assert.deepEqual(writeupCopyHint("## CTF Writeup\nflag{abc}", "flag{abc}"), {
    label: "复制 Writeup（含flag）",
    warning: null,
  });
  const missing = writeupCopyHint("## CTF Writeup\n暂无 flag", "flag{abc}");
  assert.equal(missing.label, "复制 Writeup");
  assert.match(missing.warning, /未包含候选 flag/);
  assert.deepEqual(writeupCopyHint("## CTF Writeup", ""), { label: "复制 Writeup", warning: null });
});

test("状态文案三态齐全，未知状态原样返回", () => {
  assert.equal(flagReviewStateLabel("pending"), "待人工验证");
  assert.equal(flagReviewStateLabel("accepted"), "平台已通过");
  assert.equal(flagReviewStateLabel("rejected"), "已打回");
  assert.equal(flagReviewStateLabel("archived"), "archived");
});
