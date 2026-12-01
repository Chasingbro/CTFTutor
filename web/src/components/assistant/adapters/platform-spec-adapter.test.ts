// 平台适配 spec Adapter 的纯状态测试：不引 React、不引测试框架。
// platform-spec-adapter.ts 是 .ts（Node 类型剥离可执行），用 createRequire 带显式扩展名加载，
// 类型仍由 tsc 通过无扩展名 type-only import 校验（同 form-state.test.ts 模式）。

import type { ApprovedPatch, FieldValue, FormAdapter } from "../../assistant/form-contract";
import type { PlatformSpecEditable, PlatformSpecSnapshot } from "./platform-spec-adapter";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

const req = createRequire(import.meta.url);
const {
  PLATFORM_SPEC_FORM_KEY,
  PLATFORM_OP_CAPABILITIES,
  createPlatformSpecAdapter,
  platformSpecFormFields,
  platformSpecFormTarget,
} = req("./platform-spec-adapter.ts") as typeof import("./platform-spec-adapter");

function baseEditable(overrides: Partial<PlatformSpecEditable> = {}): PlatformSpecEditable {
  return {
    id: null,
    kind: "custom",
    key: "",
    label: "",
    provenance: "custom",
    base_url: "",
    authMode: "bearer",
    header: "",
    prefix: "",
    creds: [{ name: "api_token", label: "API Token", secret: true }],
    ops: { list_collections: null, list_challenges: null, challenge_detail: null, submit_flag: null },
    attachmentsMode: "none",
    attachmentsEvidence: "",
    ...overrides,
  };
}

function makeAdapter(initial: PlatformSpecEditable) {
  let state: PlatformSpecSnapshot = { editable: initial, revision: 0, recordId: "adapter-new" };
  const commits: PlatformSpecSnapshot[] = [];
  const adapter: FormAdapter = createPlatformSpecAdapter(
    platformSpecFormTarget({
      pageKey: "ctf-platform-adapters",
      instanceId: "adapter-new",
      label: "新建适配器",
      route: "/ctf/platform",
    }),
    () => state,
    (next) => {
      state = next;
      commits.push(next);
    },
  );
  return { adapter, commits, current: () => state };
}

function patchOf(adapter: FormAdapter, fields: { fieldId: string; value: FieldValue }[]): ApprovedPatch {
  return {
    proposalId: "proposal-1",
    target: adapter.target,
    expectedRevision: adapter.getRevision(),
    fields: fields.map((f) => ({ fieldId: f.fieldId, expectedValue: null, value: f.value })),
  };
}

function fieldBy(adapter: FormAdapter, fieldId: string) {
  const found = adapter.getFields().find((f) => f.fieldId === fieldId);
  assert.ok(found, `缺少字段 ${fieldId}`);
  return found;
}

test("target 使用 platform_adapter_spec 并保留稳定身份", () => {
  const { adapter } = makeAdapter(baseEditable());
  assert.equal(adapter.target.formKey, PLATFORM_SPEC_FORM_KEY);
  assert.equal(adapter.target.formKey, "platform_adapter_spec");
  assert.equal(adapter.target.instanceId, "adapter-new");
});

test("空白草稿导出稳定路径：空 key/label 仍导出，method 默认 GET，附件 none 不导出 mode", () => {
  const { adapter } = makeAdapter(baseEditable());
  const ids = adapter.getFields().map((f) => f.fieldId);

  for (const required of [
    "key",
    "label",
    "provenance",
    "base_url",
    "auth.mode",
    "auth.header",
    "auth.prefix",
    "auth.credential_fields",
    "capabilities.list_collections.method",
    "capabilities.list_collections.url",
    "capabilities.list_collections.extract",
    "capabilities.submit_flag.url",
    "evidence",
  ]) {
    assert.ok(ids.includes(required), `缺少稳定路径 ${required}`);
  }

  assert.equal(fieldBy(adapter, "key").value, "");
  assert.equal(fieldBy(adapter, "label").value, "");
  assert.equal(fieldBy(adapter, "capabilities.list_challenges.method").value, "GET");
  assert.equal(fieldBy(adapter, "capabilities.list_challenges.extract").value, null);
  assert.deepEqual(fieldBy(adapter, "evidence").value, {});
  // 附件不支持时不导出 mode（后端枚举不含 none）。
  assert.ok(!ids.includes("capabilities.attachments.mode"));
});

test("credential_fields 只导出 schema 声明，绝不导出具体值键", () => {
  const editable = baseEditable({
    creds: [{ name: "api_token", label: "API Token", secret: true, required_when: "auth.mode=bearer" }],
  });
  const { adapter } = makeAdapter(editable);
  const decls = fieldBy(adapter, "auth.credential_fields").value as FieldValue[];
  assert.equal(decls.length, 1);
  const decl = decls[0] as { [key: string]: FieldValue };
  assert.deepEqual(new Set(Object.keys(decl)), new Set(["name", "label", "secret", "required_when"]));
  assert.equal(decl.name, "api_token");
  assert.equal(decl.secret, true);
  assert.equal("value" in decl, false);
});

test("启用的能力与附件正确导出 url/extract/mode 与 evidence", () => {
  const editable = baseEditable({
    ops: {
      list_collections: null,
      list_challenges: {
        method: "POST",
        url: "{{base_url}}/api/challenges",
        extract: '{"items":"$.data"}',
        evidence: "文档原文：POST /api/challenges",
      },
      challenge_detail: null,
      submit_flag: null,
    },
    attachmentsMode: "direct_url",
    attachmentsEvidence: "文档原文：附件直链下载",
  });
  const { adapter } = makeAdapter(editable);

  assert.equal(fieldBy(adapter, "capabilities.list_challenges.method").value, "POST");
  assert.equal(fieldBy(adapter, "capabilities.list_challenges.url").value, "{{base_url}}/api/challenges");
  assert.deepEqual(fieldBy(adapter, "capabilities.list_challenges.extract").value, { items: "$.data" });
  assert.equal(fieldBy(adapter, "capabilities.attachments.mode").value, "direct_url");
  assert.deepEqual(fieldBy(adapter, "evidence").value, {
    list_challenges: "文档原文：POST /api/challenges",
    attachments: "文档原文：附件直链下载",
  });
});

test("getContext 只含非秘密上下文与计数", () => {
  const editable = baseEditable({
    id: 7,
    kind: "custom",
    ops: {
      list_collections: null,
      list_challenges: { method: "GET", url: "{{base_url}}/api/challenges", extract: "", evidence: "" },
      challenge_detail: null,
      submit_flag: null,
    },
  });
  const { adapter } = makeAdapter(editable);
  const context = adapter.getContext();
  assert.equal(context.adapter_kind, "custom");
  assert.equal(context.adapter_id, 7);
  assert.deepEqual(context.enabled_capabilities, ["list_challenges"]);
  assert.equal(context.credential_field_count, 1);
  const serialized = JSON.stringify(context).toLowerCase();
  for (const banned of ["sk-", "ghp_", "bearer ", "password", "api_key", "token:"]) {
    assert.equal(serialized.includes(banned), false, `context 泄漏疑似凭据片段 ${banned}`);
  }
});

test("applyPatch 回填 spec 叶子并推进 revision，且只改本地草稿", () => {
  const { adapter, commits, current } = makeAdapter(baseEditable());
  const result = adapter.applyPatch(
    patchOf(adapter, [
      { fieldId: "key", value: "my-ctfd" },
      { fieldId: "label", value: "自建 CTFd" },
      { fieldId: "base_url", value: "http://127.0.0.1:8000" },
      { fieldId: "auth.mode", value: "custom-header" },
      { fieldId: "auth.header", value: "X-Api-Key" },
    ]),
  );
  assert.deepEqual(result, { ok: true, revision: "1" });
  assert.equal(commits.length, 1);
  const editable = current().editable;
  assert.equal(editable.key, "my-ctfd");
  assert.equal(editable.label, "自建 CTFd");
  assert.equal(editable.base_url, "http://127.0.0.1:8000");
  assert.equal(editable.authMode, "custom-header");
  assert.equal(editable.header, "X-Api-Key");
  assert.equal(adapter.getRevision(), "1");
});

test("applyPatch 对禁用的能力写 url 会自动启用该能力", () => {
  const { adapter, current } = makeAdapter(baseEditable());
  const result = adapter.applyPatch(
    patchOf(adapter, [
      { fieldId: "capabilities.list_challenges.method", value: "GET" },
      { fieldId: "capabilities.list_challenges.url", value: "{{base_url}}/api/challenges" },
      { fieldId: "capabilities.list_challenges.extract", value: { items: "$.data" } },
    ]),
  );
  assert.equal(result.ok, true);
  const op = current().editable.ops.list_challenges;
  assert.ok(op);
  assert.equal(op?.method, "GET");
  assert.equal(op?.url, "{{base_url}}/api/challenges");
  assert.deepEqual(JSON.parse(op?.extract ?? "null"), { items: "$.data" });
});

test("applyPatch 接受凭据 schema 声明，拒绝任何具体凭据值键", () => {
  const { adapter, commits, current } = makeAdapter(baseEditable());

  const ok = adapter.applyPatch(
    patchOf(adapter, [
      {
        fieldId: "auth.credential_fields",
        value: [{ name: "api_token", label: "API Token", secret: true, required_when: "" }],
      },
    ]),
  );
  assert.equal(ok.ok, true);
  assert.equal(current().editable.creds[0]?.name, "api_token");

  const before = commits.length;
  const bad = adapter.applyPatch(
    patchOf(adapter, [
      { fieldId: "auth.credential_fields", value: [{ name: "api_token", secret: true, value: "sk-live-abc" }] },
    ]),
  );
  assert.deepEqual(bad, { ok: false, reason: "invalid" });
  assert.equal(commits.length, before, "非法凭据值不应产生回填");
});

test("applyPatch 拒绝 JSON Pointer、未知路径与非法枚举/类型", () => {
  const { adapter } = makeAdapter(baseEditable());
  const rejected = [
    "/capabilities/list_challenges/url",
    "#/auth/mode",
    "capabilities.list_challenges.url[0]",
    "capabilities.*.url",
    "auth.credentials",
    "capabilities.list_challenges",
    "capabilities.list_challenges.unknown",
    "pagination.mode",
  ];
  for (const fieldId of rejected) {
    const result = adapter.applyPatch(patchOf(adapter, [{ fieldId, value: "x" }]));
    assert.deepEqual(result, { ok: false, reason: "invalid" }, `应拒绝路径 ${fieldId}`);
  }

  assert.deepEqual(adapter.applyPatch(patchOf(adapter, [{ fieldId: "auth.mode", value: "digest" }])), {
    ok: false,
    reason: "invalid",
  });
  assert.deepEqual(adapter.applyPatch(patchOf(adapter, [{ fieldId: "key", value: 42 }])), {
    ok: false,
    reason: "invalid",
  });
});

test("applyPatch 拒绝证据里未声明的能力键", () => {
  const { adapter } = makeAdapter(baseEditable());
  const result = adapter.applyPatch(patchOf(adapter, [{ fieldId: "evidence", value: { scoreboard: "文档原文" } }]));
  assert.deepEqual(result, { ok: false, reason: "invalid" });
});

test("platformSpecFormFields 与各能力对齐：op 能力集合不含 attachments", () => {
  assert.deepEqual(
    [...PLATFORM_OP_CAPABILITIES],
    ["list_collections", "list_challenges", "challenge_detail", "submit_flag"],
  );
  const fields = platformSpecFormFields(baseEditable());
  for (const field of fields) {
    // 导出字段只允许出现这些「稳定路径」形态，绝不出现裸 auth.token 等。
    assert.equal(/[/~[\]*#\\\s]/.test(field.fieldId), false, `非法路径字符 ${field.fieldId}`);
  }
});
