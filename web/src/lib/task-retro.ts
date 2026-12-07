// 任务复盘 T4：运行选择、报告读回与技能观测展示的纯逻辑。
// 设计：docs/plans/2026-12-03-task-retro-skill-evidence.md §T4。
//
// 本文件不发请求、不判断资格：可复盘的运行只来自 GET /api/tasks/{id}/retro-runs，
// 这里只做 URL 解析、选择计划与文案投影。未知值一律保留原样（带「未知」前缀），
// 不用界面兜底逻辑把「没读到」写成「确认没有」。

export interface RetroRun {
  id: number;
  task_id: number;
  status: string;
  started_at: string;
  ended_at: string | null;
  summary?: unknown;
}

export interface RetroRunsResponse {
  task_id: number;
  default_run_id: number | null;
  runs: RetroRun[];
}

export interface RetroRunEvidence {
  source_kind: string;
  status: string;
  started_at: string;
  ended_at: string | null;
  summary?: unknown;
}

export interface RetroSelectionSnapshot {
  task_id: number;
  run_id: number | null;
  source_state: string;
  source_digest?: string;
  evidence?: RetroRunEvidence;
}

export interface RetroEvidenceRef {
  task_id: number;
  run_id: number;
  check_id: string;
}

export interface RetroDecision {
  task_id: number;
  run_id: number | null;
  state: string;
  basis: string[];
  missing: string[];
  next_step: string;
}

export interface RetroPattern {
  cause: string;
  affected_tasks: number[];
  evidence_refs: RetroEvidenceRef[];
  counter_examples: RetroEvidenceRef[];
}

export interface RetroCandidate {
  type: string;
  target_ref: string;
  target_version: string;
  change: string;
  evidence_refs: RetroEvidenceRef[];
  overturn: string;
  holdout_ref?: RetroEvidenceRef;
}

export interface RetroReport {
  id: number;
  owner_id?: number;
  revision: number;
  created_at?: string;
  selections: RetroSelectionSnapshot[];
  decisions: RetroDecision[];
  patterns: RetroPattern[];
  candidates: RetroCandidate[];
  skill_usage: unknown;
}

export interface RetroSkillUsageSkill {
  skill_id: string;
  skill_revision: string;
  successes: number;
  failures: number;
  hit_tasks: number;
}

export interface RetroSkillUsage {
  selected_runs: number;
  complete_runs: number;
  partial_runs: number;
  unobserved_runs: number;
  state: string;
  successes: number;
  failures: number;
  hit_tasks: number;
  effectiveness?: string;
  skills: RetroSkillUsageSkill[];
}

export interface RetroSkillCatalogEntry {
  skill_id: string;
  name?: string;
  description?: string;
  revision: string;
}

export interface RetroSkillCatalogResponse {
  available: boolean;
  skills: RetroSkillCatalogEntry[];
  observation_mode?: string;
  production_observed?: boolean;
  limitation?: string;
}

const DECISION_LABELS: Record<string, string> = {
  reverify: "建议复验",
  need_evidence: "先补证据",
  no_rerun: "无需重跑",
};

const SOURCE_LABELS: Record<string, string> = {
  ok: "来源可用",
  changed: "来源已变更（冻结快照不变）",
  unavailable: "来源不可用",
  missing: "缺证据",
};

const RUN_STATUS_LABELS: Record<string, string> = {
  running: "进行中",
  succeeded: "成功",
  failed: "失败",
  canceled: "已取消",
};

const OBSERVATION_LABELS: Record<string, string> = {
  complete: "完整观测",
  partial: "部分观测",
  unobserved: "未观测",
  unavailable: "统计不可用",
};

export function retroDecisionLabel(state: string): string {
  if (!state) return "状态缺失";
  return DECISION_LABELS[state] ?? `未知状态：${state}`;
}

export function retroSourceLabel(state: string): string {
  return SOURCE_LABELS[state] ?? `未知来源状态：${state}`;
}

// 运行状态直接展示服务端值：这是事实字段，未知值不改写成中文结论。
export function retroRunStatusLabel(status: string): string {
  return RUN_STATUS_LABELS[status] ?? status;
}

export function retroCandidateTypeLabel(type: string): string {
  if (type === "template") return "共享模板";
  if (type === "skill") return "通用技能";
  if (type === "prompt") return "提示词";
  return type;
}

// 运行与报告时间戳只做展示；解析失败时原样显示，不改写成「未知时间」。
export function formatRetroStamp(value?: string | null): string {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString("zh-CN", { hour12: false });
}

function positiveInt(raw: string | null | undefined): number | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) return null;
  const value = Number(trimmed);
  return Number.isSafeInteger(value) && value > 0 ? value : null;
}

export interface RetroQuery {
  taskIds: number[];
  runChoices: Record<number, number>;
  reportId: number | null;
}

export interface RetroQueryInput {
  tasks?: string | null;
  runs?: string | null;
  report?: string | null;
}

// 只接受升序去重的合法任务 id；运行选择必须挂在本次选中的任务上，
// 否则一个旧链接就能把别的任务/运行塞进生成请求。
export function parseRetroQuery(input: RetroQueryInput): RetroQuery {
  const taskIds: number[] = [];
  for (const item of (input.tasks ?? "").split(",")) {
    const id = positiveInt(item);
    if (id !== null && !taskIds.includes(id)) taskIds.push(id);
  }
  taskIds.sort((left, right) => left - right);
  const selected = new Set(taskIds);

  const runChoices: Record<number, number> = {};
  for (const item of (input.runs ?? "").split(",")) {
    const [taskRaw, runRaw] = item.split(":");
    const taskId = positiveInt(taskRaw);
    const runId = positiveInt(runRaw);
    if (taskId === null || runId === null || !selected.has(taskId)) continue;
    if (runChoices[taskId] === undefined) runChoices[taskId] = runId;
  }

  const reportId = positiveInt(input.report);
  return { taskIds, runChoices, reportId };
}

export interface RetroHrefInput {
  taskIds?: number[];
  runChoices?: Record<number, number>;
  reportId?: number | null;
}

export function retroHref(query: RetroHrefInput): string {
  const base = "/function/tasks/retro";
  const params = new URLSearchParams();
  const taskIds = [...new Set(query.taskIds ?? [])]
    .filter((id) => Number.isSafeInteger(id) && id > 0)
    .sort((left, right) => left - right);
  if (taskIds.length > 0) params.set("tasks", taskIds.join(","));

  const choices = Object.entries(query.runChoices ?? {})
    .map(([task, run]) => [Number(task), Number(run)] as const)
    .filter(([task, run]) => taskIds.includes(task) && Number.isSafeInteger(run) && run > 0)
    .sort((left, right) => left[0] - right[0]);
  if (choices.length > 0) params.set("runs", choices.map(([task, run]) => `${task}:${run}`).join(","));

  if (query.reportId && Number.isSafeInteger(query.reportId) && query.reportId > 0) {
    params.set("report", String(query.reportId));
  }
  const search = params.toString();
  return search ? `${base}?${search}` : base;
}

export interface RetroRunRow {
  taskId: number;
  runs: RetroRun[];
  // 服务端给的最新已结束运行（默认选择）。
  defaultRunId: number | null;
  chosenRunId: number | null;
  // 是否由 URL 显式指定了历史运行。
  explicit: boolean;
  // 有响应且确实没有合格历史运行 = 缺证据；读取失败与仍在加载都不算缺证据。
  missing: boolean;
  loading: boolean;
  error: string;
}

export function planRetroRunRows(
  taskIds: number[],
  responses: Record<number, RetroRunsResponse | undefined>,
  errors: Record<number, string | undefined>,
  runChoices: Record<number, number>,
): RetroRunRow[] {
  return taskIds.map((taskId) => {
    const error = (errors[taskId] ?? "").trim();
    const response = responses[taskId];
    const runs = response?.runs ?? [];
    const runIds = new Set(runs.map((run) => run.id));
    let defaultRunId = response?.default_run_id ?? null;
    if (defaultRunId !== null && !runIds.has(defaultRunId)) {
      defaultRunId = runs.length > 0 ? runs[0].id : null;
    }
    const requested = runChoices[taskId];
    const explicit = requested !== undefined && runIds.has(requested);
    return {
      taskId,
      runs: [...runs],
      defaultRunId,
      chosenRunId: explicit ? requested : defaultRunId,
      explicit,
      missing: response !== undefined && error === "" && runs.length === 0,
      loading: response === undefined && error === "",
      error,
    };
  });
}

export interface RetroSelectionPayload {
  selections: { task_id: number; run_id: number | null }[];
  // 缺证据任务照样提交（run_id null），由服务端在报告里记成 missing。
  missing: number[];
  // 运行读取失败的任务不提交：读不到不等于没有合格历史。
  failed: number[];
}

export function retroSelectionPayload(rows: RetroRunRow[]): RetroSelectionPayload {
  const payload: RetroSelectionPayload = { selections: [], missing: [], failed: [] };
  for (const row of rows) {
    if (row.error) {
      payload.failed.push(row.taskId);
      continue;
    }
    if (row.chosenRunId !== null) {
      payload.selections.push({ task_id: row.taskId, run_id: row.chosenRunId });
      continue;
    }
    if (row.missing) {
      payload.selections.push({ task_id: row.taskId, run_id: null });
      payload.missing.push(row.taskId);
    }
  }
  return payload;
}

export function retroEvidenceRefLabel(ref: RetroEvidenceRef): string {
  return `任务 #${ref.task_id} · 运行 #${ref.run_id} · 检查项 ${ref.check_id}`;
}

// 证据回查原任务；带上报告 id 让详情页能链回本报告。
export function retroEvidenceHref(ref: RetroEvidenceRef, reportId: number | null): string {
  const params = new URLSearchParams({ id: String(ref.task_id) });
  if (reportId && reportId > 0) params.set("report", String(reportId));
  return `/function/tasks/detail?${params.toString()}`;
}

export interface RetroDecisionCounts {
  reverify: number;
  needEvidence: number;
  noRerun: number;
}

export function countRetroDecisionStates(decisions: ReadonlyArray<{ state?: unknown }>): RetroDecisionCounts {
  const counts: RetroDecisionCounts = { reverify: 0, needEvidence: 0, noRerun: 0 };
  for (const decision of decisions) {
    if (decision.state === "reverify") counts.reverify += 1;
    else if (decision.state === "need_evidence") counts.needEvidence += 1;
    else if (decision.state === "no_rerun") counts.noRerun += 1;
  }
  return counts;
}

// 报告有选择但没有对应决策：证据不可解析或缺证据，不能当成「无需重跑」。
export function retroSelectionWithoutDecision(report: {
  selections?: ReadonlyArray<{ task_id: number }>;
  decisions?: ReadonlyArray<{ task_id: number }>;
}): number[] {
  const decided = new Set((report.decisions ?? []).map((decision) => decision.task_id));
  const out: number[] = [];
  for (const selection of report.selections ?? []) {
    if (!decided.has(selection.task_id) && !out.includes(selection.task_id)) out.push(selection.task_id);
  }
  out.sort((left, right) => left - right);
  return out;
}

export interface RetroUsageMetric {
  label: string;
  value: number;
}

export interface RetroUsageSkillView {
  skillId: string;
  skillRevision: string;
  successes: number;
  failures: number;
  hitTasks: number;
}

export interface RetroUsageView {
  state: "complete" | "partial" | "unobserved" | "unavailable";
  label: string;
  metrics: RetroUsageMetric[];
  skills: RetroUsageSkillView[];
  effectiveness: string;
  // 只有完整观测时，0 次调用才是确认结论。
  zeroIsFact: boolean;
  note: string;
}

function usageState(value: string | undefined): RetroUsageView["state"] {
  if (value === "complete" || value === "partial" || value === "unobserved") return value;
  return "unobserved";
}

// 投影技能调用统计。未观测/部分观测不展示零值：没有采集覆盖时，
// 「0 次调用」和「没采到」在界面上必须能区分。
export function projectRetroSkillUsage(usage: RetroSkillUsage | null | undefined): RetroUsageView {
  if (!usage) {
    return {
      state: "unavailable",
      label: OBSERVATION_LABELS.unavailable,
      metrics: [],
      skills: [],
      effectiveness: "",
      zeroIsFact: false,
      note: "统计接口不可用，未取得观测数据；不代表零调用。",
    };
  }
  const state = usageState(usage.state);
  const skills = usage.skills.map((skill) => ({
    skillId: skill.skill_id,
    skillRevision: skill.skill_revision,
    successes: skill.successes,
    failures: skill.failures,
    hitTasks: skill.hit_tasks,
  }));
  const effectiveness = (usage.effectiveness ?? "").trim();

  if (state === "unobserved") {
    return {
      state,
      label: OBSERVATION_LABELS.unobserved,
      metrics: [],
      skills,
      effectiveness,
      zeroIsFact: false,
      note: "未观测：选中运行没有可核对的调用采集记录，不能把零调用当作事实。",
    };
  }
  if (state === "partial") {
    return {
      state,
      label: OBSERVATION_LABELS.partial,
      metrics: [
        { label: "选中运行", value: usage.selected_runs },
        { label: "完整观测运行", value: usage.complete_runs },
        { label: "部分观测运行", value: usage.partial_runs },
        { label: "未观测运行", value: usage.unobserved_runs },
        { label: "成功调用", value: usage.successes },
        { label: "失败调用", value: usage.failures },
        { label: "命中任务", value: usage.hit_tasks },
      ],
      skills,
      effectiveness,
      zeroIsFact: false,
      note: "部分观测：存在未采集或缺覆盖的运行，零调用不等于确认零调用。",
    };
  }
  return {
    state: "complete",
    label: OBSERVATION_LABELS.complete,
    metrics: [
      { label: "选中运行", value: usage.selected_runs },
      { label: "完整观测运行", value: usage.complete_runs },
      { label: "成功调用", value: usage.successes },
      { label: "失败调用", value: usage.failures },
      { label: "命中任务", value: usage.hit_tasks },
    ],
    skills,
    effectiveness,
    zeroIsFact: true,
    note: "完整观测：这些运行已有可核对的采集完成记录，零调用即确认无调用。",
  };
}

export interface RetroFrozenUsageView {
  // frozen = 本报告生成时冻结的统计；no_runs = 报告没有选中任何运行；
  // legacy = 旧版报告的数组快照（生成时未冻结统计）；unavailable = 快照不可解析。
  kind: "frozen" | "no_runs" | "legacy" | "unavailable";
  state: RetroUsageView["state"] | "no_runs" | "legacy";
  label: string;
  metrics: RetroUsageMetric[];
  skills: RetroUsageSkillView[];
  effectiveness: string;
  zeroIsFact: boolean;
  note: string;
}

function nonNegativeInt(value: unknown): number | null {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : null;
}

// 只接受字段完整、计数为非负整数的快照；任何缺项都标为不可用，
// 不用 0 补齐一个没读到的统计。
function readFrozenSkillUsage(raw: Record<string, unknown>): RetroSkillUsage | null {
  const state = typeof raw.state === "string" ? raw.state : "";
  const selectedRuns = nonNegativeInt(raw.selected_runs);
  const completeRuns = nonNegativeInt(raw.complete_runs);
  const partialRuns = nonNegativeInt(raw.partial_runs);
  const unobservedRuns = nonNegativeInt(raw.unobserved_runs);
  const successes = nonNegativeInt(raw.successes);
  const failures = nonNegativeInt(raw.failures);
  const hitTasks = nonNegativeInt(raw.hit_tasks);
  if (
    state === "" ||
    [selectedRuns, completeRuns, partialRuns, unobservedRuns, successes, failures, hitTasks].includes(null)
  ) {
    return null;
  }
  if (!Array.isArray(raw.skills)) return null;
  const skills: RetroSkillUsageSkill[] = [];
  for (const item of raw.skills) {
    if (!item || typeof item !== "object") return null;
    const row = item as Record<string, unknown>;
    const skillId = typeof row.skill_id === "string" ? row.skill_id : "";
    const skillRevision = typeof row.skill_revision === "string" ? row.skill_revision : "";
    const skillSuccesses = nonNegativeInt(row.successes);
    const skillFailures = nonNegativeInt(row.failures);
    const skillHitTasks = nonNegativeInt(row.hit_tasks);
    if (!skillId || !skillRevision || skillSuccesses === null || skillFailures === null || skillHitTasks === null) {
      return null;
    }
    skills.push({
      skill_id: skillId,
      skill_revision: skillRevision,
      successes: skillSuccesses,
      failures: skillFailures,
      hit_tasks: skillHitTasks,
    });
  }
  return {
    selected_runs: selectedRuns as number,
    complete_runs: completeRuns as number,
    partial_runs: partialRuns as number,
    unobserved_runs: unobservedRuns as number,
    state,
    successes: successes as number,
    failures: failures as number,
    hit_tasks: hitTasks as number,
    effectiveness: typeof raw.effectiveness === "string" ? raw.effectiveness : undefined,
    skills,
  };
}

const LEGACY_USAGE_NOTE =
  "旧版报告：生成于技能统计冻结之前，没有冻结的调用统计；重新生成报告才会冻结。下方按当前观测读取的分任务统计不是本报告的结论。";
const NO_RUN_USAGE_NOTE = "本报告没有选中任何运行，没有可汇总的调用观测；零调用不是结论。";
const UNREADABLE_USAGE_NOTE = "报告里的技能统计快照不可解析；不借用零值。";

// 投影报告冻结的 skill_usage。旧版报告存的是空数组，必须标成旧快照而不是
// 「确认零调用」；新报告的「无运行」状态同样不展示调用计数。
export function projectRetroFrozenSkillUsage(raw: unknown): RetroFrozenUsageView {
  if (Array.isArray(raw)) {
    return {
      kind: "legacy",
      state: "legacy",
      label: "旧版报告（未冻结）",
      metrics: [],
      skills: [],
      effectiveness: "",
      zeroIsFact: false,
      note: LEGACY_USAGE_NOTE,
    };
  }
  if (raw && typeof raw === "object") {
    const record = raw as Record<string, unknown>;
    if (record.state === "no_runs") {
      const note = typeof record.note === "string" && record.note.trim() !== "" ? record.note : NO_RUN_USAGE_NOTE;
      return {
        kind: "no_runs",
        state: "no_runs",
        label: "无选中运行",
        metrics: [],
        skills: [],
        effectiveness: "",
        zeroIsFact: false,
        note,
      };
    }
    const usage = readFrozenSkillUsage(record);
    if (usage) {
      const view = projectRetroSkillUsage(usage);
      return { kind: "frozen", ...view, note: `报告生成时冻结。${view.note}` };
    }
  }
  return {
    kind: "unavailable",
    state: "unavailable",
    label: OBSERVATION_LABELS.unavailable,
    metrics: [],
    skills: [],
    effectiveness: "",
    zeroIsFact: false,
    note: UNREADABLE_USAGE_NOTE,
  };
}

export interface RetroCatalogEntryView {
  skillId: string;
  name: string;
  description: string;
  revision: string;
}

export interface RetroCatalogView {
  kind: "available" | "empty" | "unavailable";
  entries: RetroCatalogEntryView[];
  reason: string;
}

export function projectRetroSkillCatalog(response: RetroSkillCatalogResponse | null | undefined): RetroCatalogView {
  if (!response) {
    return { kind: "unavailable", entries: [], reason: "技能目录接口不可用" };
  }
  if (!response.available) {
    return { kind: "empty", entries: [], reason: "范围目录未接线：未纳入范围的技能不展示" };
  }
  return {
    kind: "available",
    entries: response.skills.map((skill) => ({
      skillId: skill.skill_id,
      name: skill.name ?? "",
      description: skill.description ?? "",
      revision: skill.revision,
    })),
    reason: "",
  };
}
