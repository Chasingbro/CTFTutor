import assert from "node:assert/strict";
import test from "node:test";

import {
  formatUptime,
  groupSelfCheckServices,
  overallSelfCheckLabel,
  selfCheckStatusLabel,
  selfCheckTone,
} from "./self-check.ts";

test("状态文案与色调抽样", () => {
  assert.equal(selfCheckStatusLabel("not_configured"), "未配置");
  assert.equal(selfCheckStatusLabel("stale"), "心跳超时");
  assert.equal(selfCheckTone("ok"), "ok");
  assert.equal(selfCheckTone("stale"), "warn");
  assert.equal(selfCheckTone("degraded"), "warn");
  assert.equal(selfCheckTone("error"), "danger");
  assert.equal(selfCheckTone("disabled"), "muted");
});

test("uptime 与分组稳定", () => {
  assert.equal(formatUptime(0), "0 秒");
  assert.equal(formatUptime(3661), "1 小时 1 分");
  assert.equal(formatUptime(90061), "1 天 1 小时");
  assert.equal(formatUptime(-5), "0 秒");
  assert.equal(formatUptime(Number.NaN), "未知");
  assert.equal(formatUptime(undefined), "未知");
  const groups = groupSelfCheckServices([
    { key: "db", label: "DB", kind: "dependency", status: "ok" },
    { key: "scheduler", label: "调度", kind: "interval", status: "ok" },
  ]);
  assert.deepEqual(groups.background.map((s) => s.key), ["scheduler"]);
  assert.deepEqual(groups.dependencies.map((s) => s.key), ["db"]);
});

test("分组只做过滤不重建对象", () => {
  const failing = {
    key: "llm",
    label: "LLM",
    kind: "dependency",
    status: "degraded",
    last_failure: "401 invalid api key",
    last_failure_at: "2026-12-04T10:00:00Z",
    failure_count: 0,
  };
  const groups = groupSelfCheckServices([failing]);
  assert.equal(groups.dependencies.length, 1);
  assert.equal(groups.dependencies[0], failing);
  assert.deepEqual(groups.background, []);
});

test("未知 kind 被分组丢弃（记录现状）", () => {
  const groups = groupSelfCheckServices([
    { key: "mystery", label: "未知", kind: "mystery", status: "ok" },
  ]);
  assert.deepEqual(groups.background, []);
  assert.deepEqual(groups.dependencies, []);
});

test("九个后端状态的文案与色调、三种整体状态文案逐项锁定", () => {
  assert.equal(selfCheckStatusLabel("starting"), "启动中");
  assert.equal(selfCheckStatusLabel("ok"), "正常");
  assert.equal(selfCheckStatusLabel("stale"), "心跳超时");
  assert.equal(selfCheckStatusLabel("error"), "错误");
  assert.equal(selfCheckStatusLabel("completed"), "已完成");
  assert.equal(selfCheckStatusLabel("disabled"), "已停用");
  assert.equal(selfCheckStatusLabel("not_started"), "未启动");
  assert.equal(selfCheckStatusLabel("not_configured"), "未配置");
  assert.equal(selfCheckStatusLabel("degraded"), "降级");

  assert.equal(selfCheckTone("starting"), "warn");
  assert.equal(selfCheckTone("ok"), "ok");
  assert.equal(selfCheckTone("stale"), "warn");
  assert.equal(selfCheckTone("error"), "danger");
  assert.equal(selfCheckTone("completed"), "ok");
  assert.equal(selfCheckTone("disabled"), "muted");
  assert.equal(selfCheckTone("not_started"), "muted");
  assert.equal(selfCheckTone("not_configured"), "muted");
  assert.equal(selfCheckTone("degraded"), "warn");

  assert.equal(overallSelfCheckLabel("healthy"), "正常");
  assert.equal(overallSelfCheckLabel("degraded"), "降级");
  assert.equal(overallSelfCheckLabel("blocked"), "阻塞");
  assert.equal(overallSelfCheckLabel(undefined), "未知");
});
