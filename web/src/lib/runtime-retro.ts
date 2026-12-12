// 任务运行时复盘（runtime retro）跨端契约的前端类型与纯逻辑。
// 契约来源：docs/plans/2026-12-11-task-retro-center.md「跨端契约」。
// 这里只有读取、人工采纳/验证状态与批量发起的判定；没有任务启动、执行或重跑入口。

export type RuntimeRetroReason = "paused" | "terminal" | "running" | "not_found";

export interface RuntimeRetroEligibility {
  task_id: string;
  eligible: boolean;
  reason: RuntimeRetroReason | string;
}

export type RuntimeRetroBulkStatus = "created" | "existing" | "ineligible" | "not_found" | "failed";

export interface RuntimeRetroBulkResult {
  task_id: string;
  status: RuntimeRetroBulkStatus;
  report_id?: string;
}

export interface RuntimeRetroBulkResponse {
  results: RuntimeRetroBulkResult[];
}

export type RuntimeRetroEvidenceState = "available" | "insufficient";

export interface RuntimeRetroSummary {
  id: string;
  task_id: string;
  created_at: string;
  evidence_state: RuntimeRetroEvidenceState;
}

export interface RuntimeRetroListResponse {
  reports: RuntimeRetroSummary[];
}

export interface RuntimeRetroEvidenceItem {
  // 后端改为可空：null/缺省表示没有可引用的原始事件；不得把账本行号当点位。
  event_id?: string | null;
  // 分类身份的独立编号；与 event_id 解耦，缺失时兼容旧响应。
  evidence_id?: string;
  category: string;
  count: number;
}

// 快照只覆盖最近观察窗口；计数不是历史累计，窗口外事件未知。
export const RUNTIME_RETRO_EVIDENCE_WINDOW_NOTE =
  "计数为快照覆盖的最近观察窗口内的事件数，不是历史累计；窗口外的事件未知。";

export type RuntimeRetroAdoptionState = "pending" | "adopted" | "rejected";
export type RuntimeRetroVerificationState = "unverified" | "verified" | "failed";

export interface RuntimeRetroRecommendation {
  key: string;
  title: string;
  action: string;
  verification: string;
  adoption_state: RuntimeRetroAdoptionState;
  verification_state: RuntimeRetroVerificationState;
}

export type RuntimeRetroCoverage = "complete" | "partial" | "unknown";

export interface RuntimeRetroCoverageNotice {
  tone: "warning" | "info";
  text: string;
}

export interface RuntimeRetroReport extends RuntimeRetroSummary {
  task_status: string;
  // 旧响应可能没有该字段；缺省/未知值按 unknown 处理，不推测任务状态或元数据。
  coverage?: string;
  evidence: RuntimeRetroEvidenceItem[];
  recommendations: RuntimeRetroRecommendation[];
}

export interface RuntimeRetroRecommendationPatch {
  adoption_state?: RuntimeRetroAdoptionState;
  verification_state?: RuntimeRetroVerificationState;
}

const REASON_LABELS: Record<string, string> = {
  paused: "已暂停",
  terminal: "已结束",
  running: "运行中",
  not_found: "未找到",
};

const REASON_MESSAGES: Record<string, string> = {
  paused: "任务已暂停，可基于已提交证据冻结复盘快照。",
  terminal: "任务已结束，可基于已提交证据冻结复盘快照。",
  running: "任务运行中，暂停或结束后才能复盘。",
  not_found: "任务不存在或无权访问。",
};

const BULK_STATUS_LABELS: Record<string, string> = {
  created: "已创建",
  existing: "已存在",
  ineligible: "资格不足",
  not_found: "未找到",
  failed: "失败（可重试）",
};

const ADOPTION_LABELS: Record<RuntimeRetroAdoptionState, string> = {
  pending: "待采纳",
  adopted: "已采纳",
  rejected: "已驳回",
};

const VERIFICATION_LABELS: Record<RuntimeRetroVerificationState, string> = {
  unverified: "未验证",
  verified: "验证通过",
  failed: "验证失败",
};

const EVIDENCE_STATE_LABELS: Record<string, string> = {
  available: "有证据条目",
  insufficient: "证据不足",
};

export const RUNTIME_RETRO_BATCH_LIMIT = 25;

export function eligibilityReasonLabel(reason: string): string {
  return REASON_LABELS[reason] ?? "未知原因";
}

export function eligibilityReasonMessage(reason: string): string {
  return REASON_MESSAGES[reason] ?? `无法复盘（原因：${reason || "未知"}）。`;
}

export function bulkStatusLabel(status: string): string {
  return BULK_STATUS_LABELS[status] ?? `未知状态（${status}）`;
}

export function adoptionStateLabel(state: string): string {
  return ADOPTION_LABELS[state as RuntimeRetroAdoptionState] ?? `未知状态（${state}）`;
}

export function verificationStateLabel(state: string): string {
  return VERIFICATION_LABELS[state as RuntimeRetroVerificationState] ?? `未知状态（${state}）`;
}

export function evidenceStateLabel(state: string): string {
  return EVIDENCE_STATE_LABELS[state] ?? `未知状态（${state}）`;
}

// 覆盖范围只描述快照窗口本身，不推断任务状态变化或缺失元数据。
export function normalizeRuntimeRetroCoverage(value: unknown): RuntimeRetroCoverage {
  return value === "complete" || value === "partial" ? value : "unknown";
}

export function coverageNotice(coverage: RuntimeRetroCoverage): RuntimeRetroCoverageNotice {
  if (coverage === "partial") {
    return {
      tone: "warning",
      text: "覆盖部分：证据来自有界窗口，窗口不完整。",
    };
  }
  if (coverage === "complete") {
    return {
      tone: "info",
      text: "覆盖窗口完整：当时快照未截断，不代表覆盖全部历史。",
    };
  }
  return {
    tone: "warning",
    text: "覆盖未知；以下仅为历史观测，不能据此判断当前任务",
  };
}

// 证据行身份：优先分类身份 evidence_id，其次原始事件，最后退化为序号；
// 无原始事件时仍可渲染，但点位文案固定为「无原始事件」。
export function evidenceKey(item: RuntimeRetroEvidenceItem, index: number): string {
  if (item.evidence_id) return `evidence-${item.evidence_id}`;
  if (item.event_id) return `event-${item.event_id}`;
  return `category-${item.category}-${index}`;
}

export function evidencePointLabel(item: RuntimeRetroEvidenceItem): string {
  return item.event_id ? `事件 #${item.event_id}` : "无原始事件";
}

export function evidenceCategoryLabel(item: RuntimeRetroEvidenceItem): string {
  if (item.evidence_id) return `分类 #${item.evidence_id} · ${item.category}`;
  return item.category;
}

// 批量提交只送当前预览为可复盘的题目；被拦截的题目保留在预览里展示原因。
export function partitionEligible(items: readonly RuntimeRetroEligibility[]): {
  eligibleTaskIds: string[];
  blocked: RuntimeRetroEligibility[];
} {
  const eligibleTaskIds: string[] = [];
  const blocked: RuntimeRetroEligibility[] = [];
  for (const item of items) {
    if (item.eligible) eligibleTaskIds.push(String(item.task_id));
    else blocked.push(item);
  }
  return { eligibleTaskIds, blocked };
}

export function batchLimitError(taskIds: readonly string[]): string {
  if (taskIds.length === 0) return "至少选择一道题目";
  if (taskIds.length > RUNTIME_RETRO_BATCH_LIMIT) {
    return `单次最多 ${RUNTIME_RETRO_BATCH_LIMIT} 道题目（当前 ${taskIds.length}）`;
  }
  return "";
}

export function summarizeBulkResults(results: readonly RuntimeRetroBulkResult[]): {
  total: number;
  created: number;
  existing: number;
  skipped: number;
  failed: number;
} {
  let created = 0;
  let existing = 0;
  let skipped = 0;
  let failed = 0;
  for (const result of results) {
    if (result.status === "created") created += 1;
    else if (result.status === "existing") existing += 1;
    else if (result.status === "failed") failed += 1;
    else skipped += 1;
  }
  return { total: results.length, created, existing, skipped, failed };
}

export function bulkSummaryText(results: readonly RuntimeRetroBulkResult[]): string {
  if (results.length === 0) return "尚未发起批量复盘。";
  const summary = summarizeBulkResults(results);
  return `共 ${summary.total} 道：创建 ${summary.created} · 已存在 ${summary.existing} · 跳过 ${summary.skipped} · 失败 ${summary.failed}`;
}

export function collectReportIds(results: readonly RuntimeRetroBulkResult[]): string[] {
  const ids: string[] = [];
  for (const result of results) {
    if (!result.report_id) continue;
    const id = String(result.report_id);
    if (!ids.includes(id)) ids.push(id);
  }
  return ids;
}

// 服务端取消采纳或驳回时会重置验证；仅用于展示说明，不参与本地推断。
export function adoptionResetsVerification(state: RuntimeRetroAdoptionState): boolean {
  return state !== "adopted";
}

export function isStaleRetroRequest(started: number, current: number): boolean {
  return started !== current;
}
