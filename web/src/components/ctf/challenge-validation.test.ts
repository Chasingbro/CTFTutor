// 建题前置校验的纯状态测试：node src/components/ctf/challenge-validation.test.ts
// 规则与 server/challenge_drafts.go 的 validateChallengeDraft 对齐；服务端仍是最终裁决。

import type { ChallengeDraftInput } from "@/lib/types";

import assert from "node:assert/strict";
import { createRequire } from "node:module";

const req = createRequire(import.meta.url);
const { emptyChallengeDraftInput, validateChallengeInput } = req(
  "./challenge-create-state.ts",
) as typeof import("@/components/ctf/challenge-create-state");

function input(overrides: Partial<ChallengeDraftInput> = {}): ChallengeDraftInput {
  return { ...emptyChallengeDraftInput(), name: "示例题", description: "题面", ...overrides };
}

const fields = (issues: { field: string }[]) => issues.map((issue) => issue.field);

// 手填、助手回填都走同一个 input：空名称/空题面在进入下一步前被拦。
assert.deepEqual(fields(validateChallengeInput(input({ name: " " }))), ["name"]);
assert.deepEqual(fields(validateChallengeInput(input({ description: "" }))), ["description"]);
assert.deepEqual(validateChallengeInput(input()), []);

// 地址留空合法：离线附件题不需要靶机。
assert.deepEqual(validateChallengeInput(input({ connection_info: "" })), []);

// coach 不允许自动验证（与服务端 auto_requires_solve 一致）。
assert.deepEqual(fields(validateChallengeInput(input({ mode: "coach", verify_mode: "auto" }))), ["verify_mode"]);
assert.deepEqual(validateChallengeInput(input({ mode: "solve", verify_mode: "auto" })), []);

// checkpoint id 非空且不重复。
const cp = { id: "step-1", title: "取 flag", probe: {} };
assert.deepEqual(fields(validateChallengeInput(input({ checkpoints: [cp, { ...cp }] }))), ["checkpoints"]);
assert.deepEqual(fields(validateChallengeInput(input({ checkpoints: [{ ...cp, id: " " }] }))), ["checkpoints"]);
assert.deepEqual(validateChallengeInput(input({ checkpoints: [cp] })), []);

// 表单里尚未解析成功的 probe 行即使 input 仍保留旧合法对象，也必须拦住。
const issues = validateChallengeInput(input({ checkpoints: [cp] }), [0]);
assert.deepEqual(fields(issues), ["checkpoints"]);
assert.match(issues[0].message, /第 1 个 checkpoint/);

// 多处问题一次报全，顺序稳定：名称、题面在前。
assert.deepEqual(
  fields(validateChallengeInput({ ...emptyChallengeDraftInput(), verify_mode: "auto", mode: "coach" })),
  ["name", "description", "verify_mode"],
);

console.log("challenge-validation: all assertions passed");
