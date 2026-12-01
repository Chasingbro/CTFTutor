"use client";

// 平台找题筛选的 FormAdapter（P4，formKey="platform_challenge_filter"）。
// 只登记页面能落实的 search / candidateKeys：category / difficulty / unsolvedOnly
// 在服务端注册表里存在但本页没有对应过滤 UI，不上送也不登记——模型只能就快照内
// 字段提案，未登记字段天然 fail-closed。
// candidateKeys 是替换语义的完整勾选集合；提案值每一项都必须属于当前已加载候选
// 快照，非快照成员整批 invalid（零写入）。回填只改本地输入与勾选，绝不触发
// 刷新 / 请求 / 导入 / 预览 / 建题。

import type {
  ApplyResult,
  ApprovedPatch,
  FieldValue,
  FormAdapter,
  FormField,
  FormTarget,
} from "../../assistant/form-contract";

export const CATALOG_FORM_KEY = "platform_challenge_filter";

/** 与服务端 candidateKeys maxItems 对齐。 */
export const CATALOG_MAX_CANDIDATE_KEYS = 50;

/** 实例 ID 前缀；完整实例 ID 由 catalogFilterInstanceId 绑定账号/集合/加载世代。 */
export const CATALOG_FILTER_INSTANCE_PREFIX = "platform-challenge-filter";

/**
 * 实例身份必须绑定账号/集合/候选加载世代（SFA-P4-02）：切账号、切集合或重新加载
 * 开始时旧实例立即 endInstance 终结、世代递增，慢响应期间旧候选不再可提案/可回填；
 * 不同账号/集合下相同题目 ID 也无法借共享实例互相污染。
 */
export function catalogFilterInstanceId(opts: { accountId: string; ground: string; generation: number }): string {
  return `${CATALOG_FILTER_INSTANCE_PREFIX}:acct=${opts.accountId}:ground=${opts.ground || "all"}:gen=${opts.generation}`;
}

/** 页面已主动加载的候选条目：只有非秘密的 id / 标题 / 赛道 / 难度。 */
export type CatalogCandidate = {
  id: string;
  title: string;
  category: string;
  difficulty: string;
};

export type CatalogFilterSnapshot = {
  /** 题名关键词（manual 页签的本地过滤输入，不触发请求）。 */
  search: string;
  /** 当前完整勾选集合（替换语义）。 */
  selectedKeys: string[];
  /** 当前页已加载候选；提案里的 candidateKeys 成员必须出自这里。 */
  candidates: CatalogCandidate[];
  /** 覆盖范围元数据：服务端总数与当前分页。 */
  total: number;
  page: number;
  totalPage: number;
  revision: number;
};

const FIELD_IDS = ["search", "candidateKeys"] as const;
export type CatalogWritableField = (typeof FIELD_IDS)[number];

export function catalogFilterFields(snapshot: CatalogFilterSnapshot): FormField[] {
  return [
    { fieldId: "search", label: "题名关键词", type: "string", value: snapshot.search, required: false },
    {
      fieldId: "candidateKeys",
      label: "勾选的题目（完整集合）",
      type: "array",
      value: snapshot.selectedKeys,
      required: false,
    },
  ];
}

export function createCatalogFilterAdapter(
  target: FormTarget,
  getSnapshot: () => CatalogFilterSnapshot,
  commit: (next: CatalogFilterSnapshot) => void,
): FormAdapter {
  return {
    target,
    getContext(): Record<string, FieldValue> {
      const snapshot = getSnapshot();
      return {
        loaded_count: snapshot.candidates.length,
        total: snapshot.total,
        page: snapshot.page,
        total_page: snapshot.totalPage,
        candidates: snapshot.candidates.map((c) => ({
          id: c.id,
          title: c.title,
          category: c.category,
          difficulty: c.difficulty,
        })),
      };
    },
    getFields(): FormField[] {
      return catalogFilterFields(getSnapshot());
    },
    getRevision(): string {
      return String(getSnapshot().revision);
    },
    applyPatch(patch: ApprovedPatch): ApplyResult {
      const snapshot = getSnapshot();
      let search = snapshot.search;
      let selectedKeys = snapshot.selectedKeys;
      for (const field of patch.fields) {
        const fieldId = field.fieldId as CatalogWritableField;
        // 服务端注册表之外的字段（含一切秘密字段）整批拒绝。
        if (!FIELD_IDS.includes(fieldId)) return { ok: false, reason: "invalid" };
        if (fieldId === "search") {
          if (typeof field.value !== "string") return { ok: false, reason: "invalid" };
          search = field.value;
          continue;
        }
        // candidateKeys：数组、字符串项、无重复，且每一项都必须是当前已加载候选。
        if (!Array.isArray(field.value)) return { ok: false, reason: "invalid" };
        if (field.value.length > CATALOG_MAX_CANDIDATE_KEYS) return { ok: false, reason: "invalid" };
        const known = new Set(snapshot.candidates.map((c) => c.id));
        const seen = new Set<string>();
        const nextKeys: string[] = [];
        for (const item of field.value) {
          if (typeof item !== "string" || item === "" || seen.has(item)) {
            return { ok: false, reason: "invalid" };
          }
          seen.add(item);
          if (!known.has(item)) return { ok: false, reason: "invalid" };
          nextKeys.push(item);
        }
        selectedKeys = nextKeys;
      }
      const revision = snapshot.revision + 1;
      commit({ ...snapshot, search, selectedKeys, revision });
      return { ok: true, revision: String(revision) };
    },
  };
}

export function catalogFilterTarget(opts: {
  pageKey: string;
  instanceId: string;
  label: string;
  route: string;
}): FormTarget {
  return {
    pageKey: opts.pageKey,
    formKey: CATALOG_FORM_KEY,
    instanceId: opts.instanceId,
    label: opts.label,
    route: opts.route,
  };
}
