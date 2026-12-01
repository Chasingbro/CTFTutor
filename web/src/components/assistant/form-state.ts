// 表单回填的纯状态函数：applyPatch 前的裁决、目标选择、撤销快照。
// 全部是纯函数，Node --experimental-strip-types 可直接执行；不做 IO、不碰 React。

import type { ApplyResult, ApprovedPatch, FieldValue, FormAdapter, FormField } from "./form-contract";

export type TargetRegistration = {
  adapter: FormAdapter;
  /** 页面或真实模态栈层，数字越大越靠上；不依赖 DOM 焦点猜测。 */
  layer: number;
};

/**
 * 秘密/硬禁止字段名片段：命中即整批拒绝回填。
 * 与后端 SidebarFieldForbidden（server/sidebar_assistant_api.go）的硬禁止集合对齐，
 * 含其后补的 command / workdir / role / is_admin；归一化剔除全部非字母数字，
 * 因此 snake_case / camelCase / kebab-case / 路径段（. / \）拼写全部覆盖。
 * 匹配用子串（后端是后缀匹配），比后端更严：宁拒勿漏；
 * authorization / authheader / session 为前端额外加固项。
 */
const SECRET_FIELD_PATTERNS = [
  "token",
  "secret",
  "password",
  "passwd",
  "credential",
  "apikey",
  "cookie",
  "authorization",
  "authheader",
  "bypassperms",
  "privatekey",
  "session",
  "command",
  "workdir",
  "role",
  "isadmin",
] as const;

export function isSecretFieldName(fieldId: string): boolean {
  const normalized = fieldId.toLowerCase().replace(/[^a-z0-9]/g, "");
  return SECRET_FIELD_PATTERNS.some((pattern) => normalized.includes(pattern));
}

/**
 * isSecretFieldName 的唯一受控例外：platform_adapter_spec 表单（与
 * platform-spec-adapter 的 PLATFORM_SPEC_FORM_KEY 对齐）的 auth.credential_fields
 * 是凭据「字段声明」——字段名含 credential 但按 schema 只承载 name/label/secret/
 * required_when 元数据，不承载凭据值。其余任何含 credential 的字段一律照旧拦截。
 */
const SPEC_CREDENTIAL_FIELDS = {
  formKey: "platform_adapter_spec",
  fieldId: "auth.credential_fields",
} as const;

/**
 * auth.credential_fields 的值校验（前置防线，形状/键的完整白名单仍由
 * platform-spec-adapter 与服务端裁决）：值必须是对象数组，且任何层级的键都不得是
 * 具体凭据值键——value 显式禁止（SECRET_FIELD_PATTERNS 不覆盖），
 * token / password / secret_value 等由 isSecretFieldName 覆盖；
 * secret 单键放行：声明里的 secret:true 布尔标记不是凭据值，与服务端
 * scanSecrets 对 credential_fields 的豁免一致。
 */
function credentialDeclValueOk(value: FieldValue): boolean {
  if (!Array.isArray(value)) return false;
  const isValueKey = (key: string): boolean => {
    const normalized = key.toLowerCase().replace(/[^a-z0-9]/g, "");
    if (normalized === "secret") return false;
    return normalized === "value" || isSecretFieldName(key);
  };
  const carriesValueKey = (item: FieldValue): boolean => {
    if (Array.isArray(item)) return item.some(carriesValueKey);
    if (typeof item === "object" && item !== null) {
      return Object.entries(item).some(([key, child]) => isValueKey(key) || carriesValueKey(child));
    }
    return false;
  };
  return value.every(
    (item) => typeof item === "object" && item !== null && !Array.isArray(item) && !carriesValueKey(item),
  );
}

/** FieldValue 的深比较：提案卡用它判「当前值 ≠ 提案基线」的冲突提示；checkPatch 用它判 conflict。 */
export function fieldValueEquals(a: FieldValue, b: FieldValue): boolean {
  if (a === b) return true;
  if (typeof a !== typeof b || a === null || b === null) return false;
  if (Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((v, i) => fieldValueEquals(v, b[i] as FieldValue));
  }
  if (typeof a === "object" && typeof b === "object") {
    const ao = a as { [key: string]: FieldValue };
    const bo = b as { [key: string]: FieldValue };
    const ak = Object.keys(ao);
    const bk = Object.keys(bo);
    return ak.length === bk.length && ak.every((k) => fieldValueEquals(ao[k], bo[k]));
  }
  return false;
}

function valueMatchesType(field: FormField, value: FieldValue): boolean {
  switch (field.type) {
    case "string":
      return typeof value === "string";
    case "number":
      return typeof value === "number" && Number.isFinite(value);
    case "boolean":
      return typeof value === "boolean";
    case "enum":
      return field.options?.some((option) => fieldValueEquals(option, value)) ?? false;
    case "array":
      return Array.isArray(value);
    case "object":
      return typeof value === "object" && value !== null && !Array.isArray(value);
  }
}

/**
 * applyPatch 前的确定性裁决，顺序：closed → wrong_target → invalid → conflict。
 * invalid 整批拒绝：秘密字段、未知 fieldId、重复 fieldId、类型/枚举不匹配。
 * conflict 只看受影响字段的 expectedValue 是否仍深度等于当前值；
 * revision 只是快速变更信号——无关字段变化绝不阻塞回填，字段值全部匹配时
 * revision 漂移也不得推翻裁决。
 */
export function checkPatch(
  adapter: Pick<FormAdapter, "target" | "getFields" | "getRevision">,
  patch: ApprovedPatch,
  closedInstanceIds?: ReadonlySet<string>,
): ApplyResult {
  const { target } = patch;
  if (closedInstanceIds?.has(target.instanceId)) {
    return { ok: false, reason: "closed" };
  }
  const adapterTarget = adapter.target;
  // target 身份比对必须全字段：instanceId 撞号时靠 route/recordId 兜底，
  // recordId 用 ?? "" 规范化（undefined 与空串视为同一「无记录」态）。
  const sameInstance =
    adapterTarget.instanceId === target.instanceId &&
    adapterTarget.pageKey === target.pageKey &&
    adapterTarget.formKey === target.formKey &&
    adapterTarget.route === target.route &&
    (adapterTarget.recordId ?? "") === (target.recordId ?? "");
  if (!sameInstance) {
    return { ok: false, reason: "wrong_target" };
  }

  const fields = adapter.getFields();
  const byFieldId = new Map(fields.map((field) => [field.fieldId, field]));
  const seen = new Set<string>();
  for (const field of patch.fields) {
    if (seen.has(field.fieldId)) return { ok: false, reason: "invalid" };
    seen.add(field.fieldId);
    const specCredentialFields =
      target.formKey === SPEC_CREDENTIAL_FIELDS.formKey && field.fieldId === SPEC_CREDENTIAL_FIELDS.fieldId;
    if (!specCredentialFields && isSecretFieldName(field.fieldId)) return { ok: false, reason: "invalid" };
    const registered = byFieldId.get(field.fieldId);
    if (!registered) return { ok: false, reason: "invalid" };
    if (!valueMatchesType(registered, field.value)) return { ok: false, reason: "invalid" };
    if (specCredentialFields && !credentialDeclValueOk(field.value)) return { ok: false, reason: "invalid" };
    if (!fieldValueEquals(registered.value, field.expectedValue)) return { ok: false, reason: "conflict" };
  }
  return { ok: true, revision: adapter.getRevision() };
}

/**
 * 目标选择：显式聚焦 > 最高 layer（同层后注册者胜，模态栈顶语义）。
 * 显式选择不穿透后开的高层模态：聚焦目标被更高层压住时让位给模态，
 * 模态卸载后聚焦自动恢复。
 */
export function selectTarget(
  registrations: readonly TargetRegistration[],
  explicitInstanceId?: string,
): TargetRegistration | null {
  if (registrations.length === 0) return null;
  let top = registrations[0];
  for (const r of registrations) {
    if (r.layer >= top.layer) top = r;
  }
  if (!explicitInstanceId) return top;
  const focused = registrations.find((r) => r.adapter.target.instanceId === explicitInstanceId);
  if (!focused) return null;
  return focused.layer >= top.layer ? focused : top;
}

/** 撤销快照：应用前的受影响字段值 + 已应用的值。恢复时按 appliedValue 作 expectedValue 写回。 */
export type UndoSnapshot = {
  instanceId: string;
  fields: { fieldId: string; previousValue: FieldValue; appliedValue: FieldValue }[];
};

export function buildUndo(previousFields: readonly FormField[], patch: ApprovedPatch): UndoSnapshot {
  const previous = new Map(previousFields.map((field) => [field.fieldId, field.value]));
  return {
    instanceId: patch.target.instanceId,
    fields: patch.fields.map((field) => ({
      fieldId: field.fieldId,
      previousValue: previous.get(field.fieldId) ?? field.expectedValue,
      appliedValue: field.value,
    })),
  };
}
