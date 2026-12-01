// 纯状态机测试：不引 React、不引测试框架。
// form-state.ts 是 .ts（Node 类型剥离可执行），用 createRequire 带显式扩展名加载，
// 类型仍由 tsc 通过无扩展名 type-only import 校验（同 challenge-create-state.test.ts 模式）。

import type { ApprovedPatch, FieldValue, FormAdapter, FormField, FormTarget } from "./form-contract";
import type { TargetRegistration, UndoSnapshot } from "./form-state";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

const req = createRequire(import.meta.url);
const { buildUndo, checkPatch, isSecretFieldName, selectTarget } = req(
  "./form-state.ts",
) as typeof import("./form-state");

function makeAdapter(
  overrides: Omit<Partial<FormAdapter>, "target"> & { target?: Partial<FormTarget> } = {},
): FormAdapter {
  const fields = overrides.getFields ? undefined : defaultValueFields();
  return {
    target: {
      pageKey: "challenge-edit",
      formKey: "challenge",
      instanceId: "inst-1",
      label: "题目表单",
      route: "/ctf/challenges/1/edit",
      ...overrides.target,
    },
    getContext: overrides.getContext ?? (() => ({})),
    getFields: overrides.getFields ?? (() => fields ?? []),
    getRevision: overrides.getRevision ?? (() => "r1"),
    applyPatch:
      overrides.applyPatch ??
      ((patch) => {
        const result = checkPatch(adapterRef, patch);
        return result;
      }),
  };
  function defaultValueFields(): FormField[] {
    return [
      { fieldId: "name", label: "题名", type: "string", value: "旧题名", required: true },
      {
        fieldId: "difficulty",
        label: "难度",
        type: "enum",
        value: "easy",
        required: true,
        options: ["easy", "medium", "hard"],
      },
      { fieldId: "score", label: "分值", type: "number", value: 100, required: false },
      { fieldId: "tags", label: "标签", type: "array", value: ["web"], required: false },
      { fieldId: "meta.hint", label: "提示", type: "object", value: { text: "", show: false }, required: false },
    ];
  }
}
const adapterRef = makeAdapter();

// platform_adapter_spec 表单（SFA-P4-01 受控例外的宿主）：注册 auth.credential_fields。
function makeSpecAdapter(overrides: { credentialValue?: FieldValue } = {}): FormAdapter {
  return makeAdapter({
    target: {
      pageKey: "adapter-workbench",
      formKey: "platform_adapter_spec",
      instanceId: "spec-1",
      label: "适配器 spec 表单",
      route: "/ctf/platform/adapter-workbench",
    },
    getFields: () => [
      {
        fieldId: "auth.credential_fields",
        label: "所需凭据字段（仅 schema 声明，不含值）",
        type: "array",
        value: overrides.credentialValue ?? [],
        required: false,
      },
    ],
  });
}

const SPEC_DECL: FieldValue = [
  { name: "api_token", label: "API Token", secret: true },
  { name: "csrf_token", label: "CSRF", secret: true, required_when: "auth.mode=cookie-csrf" },
];

function patchOf(
  adapter: FormAdapter,
  fields: ApprovedPatch["fields"],
  overrides: Partial<ApprovedPatch> = {},
): ApprovedPatch {
  return {
    proposalId: "prop-1",
    target: adapter.target,
    expectedRevision: adapter.getRevision(),
    fields,
    ...overrides,
  };
}

// —— 计划书 §3 验收样例：closed / different form 不能接受提案 ——

test("closed instance rejects patch", () => {
  const adapter = makeAdapter();
  const closed = new Set(["inst-1"]);
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "name", expectedValue: "旧题名", value: "新题名" }]),
    closed,
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "closed");
});

test("different instance rejects with wrong_target", () => {
  const adapter = makeAdapter();
  const result = checkPatch(adapter, patchOf(adapter, [], { target: { ...adapter.target, instanceId: "inst-old" } }));
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "wrong_target");
});

test("different pageKey or formKey rejects with wrong_target", () => {
  const adapter = makeAdapter();
  const byPage = checkPatch(adapter, patchOf(adapter, [], { target: { ...adapter.target, pageKey: "other-page" } }));
  assert.equal(byPage.ok, false);
  if (!byPage.ok) assert.equal(byPage.reason, "wrong_target");
  const byForm = checkPatch(adapter, patchOf(adapter, [], { target: { ...adapter.target, formKey: "other-form" } }));
  assert.equal(byForm.ok, false);
  if (!byForm.ok) assert.equal(byForm.reason, "wrong_target");
});

test("same instanceId but different route or recordId rejects with wrong_target", () => {
  const adapter = makeAdapter();
  const byRoute = checkPatch(
    adapter,
    patchOf(adapter, [], { target: { ...adapter.target, route: "/ctf/challenges/2/edit" } }),
  );
  assert.equal(byRoute.ok, false);
  if (!byRoute.ok) assert.equal(byRoute.reason, "wrong_target");
  const byRecord = checkPatch(adapter, patchOf(adapter, [], { target: { ...adapter.target, recordId: "9" } }));
  assert.equal(byRecord.ok, false);
  if (!byRecord.ok) assert.equal(byRecord.reason, "wrong_target");
  // recordId 规范化：undefined 与空串视为同一「无记录」态，不误判。
  const noRecord = checkPatch(adapter, patchOf(adapter, [], { target: { ...adapter.target, recordId: undefined } }));
  assert.equal(noRecord.ok, true);
});

test("closed takes precedence over wrong_target when both hold", () => {
  const adapter = makeAdapter();
  const closed = new Set(["inst-old"]);
  const result = checkPatch(
    adapter,
    patchOf(adapter, [], { target: { ...adapter.target, instanceId: "inst-old" } }),
    closed,
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "closed");
});

// —— invalid：秘密字段与类型/枚举整批拒绝 ——

test("secret-named field rejects the whole batch", () => {
  const adapter = makeAdapter();
  for (const fieldId of ["api_token", "accessToken", "api-key", "passwordHash", "credential_ref", "cookieJar"]) {
    const result = checkPatch(adapter, patchOf(adapter, [{ fieldId, expectedValue: null, value: "x" }]));
    assert.equal(result.ok, false, fieldId);
    if (!result.ok) assert.equal(result.reason, "invalid", fieldId);
  }
  assert.equal(isSecretFieldName("token_count"), true);
  assert.equal(isSecretFieldName("description"), false);
});

test("backend-aligned hard-forbidden fields (command/workdir/role/is_admin) reject the whole batch", () => {
  const adapter = makeAdapter();
  // 大小写 / snake_case / camelCase / 路径段拼写全部覆盖（对齐后端 SidebarFieldForbidden）。
  for (const fieldId of [
    "command",
    "run.command",
    "runCommand",
    "exec_command",
    "workdir",
    "work_dir",
    "workDir",
    "task.workdir",
    "role",
    "user_role",
    "userRole",
    "is_admin",
    "isAdmin",
    "meta.is_admin",
  ]) {
    const result = checkPatch(adapter, patchOf(adapter, [{ fieldId, expectedValue: null, value: "x" }]));
    assert.equal(result.ok, false, fieldId);
    if (!result.ok) assert.equal(result.reason, "invalid", fieldId);
    assert.equal(isSecretFieldName(fieldId), true, fieldId);
  }
});

// —— SFA-P4-01：platform_adapter_spec 的 auth.credential_fields 受控例外 ——

test("spec form: auth.credential_fields schema declarations pass checkPatch", () => {
  const adapter = makeSpecAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "auth.credential_fields", expectedValue: [], value: SPEC_DECL }]),
  );
  assert.equal(result.ok, true);
  if (result.ok) assert.equal(result.revision, "r1");
});

test("spec form: empty declaration list also passes", () => {
  const adapter = makeSpecAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "auth.credential_fields", expectedValue: [], value: [] }]),
  );
  assert.equal(result.ok, true);
});

test("spec form: declaration elements carrying value/token/password/secret_value keys reject", () => {
  const adapter = makeSpecAdapter();
  // 只验证「键名」触发拦截，值本身用无争议占位串，避免触碰会话侧凭据脱敏钩子。
  const smuggles: [string, FieldValue][] = [
    ["value", [{ name: "api_token", secret: true, value: "sk-live-abcdef" }]],
    ["token", [{ name: "api_token", token: "x" }]],
    ["password", [{ name: "api_token", password: "x" }]],
    ["secret_value", [{ name: "api_token", secret_value: "x" }]],
    ["nested value", [{ name: "api_token", meta: { secret: true, nested: { value: "sk" } } }]],
  ];
  for (const [tag, value] of smuggles) {
    const result = checkPatch(
      adapter,
      patchOf(adapter, [{ fieldId: "auth.credential_fields", expectedValue: [], value }]),
    );
    assert.equal(result.ok, false, tag);
    if (!result.ok) assert.equal(result.reason, "invalid", tag);
  }
});

test("spec form: non-array or non-object-element values reject", () => {
  const adapter = makeSpecAdapter();
  for (const value of ["api_token", [["api_token"]], ["api_token"]] as FieldValue[]) {
    const result = checkPatch(
      adapter,
      patchOf(adapter, [{ fieldId: "auth.credential_fields", expectedValue: [], value }]),
    );
    assert.equal(result.ok, false, JSON.stringify(value));
    if (!result.ok) assert.equal(result.reason, "invalid", JSON.stringify(value));
  }
});

test("spec form: other credential-named fields still reject on the same form", () => {
  const adapter = makeSpecAdapter();
  for (const fieldId of ["auth.credential_ref", "credentials", "credential.value", "auth.credential_fields.x"]) {
    const result = checkPatch(adapter, patchOf(adapter, [{ fieldId, expectedValue: null, value: "x" }]));
    assert.equal(result.ok, false, fieldId);
    if (!result.ok) assert.equal(result.reason, "invalid", fieldId);
  }
});

test("non-spec forms: auth.credential_fields itself stays rejected", () => {
  // 与 spec 表单同名同形的字段，在其他 formKey 上没有例外：字段名照旧拦截。
  const adapter = makeAdapter({
    getFields: () => [
      {
        fieldId: "auth.credential_fields",
        label: "所需凭据字段",
        type: "array",
        value: [],
        required: false,
      },
    ],
  });
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "auth.credential_fields", expectedValue: [], value: SPEC_DECL }]),
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "invalid");
});

test("wrong typed value rejects the whole batch", () => {
  const adapter = makeAdapter();
  const bad: ApprovedPatch["fields"] = [
    { fieldId: "name", expectedValue: "旧题名", value: "新题名" },
    { fieldId: "score", expectedValue: 100, value: "200" as unknown as FieldValue },
  ];
  const result = checkPatch(adapter, patchOf(adapter, bad));
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "invalid");
});

test("enum value outside options rejects the whole batch", () => {
  const adapter = makeAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "difficulty", expectedValue: "easy", value: "impossible" }]),
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "invalid");
});

test("unknown fieldId rejects the whole batch", () => {
  const adapter = makeAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [
      { fieldId: "name", expectedValue: "旧题名", value: "新题名" },
      { fieldId: "not_registered", expectedValue: "", value: "x" },
    ]),
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "invalid");
  assert.equal(adapter.getFields()[0].value, "旧题名", "整批拒绝后第一个字段也不写入");
});

test("duplicate fieldId in one patch rejects", () => {
  const adapter = makeAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [
      { fieldId: "name", expectedValue: "旧题名", value: "a" },
      { fieldId: "name", expectedValue: "旧题名", value: "b" },
    ]),
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "invalid");
});

// —— conflict：仅受影响字段变化冲突；无关字段不阻塞 ——

test("unrelated field change does not block apply", () => {
  const fields = makeAdapter().getFields();
  fields.push({ fieldId: "extra_note", label: "备注", type: "string", value: "", required: false });
  const adapter = makeAdapter({
    getFields: () => fields.map((f) => (f.fieldId === "extra_note" ? { ...f, value: "用户自己写的备注" } : f)),
  });
  const result = checkPatch(adapter, patchOf(adapter, [{ fieldId: "name", expectedValue: "旧题名", value: "新题名" }]));
  assert.equal(result.ok, true);
  if (result.ok) assert.equal(result.revision, "r1");
});

test("affected field changed since proposal conflicts", () => {
  const base = makeAdapter().getFields();
  const adapter = makeAdapter({
    getFields: () => base.map((f) => (f.fieldId === "name" ? { ...f, value: "用户已改名" } : f)),
  });
  const result = checkPatch(
    adapter,
    patchOf(adapter, [
      { fieldId: "name", expectedValue: "旧题名", value: "新题名" },
      { fieldId: "score", expectedValue: 100, value: 200 },
    ]),
  );
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "conflict");
});

test("deep-equal expectedValue (object/array) does not false-conflict", () => {
  const adapter = makeAdapter();
  const result = checkPatch(
    adapter,
    patchOf(adapter, [
      { fieldId: "tags", expectedValue: ["web"], value: ["web", "crypto"] },
      { fieldId: "meta.hint", expectedValue: { text: "", show: false }, value: { text: "先看响应头", show: true } },
    ]),
  );
  assert.equal(result.ok, true);
});

test("revision drift alone does not block apply when all affected values still match", () => {
  // revision 只是快速信号：无关字段变化推高了 revision，但受影响字段值未变 → 放行。
  const fields = makeAdapter().getFields();
  const adapter = makeAdapter({
    getFields: () => fields.map((f) => (f.fieldId === "extra" ? f : f)),
    getRevision: () => "r42",
  });
  adapter.getFields().push({ fieldId: "extra", label: "新增字段", type: "string", value: "x", required: false });
  const result = checkPatch(
    adapter,
    patchOf(adapter, [{ fieldId: "name", expectedValue: "旧题名", value: "新题名" }], { expectedRevision: "r1" }),
  );
  assert.equal(result.ok, true);
  if (result.ok) assert.equal(result.revision, "r42");
});

// —— selectTarget：显式聚焦 > 高 layer 模态 > 页面主表单；显式不穿透后开模态 ——

function regOf(adapter: FormAdapter, layer: number): TargetRegistration {
  return { adapter, layer };
}

test("no registrations selects nothing", () => {
  assert.equal(selectTarget([]), null);
});

test("highest layer modal wins over page form when not focused", () => {
  const page = makeAdapter({ target: { instanceId: "page" } });
  const modal = makeAdapter({
    target: { instanceId: "modal", pageKey: "connection-dialog", formKey: "connection", label: "连接弹窗" },
  });
  const target = selectTarget([regOf(page, 0), regOf(modal, 10)]);
  assert.equal(target?.adapter.target.instanceId, "modal");
});

test("explicit focus beats same-or-lower layers", () => {
  const page = makeAdapter({ target: { instanceId: "page" } });
  const sibling = makeAdapter({ target: { instanceId: "sibling", formKey: "connection" } });
  const target = selectTarget([regOf(page, 0), regOf(sibling, 0)], "sibling");
  assert.equal(target?.adapter.target.instanceId, "sibling");
});

test("explicit focus does not pierce a later, higher-layer modal", () => {
  const page = makeAdapter({ target: { instanceId: "page", label: "页面表单" } });
  const modal = makeAdapter({ target: { instanceId: "modal", pageKey: "connection-dialog", label: "后开的模态" } });
  assert.equal(selectTarget([regOf(page, 0), regOf(modal, 10)], "page")?.adapter.target.instanceId, "modal");
  // 模态关掉（unregister）后聚焦恢复。
  assert.equal(selectTarget([regOf(page, 0)], "page")?.adapter.target.instanceId, "page");
});

test("focused target at the top layer wins over same-layer sibling", () => {
  const modalA = makeAdapter({ target: { instanceId: "modal-a", pageKey: "d1" } });
  const modalB = makeAdapter({ target: { instanceId: "modal-b", pageKey: "d2" } });
  const target = selectTarget([regOf(modalA, 11), regOf(modalB, 11)], "modal-a");
  assert.equal(target?.adapter.target.instanceId, "modal-a");
});

test("unknown explicit instanceId selects nothing", () => {
  const page = makeAdapter({ target: { instanceId: "page" } });
  assert.equal(selectTarget([regOf(page, 0)], "ghost"), null);
});

// —— buildUndo ——

test("buildUndo captures previous and applied values for undo", () => {
  const adapter = makeAdapter();
  const previous = adapter.getFields();
  const patch = patchOf(adapter, [
    { fieldId: "name", expectedValue: "旧题名", value: "新题名" },
    { fieldId: "score", expectedValue: 100, value: 200 },
  ]);
  const undo: UndoSnapshot = buildUndo(previous, patch);
  assert.equal(undo.instanceId, "inst-1");
  assert.deepEqual(
    undo.fields.map((f) => [f.fieldId, f.previousValue, f.appliedValue]),
    [
      ["name", "旧题名", "新题名"],
      ["score", 100, 200],
    ],
  );
  // 撤销方向：用 appliedValue 当 expectedValue、previousValue 当新值，checkPatch 应通过。
  const adapterAfterApply = makeAdapter({
    getFields: () =>
      previous.map((f) => {
        const applied = undo.fields.find((u) => u.fieldId === f.fieldId);
        return applied ? { ...f, value: applied.appliedValue } : f;
      }),
  });
  const undoPatch: ApprovedPatch = {
    proposalId: "undo",
    target: adapter.target,
    expectedRevision: adapter.getRevision(),
    fields: undo.fields.map((f) => ({ fieldId: f.fieldId, expectedValue: f.appliedValue, value: f.previousValue })),
  };
  const result = checkPatch(adapterAfterApply, undoPatch);
  assert.equal(result.ok, true);
});

test("buildUndo falls back to expectedValue when field no longer registered", () => {
  const patch = patchOf(makeAdapter(), [{ fieldId: "name", expectedValue: "快照基线", value: "新值" }]);
  const undo = buildUndo([], patch);
  assert.equal(undo.fields[0].previousValue, "快照基线");
});

test("undo conflicts instead of overwriting when user edited a field after apply", () => {
  const previous = makeAdapter().getFields();
  const patch = patchOf(makeAdapter(), [{ fieldId: "name", expectedValue: "旧题名", value: "新题名" }]);
  const undo = buildUndo(previous, patch);
  // 回填后用户把 name 又改成了自己的值 → 当前值 ≠ appliedValue → 撤销必须 conflict。
  const adapterAfterUserEdit = makeAdapter({
    getFields: () => previous.map((f) => (f.fieldId === "name" ? { ...f, value: "用户手改的名字" } : f)),
  });
  const undoPatch: ApprovedPatch = {
    proposalId: "undo",
    target: adapterAfterUserEdit.target,
    expectedRevision: adapterAfterUserEdit.getRevision(),
    fields: undo.fields.map((f) => ({ fieldId: f.fieldId, expectedValue: f.appliedValue, value: f.previousValue })),
  };
  const result = checkPatch(adapterAfterUserEdit, undoPatch);
  assert.equal(result.ok, false);
  if (!result.ok) assert.equal(result.reason, "conflict");
  assert.equal(adapterAfterUserEdit.getFields()[0].value, "用户手改的名字", "conflict 后用户的新修改不被覆盖");
});
