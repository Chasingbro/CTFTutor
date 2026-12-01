// 纯状态机测试：不引 React、不引测试框架。
// catalog-adapter.ts 是 .ts（Node 类型剥离可执行），用 createRequire 带显式扩展名加载，
// 类型仍由 tsc 通过无扩展名 type-only import 校验（同 form-state.test.ts 模式）。

import type { ApprovedPatch, FormAdapter, FormTarget } from "../../assistant/form-contract";
import type { CatalogFilterSnapshot } from "./catalog-adapter";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

const req = createRequire(import.meta.url);
const { checkPatch } = req("../form-state.ts") as typeof import("../form-state");
const {
  CATALOG_FORM_KEY,
  CATALOG_MAX_CANDIDATE_KEYS,
  catalogFilterFields,
  catalogFilterInstanceId,
  catalogFilterTarget,
  createCatalogFilterAdapter,
} = req("./catalog-adapter.ts") as typeof import("./catalog-adapter");

const CANDIDATES = [
  { id: "ch-1", title: "SQL 注入入门", category: "web", difficulty: "easy" },
  { id: "ch-2", title: "格式化字符串", category: "pwn", difficulty: "medium" },
  { id: "ch-3", title: "RSA 低指数", category: "crypto", difficulty: "hard" },
];

const TARGET: FormTarget = catalogFilterTarget({
  pageKey: "challenge-create",
  instanceId: "platform-challenge-filter",
  label: "平台找题筛选",
  route: "/ctf/challenges/new",
});

function harness(initial?: Partial<CatalogFilterSnapshot>, target: FormTarget = TARGET) {
  let snapshot: CatalogFilterSnapshot = {
    search: "",
    selectedKeys: [],
    candidates: CANDIDATES,
    total: 3,
    page: 1,
    totalPage: 1,
    revision: 1,
    ...initial,
  };
  let commits = 0;
  const adapter = createCatalogFilterAdapter(
    target,
    () => snapshot,
    (next) => {
      snapshot = next;
      commits += 1;
    },
  );
  return { adapter, snapshot: () => snapshot, commits: () => commits };
}

function patchOf(adapter: FormAdapter, fields: ApprovedPatch["fields"]): ApprovedPatch {
  return {
    proposalId: "p1",
    target: adapter.target,
    expectedRevision: adapter.getRevision(),
    fields,
  };
}

test("catalog: formKey 与字段白名单只含 search / candidateKeys", () => {
  assert.equal(CATALOG_FORM_KEY, "platform_challenge_filter");
  const { adapter } = harness();
  assert.equal(adapter.target.formKey, "platform_challenge_filter");
  assert.deepEqual(
    adapter.getFields().map((f) => f.fieldId),
    ["search", "candidateKeys"],
  );
  // category / difficulty / unsolvedOnly 未登记：模型快照里不出现，天然不可提案。
  assert.deepEqual(
    catalogFilterFields(harness().snapshot()).map((f) => f.fieldId),
    ["search", "candidateKeys"],
  );
});

test("catalog: 上下文只含已加载候选的非秘密快照与覆盖范围", () => {
  const { adapter } = harness();
  const context = adapter.getContext();
  assert.equal(context.loaded_count, 3);
  assert.equal(context.total, 3);
  assert.deepEqual(context.total_page, 1);
  const candidates = context.candidates as { [key: string]: unknown }[];
  assert.equal(candidates.length, 3);
  for (const candidate of candidates) {
    assert.deepEqual(Object.keys(candidate).sort(), ["category", "difficulty", "id", "title"]);
  }
  assert.deepEqual(candidates[0], { id: "ch-1", title: "SQL 注入入门", category: "web", difficulty: "easy" });
});

test("catalog: 建议的候选 ID 不是快照成员时整批 invalid 且零提交", () => {
  const { adapter, commits, snapshot } = harness();
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1", "ghost-9"] }]),
  );
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
  assert.deepEqual(snapshot().selectedKeys, []);
});

test("catalog: 秘密字段在 adapter 层与 checkPatch 前置门都被拒绝", () => {
  const { adapter, commits } = harness();
  const patch = patchOf(adapter, [{ fieldId: "token", expectedValue: null, value: "x" }]);
  assert.deepEqual(adapter.applyPatch(patch), { ok: false, reason: "invalid" });
  const verdict = checkPatch(adapter, patch);
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "invalid");
  assert.equal(commits(), 0);
});

test("catalog: 勾选基线不一致判 conflict，零写入", () => {
  const { adapter, commits, snapshot } = harness({ selectedKeys: ["ch-1"] });
  const verdict = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-2"] }]),
  );
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "conflict");
  assert.deepEqual(snapshot().selectedKeys, ["ch-1"]);
  assert.equal(commits(), 0);
});

test("catalog: 同一批里 search 合法但候选越界，整批拒绝（原子性）", () => {
  const { adapter, commits, snapshot } = harness();
  const patch = patchOf(adapter, [
    { fieldId: "search", expectedValue: "", value: "sql" },
    { fieldId: "candidateKeys", expectedValue: [], value: ["not-loaded"] },
  ]);
  assert.deepEqual(adapter.applyPatch(patch), { ok: false, reason: "invalid" });
  assert.equal(snapshot().search, "");
  assert.equal(commits(), 0);
});

test("catalog: 合法提案一次回填 search 与勾选，revision 推进", () => {
  const { adapter, commits, snapshot } = harness();
  const patch = patchOf(adapter, [
    { fieldId: "search", expectedValue: "", value: "sql" },
    { fieldId: "candidateKeys", expectedValue: [], value: ["ch-1", "ch-3"] },
  ]);
  assert.equal(checkPatch(adapter, patch).ok, true);
  const result = adapter.applyPatch(patch);
  assert.ok(result.ok);
  assert.equal(result.revision, "2");
  assert.equal(snapshot().search, "sql");
  assert.deepEqual(snapshot().selectedKeys, ["ch-1", "ch-3"]);
  assert.equal(commits(), 1);
});

test("catalog: candidateKeys 是替换语义的完整勾选集合", () => {
  const { adapter, snapshot } = harness({ selectedKeys: ["ch-1"] });
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: ["ch-1"], value: ["ch-2"] }]),
  );
  assert.ok(result.ok);
  assert.deepEqual(snapshot().selectedKeys, ["ch-2"]);
});

test("catalog: 候选值重复或含空串被拒绝", () => {
  const { adapter, commits } = harness();
  for (const value of [["ch-1", "ch-1"], [""], ["ch-1", ""]]) {
    const result = adapter.applyPatch(patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value }]));
    assert.deepEqual(result, { ok: false, reason: "invalid" }, JSON.stringify(value));
  }
  assert.equal(commits(), 0);
});

test("catalog: 超过服务端 maxItems 上限的候选集合被拒绝", () => {
  const { adapter, commits } = harness();
  const tooMany = Array.from({ length: CATALOG_MAX_CANDIDATE_KEYS + 1 }, (_, i) => `ch-${i}`);
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: tooMany }]),
  );
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
});

test("catalog: 候选值非字符串数组被拒绝", () => {
  const { adapter, commits } = harness();
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1", 42] }]),
  );
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
});

test("catalog: search 非字符串被拒绝", () => {
  const { adapter, commits } = harness();
  const result = adapter.applyPatch(patchOf(adapter, [{ fieldId: "search", expectedValue: "", value: 42 }]));
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
});

test("catalog: 快照为空时任何候选提案都不可应用（只在已加载题中匹配）", () => {
  const { adapter, commits } = harness({ candidates: [], total: 0 });
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1"] }]),
  );
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
  assert.equal(adapter.getContext().loaded_count, 0);
});

// —— SFA-P4-02：实例身份绑定账号/集合/加载世代 ——

function targetFor(accountId: string, ground: string, generation: number): FormTarget {
  return catalogFilterTarget({
    pageKey: "challenge-create",
    instanceId: catalogFilterInstanceId({ accountId, ground, generation }),
    label: "平台找题筛选",
    route: "/ctf/challenges/new",
  });
}

test("catalog: instanceId 绑定账号、集合与加载世代", () => {
  const base = catalogFilterInstanceId({ accountId: "1", ground: "match-1", generation: 3 });
  assert.notEqual(base, catalogFilterInstanceId({ accountId: "2", ground: "match-1", generation: 3 }));
  assert.notEqual(base, catalogFilterInstanceId({ accountId: "1", ground: "match-2", generation: 3 }));
  assert.notEqual(base, catalogFilterInstanceId({ accountId: "1", ground: "match-1", generation: 4 }));
});

test("catalog: 不同账号下相同题目 ID 属于不同实例，跨账号提案被拒", () => {
  const acct1 = harness(undefined, targetFor("1", "", 0));
  const acct2 = harness(undefined, targetFor("2", "", 0));
  // 同一道 ch-1 在两个账号的快照里都存在：身份仍必须区分。
  const patch = patchOf(acct1.adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1"] }]);
  const verdict = checkPatch(acct2.adapter, patch);
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "wrong_target");
  assert.equal(acct2.commits(), 0);
});

test("catalog: 不同集合下相同题目 ID 属于不同实例，跨集合提案被拒", () => {
  const match1 = harness(undefined, targetFor("7", "match-1", 0));
  const match2 = harness(undefined, targetFor("7", "match-2", 0));
  const patch = patchOf(match1.adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1"] }]);
  const verdict = checkPatch(match2.adapter, patch);
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "wrong_target");
  assert.equal(match2.commits(), 0);
});

test("catalog: 重新加载换代后旧实例提案被拒（wrong_target；endInstance 后 closed 兜底）", () => {
  const gen1 = harness(undefined, targetFor("7", "match-1", 1));
  const gen2 = harness(undefined, targetFor("7", "match-1", 2));
  // 换代期间慢响应未回：gen2 已注册且快照同样含 ch-1，但旧实例提案身份不再匹配。
  const stalePatch = patchOf(gen1.adapter, [{ fieldId: "candidateKeys", expectedValue: [], value: ["ch-1"] }]);
  const withoutClosed = checkPatch(gen2.adapter, stalePatch);
  assert.equal(withoutClosed.ok, false);
  if (!withoutClosed.ok) assert.equal(withoutClosed.reason, "wrong_target");
  // 旧实例已 endInstance 进 closedInstanceIds：晚到提案即使撞上新快照成员也被拒。
  const withClosed = checkPatch(gen2.adapter, stalePatch, new Set([gen1.adapter.target.instanceId]));
  assert.equal(withClosed.ok, false);
  if (!withClosed.ok) assert.equal(withClosed.reason, "closed");
  assert.equal(gen2.commits(), 0);
});
