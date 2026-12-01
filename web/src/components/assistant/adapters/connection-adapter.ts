"use client";

// 平台连接表单的 FormAdapter（P4，formKey="agenthub_connection"）。
// 只登记服务端注册表（server/sidebar_assistant_api.go agenthubConnectionRules）
// 里的非秘密字段，键名与注册表一致用 camelCase：label / adapterKind / baseUrl /
// model / template。token / credential_ref / command / workdir / bypass_perms /
// timeout_ms / is_local_endpoint 有意不进快照、上下文或回填集合——模型既看不到
// 也改不了；手动保存与测试连接行为不变。

import type {
  ApplyResult,
  ApprovedPatch,
  FieldValue,
  FormAdapter,
  FormField,
  FormTarget,
} from "../../assistant/form-contract";

export const CONNECTION_FORM_KEY = "agenthub_connection";

/** 与服务端 adapterKind 枚举一致。 */
export const CONNECTION_KINDS = [
  "openai-chat",
  "anthropic",
  "http-template",
  "claude-cli",
  "pi-cli",
  "custom-cli",
] as const;

const FIELD_IDS = ["label", "adapterKind", "baseUrl", "model", "template"] as const;
export type ConnectionWritableField = (typeof FIELD_IDS)[number];

const FIELD_LABELS: Record<ConnectionWritableField, string> = {
  label: "名称",
  adapterKind: "适配器类型",
  baseUrl: "base_url",
  model: "模型",
  template: "请求模板（JSON 对象）",
};

/**
 * 弹窗的非秘密快照。秘密字段（token / credential_ref / command / workdir /
 * bypass_perms 等）有意不在此结构内：adapter 的读取与回填只接触这五个输入。
 */
export type ConnectionFormSnapshot = {
  label: string;
  adapterKind: string;
  baseUrl: string;
  model: string;
  /** 请求模板 Textarea 原文（JSON 字符串）；字段值按解析后的对象上送。 */
  templateText: string;
  /** CLI 形态上下文标记；CLI 专有字段不在可写集合内。 */
  cliMode: boolean;
  editing: boolean;
  revision: number;
};

/**
 * 服务端规则里 label / baseUrl 是 nonEmpty：空值必须以 null 上送（nil 通过校验，
 * 空串会被 400 拒绝），非空时送原文。
 */
function stringValueOf(raw: string): FieldValue {
  return raw.trim() === "" ? null : raw;
}

/** 解析模板原文为对象字段值；空 / 非法 JSON / 非对象一律 null（与后端 object 规则一致）。 */
export function connectionTemplateValue(templateText: string): FieldValue {
  const text = templateText.trim();
  if (!text) return null;
  try {
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
      return parsed as { [key: string]: FieldValue };
    }
    return null;
  } catch {
    return null;
  }
}

function fieldTypeOf(fieldId: ConnectionWritableField): FormField["type"] {
  switch (fieldId) {
    case "adapterKind":
      return "enum";
    case "template":
      return "object";
    default:
      return "string";
  }
}

function fieldValueOf(snapshot: ConnectionFormSnapshot, fieldId: ConnectionWritableField): FieldValue {
  switch (fieldId) {
    case "label":
      return stringValueOf(snapshot.label);
    case "adapterKind":
      return snapshot.adapterKind;
    case "baseUrl":
      return stringValueOf(snapshot.baseUrl);
    case "model":
      return snapshot.model;
    default:
      return connectionTemplateValue(snapshot.templateText);
  }
}

export function connectionFormFields(snapshot: ConnectionFormSnapshot): FormField[] {
  return FIELD_IDS.map((fieldId) => ({
    fieldId,
    label: FIELD_LABELS[fieldId],
    type: fieldTypeOf(fieldId),
    value: fieldValueOf(snapshot, fieldId),
    required: fieldId === "label" || fieldId === "baseUrl",
    options: fieldId === "adapterKind" ? [...CONNECTION_KINDS] : undefined,
  }));
}

export function createConnectionAdapter(
  target: FormTarget,
  getSnapshot: () => ConnectionFormSnapshot,
  commit: (next: ConnectionFormSnapshot) => void,
): FormAdapter {
  return {
    target,
    getContext(): Record<string, FieldValue> {
      const snapshot = getSnapshot();
      // 上下文只含形态标记；凭据与 CLI 命令永不导出。
      return { cli_mode: snapshot.cliMode, editing: snapshot.editing };
    },
    getFields(): FormField[] {
      return connectionFormFields(getSnapshot());
    },
    getRevision(): string {
      return String(getSnapshot().revision);
    },
    applyPatch(patch: ApprovedPatch): ApplyResult {
      const snapshot = getSnapshot();
      let { label, adapterKind, baseUrl, model, templateText } = snapshot;
      for (const field of patch.fields) {
        const fieldId = field.fieldId as ConnectionWritableField;
        // 服务端注册表之外的字段（含一切秘密字段）整批拒绝。
        if (!FIELD_IDS.includes(fieldId)) return { ok: false, reason: "invalid" };
        switch (fieldId) {
          case "label":
          case "baseUrl":
          case "model":
            if (typeof field.value !== "string") return { ok: false, reason: "invalid" };
            if (fieldId === "label") label = field.value;
            else if (fieldId === "baseUrl") baseUrl = field.value;
            else model = field.value;
            break;
          case "adapterKind": {
            if (typeof field.value !== "string" || !(CONNECTION_KINDS as readonly string[]).includes(field.value)) {
              return { ok: false, reason: "invalid" };
            }
            adapterKind = field.value;
            break;
          }
          case "template": {
            if (field.value === null) {
              templateText = "";
              break;
            }
            if (typeof field.value !== "object" || Array.isArray(field.value)) {
              return { ok: false, reason: "invalid" };
            }
            templateText = JSON.stringify(field.value, null, 2);
            break;
          }
        }
      }
      const revision = snapshot.revision + 1;
      commit({ ...snapshot, label, adapterKind, baseUrl, model, templateText, revision });
      return { ok: true, revision: String(revision) };
    },
  };
}

export function connectionFormTarget(opts: { instanceId: string; recordId?: string; label: string }): FormTarget {
  return {
    pageKey: "agent-hub",
    formKey: CONNECTION_FORM_KEY,
    instanceId: opts.instanceId,
    recordId: opts.recordId,
    label: opts.label,
    route: "/ctf/agent-hub",
  };
}
