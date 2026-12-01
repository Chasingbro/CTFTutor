// P1 冻结接口（docs/plans/2026-11-26-sidebar-form-assistant-impl.md §2）。
// 后续阶段不得改名或放宽语义；复杂 spec 的 fieldId 采用服务端登记的稳定叶子/对象路径。

export type FieldValue = string | number | boolean | null | FieldValue[] | { [key: string]: FieldValue };

export type FormTarget = {
  pageKey: string;
  formKey: string;
  instanceId: string;
  recordId?: string;
  label: string;
  route: string;
};

export type FormField = {
  fieldId: string;
  label: string;
  type: "string" | "number" | "boolean" | "enum" | "array" | "object";
  value: FieldValue;
  required: boolean;
  options?: FieldValue[];
};

export type ProposedField = {
  fieldId: string;
  originalValue: FieldValue;
  suggestedValue: FieldValue;
  sourceIds: string[];
  basis: "extracted" | "transformed" | "inferred" | "user_edited";
};

export type FormProposal = {
  id: string;
  runId: string;
  target: FormTarget;
  baseRevision: string;
  fields: ProposedField[];
  status: "pending" | "applied" | "stale" | "discarded";
};

export type ApprovedPatch = {
  proposalId: string;
  target: FormTarget;
  expectedRevision: string;
  fields: { fieldId: string; expectedValue: FieldValue; value: FieldValue }[];
};

export type ApplyResult =
  | { ok: true; revision: string }
  | { ok: false; reason: "wrong_target" | "conflict" | "invalid" | "closed" };

export interface FormAdapter {
  target: FormTarget;
  getContext(): Record<string, FieldValue>;
  getFields(): FormField[];
  getRevision(): string;
  applyPatch(patch: ApprovedPatch): ApplyResult;
}
