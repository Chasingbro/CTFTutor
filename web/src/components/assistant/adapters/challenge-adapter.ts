"use client";

// 题目新建/编辑表单的 FormAdapter（P2 纵向闭环，formKey="challenge_draft"）。
// 快照与回填都是纯本地状态操作：getContext/getFields/getRevision 读草稿输入快照，
// applyPatch 只改内存草稿并推进 revision——零业务写请求（保存/预览仍由页面按钮显式发起）。

import type { ChallengeDraftInput } from "@/lib/types";

import type {
  ApplyResult,
  ApprovedPatch,
  FieldValue,
  FormAdapter,
  FormField,
  FormTarget,
} from "../../assistant/form-contract";

/** 服务端登记的可写叶子字段（server/sidebar_assistant_api.go challengeDraftRules 的一致子集）。 */
export const CHALLENGE_FORM_KEY = "challenge_draft";

const FIELD_IDS = ["name", "description", "goal", "category", "difficulty", "connection_info"] as const;
export type ChallengeWritableField = (typeof FIELD_IDS)[number];

const FIELD_LABELS: Record<ChallengeWritableField, string> = {
  name: "题目名称",
  description: "题面描述",
  goal: "目标",
  category: "赛道",
  difficulty: "难度",
  connection_info: "容器 / 靶机地址",
};

const CATEGORIES = ["web", "pwn", "rev", "crypto", "forensics", "misc"];
const DIFFICULTIES = ["easy", "medium", "hard"];

function fieldSpec(fieldId: ChallengeWritableField): Omit<FormField, "value"> {
  switch (fieldId) {
    case "category":
      return { fieldId, label: FIELD_LABELS[fieldId], type: "enum", required: false, options: CATEGORIES };
    case "difficulty":
      return { fieldId, label: FIELD_LABELS[fieldId], type: "enum", required: false, options: DIFFICULTIES };
    case "description":
      return { fieldId, label: FIELD_LABELS[fieldId], type: "string", required: true };
    default:
      return { fieldId, label: FIELD_LABELS[fieldId], type: "string", required: false };
  }
}

/** 受控快照：每次输入变化重建；applyPatch 只改 fields 内登记的叶子，绝不整对象替换。 */
export type ChallengeFormSnapshot = {
  input: ChallengeDraftInput;
  revision: number;
  recordId?: string;
};

function fieldValueOf(input: ChallengeDraftInput, fieldId: ChallengeWritableField): FieldValue {
  return input[fieldId];
}

function withValue(
  input: ChallengeDraftInput,
  fieldId: ChallengeWritableField,
  value: FieldValue,
): ChallengeDraftInput {
  // 服务端规则只放行 string 与 enum(string)，值必须是字符串；这里二次兜底。
  return { ...input, [fieldId]: typeof value === "string" ? value : String(value ?? "") };
}

export function challengeFormFields(snapshot: ChallengeFormSnapshot): FormField[] {
  return FIELD_IDS.map((fieldId) => ({
    ...fieldSpec(fieldId),
    value: fieldValueOf(snapshot.input, fieldId),
  }));
}

/** 构建题目表单 adapter；instanceId 由调用方按表单实例给定（草稿 id 或 "new"）。 */
export function createChallengeAdapter(
  target: FormTarget,
  getSnapshot: () => ChallengeFormSnapshot,
  commit: (next: ChallengeFormSnapshot) => void,
): FormAdapter {
  return {
    target,
    getContext(): Record<string, FieldValue> {
      const { input } = getSnapshot();
      return {
        mode: input.mode,
        verify_mode: input.verify_mode,
        source: input.source,
        checkpoint_count: input.checkpoints.length,
        attachment_count: input.attachment_ids.length,
      };
    },
    getFields(): FormField[] {
      return challengeFormFields(getSnapshot());
    },
    getRevision(): string {
      return String(getSnapshot().revision);
    },
    applyPatch(patch: ApprovedPatch): ApplyResult {
      const snapshot = getSnapshot();
      let input = snapshot.input;
      for (const field of patch.fields) {
        const fieldId = field.fieldId as ChallengeWritableField;
        if (!FIELD_IDS.includes(fieldId)) return { ok: false, reason: "invalid" };
        input = withValue(input, fieldId, field.value);
      }
      commit({ ...snapshot, input, revision: snapshot.revision + 1 });
      return { ok: true, revision: String(snapshot.revision + 1) };
    },
  };
}

/** 回填目标：新建表单（无草稿 id）的稳定 instanceId。 */
export const CHALLENGE_NEW_INSTANCE_ID = "new";

export function challengeFormTarget(opts: {
  pageKey: string;
  instanceId: string;
  recordId?: string;
  label: string;
  route: string;
}): FormTarget {
  return {
    pageKey: opts.pageKey,
    formKey: CHALLENGE_FORM_KEY,
    instanceId: opts.instanceId,
    recordId: opts.recordId,
    label: opts.label,
    route: opts.route,
  };
}

/** 建议值与当前值是否一致（apply 前「无需变更」跳过判断用）。 */
export function valuesEqual(a: FieldValue, b: FieldValue): boolean {
  if (a === b) return true;
  if (typeof a !== typeof b || a === null || b === null) return false;
  if (Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((v, i) => valuesEqual(v, b[i]));
  if (typeof a === "object" && typeof b === "object") {
    const ao = a as { [key: string]: FieldValue };
    const bo = b as { [key: string]: FieldValue };
    const ak = Object.keys(ao);
    const bk = Object.keys(bo);
    return ak.length === bk.length && ak.every((k) => valuesEqual(ao[k], bo[k]));
  }
  return false;
}

export type { ApplyResult, ApprovedPatch, FieldValue, FormAdapter, FormField, FormTarget };
