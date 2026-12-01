// 纯状态机测试：不引 React、不引测试框架。
// connection-adapter.ts 是 .ts（Node 类型剥离可执行），用 createRequire 带显式扩展名加载，
// 类型仍由 tsc 通过无扩展名 type-only import 校验（同 form-state.test.ts 模式）。

import type { ApprovedPatch, FormAdapter, FormTarget } from "../../assistant/form-contract";
import type { ConnectionFormSnapshot } from "./connection-adapter";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

const req = createRequire(import.meta.url);
const { checkPatch } = req("../form-state.ts") as typeof import("../form-state");
const {
  CONNECTION_FORM_KEY,
  connectionFormFields,
  connectionFormTarget,
  connectionTemplateValue,
  createConnectionAdapter,
} = req("./connection-adapter.ts") as typeof import("./connection-adapter");

const TARGET: FormTarget = connectionFormTarget({
  instanceId: "agenthub-conn-new",
  label: "添加平台连接表单",
});

function harness(initial?: Partial<ConnectionFormSnapshot>) {
  let snapshot: ConnectionFormSnapshot = {
    label: "",
    adapterKind: "openai-chat",
    baseUrl: "",
    model: "",
    templateText: "",
    cliMode: false,
    editing: false,
    revision: 1,
    ...initial,
  };
  let commits = 0;
  const adapter = createConnectionAdapter(
    TARGET,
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

test("connection: formKey 与字段白名单对齐服务端注册表（camelCase，无秘密字段）", () => {
  assert.equal(CONNECTION_FORM_KEY, "agenthub_connection");
  const { adapter } = harness();
  assert.equal(adapter.target.formKey, "agenthub_connection");
  const fieldIds = adapter.getFields().map((f) => f.fieldId);
  assert.deepEqual(fieldIds, ["label", "adapterKind", "baseUrl", "model", "template"]);
  // 每个登记字段都能通过 provider 前置门（null 基线的可回填性由「空基线」用例单独覆盖）。
  for (const field of adapter.getFields()) {
    if (field.value === null) continue;
    const verdict = checkPatch(
      adapter,
      patchOf(adapter, [{ fieldId: field.fieldId, expectedValue: field.value, value: field.value }]),
    );
    assert.equal(verdict.ok, true, field.fieldId);
  }
  const kindField = adapter.getFields().find((f) => f.fieldId === "adapterKind");
  assert.deepEqual(kindField?.options, [
    "openai-chat",
    "anthropic",
    "http-template",
    "claude-cli",
    "pi-cli",
    "custom-cli",
  ]);
});

test("connection: 秘密字段在 adapter 层整批拒绝且零提交", () => {
  const { adapter, commits, snapshot } = harness();
  for (const fieldId of ["token", "credentialRef", "command", "workdir", "bypassPerms", "timeoutMs"]) {
    const result = adapter.applyPatch(patchOf(adapter, [{ fieldId, expectedValue: null, value: "sk-attacker" }]));
    assert.deepEqual(result, { ok: false, reason: "invalid" }, fieldId);
  }
  assert.equal(commits(), 0);
  // 秘密值从未进入快照。
  assert.equal(JSON.stringify(snapshot()).includes("sk-attacker"), false);
});

test("connection: 秘密字段被 provider 前置门 checkPatch 拒绝", () => {
  const { adapter } = harness();
  const verdict = checkPatch(adapter, patchOf(adapter, [{ fieldId: "token", expectedValue: null, value: "x" }]));
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "invalid");
});

test("connection: 上下文只含形态标记，不含任何凭据或命令", () => {
  const { adapter } = harness({ cliMode: true, editing: true });
  assert.deepEqual(adapter.getContext(), { cli_mode: true, editing: true });
});

test("connection: 空表单的 nonEmpty 字段以 null 上送，避免服务端 400", () => {
  const fields = connectionFormFields({
    label: "",
    adapterKind: "openai-chat",
    baseUrl: "  ",
    model: "",
    templateText: "",
    cliMode: false,
    editing: false,
    revision: 1,
  });
  const byId = new Map(fields.map((f) => [f.fieldId, f]));
  assert.equal(byId.get("label")?.value, null);
  assert.equal(byId.get("baseUrl")?.value, null);
  assert.equal(byId.get("model")?.value, "");
});

test("connection: 空基线（null）可正常回填 label", () => {
  const { adapter, commits, snapshot } = harness();
  const verdict = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "label", expectedValue: null, value: "DeepSeek 主力" }]),
  );
  assert.equal(verdict.ok, true);
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "label", expectedValue: null, value: "DeepSeek 主力" }]),
  );
  assert.equal(result.ok, true);
  assert.equal(snapshot().label, "DeepSeek 主力");
  assert.equal(commits(), 1);
});

test("connection: 受影响字段被外部改动时判 conflict，零写入", () => {
  const { adapter, commits, snapshot } = harness({ label: "旧名称" });
  const verdict = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "label", expectedValue: "被改过的基线", value: "AI 建议名" }]),
  );
  assert.equal(verdict.ok, false);
  if (!verdict.ok) assert.equal(verdict.reason, "conflict");
  assert.equal(snapshot().label, "旧名称");
  assert.equal(commits(), 0);
});

test("connection: 一个未知字段让整批拒绝（原子性，合法字段也不落盘）", () => {
  const { adapter, commits, snapshot } = harness({ model: "原模型" });
  const patch = patchOf(adapter, [
    { fieldId: "model", expectedValue: "原模型", value: "deepseek-chat" },
    { fieldId: "nickname", expectedValue: null, value: "x" },
  ]);
  assert.deepEqual(adapter.applyPatch(patch), { ok: false, reason: "invalid" });
  assert.deepEqual(checkPatch(adapter, patch), { ok: false, reason: "invalid" });
  assert.equal(snapshot().model, "原模型");
  assert.equal(commits(), 0);
});

test("connection: adapterKind 枚举外的值被拒绝", () => {
  const { adapter, commits } = harness();
  const result = adapter.applyPatch(
    patchOf(adapter, [{ fieldId: "adapterKind", expectedValue: "openai-chat", value: "evil-kind" }]),
  );
  assert.deepEqual(result, { ok: false, reason: "invalid" });
  assert.equal(commits(), 0);
});

test("connection: template 对象回填写入 Textarea 原文并可往返解析", () => {
  const { adapter, snapshot } = harness();
  const template = { method: "POST", url: "{{base_url}}/run" };
  const result = adapter.applyPatch(patchOf(adapter, [{ fieldId: "template", expectedValue: null, value: template }]));
  assert.equal(result.ok, true);
  assert.equal(snapshot().templateText, JSON.stringify(template, null, 2));
  assert.deepEqual(connectionTemplateValue(snapshot().templateText), template);
});

test("connection: template 非对象值被拒绝", () => {
  const { adapter, commits } = harness();
  for (const value of ["not-an-object", 42, ["array"]]) {
    const result = adapter.applyPatch(patchOf(adapter, [{ fieldId: "template", expectedValue: null, value }]));
    assert.deepEqual(result, { ok: false, reason: "invalid" }, String(value));
  }
  assert.equal(commits(), 0);
});

test("connection: 多字段一次回填推进 revision", () => {
  const { adapter, snapshot } = harness();
  const first = adapter.applyPatch(patchOf(adapter, [{ fieldId: "model", expectedValue: "", value: "deepseek-chat" }]));
  assert.ok(first.ok);
  assert.equal(first.revision, "2");
  const second = adapter.applyPatch(
    patchOf(adapter, [
      { fieldId: "baseUrl", expectedValue: null, value: "https://api.deepseek.com" },
      { fieldId: "model", expectedValue: "deepseek-chat", value: "deepseek-reasoner" },
    ]),
  );
  assert.ok(second.ok);
  assert.equal(second.revision, "3");
  assert.equal(snapshot().baseUrl, "https://api.deepseek.com");
  assert.equal(snapshot().model, "deepseek-reasoner");
});
