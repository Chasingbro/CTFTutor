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

// ---- AI 深度复盘（LLM Judge，计划 P3-3）----
// 这里的类型全部可选/可缺省：旧响应没有 judge 对象；payload 只在 status === "done" 时有值；
// 提案字段只描述后端已校验过的结构，前端不从模型输出自行推断。

export type RuntimeRetroJudgeStatus = "none" | "queued" | "running" | "done" | "failed";

export interface RuntimeRetroRootCause {
  id: string;
  summary: string;
  detail?: string;
  // 证据引用形如 "intent:12" / "tool:nmap"：诊断依据标签，不是可点击点位。
  evidence?: string[];
}

export type RuntimeRetroKBProposalKind = "concept" | "technique" | "tool" | "heuristic";

export interface RuntimeRetroKBProposal {
  id: string;
  name: string;
  category: string;
  kind: RuntimeRetroKBProposalKind | string;
  content: string;
}

export interface RuntimeRetroSkillProposal {
  id: string;
  skill_name: string;
  section: string;
  patch: string;
  patch_summary: string;
}

// 策略键只可能是这七个；值类型随键变化（枚举字符串 / 布尔 / 1–3 或 0–2 的整数）。
export type RuntimeRetroStrategyKey =
  | "attitude_strategy"
  | "scout_first"
  | "easy_concurrency"
  | "medium_concurrency"
  | "hard_concurrency"
  | "scout_slots"
  | "network_mode";

export interface RuntimeRetroStrategyProposal {
  id: string;
  key: RuntimeRetroStrategyKey | string;
  value: string | number | boolean;
  reason: string;
}

export interface RuntimeRetroJudgePayload {
  model?: string;
  generated_at?: string;
  evidence_bytes?: number;
  root_causes?: RuntimeRetroRootCause[];
  kb_proposals?: RuntimeRetroKBProposal[];
  skill_proposals?: RuntimeRetroSkillProposal[];
  strategy_proposals?: RuntimeRetroStrategyProposal[];
  // 模型输出里被后端拒绝的键（如 posture）：已丢弃，不参与落盘。
  rejected_fields?: string[];
}

export type RuntimeRetroJudgeDecisionState = "adopted" | "ignored";

export interface RuntimeRetroJudgeDecisionResult {
  kind?: string;
  node_id?: string;
  status?: string;
}

export interface RuntimeRetroJudgeDecision {
  state: RuntimeRetroJudgeDecisionState | string;
  at?: string;
  result?: RuntimeRetroJudgeDecisionResult;
}

export interface RuntimeRetroJudge {
  status: RuntimeRetroJudgeStatus | string;
  error?: string;
  updated_at?: string | null;
  payload?: RuntimeRetroJudgePayload | null;
  // 提案 id → 决策；没有决策的提案不出现在这里。
  decisions?: Record<string, RuntimeRetroJudgeDecision>;
}

export interface RuntimeRetroJudgeStartResponse {
  ok: boolean;
  judge_status?: string;
}

export interface RuntimeRetroProposalDecisionResponse {
  ok: boolean;
  decision?: RuntimeRetroJudgeDecision;
}

export interface RuntimeRetroReport extends RuntimeRetroSummary {
  task_status: string;
  // 旧响应可能没有该字段；缺省/未知值按 unknown 处理，不推测任务状态或元数据。
  coverage?: string;
  evidence: RuntimeRetroEvidenceItem[];
  recommendations: RuntimeRetroRecommendation[];
  // 旧响应没有 judge 对象；缺省按「未启动」展示，不发起任何自动行动。
  judge?: RuntimeRetroJudge;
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

// ---- Judge 状态与提案展示（纯函数；界面与控制器共用同一套判定）----

export const RUNTIME_RETRO_JUDGE_POLL_INTERVAL_MS = 3000;

const JUDGE_STATUS_LABELS: Record<string, string> = {
  none: "未启动",
  queued: "排队中",
  running: "生成中",
  done: "已完成",
  failed: "生成失败",
};

const PROPOSAL_DECISION_LABELS: Record<string, string> = {
  adopted: "已采纳",
  ignored: "已忽略",
};

const KB_PROPOSAL_KIND_LABELS: Record<string, string> = {
  concept: "概念",
  technique: "技巧",
  tool: "工具",
  heuristic: "启发式",
};

const STRATEGY_KEY_LABELS: Record<string, string> = {
  attitude_strategy: "出题顺序策略",
  scout_first: "先侦察",
  easy_concurrency: "简单题并发",
  medium_concurrency: "中等题并发",
  hard_concurrency: "困难题并发",
  scout_slots: "侦察槽位",
  network_mode: "网络模式",
};

const STRATEGY_VALUE_LABELS: Record<string, string> = {
  easy_first: "先易后难",
  hard_first: "先难后易",
  score_ratio: "按分值比",
  balanced: "均衡",
  auto: "自动",
  local_online: "本地在线",
  remote_offline: "远程离线",
};

export function judgeStatusLabel(status: string): string {
  return JUDGE_STATUS_LABELS[status] ?? `未知状态（${status || "未知"}）`;
}

export function proposalDecisionLabel(state: string): string {
  return PROPOSAL_DECISION_LABELS[state] ?? `未知状态（${state || "未知"}）`;
}

export function kbProposalKindLabel(kind: string): string {
  return KB_PROPOSAL_KIND_LABELS[kind] ?? (kind || "未知类型");
}

export function strategyKeyLabel(key: string): string {
  return STRATEGY_KEY_LABELS[key] ?? key;
}

// 布尔/整数/枚举值统一成可读文案；未知值原样返回，不猜测含义。
export function strategyValueLabel(value: string | number | boolean): string {
  if (typeof value === "boolean") return value ? "开启" : "关闭";
  if (typeof value === "number") return String(value);
  return STRATEGY_VALUE_LABELS[value] ?? value;
}

// 只有排队/生成中才需要轮询；none/done/failed 与未知值一律停轮询。
export function judgeShouldPoll(status: string): boolean {
  return status === "queued" || status === "running";
}

// 提案 id → 决策；未决策返回 null，界面据此启用「采纳落盘 / 忽略」。
export function judgeProposalDecision(
  judge: RuntimeRetroJudge | undefined,
  proposalId: string,
): RuntimeRetroJudgeDecision | null {
  if (!judge?.decisions) return null;
  return judge.decisions[proposalId] ?? null;
}

export function judgeRejectedFieldsNotice(fields: readonly string[] | undefined): string {
  if (!fields || fields.length === 0) return "";
  return `模型输出了被拒绝的键（${fields.join("、")}），已丢弃。`;
}
