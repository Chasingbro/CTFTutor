// 纯状态机测试：不引 React、不引测试框架，`node src/components/ctf/challenge-create-state.test.ts` 即可跑。
// challenge-create-state.ts 是 .ts（Node 类型剥离可执行），这里用 createRequire 带显式扩展名加载，
// 类型仍由 tsc 通过下面这条 type-only import 校验。

import type { CreateState } from "./challenge-create-state";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const req = createRequire(import.meta.url);
const {
  applyDefaultConnection,
  challengeCreateInitial,
  challengeCreateReducer,
  canEnterStep,
  emptyChallengeDraftInput,
} = req("./challenge-create-state.ts") as typeof import("./challenge-create-state");

// —— 计划书 Task 6 的验收样例 ——
const initial: CreateState = {
  step: 2,
  revision: 4,
  previewRevision: 4,
  input: { ...emptyChallengeDraftInput(), name: "示例题" },
  connectionId: 3,
  connectionExplicitlySelected: false,
  taskId: null,
  dispatchError: "",
};

const edited = challengeCreateReducer(initial, { type: "edit", patch: { name: "修改后" } });
assert.equal(edited.previewRevision, null);
assert.equal(edited.input.name, "修改后");
assert.equal(edited.step, 2);

const saved = challengeCreateReducer(edited, { type: "saved", taskId: "42" });
assert.equal(saved.taskId, "42");
assert.equal(saved.step, 3);

const failed = challengeCreateReducer(saved, { type: "dispatchFailed", error: "unavailable" });
assert.equal(failed.taskId, "42");
assert.equal(failed.step, 3);
assert.equal(failed.dispatchError, "unavailable");

const withDefault = applyDefaultConnection(challengeCreateInitial(), 7, [7, 8]);
assert.equal(withDefault.connectionId, 7);
assert.equal(applyDefaultConnection(withDefault, 8, [7, 8]).connectionId, 7, "默认应用后不覆盖显式选择");
assert.equal(applyDefaultConnection(challengeCreateInitial(), null, [7]).connectionId, null);
assert.equal(applyDefaultConnection(challengeCreateInitial(), 9, [7]).connectionId, null, "不可用默认不应用");
const unassigned = challengeCreateReducer(challengeCreateInitial(), { type: "selectConnection", id: null });
assert.equal(applyDefaultConnection(unassigned, 7, [7]).connectionId, null, "不指派后不再自动应用默认");

// —— canEnterStep 的闸门 ——
assert.equal(canEnterStep(initial, 2), true);
assert.equal(canEnterStep(edited, 2), false, "编辑后预览作废，不能停在预览步");
assert.equal(canEnterStep(saved, 3), true);
assert.equal(canEnterStep({ ...saved, taskId: null }, 3), false, "未保存题目不能进入指派步");
assert.equal(canEnterStep(initial, 0), true);
assert.equal(canEnterStep(initial, 1), true);

// —— step 动作按闸门执行，越级一律原样返回 ——
assert.equal(challengeCreateReducer(edited, { type: "step", step: 2 }).step, 2, "无预览时 step(2) 被忽略");
assert.equal(
  challengeCreateReducer({ ...initial, previewRevision: 4, taskId: null }, { type: "step", step: 3 }).step,
  2,
  "未保存题目时 step(3) 被忽略",
);
const backToOne = challengeCreateReducer(initial, { type: "step", step: 1 });
assert.equal(backToOne.step, 1);
assert.equal(backToOne.input.name, "示例题", "上一步不清表单");

// —— 换智能体同样让预览失效 ——
const switched = challengeCreateReducer(initial, { type: "selectConnection", id: 5 });
assert.equal(switched.connectionId, 5);
assert.equal(switched.previewRevision, null);

// —— 过期预览不认 ——
const stalePreview = challengeCreateReducer(initial, { type: "previewOk", revision: 3 });
assert.equal(stalePreview.previewRevision, 4);
const freshPreview = challengeCreateReducer({ ...initial, revision: 5 }, { type: "previewOk", revision: 5 });
assert.equal(freshPreview.previewRevision, 5);

// —— load 从草稿恢复，已建题的草稿直接落在第 4 步 ——
const loaded = challengeCreateReducer(challengeCreateInitial(), {
  type: "load",
  draft: {
    id: "d1",
    owner_id: 1,
    input: { ...emptyChallengeDraftInput(), name: "草稿题" },
    revision: 7,
    connection_id: 2,
    task_id: null,
    created_at: "2026-11-16T00:00:00Z",
    updated_at: "2026-11-16T00:00:00Z",
  },
});
assert.equal(loaded.step, 0);
assert.equal(loaded.revision, 7);
assert.equal(loaded.connectionId, 2);
assert.equal(loaded.input.name, "草稿题");
assert.equal(loaded.previewRevision, null);
const loadedUnassigned = challengeCreateReducer(unassigned, {
  type: "load",
  draft: {
    id: "d1",
    owner_id: 1,
    input: unassigned.input,
    revision: 8,
    connection_id: null,
    task_id: null,
    created_at: "2026-11-16T00:00:00Z",
    updated_at: "2026-11-16T00:00:00Z",
  },
});
assert.equal(applyDefaultConnection(loadedUnassigned, 7, [7]).connectionId, null, "重载未指派草稿不应用默认");

const loadedCommitted = challengeCreateReducer(loaded, {
  type: "load",
  draft: {
    id: "d1",
    owner_id: 1,
    input: loaded.input,
    revision: 8,
    connection_id: 2,
    task_id: 42,
    created_at: "2026-11-16T00:00:00Z",
    updated_at: "2026-11-16T00:00:00Z",
  },
});
assert.equal(loadedCommitted.step, 3);
assert.equal(loadedCommitted.taskId, "42");

// —— dispatchOk 只清错误，不动已固定的 taskId ——
const recovered = challengeCreateReducer(failed, { type: "dispatchOk" });
assert.equal(recovered.dispatchError, "");
assert.equal(recovered.taskId, "42");

// —— reset 回到空白初始态 ——
const reset = challengeCreateReducer(loadedCommitted, { type: "reset" });
assert.equal(reset.step, 0);
assert.equal(reset.revision, 0);
assert.equal(reset.taskId, null);
assert.equal(reset.input.name, "");

console.log("challenge-create-state: ok");
