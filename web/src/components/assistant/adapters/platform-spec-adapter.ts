"use client";

// 平台适配 spec 表单的 FormAdapter（P4，formKey="platform_adapter_spec"）。
// 稳定叶子/对象路径与 server/sidebarFormRegistry["platform_adapter_spec"] 对齐；
// getContext/getFields 只导出 schema 声明与可编辑 spec 叶子，绝不导出任何具体凭据值；
// applyPatch 只改本地草稿 spec，不触发保存/校验/体检/启用等业务动作。
//
// 安全边界：
// - fieldId 只认下列稳定路径，JSON Pointer（/ ~ [ ] * # 空白）一律拒绝；
// - auth.credential_fields 只接受 {name,label,secret,required_when} 声明，
//   出现 value/token/... 等承载具体凭据的键即整批拒绝；
// - 本模块无运行期 import，可用 node --experimental-strip-types 直接加载测试。

import type {
  ApplyResult,
  ApprovedPatch,
  FieldValue,
  FormAdapter,
  FormField,
  FormTarget,
} from "../../assistant/form-contract";

export const PLATFORM_SPEC_FORM_KEY = "platform_adapter_spec";

/** 与 server/sidebarAdapterOpCapabilities 对齐：可写 method/url/extract 的能力。 */
export const PLATFORM_OP_CAPABILITIES = [
  "list_collections",
  "list_challenges",
  "challenge_detail",
  "submit_flag",
] as const;
type OpCapability = (typeof PLATFORM_OP_CAPABILITIES)[number];

const OP_CAP_LABELS: Record<OpCapability, string> = {
  list_collections: "集合/比赛列表",
  list_challenges: "题目列表",
  challenge_detail: "题目详情",
  submit_flag: "提交 flag",
};

const PROVENANCE_OPTIONS = ["official", "opensource", "reverse-engineered", "custom"] as const;
const AUTH_MODE_OPTIONS = ["bearer", "token-prefix", "cookie-csrf", "signed-query", "custom-header", "none"] as const;
const METHOD_OPTIONS = ["GET", "POST", "PUT", "DELETE"] as const;
const ATTACHMENT_MODE_OPTIONS = ["signed_url", "direct_url"] as const;

/** 凭据字段声明：只有 name/label/secret/required_when，永远不含具体值。 */
export interface PlatformCredentialDecl {
  name: string;
  label?: string;
  secret: boolean;
  required_when?: string;
}

export interface PlatformOpDraft {
  method: string;
  url: string;
  extract: string;
  evidence: string;
}

/** 适配器只读写的草稿子集；页面 Draft 结构上覆盖它，可原样传入。 */
export interface PlatformSpecEditable {
  id: number | null;
  kind: string;
  key: string;
  label: string;
  provenance: string;
  base_url: string;
  authMode: string;
  header: string;
  prefix: string;
  creds: PlatformCredentialDecl[];
  ops: Record<string, PlatformOpDraft | null>;
  attachmentsMode: string;
  attachmentsEvidence: string;
}

export interface PlatformSpecSnapshot {
  editable: PlatformSpecEditable;
  revision: number;
  recordId?: string;
}

const CREDENTIAL_DECL_KEYS = new Set(["name", "label", "secret", "required_when"]);

function isStablePath(fieldId: string): boolean {
  if (!fieldId) return false;
  // 与后端 sidebarStablePath 对齐：点分路径，拒绝 JSON Pointer 与通配符/下标/空白。
  if (/[/~[\]*#\\\s]/.test(fieldId)) return false;
  return fieldId.split(".").every((seg) => seg.length > 0);
}

function parseExtract(raw: string): FieldValue {
  const text = raw.trim();
  if (!text) return null;
  try {
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
      return parsed as FieldValue;
    }
  } catch {
    // 非法 JSON：导出为 null，交由用户修正后再保存。
  }
  return null;
}

function declarationForExport(decl: PlatformCredentialDecl): { [key: string]: FieldValue } {
  const out: { [key: string]: FieldValue } = { name: decl.name, secret: Boolean(decl.secret) };
  if (typeof decl.label === "string") out.label = decl.label;
  if (typeof decl.required_when === "string" && decl.required_when) out.required_when = decl.required_when;
  return out;
}

function evidenceOf(editable: PlatformSpecEditable): { [key: string]: FieldValue } {
  const out: { [key: string]: FieldValue } = {};
  for (const cap of PLATFORM_OP_CAPABILITIES) {
    const raw = editable.ops[cap]?.evidence ?? "";
    if (raw.trim()) out[cap] = raw;
  }
  if (editable.attachmentsMode !== "none" && editable.attachmentsEvidence.trim()) {
    out.attachments = editable.attachmentsEvidence;
  }
  return out;
}

function enabledCapabilities(editable: PlatformSpecEditable): string[] {
  const enabled: string[] = [];
  for (const cap of PLATFORM_OP_CAPABILITIES) {
    if (editable.ops[cap]?.url.trim()) enabled.push(cap);
  }
  if (editable.attachmentsMode !== "none") enabled.push("attachments");
  return enabled;
}

/** 导出稳定叶子/对象路径；任何凭据值都不在此出现，只导出 schema 声明。 */
export function platformSpecFormFields(editable: PlatformSpecEditable): FormField[] {
  const fields: FormField[] = [
    { fieldId: "key", label: "适配器 key", type: "string", value: editable.key, required: true },
    { fieldId: "label", label: "展示名", type: "string", value: editable.label, required: true },
    {
      fieldId: "provenance",
      label: "来源",
      type: "enum",
      value: editable.provenance,
      required: false,
      options: [...PROVENANCE_OPTIONS],
    },
    { fieldId: "base_url", label: "base_url", type: "string", value: editable.base_url, required: false },
    {
      fieldId: "auth.mode",
      label: "认证方式",
      type: "enum",
      value: editable.authMode,
      required: false,
      options: [...AUTH_MODE_OPTIONS],
    },
    { fieldId: "auth.header", label: "认证 header", type: "string", value: editable.header, required: false },
    { fieldId: "auth.prefix", label: "认证前缀", type: "string", value: editable.prefix, required: false },
    {
      fieldId: "auth.credential_fields",
      label: "所需凭据字段（仅 schema 声明，不含值）",
      type: "array",
      value: editable.creds.map(declarationForExport),
      required: false,
    },
  ];
  for (const cap of PLATFORM_OP_CAPABILITIES) {
    const op = editable.ops[cap];
    const method = op?.method || "GET";
    const url = op?.url ?? "";
    const extract = op?.extract ?? "";
    fields.push({
      fieldId: `capabilities.${cap}.method`,
      label: `${OP_CAP_LABELS[cap]} · 方法`,
      type: "enum",
      value: method,
      required: false,
      options: [...METHOD_OPTIONS],
    });
    fields.push({
      fieldId: `capabilities.${cap}.url`,
      label: `${OP_CAP_LABELS[cap]} · URL`,
      type: "string",
      value: url,
      required: false,
    });
    fields.push({
      fieldId: `capabilities.${cap}.extract`,
      label: `${OP_CAP_LABELS[cap]} · 提取映射`,
      type: "object",
      value: parseExtract(extract),
      required: false,
    });
  }
  if (editable.attachmentsMode !== "none") {
    fields.push({
      fieldId: "capabilities.attachments.mode",
      label: "附件下载方式",
      type: "enum",
      value: editable.attachmentsMode,
      required: false,
      options: [...ATTACHMENT_MODE_OPTIONS],
    });
  }
  fields.push({
    fieldId: "evidence",
    label: "文档原文摘录",
    type: "object",
    value: evidenceOf(editable),
    required: false,
  });
  return fields;
}

function stringIn(values: readonly string[], value: FieldValue): value is string {
  return typeof value === "string" && values.includes(value);
}

function cloneEditable(editable: PlatformSpecEditable): PlatformSpecEditable {
  const ops: Record<string, PlatformOpDraft | null> = {};
  for (const [cap, op] of Object.entries(editable.ops)) ops[cap] = op ? { ...op } : null;
  return { ...editable, creds: editable.creds.map((decl) => ({ ...decl })), ops };
}

function ensureOp(editable: PlatformSpecEditable, cap: OpCapability): PlatformOpDraft {
  const existing = editable.ops[cap];
  if (existing) return existing;
  const created: PlatformOpDraft = { method: "GET", url: "", extract: "", evidence: "" };
  editable.ops[cap] = created;
  return created;
}

/** auth.credential_fields 只接受 schema 声明，任何承载具体值的键都整批拒绝。 */
function normalizeCredentialDecls(value: FieldValue): PlatformCredentialDecl[] | null {
  if (!Array.isArray(value)) return null;
  const decls: PlatformCredentialDecl[] = [];
  for (const item of value) {
    if (typeof item !== "object" || item === null || Array.isArray(item)) return null;
    const obj = item as { [key: string]: FieldValue };
    for (const key of Object.keys(obj)) {
      if (!CREDENTIAL_DECL_KEYS.has(key)) return null;
    }
    if (typeof obj.name !== "string" || !obj.name.trim()) return null;
    if (typeof obj.secret !== "boolean") return null;
    const decl: PlatformCredentialDecl = { name: obj.name, secret: obj.secret };
    if (obj.label !== undefined) {
      if (typeof obj.label !== "string") return null;
      decl.label = obj.label;
    }
    if (obj.required_when !== undefined) {
      if (typeof obj.required_when !== "string") return null;
      if (obj.required_when) decl.required_when = obj.required_when;
    }
    decls.push(decl);
  }
  return decls;
}

function applyEvidence(editable: PlatformSpecEditable, value: FieldValue): boolean {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const obj = value as { [key: string]: FieldValue };
  const allowed = new Set<string>([...PLATFORM_OP_CAPABILITIES, "attachments"]);
  for (const [cap, raw] of Object.entries(obj)) {
    if (!allowed.has(cap)) return false;
    if (typeof raw !== "string") return false;
  }
  for (const cap of PLATFORM_OP_CAPABILITIES) {
    if (cap in obj) ensureOp(editable, cap).evidence = obj[cap] as string;
  }
  if ("attachments" in obj) editable.attachmentsEvidence = obj.attachments as string;
  return true;
}

/** 单字段写入；返回 false 表示非法 fieldId/值，整批拒绝。 */
function applyField(editable: PlatformSpecEditable, fieldId: string, value: FieldValue): boolean {
  if (!isStablePath(fieldId)) return false;
  switch (fieldId) {
    case "key":
      if (typeof value !== "string") return false;
      editable.key = value;
      return true;
    case "label":
      if (typeof value !== "string") return false;
      editable.label = value;
      return true;
    case "base_url":
      if (typeof value !== "string") return false;
      editable.base_url = value;
      return true;
    case "auth.header":
      if (typeof value !== "string") return false;
      editable.header = value;
      return true;
    case "auth.prefix":
      if (typeof value !== "string") return false;
      editable.prefix = value;
      return true;
    case "provenance":
      if (!stringIn(PROVENANCE_OPTIONS, value)) return false;
      editable.provenance = value;
      return true;
    case "auth.mode":
      if (!stringIn(AUTH_MODE_OPTIONS, value)) return false;
      editable.authMode = value;
      return true;
    case "auth.credential_fields": {
      const decls = normalizeCredentialDecls(value);
      if (!decls) return false;
      editable.creds = decls;
      return true;
    }
    case "capabilities.attachments.mode":
      if (!stringIn(ATTACHMENT_MODE_OPTIONS, value)) return false;
      editable.attachmentsMode = value;
      return true;
    case "evidence":
      return applyEvidence(editable, value);
    default:
      break;
  }

  const match = /^capabilities\.([a-z_]+)\.(method|url|extract)$/.exec(fieldId);
  if (match) {
    const cap = match[1] as OpCapability;
    if (!(PLATFORM_OP_CAPABILITIES as readonly string[]).includes(cap)) return false;
    const op = ensureOp(editable, cap);
    if (match[2] === "method") {
      if (!stringIn(METHOD_OPTIONS, value)) return false;
      op.method = value;
      return true;
    }
    if (match[2] === "url") {
      if (typeof value !== "string") return false;
      op.url = value;
      return true;
    }
    // extract：后端要求字符串映射对象或空；非对象一律拒绝，避免写坏草稿。
    if (value === null) {
      op.extract = "";
      return true;
    }
    if (typeof value !== "object" || Array.isArray(value)) return false;
    op.extract = JSON.stringify(value);
    return true;
  }
  return false;
}

export function createPlatformSpecAdapter(
  target: FormTarget,
  getSnapshot: () => PlatformSpecSnapshot,
  commit: (next: PlatformSpecSnapshot) => void,
): FormAdapter {
  return {
    target,
    getContext(): Record<string, FieldValue> {
      const { editable } = getSnapshot();
      return {
        adapter_kind: editable.kind,
        adapter_id: editable.id,
        enabled_capabilities: enabledCapabilities(editable),
        credential_field_count: editable.creds.filter((decl) => decl.name.trim()).length,
      };
    },
    getFields(): FormField[] {
      return platformSpecFormFields(getSnapshot().editable);
    },
    getRevision(): string {
      return String(getSnapshot().revision);
    },
    applyPatch(patch: ApprovedPatch): ApplyResult {
      const snapshot = getSnapshot();
      const editable = cloneEditable(snapshot.editable);
      for (const field of patch.fields) {
        if (!applyField(editable, field.fieldId, field.value)) {
          return { ok: false, reason: "invalid" };
        }
      }
      commit({ ...snapshot, editable, revision: snapshot.revision + 1 });
      return { ok: true, revision: String(snapshot.revision + 1) };
    },
  };
}

export function platformSpecFormTarget(opts: {
  pageKey: string;
  instanceId: string;
  recordId?: string;
  label: string;
  route: string;
}): FormTarget {
  return {
    pageKey: opts.pageKey,
    formKey: PLATFORM_SPEC_FORM_KEY,
    instanceId: opts.instanceId,
    recordId: opts.recordId,
    label: opts.label,
    route: opts.route,
  };
}
