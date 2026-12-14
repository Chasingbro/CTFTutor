import type {
  RuntimeRetroAdoptionState,
  RuntimeRetroBulkResponse,
  RuntimeRetroBulkResult,
  RuntimeRetroEligibility,
  RuntimeRetroJudgeStartResponse,
  RuntimeRetroListResponse,
  RuntimeRetroProposalDecisionResponse,
  RuntimeRetroRecommendation,
  RuntimeRetroRecommendationPatch,
  RuntimeRetroReport,
  RuntimeRetroSummary,
  RuntimeRetroVerificationState,
} from "./runtime-retro";

// 复盘视图与批量对话框的异步控制器。
// 界面只消费控制器快照；代次（selection/session）在响应落地时双重校验，
// 保证切换报告、关闭对话框或变更任务集合后，旧响应不写状态、不触发后续加载。

// 契约要求每次 PATCH 只改一项；验证必须先采纳。返回空串表示可以提交。
// 放在控制器里，保证界面按钮与异步守卫共用同一套规则。
const ADOPTION_VALUES: RuntimeRetroAdoptionState[] = ["pending", "adopted", "rejected"];
const VERIFICATION_VALUES: RuntimeRetroVerificationState[] = ["unverified", "verified", "failed"];
// 本地拦截文案（judge decisions 只会是这两个状态）；展示层标签仍以 runtime-retro.ts 为准。
const DECISION_STATE_TEXT: Record<string, string> = { adopted: "已采纳", ignored: "已忽略" };

export function recommendationPatchError(
  recommendation: RuntimeRetroRecommendation,
  patch: RuntimeRetroRecommendationPatch,
): string {
  const hasAdoption = patch.adoption_state !== undefined;
  const hasVerification = patch.verification_state !== undefined;
  if (!hasAdoption && !hasVerification) return "每次只能更新一项状态";
  if (hasAdoption && hasVerification) return "每次只能更新一项状态";
  if (hasAdoption && !ADOPTION_VALUES.includes(patch.adoption_state as RuntimeRetroAdoptionState)) {
    return "采纳状态无效";
  }
  if (hasVerification && !VERIFICATION_VALUES.includes(patch.verification_state as RuntimeRetroVerificationState)) {
    return "验证状态无效";
  }
  if (hasVerification && recommendation.adoption_state !== "adopted") {
    return "先采纳建议后才能验证";
  }
  return "";
}

export type PreviewState =
  | { status: "loading" }
  | { status: "ready"; eligibility: RuntimeRetroEligibility }
  | { status: "error"; message: string };

export interface ReportViewSnapshot {
  reportId: string;
  report: RuntimeRetroReport | null;
  loading: boolean;
  error: string;
  actionError: string;
  busyKey: string;
  // Judge 启动请求在途（POST 已发出、回读未落地）；用于按钮文案与防重复触发。
  judging: boolean;
  // Judge 启动/提案采纳失败信息；与建议区 actionError 分开，避免串位。
  judgeError: string;
}

// busyKey 只有一份，动作互斥：judge、每条提案、每条建议用不同 key 避免误判「同一按钮」。
export const JUDGE_BUSY_KEY = "judge";
export function proposalBusyKey(proposalId: string): string {
  return `proposal:${proposalId}`;
}

export interface RuntimeRetroReportApi {
  getReport: (reportId: string) => Promise<RuntimeRetroReport>;
  patchRecommendation: (
    reportId: string,
    key: string,
    patch: RuntimeRetroRecommendationPatch,
  ) => Promise<{ ok: boolean }>;
  startJudge: (reportId: string) => Promise<RuntimeRetroJudgeStartResponse>;
  adoptProposal: (reportId: string, proposalId: string) => Promise<RuntimeRetroProposalDecisionResponse>;
  ignoreProposal: (reportId: string, proposalId: string) => Promise<RuntimeRetroProposalDecisionResponse>;
}

export interface ReportController {
  getSnapshot: () => ReportViewSnapshot;
  select: (reportId: string) => void;
  refresh: () => void;
  updateRecommendation: (
    recommendation: RuntimeRetroRecommendation,
    patch: RuntimeRetroRecommendationPatch,
  ) => Promise<void>;
  // 启动异步 Judge；已排队/生成中时不重复提交。
  startJudge: () => Promise<void>;
  // 提案只做「采纳落盘」或「忽略」；已有决策的提案不再提交。
  adoptProposal: (proposalId: string) => Promise<void>;
  ignoreProposal: (proposalId: string) => Promise<void>;
}

const EMPTY_REPORT_VIEW: ReportViewSnapshot = {
  reportId: "",
  report: null,
  loading: false,
  error: "",
  actionError: "",
  busyKey: "",
  judging: false,
  judgeError: "",
};

export function initialReportView(): ReportViewSnapshot {
  return { ...EMPTY_REPORT_VIEW };
}

export function createReportController(
  api: RuntimeRetroReportApi,
  onChange: (snapshot: ReportViewSnapshot) => void,
): ReportController {
  let snapshot: ReportViewSnapshot = EMPTY_REPORT_VIEW;
  let generation = 0;
  let selectedId = "";

  const emit = (patch: Partial<ReportViewSnapshot>) => {
    snapshot = { ...snapshot, ...patch };
    onChange(snapshot);
  };

  const isCurrent = (startedGeneration: number, reportId: string) =>
    startedGeneration === generation && reportId === selectedId;

  const load = async (reportId: string, startedGeneration: number) => {
    try {
      const report = await api.getReport(reportId);
      if (!isCurrent(startedGeneration, reportId)) return;
      // 回读落地即视为「启动中」结束：judge 状态与 decisions 都从这份快照读，
      // 失败原因（judge.error）由界面直接读 report.judge，不复制进本地快照。
      emit({ report, loading: false, error: "", judging: false });
    } catch (cause) {
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({
        report: null,
        loading: false,
        error: cause instanceof Error ? cause.message : "读取复盘报告失败",
      });
    }
  };

  const select = (reportId: string) => {
    generation += 1;
    selectedId = reportId;
    snapshot = {
      reportId,
      report: null,
      loading: Boolean(reportId),
      error: "",
      actionError: "",
      busyKey: "",
      judging: false,
      judgeError: "",
    };
    onChange(snapshot);
    if (reportId) void load(reportId, generation);
  };

  const refresh = () => {
    if (!selectedId || snapshot.busyKey) return;
    generation += 1;
    const reportId = selectedId;
    emit({ loading: true, error: "", actionError: "", judgeError: "" });
    void load(reportId, generation);
  };

  const updateRecommendation = async (
    recommendation: RuntimeRetroRecommendation,
    patch: RuntimeRetroRecommendationPatch,
  ) => {
    const report = snapshot.report;
    if (!report || String(report.id) !== selectedId) return;
    if (snapshot.busyKey) return;
    const invalid = recommendationPatchError(recommendation, patch);
    if (invalid) {
      emit({ actionError: invalid });
      return;
    }
    const startedGeneration = generation;
    const reportId = selectedId;
    emit({ busyKey: recommendation.key, actionError: "" });
    try {
      await api.patchRecommendation(reportId, recommendation.key, patch);
      if (!isCurrent(startedGeneration, reportId)) return;
      await load(reportId, startedGeneration);
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({ busyKey: "" });
    } catch (cause) {
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({
        actionError: cause instanceof Error ? cause.message : "更新建议状态失败",
        busyKey: "",
      });
    }
  };

  // 启动 Judge：已在排队/生成中时不重复提交（后端也会 409，这里先挡一次误点）。
  const startJudge = async () => {
    const report = snapshot.report;
    if (!report || String(report.id) !== selectedId) return;
    if (snapshot.busyKey) return;
    const status = report.judge?.status ?? "none";
    if (status === "queued" || status === "running") {
      emit({ judgeError: "AI 复盘已在运行，等待当前结果即可" });
      return;
    }
    const startedGeneration = generation;
    const reportId = selectedId;
    emit({ busyKey: JUDGE_BUSY_KEY, judging: true, judgeError: "" });
    try {
      await api.startJudge(reportId);
      if (!isCurrent(startedGeneration, reportId)) return;
      // 成功后整份重读：状态与提案全部来自服务端，前端不本地推进状态机。
      await load(reportId, startedGeneration);
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({ busyKey: "", judging: false });
    } catch (cause) {
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({
        judging: false,
        busyKey: "",
        judgeError: cause instanceof Error ? cause.message : "启动 AI 复盘失败",
      });
    }
  };

  // 采纳/忽略共用一条路径：本地已决的提案不再提交（避免无谓 409），
  // 服务端 409/400 的 {error} 直接落到 judgeError。
  const decideProposal = async (proposalId: string, action: "adopt" | "ignore") => {
    const report = snapshot.report;
    if (!report || String(report.id) !== selectedId) return;
    if (snapshot.busyKey) return;
    const id = String(proposalId);
    if (!id) return;
    const existing = report.judge?.decisions?.[id];
    if (existing) {
      emit({ judgeError: `该提案已处理（${DECISION_STATE_TEXT[existing.state] ?? existing.state}）` });
      return;
    }
    const startedGeneration = generation;
    const reportId = selectedId;
    emit({ busyKey: proposalBusyKey(id), judgeError: "" });
    try {
      if (action === "adopt") await api.adoptProposal(reportId, id);
      else await api.ignoreProposal(reportId, id);
      if (!isCurrent(startedGeneration, reportId)) return;
      await load(reportId, startedGeneration);
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({ busyKey: "" });
    } catch (cause) {
      if (!isCurrent(startedGeneration, reportId)) return;
      emit({
        busyKey: "",
        judgeError: cause instanceof Error ? cause.message : action === "adopt" ? "采纳提案失败" : "忽略提案失败",
      });
    }
  };

  const adoptProposal = (proposalId: string) => decideProposal(proposalId, "adopt");
  const ignoreProposal = (proposalId: string) => decideProposal(proposalId, "ignore");

  return {
    getSnapshot: () => snapshot,
    select,
    refresh,
    updateRecommendation,
    startJudge,
    adoptProposal,
    ignoreProposal,
  };
}

export interface BatchSnapshot {
  taskIds: string[];
  previews: Record<string, PreviewState>;
  previewing: boolean;
  creating: boolean;
  retrying: boolean;
  retryArmed: boolean;
  results: RuntimeRetroBulkResult[];
  error: string;
}

export interface RuntimeRetroBatchApi {
  eligibility: (taskId: string) => Promise<RuntimeRetroEligibility>;
  create: (taskIds: string[]) => Promise<RuntimeRetroBulkResponse>;
}

export interface BatchController {
  getSnapshot: () => BatchSnapshot;
  start: (taskIds: string[]) => void;
  close: () => void;
  preview: () => Promise<void>;
  create: () => Promise<void>;
  prepareRetry: () => Promise<void>;
  retry: () => Promise<void>;
  cancelRetry: () => void;
}

const EMPTY_BATCH: BatchSnapshot = {
  taskIds: [],
  previews: {},
  previewing: false,
  creating: false,
  retrying: false,
  retryArmed: false,
  results: [],
  error: "",
};

export function failedTaskIds(results: readonly RuntimeRetroBulkResult[]): string[] {
  return results.filter((item) => item.status === "failed").map((item) => String(item.task_id));
}

export function mergeBulkResults(
  previous: readonly RuntimeRetroBulkResult[],
  incoming: readonly RuntimeRetroBulkResult[],
): RuntimeRetroBulkResult[] {
  const merged = previous.map((item) => ({ ...item }));
  const index = new Map(merged.map((item, position) => [String(item.task_id), position]));
  for (const item of incoming) {
    const key = String(item.task_id);
    const position = index.get(key);
    if (position === undefined) {
      index.set(key, merged.length);
      merged.push({ ...item });
    } else {
      merged[position] = { ...item };
    }
  }
  return merged;
}

export function eligiblePreviewIds(previews: Record<string, PreviewState>, taskIds: readonly string[]): string[] {
  const ids: string[] = [];
  for (const id of taskIds) {
    const preview = previews[id];
    if (preview?.status === "ready" && preview.eligibility.eligible) ids.push(String(id));
  }
  return ids;
}

function mergePreviews(
  current: Record<string, PreviewState>,
  ids: readonly string[],
  settled: PromiseSettledResult<RuntimeRetroEligibility>[],
): Record<string, PreviewState> {
  const next = { ...current };
  settled.forEach((outcome, position) => {
    const id = ids[position];
    if (outcome.status === "fulfilled") {
      next[id] = { status: "ready", eligibility: outcome.value };
    } else {
      next[id] = {
        status: "error",
        message: outcome.reason instanceof Error ? outcome.reason.message : "资格检查失败",
      };
    }
  });
  return next;
}

export function initialBatchSnapshot(): BatchSnapshot {
  return { ...EMPTY_BATCH, previews: {} };
}

export function createBatchController(
  api: RuntimeRetroBatchApi,
  onChange: (snapshot: BatchSnapshot) => void,
): BatchController {
  let snapshot: BatchSnapshot = EMPTY_BATCH;
  let session = 0;
  let previewOperation = 0;
  let retryOperation = 0;

  const emit = (patch: Partial<BatchSnapshot>) => {
    snapshot = { ...snapshot, ...patch };
    onChange(snapshot);
  };

  const runPreview = async (ids: string[], startedSession: number, operation: number) => {
    const settled = await Promise.allSettled(ids.map((id) => api.eligibility(id)));
    if (startedSession !== session || operation !== previewOperation) return;
    emit({ previews: mergePreviews(snapshot.previews, ids, settled), previewing: false });
  };

  const start = (taskIds: string[]) => {
    session += 1;
    previewOperation += 1;
    retryOperation += 1;
    const unique = [...new Set(taskIds.map(String))];
    const previews: Record<string, PreviewState> = {};
    for (const id of unique) previews[id] = { status: "loading" };
    snapshot = {
      taskIds: unique,
      previews,
      previewing: unique.length > 0,
      creating: false,
      retrying: false,
      retryArmed: false,
      results: [],
      error: "",
    };
    onChange(snapshot);
    if (unique.length > 0) {
      void runPreview(unique, session, previewOperation);
    }
  };

  const close = () => {
    session += 1;
    previewOperation += 1;
    retryOperation += 1;
    snapshot = EMPTY_BATCH;
    onChange(snapshot);
  };

  const preview = async () => {
    if (snapshot.taskIds.length === 0 || snapshot.results.length > 0) return;
    previewOperation += 1;
    const startedSession = session;
    const operation = previewOperation;
    const previews: Record<string, PreviewState> = {};
    for (const id of snapshot.taskIds) previews[id] = { status: "loading" };
    emit({ previews, previewing: true, error: "" });
    await runPreview(snapshot.taskIds, startedSession, operation);
  };

  const submit = async (ids: string[], startedSession: number) => {
    emit({ creating: true, error: "" });
    try {
      const response = await api.create(ids);
      if (startedSession !== session) return;
      emit({ results: mergeBulkResults(snapshot.results, response.results), creating: false });
    } catch (cause) {
      if (startedSession !== session) return;
      emit({
        creating: false,
        error: cause instanceof Error ? cause.message : "批量发起复盘失败",
      });
    }
  };

  const create = async () => {
    if (snapshot.creating || snapshot.results.length > 0) return;
    const ids = eligiblePreviewIds(snapshot.previews, snapshot.taskIds);
    if (ids.length === 0) return;
    await submit(ids, session);
  };

  const prepareRetry = async () => {
    if (snapshot.creating || snapshot.retrying) return;
    const ids = failedTaskIds(snapshot.results);
    if (ids.length === 0) return;
    retryOperation += 1;
    const startedSession = session;
    const operation = retryOperation;
    emit({
      retrying: true,
      retryArmed: false,
      error: "",
      previews: {
        ...snapshot.previews,
        ...Object.fromEntries(ids.map((id) => [id, { status: "loading" } as PreviewState])),
      },
    });
    const settled = await Promise.allSettled(ids.map((id) => api.eligibility(id)));
    if (startedSession !== session || operation !== retryOperation) return;
    emit({
      previews: mergePreviews(snapshot.previews, ids, settled),
      retrying: false,
      retryArmed: true,
    });
  };

  const retry = async () => {
    if (snapshot.creating || !snapshot.retryArmed) return;
    const failed = failedTaskIds(snapshot.results);
    const ids = eligiblePreviewIds(snapshot.previews, failed);
    emit({ retryArmed: false });
    if (ids.length === 0) {
      emit({ error: "失败项当前不可复盘（见资格原因）" });
      return;
    }
    await submit(ids, session);
  };

  const cancelRetry = () => {
    if (snapshot.creating) return;
    retryOperation += 1;
    emit({ retryArmed: false, retrying: false });
  };

  return {
    getSnapshot: () => snapshot,
    start,
    close,
    preview,
    create,
    prepareRetry,
    retry,
    cancelRetry,
  };
}

export type TaskRetroAttempt =
  | { kind: "idle" }
  | { kind: "submitting" }
  | { kind: "result"; result: RuntimeRetroBulkResult }
  | { kind: "unconfirmed"; message: string };

export interface TaskRetroSnapshot {
  taskId: string;
  eligibility: RuntimeRetroEligibility | null;
  reports: RuntimeRetroSummary[];
  selectedId: string;
  loading: boolean;
  refreshing: boolean;
  confirming: boolean;
  attempt: TaskRetroAttempt;
  error: string;
}

export interface RuntimeRetroTaskApi {
  eligibility: (taskId: string) => Promise<RuntimeRetroEligibility>;
  listReports: () => Promise<RuntimeRetroListResponse>;
  create: (taskIds: string[]) => Promise<RuntimeRetroBulkResponse>;
}

export interface TaskRetroController {
  getSnapshot: () => TaskRetroSnapshot;
  selectTask: (taskId: string) => void;
  selectReport: (reportId: string) => void;
  beginConfirm: () => void;
  cancelConfirm: () => void;
  confirmCreate: () => Promise<void>;
  refreshReports: () => Promise<void>;
  reload: () => void;
}

function emptyTaskSnapshot(): TaskRetroSnapshot {
  return {
    taskId: "",
    eligibility: null,
    reports: [],
    selectedId: "",
    loading: false,
    refreshing: false,
    confirming: false,
    attempt: { kind: "idle" },
    error: "",
  };
}

export function initialTaskSnapshot(): TaskRetroSnapshot {
  return emptyTaskSnapshot();
}

// 单任务复盘：每次尝试从「人工确认」开始并清空上次结果提示。
// 无创建响应只标为「结果未确认」；刷新只读列表，不自动重发。
export function createTaskRetroController(
  api: RuntimeRetroTaskApi,
  onChange: (snapshot: TaskRetroSnapshot) => void,
): TaskRetroController {
  let snapshot: TaskRetroSnapshot = emptyTaskSnapshot();
  let generation = 0;
  // create 后回读、手动刷新、资格加载的列表请求共用同一条序号：
  // 只有当前任务最新一次列表请求可以更新报告列表/错误/refreshing。
  let listRequest = 0;

  const emit = (patch: Partial<TaskRetroSnapshot>) => {
    snapshot = { ...snapshot, ...patch };
    onChange(snapshot);
  };

  const isCurrent = (startedGeneration: number, taskId: string) =>
    startedGeneration === generation && taskId === snapshot.taskId;

  const startListRequest = () => {
    listRequest += 1;
    return listRequest;
  };

  const isLatestList = (startedGeneration: number, taskId: string, request: number) =>
    isCurrent(startedGeneration, taskId) && request === listRequest;

  const taskReports = (taskId: string, reports: RuntimeRetroSummary[]) =>
    reports.filter((item) => String(item.task_id) === String(taskId));

  const applyReports = (taskId: string, reports: RuntimeRetroSummary[], selectIfEmpty: boolean) => {
    const filtered = taskReports(taskId, reports);
    let selectedId = snapshot.selectedId;
    if (!selectedId && selectIfEmpty && filtered.length > 0) selectedId = String(filtered[0].id);
    emit({ reports: filtered, selectedId });
  };

  const loadTask = async (taskId: string, startedGeneration: number) => {
    const request = startListRequest();
    const settled = await Promise.allSettled([api.eligibility(taskId), api.listReports()]);
    if (!isCurrent(startedGeneration, taskId)) return;
    const patch: Partial<TaskRetroSnapshot> = { loading: false };
    if (settled[0].status === "fulfilled") patch.eligibility = settled[0].value;
    else patch.error = settled[0].reason instanceof Error ? settled[0].reason.message : "读取复盘资格失败";
    if (request === listRequest) {
      patch.refreshing = false;
      if (settled[1].status === "fulfilled") {
        const filtered = taskReports(taskId, settled[1].value.reports);
        patch.reports = filtered;
        if (!snapshot.selectedId && filtered.length > 0) patch.selectedId = String(filtered[0].id);
      } else if (!patch.error) {
        patch.error = settled[1].reason instanceof Error ? settled[1].reason.message : "读取复盘报告列表失败";
      }
    }
    emit(patch);
  };

  const selectTask = (taskId: string) => {
    generation += 1;
    snapshot = { ...emptyTaskSnapshot(), taskId, loading: Boolean(taskId) };
    onChange(snapshot);
    if (taskId) void loadTask(taskId, generation);
  };

  const selectReport = (reportId: string) => {
    emit({ selectedId: reportId });
  };

  const beginConfirm = () => {
    if (snapshot.attempt.kind === "submitting") return;
    emit({ confirming: true, attempt: { kind: "idle" } });
  };

  const cancelConfirm = () => {
    emit({ confirming: false });
  };

  const confirmCreate = async () => {
    if (!snapshot.confirming || snapshot.attempt.kind === "submitting") return;
    const taskId = snapshot.taskId;
    if (!taskId) return;
    const startedGeneration = generation;
    emit({ confirming: false, attempt: { kind: "submitting" } });
    try {
      const response = await api.create([taskId]);
      if (!isCurrent(startedGeneration, taskId)) return;
      const result = response.results[0];
      if (!result) {
        emit({ attempt: { kind: "unconfirmed", message: "服务端未返回本次创建结果" } });
        return;
      }
      const patch: Partial<TaskRetroSnapshot> = { attempt: { kind: "result", result } };
      if (result.report_id) patch.selectedId = String(result.report_id);
      emit(patch);
      const request = startListRequest();
      try {
        const list = await api.listReports();
        if (!isLatestList(startedGeneration, taskId, request)) return;
        applyReports(taskId, list.reports, false);
        emit({ refreshing: false });
      } catch (cause) {
        if (!isLatestList(startedGeneration, taskId, request)) return;
        emit({
          refreshing: false,
          error: cause instanceof Error ? cause.message : "刷新复盘报告列表失败",
        });
      }
    } catch (cause) {
      if (!isCurrent(startedGeneration, taskId)) return;
      emit({
        attempt: {
          kind: "unconfirmed",
          message: cause instanceof Error ? cause.message : "未取得创建响应",
        },
      });
    }
  };

  const refreshReports = async () => {
    if (!snapshot.taskId || snapshot.refreshing) return;
    const taskId = snapshot.taskId;
    const startedGeneration = generation;
    const request = startListRequest();
    emit({ refreshing: true, error: "" });
    try {
      const list = await api.listReports();
      if (!isLatestList(startedGeneration, taskId, request)) return;
      applyReports(taskId, list.reports, true);
      emit({ refreshing: false });
    } catch (cause) {
      if (!isLatestList(startedGeneration, taskId, request)) return;
      emit({
        refreshing: false,
        error: cause instanceof Error ? cause.message : "刷新复盘报告列表失败",
      });
    }
  };

  const reload = () => {
    if (!snapshot.taskId) return;
    generation += 1;
    const taskId = snapshot.taskId;
    emit({ loading: true, error: "" });
    void loadTask(taskId, generation);
  };

  return {
    getSnapshot: () => snapshot,
    selectTask,
    selectReport,
    beginConfirm,
    cancelConfirm,
    confirmCreate,
    refreshReports,
    reload,
  };
}
