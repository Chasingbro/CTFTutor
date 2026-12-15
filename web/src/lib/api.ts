// Real backend client. /api/* is proxied to the Go backend (next.config rewrites).
// Returns the domain types in lib/types.ts. Shapes match the backend handlers;
// a few fields the backend serializes differently (e.g. created_at as a unix int)
// are passed through and formatted at the call site.

import type { ChatMention } from "@/lib/chat-mentions";
import { readDraftSSE } from "@/lib/draft-sse";
import type {
  Activity,
  Agent,
  AgentConnRuntimeConfigResponse,
  AgentConnSelfCheckResponse,
  AgentDetail,
  AgentTrigger,
  ArchiveBatchItem,
  Asset,
  Audit,
  BatchCategoryItem,
  BatchControlItem,
  ChallengeDraft,
  ChallengeDraftAssistantReply,
  ChallengeDraftImage,
  ChallengeDraftInput,
  ChallengeDraftMessage,
  ChallengeDraftPreview,
  ChatAttachment,
  CommandRecord,
  TaskAssetScopeRule,
  Conversation,
  ConvTokenSummary,
  CoverageAssetRefs,
  CoverageGraphData,
  CtfChallengeAggregate,
  CtfChallengeCard,
  CtfChallengeFile,
  CtfCheckpoint,
  CtfCheckpointDef,
  CtfDiagnosis,
  CtfDueReview,
  CtfHint,
  CtfHintGate,
  CtfHintRequest,
  CtfImportPreview,
  CtfKBNode,
  CtfProbeResult,
  CtfScoreBreakdown,
  CtfScoreResponse,
  CtfUserProgress,
  CtfUserSummary,
  IntelGraphResponse,
  IntelKBMatchesResponse,
  KBGlobalSearchResponse,
  TaskKBHitsResponse,
  UnifiedRunStatusResponse,
  CtfWeakNode,
  DailyTokenBucket,
  DeleteTaskOptions,
  DeleteTaskResult,
  Edge,
  ExplorationNodePage,
  ExplorationNodeQuery,
  Finding,
  IntentAsset,
  InterceptApprovalFilter,
  InterceptApprovalRow,
  InterceptDetail,
  InterceptPending,
  InterceptRule,
  JudgeConfig,
  JudgeUsage,
  KBEmbeddingConfigInput,
  KBEmbeddingStatus,
  KBEmbeddingSyncStats,
  LLMPoolStatus,
  LLMProfile,
  LLMRecordDetail,
  LLMRecordItem,
  LLMRetryOverride,
  LLMRetryPolicy,
  LLMTask,
  MCPServer,
  MCPTool,
  MissingSkill,
  ModelTokenStat,
  NotificationChannel,
  NotificationFilter,
  NotificationMeta,
  PromptVar,
  PromptVersion,
  SessionTokenUsage,
  SelfCheckProbeResult,
  SelfCheckResponse,
  Settings,
  Severity,
  SkillCall,
  SkillItem,
  Stats,
  Task,
  TaskArchive,
  TaskArchivePage,
  TaskAssetMutation,
  TaskAssetScopeMutation,
  TaskCategory,
  TaskConstraint,
  TaskGoal,
  TaskLLMResolutions,
  TaskNode,
  TaskScopeRow,
  TaskTemplate,
  TokenTotal,
  TokenUsage,
  Tool,
  ToolStat,
  UsageStats,
  WorkspaceFile,
  WorkspaceListing,
} from "@/lib/types";

function getToken(): string | null {
  if (typeof window === "undefined") return null;
  return localStorage.getItem("artex_token");
}

export async function http<T>(path: string, init?: RequestInit): Promise<T> {
  const token = getToken();
  const r = await fetch(`/api${path}`, {
    ...init,
    headers: {
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(init?.headers as Record<string, string> | undefined),
    },
  });
  if (r.status === 401) {
    if (typeof window !== "undefined") {
      localStorage.removeItem("artex_token");
      document.cookie = "artex_token=; path=/; max-age=0";
      window.location.href = "/login";
    }
    throw new Error("未授权");
  }
  if (!r.ok) {
    const fallback = `${init?.method ?? "GET"} ${path}: ${r.status}`;
    let message = fallback;
    let issues: string[] | undefined;
    try {
      const payload = (await r.json()) as { error?: unknown; issues?: unknown };
      if (typeof payload.error === "string" && payload.error.trim()) {
        message = payload.error.trim();
      }
      // 发布前校验返回 issues 列表；挂在 Error 上让调用方能逐条展示。
      if (Array.isArray(payload.issues)) {
        issues = payload.issues.filter((x): x is string => typeof x === "string");
      }
    } catch {
      // Keep the status-based fallback for empty or non-JSON error responses.
    }
    const err = new Error(message) as Error & { issues?: string[]; status?: number };
    // 调用方需要区分 409（版本过期/已建题）与其它失败，这里带上状态码。
    err.status = r.status;
    if (issues?.length) err.issues = issues;
    throw err;
  }
  if (r.status === 204) return undefined as T;
  return r.json();
}

// sseUrl builds a URL for Server-Sent Events streams.
//
// Production (static export / Docker): the Go backend serves the web UI *and* the
// SSE streams on the same port, so we default to a same-origin (relative) URL.
// This is what makes reverse-proxy deploys work: a page loaded from
// https://<domain>/ connects to https://<domain>/api/..., which the proxy forwards
// to the backend — no need to expose the backend port publicly. Hardcoding it here
// used to break exactly that (https://<domain>:<port>/... is unreachable when only 443 is open).
//
// Dev (next dev): SSE must NOT go through the Next.js `/api` rewrite — that proxy
// buffers the streamed response, so event frames never reach the browser (the
// EventSource opens but receives 0 messages). So in dev only we connect straight
// to the Go backend on :9787, whose CORS is open.
//
// Override either default with NEXT_PUBLIC_SSE_BASE (set it to "" to force same-origin).
// Token is appended as ?token= because SSE can't carry cookies cross-origin.
export function sseUrl(path: string): string {
  const base =
    process.env.NEXT_PUBLIC_SSE_BASE ??
    (process.env.NODE_ENV !== "production" && typeof window !== "undefined"
      ? `${window.location.protocol}//${window.location.hostname}:9787`
      : "");
  const token = getToken();
  const sep = path.includes("?") ? "&" : "?";
  return token ? `${base}${path}${sep}token=${encodeURIComponent(token)}` : `${base}${path}`;
}

const get = <T>(p: string) => http<T>(p);
const post = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "POST", body: body ? JSON.stringify(body) : undefined });
const put = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PUT", body: body ? JSON.stringify(body) : undefined });
const patch = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PATCH", body: body ? JSON.stringify(body) : undefined });
const del = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "DELETE", body: body ? JSON.stringify(body) : undefined });

// Go serializes nil slices as JSON null — coerce to [].
const arr = <T>(x: T[] | null | undefined): T[] => x ?? [];
const tq = (task?: string, sep: "?" | "&" = "?") => (task ? `${sep}task=${encodeURIComponent(task)}` : "");

// findingFilterParams 把发现页的筛选条件序列化成 query string。列表 / 分组 /
// 资产树 / 导出共用同一份,新增筛选项只改这里(后端也只解析这一份)。
function interceptPageQuery(page: number, size: number, filter: InterceptApprovalFilter) {
  const query = new URLSearchParams({ page: String(page), size: String(size) });
  if (filter.status) query.set("status", filter.status);
  if (filter.decision_source) query.set("decision_source", filter.decision_source);
  return query.toString();
}

// ---- 固定评测指标与批次对比（benchmark harness §1.2）----
// token 字段为 null 表示该批次（direct_cli）没有账本，不能当成 0 读。
export interface EvaluationItemMetrics {
  measured_calls?: number;
  item_id: number;
  source_task_id: number | null;
  name: string;
  status: string;
  attempts: number;
  wall_ms: number;
  input_tokens: number | null;
  output_tokens: number | null;
  failure_reasons: Record<string, number>;
}

export interface EvaluationMetrics {
  runtime_kind?: string;
  elapsed_ms?: number | null;
  calls?: { total: number; measured: number };
  batch_id: number;
  strategy: string;
  token_status: "ledger" | "unavailable";
  items: EvaluationItemMetrics[];
  totals: {
    items: number;
    passed: number;
    wall_ms: number;
    input_tokens: number | null;
    output_tokens: number | null;
    items_by_status: Record<string, number>;
  };
}

// 对比的单侧题项快照：缺失侧只序列化 {"missing":true}，其余字段不存在。
export type EvaluationCompareSide =
  | { missing: true }
  | {
      missing: false;
      item_id: number;
      status: string;
      attempts: number;
      wall_ms: number;
      input_tokens: number | null;
      output_tokens: number | null;
      failure_reasons: Record<string, number> | null;
    };

export interface EvaluationCompareBatch {
  batch_id: number;
  strategy: string;
  token_status: "ledger" | "unavailable";
  items: number;
  passed: number;
  wall_ms: number;
  input_tokens: number | null;
  output_tokens: number | null;
}

export interface EvaluationCompareRow {
  key: string;
  source_task_id: number | null;
  name: string;
  base: EvaluationCompareSide;
  cand: EvaluationCompareSide;
  // delta = cand − base；delta.passed 只表示「base 未解出、cand 解出」（转绿）。
  // 缺一侧或 token 任一侧无账本时对应 delta 为 null。
  delta: {
    passed: boolean;
    wall_ms: number | null;
    input_tokens: number | null;
    output_tokens: number | null;
  };
}

export interface EvaluationCompareResult {
  base: EvaluationCompareBatch;
  cand: EvaluationCompareBatch;
  rows: EvaluationCompareRow[];
  totals: {
    items: number;
    passed: number;
    wall_ms: number;
    input_tokens: number | null;
    output_tokens: number | null;
  };
}

export const api = {
  // 后端应用版本号（release 时由 ldflags 注入，默认 "dev"）。
  health: () => get<{ ok: boolean; service: string; version: string }>("/health"),

  // ---- auth ----
  authStatus: () => get<{ initialized: boolean }>("/auth/status"),
  login: (username: string, password: string) => post<{ token: string }>("/auth/login", { username, password }),
  initPassword: (password: string, username?: string) =>
    post<{ token: string }>("/auth/init", username ? { password, username } : { password }),
  changePassword: (oldPassword: string, newPassword: string) =>
    post<{ ok: boolean }>("/auth/change-password", { old_password: oldPassword, new_password: newPassword }),

  // ---- tasks ----
  tasks: () =>
    get<{ tasks: Task[]; active: string }>("/tasks").then((r) => ({ tasks: arr(r.tasks), active: r.active ?? "" })),
  task: (id: string) => get<Task>(`/tasks/${encodeURIComponent(id)}`),
  createTask: (input: {
    name?: string;
    categoryId?: number;
    description: string;
    goal: string;
    llmProfileIds?: number[];
    sourceTaskIds?: string[];
    timeoutSeconds?: number;
    seedFirstIntent?: boolean;
    planHeartbeatSeconds?: number;
    coverageEnabled?: boolean;
    mode?: "solve" | "coach";
    challengeCard?: Omit<
      CtfChallengeCard,
      "dispatched_at" | "dispatched_by" | "checkpoint_total" | "origin" | "shortest_path_source" | "verified_flag"
    >;
    checkpoints?: CtfCheckpointDef[];
    flag?: string;
    targetAuthorized?: boolean;
    deferStart?: boolean;
  }) =>
    post<Task>("/tasks", {
      name: input.name ?? "",
      category_id: input.categoryId ?? null,
      description: input.description,
      goal: input.goal,
      llm_profile_ids: input.llmProfileIds ?? [],
      source_task_ids: input.sourceTaskIds ?? [],
      timeout_seconds: input.timeoutSeconds ?? 0,
      seed_first_intent: input.seedFirstIntent ?? false,
      plan_heartbeat_seconds: input.planHeartbeatSeconds ?? 0, // 0 = 后端归一到默认 600(10min)
      coverage_enabled: input.coverageEnabled ?? true, // 默认开;false=关闭资产覆盖度功能
      mode: input.mode ?? "",
      challenge_card: input.challengeCard ?? null,
      checkpoints: input.checkpoints ?? [],
      flag: input.flag ?? "",
      target_authorized: input.targetAuthorized ?? false,
      defer_start: input.deferStart ?? false,
    }),
  taskCategories: () => get<{ categories: TaskCategory[] }>("/task-categories").then((r) => arr(r.categories)),
  updateTask: (id: string, input: { name?: string; pinned?: boolean }) => patch<Task>(`/tasks/${id}`, input),
  renameTask: (id: string, name: string) => patch<Task>(`/tasks/${id}`, { name }),
  pinTask: (id: string, pinned: boolean) => patch<Task>(`/tasks/${id}`, { pinned }),
  createTaskCategory: (name: string) => post<TaskCategory>("/task-categories", { name }),
  renameTaskCategory: (id: number, name: string) => patch<TaskCategory>(`/task-categories/${id}`, { name }),
  deleteTaskCategory: (id: number) => del<{ deleted: number }>(`/task-categories/${id}`),
  updateTaskCategory: (taskId: string, categoryId?: number) =>
    patch<Task>(`/tasks/${taskId}/category`, { category_id: categoryId ?? null }),
  // categoryId 省略/undefined = 移出分类（后端收到 null）
  updateTasksCategory: (taskIds: string[], categoryId?: number) =>
    post<{ items: BatchCategoryItem[]; category: TaskCategory | null }>("/tasks/category/batch", {
      task_ids: taskIds,
      category_id: categoryId ?? null,
    }),
  taskTemplates: () => get<{ templates: TaskTemplate[] }>("/task-templates").then((r) => arr(r.templates)),
  createTaskTemplate: (input: Pick<TaskTemplate, "name" | "description" | "goal" | "category_id">) =>
    post<TaskTemplate>("/task-templates", input),
  updateTaskTemplate: (
    id: number,
    input: Partial<Pick<TaskTemplate, "name" | "description" | "goal" | "category_id">>,
  ) => patch<TaskTemplate>(`/task-templates/${id}`, input),
  deleteTaskTemplate: (id: number) => del<{ deleted: number }>(`/task-templates/${id}`),
  updateTaskLLMProfiles: (id: string, llmProfileIds: number[], activeLLMProfileId?: number) =>
    put<{
      id: string;
      llm_profile_ids: number[];
      active_llm_profile_id?: number;
      llm_failover_state: string;
      reopened_intents: number;
      switch_event?: Activity;
    }>(`/tasks/${id}/llm`, {
      llm_profile_ids: llmProfileIds,
      active_llm_profile_id: activeLLMProfileId ?? null,
    }),
  deleteTask: (id: string, options: DeleteTaskOptions) => del<DeleteTaskResult>(`/tasks/${id}`, options),
  controlTask: (id: string, action: "pause" | "resume") =>
    post<{ id: string; paused: boolean; queued: boolean; status: string }>(`/tasks/${id}/control`, { action }),
  controlTasksBatch: (taskIds: string[], action: "pause" | "resume") =>
    post<{ items: BatchControlItem[] }>("/tasks/control/batch", { task_ids: taskIds, action }),
  taskArchives: (input?: { page?: number; size?: number; q?: string; state?: string }) => {
    const query = new URLSearchParams();
    query.set("page", String(input?.page ?? 1));
    query.set("size", String(input?.size ?? 20));
    if (input?.q) query.set("q", input.q);
    if (input?.state) query.set("state", input.state);
    return get<TaskArchivePage>(`/task-archives?${query.toString()}`).then((response) => ({
      ...response,
      items: arr(response.items),
    }));
  },
  taskArchive: (id: number) => get<TaskArchive>(`/task-archives/${id}`),
  archiveTask: (id: string) => post<TaskArchive>(`/tasks/${id}/archive`),
  archiveTasks: (taskIds: string[]) =>
    post<{ items: ArchiveBatchItem[] }>("/tasks/archive/batch", { task_ids: taskIds }),
  restoreTaskArchive: (id: number) => post<TaskArchive>(`/task-archives/${id}/restore`),
  restoreTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/restore/batch", { archive_ids: archiveIds }),
  deleteTaskArchive: (id: number) => del<TaskArchive>(`/task-archives/${id}`),
  deleteTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/delete/batch", { archive_ids: archiveIds }),
  controlIntent: (
    taskId: string,
    intentId: string,
    action: "pause" | "resume" | "cancel",
    reason?: string,
    // cancel 专用:soft(默认,假删除,意图置 deleted + 记删除原因)| hard(真删除,级联移除独占子孙)。
    mode?: "soft" | "hard",
  ) =>
    post<{
      id: number;
      state: "paused" | "open" | "deleted" | "";
      deleted?: { intents: number; facts: number; findings: number; activities: number };
    }>(`/tasks/${taskId}/intents/${intentId}/control`, { action, reason: reason ?? "", mode: mode ?? "soft" }),
  sendWorkerMessage: (taskId: string, intentId: string, message: string, requestId: string) =>
    post<{
      id: number;
      state: "running";
      accepted: true;
      request_id: string;
    }>(`/tasks/${taskId}/intents/${intentId}/messages`, { message, request_id: requestId }),
  taskLLMResolution: (id: string) => get<TaskLLMResolutions>(`/tasks/${id}/llm/resolution`),
  // 重跑一条没跑成功的意图(blocked/exhausted/stopped)：置回 open，worker 会重新认领、从头再跑。
  rerunIntent: (taskId: string, intentId: string) =>
    post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/${intentId}/rerun`),
  // 批量重跑本任务全部 blocked 意图（一次网络/LLM 断连导致多条 blocked 时一键全部重试）。
  rerunBlocked: (taskId: string) => post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/rerun-blocked`),
  setActive: (id: string) => post<{ active: string }>("/active", { id }),
  // ---- stats ----
  stats: (task?: string) => get<Stats>(`/stats${tq(task)}`),
  // 资产测试覆盖度(粗估，供参考)：范围内资产被 fact 碰过的占比 + 按类型的 总数/已测。
  taskCoverage: (id: string) =>
    get<{
      enabled: boolean; // 资产覆盖度功能是否开启；false 时其余字段为零值
      scope_rows: number;
      denominator: number;
      tested: number;
      pct: number | null;
      by_type: { type: string; total: number; tested: number }[];
    }>(`/tasks/${id}/coverage`),
  // 资产覆盖图：范围内全部资产 + 连接用的根域名/公司节点，含 tested/in_scope。
  taskCoverageGraph: (id: string) => get<CoverageGraphData>(`/tasks/${id}/coverage-graph`),
  // 全局 llm_usage 聚合（仪表盘新版 token 视图）：按 profile 总量 + 按天分桶。
  usageStats: (days = 365) => get<UsageStats>(`/tokens/usage?days=${days}`),
  // ---- 目标管理（总览）----
  // 本任务全部目标（text/vulnclass/state）。
  taskGoals: (id: string) =>
    get<{ goals: TaskGoal[] | null }>(`/tasks/${id}/goals`).then((response) => ({ goals: arr(response.goals) })),
  // 人工新增目标：写入图谱并通知 planner、复活任务。
  addGoal: (id: string, text: string, vulnclass?: string) =>
    post<TaskGoal>(`/tasks/${id}/goals`, { text, vulnclass: vulnclass ?? "" }),
  // 人工修改目标文本（及 vulnclass）：通知 planner「由 old 变为 new」、复活任务。
  updateGoal: (id: string, goalId: string, text: string, vulnclass?: string) =>
    patch<TaskGoal>(`/tasks/${id}/goals/${goalId}`, { text, vulnclass: vulnclass ?? "" }),
  // 人工删除目标（硬删除）：通知 planner，删除不复活任务。
  deleteGoal: (id: string, goalId: string) => del<{ ok: boolean }>(`/tasks/${id}/goals/${goalId}`),

  // ---- 操作约束管理（总览）----
  // 本任务全部操作约束（allow/deny）。
  taskConstraints: (id: string) =>
    get<{ constraints: TaskConstraint[] | null }>(`/tasks/${id}/constraints`).then((response) => ({
      constraints: arr(response.constraints),
    })),
  // 新增约束（不通知 planner，下一轮规划自然读到）。
  addConstraint: (id: string, text: string, kind: TaskConstraint["kind"]) =>
    post<TaskConstraint>(`/tasks/${id}/constraints`, { text, kind }),
  // 修改约束（文本 + allow/deny）。
  updateConstraint: (id: string, constraintId: string, text: string, kind: TaskConstraint["kind"]) =>
    patch<TaskConstraint>(`/tasks/${id}/constraints/${constraintId}`, { text, kind }),
  // 删除约束。
  deleteConstraint: (id: string, constraintId: string) =>
    del<{ ok: boolean }>(`/tasks/${id}/constraints/${constraintId}`),

  // 本任务测试范围列表（含继承自来源任务的范围）。
  taskScope: (id: string) => get<{ scope: TaskScopeRow[] }>(`/tasks/${id}/scope`),
  // 手动新增一条测试范围（kind=root_domain/subdomain/ip/cidr）。
  addTaskScope: (id: string, kind: string, value: string, reason?: string) =>
    post<TaskScopeRow>(`/tasks/${id}/scope`, { kind, value, reason }),
  // 删除本任务的一条测试范围。
  deleteTaskScope: (id: string, scopeId: number) => del<{ ok: boolean }>(`/tasks/${id}/scope/${scopeId}`),
  // 某资产在本任务里关联的意图 / 事实 / 发现（覆盖图节点抽屉用）。
  taskAssetRefs: (id: string, assetId: number) => get<CoverageAssetRefs>(`/tasks/${id}/asset-refs?asset_id=${assetId}`),

  // ---- workspace file manager (workDir) ----
  workspaceList: (path = "") => get<WorkspaceListing>(`/workspace/list?path=${encodeURIComponent(path)}`),
  workspaceRead: (path: string) => get<WorkspaceFile>(`/workspace/read?path=${encodeURIComponent(path)}`),
  workspaceWrite: (path: string, content: string) =>
    post<{ ok: boolean; path: string }>(`/workspace/write`, { path, content }),
  workspaceMkdir: (path: string) => post<{ ok: boolean; path: string }>(`/workspace/mkdir`, { path }),
  workspaceDelete: (path: string) => del<{ ok: boolean }>(`/workspace/delete?path=${encodeURIComponent(path)}`),
  workspaceUpload: async (dir: string, files: File[]) => {
    const fd = new FormData();
    for (const f of files) fd.append("file", f);
    const token = getToken();
    const r = await fetch(`/api/workspace/upload?path=${encodeURIComponent(dir)}`, {
      method: "POST",
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: fd,
    });
    if (!r.ok) throw new Error(`上传失败: ${r.status}`);
    return r.json() as Promise<{ uploaded: number }>;
  },
  workspaceDownload: async (path: string) => {
    const token = getToken();
    const r = await fetch(`/api/workspace/download?path=${encodeURIComponent(path)}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`下载失败: ${r.status}`);
    const blob = await r.blob();
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = path.split("/").pop() || "download";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },

  // ---- assets ----
  // Server-side paginated: pass limit/offset, get back the page + full match total.
  assets: (type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(`/assets?type=${type}&limit=${limit}&offset=${offset}`).then(
      (r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 }),
    ),
  searchAssets: (dsl: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?dsl=${encodeURIComponent(dsl)}${type ? `&type=${encodeURIComponent(type)}` : ""}&limit=${limit}&offset=${offset}`,
    ).then((r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 })),
  assetCounts: (taskId = "") =>
    get<Record<string, number>>(`/assets/counts${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ""}`),
  deleteAssets: (ids: number[]) =>
    http<{ deleted: number }>("/assets", { method: "DELETE", body: JSON.stringify({ ids }) }),
  // task-scoped view of the same endpoint — server-side paginated like `assets`
  taskAssets: (taskId: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 })),
  // DSL search scoped to a task — the backend forces the task_id filter, so it
  // always stays within that task's assets (same DSL grammar as `searchAssets`).
  searchTaskAssets: (taskId: string, dsl: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&dsl=${encodeURIComponent(dsl)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 })),
  attachTaskAssets: (taskId: string, assetIds: number[], sourceSummary: string) =>
    post<TaskAssetMutation>(`/tasks/${taskId}/assets`, {
      asset_ids: assetIds,
      source_summary: sourceSummary,
    }),
  registerTaskAssetScopes: (taskId: string, scope: TaskAssetScopeRule[]) =>
    post<TaskAssetScopeMutation>(`/tasks/${taskId}/assets`, { scope }),
  detachTaskAsset: (taskId: string, assetId: number) => del<{ detached: number }>(`/tasks/${taskId}/assets/${assetId}`),
  taskIntentAssets: (taskId: string) =>
    get<{ assets: IntentAsset[] }>(`/tasks/${taskId}/intent-assets`).then((r) => arr(r.assets)),

  // ---- exploration (per task) ----
  frontier: (task?: string) => get<TaskNode[]>(`/exploration/frontier${tq(task)}`).then(arr),
  findings: (task: string) => get<Finding[]>(`/exploration/findings${tq(task)}`).then(arr),
  getFinding: (id: string, contextTaskId?: string) =>
    get<Finding>(
      `/exploration/findings/${id}${contextTaskId ? `?context_task=${encodeURIComponent(contextTaskId)}` : ""}`,
    ),
  // 漏洞链路:该漏洞节点回溯到任务初始节点的子图(节点 + 关系)。
  findingLineage: (id: string) => get<{ nodes: TaskNode[]; edges: Edge[] }>(`/exploration/findings/${id}/lineage`),
  setFindingStatus: (id: string, status: import("./status").WritableFindingStatus) => patch<Finding>(`/exploration/findings/${id}`, { status }),
  setFindingSeverity: (id: string, severity: Severity) => patch<Finding>(`/exploration/findings/${id}`, { severity }),
  // 一次保存漏洞的名称/类别/严重等级(发现列表行内编辑用),只传出现的字段。
  updateFinding: (
    id: string,
    fields: { name?: string; vulnclass?: string; severity?: Severity; status?: import("./status").WritableFindingStatus },
  ) => patch<Finding>(`/exploration/findings/${id}`, fields),
  // 删除漏洞:移除 findings 记录 + 来源探索节点(从发现列表/任务发现 Tab/探索图一并消失)。
  deleteFinding: (id: string) => del<{ deleted: boolean; id: number }>(`/exploration/findings/${id}`),
  intents: (task?: string) => get<TaskNode[]>(`/exploration/intents${tq(task)}`).then(arr),
  tokenStats: (task?: string) =>
    get<{ workers: TokenUsage[]; sessions: SessionTokenUsage[]; total: TokenTotal }>(
      `/exploration/tokens${tq(task)}`,
    ).then((r) => ({
      workers: arr(r.workers),
      sessions: arr(r.sessions),
      total: r.total,
    })),
  tokenDaily: (days = 30) => get<DailyTokenBucket[]>(`/tokens/daily?days=${days}`).then(arr),
  conversationTokens: () =>
    get<ConvTokenSummary[]>("/tokens/conversations")
      .then(arr)
      .catch(() => [] as ConvTokenSummary[]),
  explorationGraph: (task?: string) => get<{ nodes: TaskNode[]; edges: Edge[] }>(`/exploration/graph${tq(task)}`),
  // 播报板:服务端按创建顺序分页的探索节点(默认最新在前)。
  explorationNodes: (task: string, query: ExplorationNodeQuery = {}) => {
    const q = new URLSearchParams();
    if (task) q.set("task", task);
    q.set("page", String(query.page ?? 1));
    q.set("size", String(query.size ?? 20));
    if (query.kinds?.length) q.set("kind", query.kinds.join(","));
    if (query.states?.length) q.set("state", query.states.join(","));
    if (query.q?.trim()) q.set("q", query.q.trim());
    if (query.order === "asc") q.set("order", "asc");
    return get<ExplorationNodePage>(`/exploration/nodes?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      total: r.total ?? 0,
      page: r.page ?? 1,
      size: r.size ?? query.size ?? 20,
      edges: arr(r.edges),
      refs: r.refs ?? {},
      assets: r.assets ?? {},
    }));
  },
  activity: (task?: string, opts?: { intent?: string; since?: number; limit?: number }) => {
    const q = new URLSearchParams();
    if (task) q.set("task", task);
    if (opts?.intent) q.set("intent", opts.intent);
    if (opts?.since) q.set("since", String(opts.since));
    if (opts?.limit) q.set("limit", String(opts.limit));
    return get<{ items: Activity[]; cursor: number }>(`/exploration/activity?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      cursor: r.cursor ?? 0,
    }));
  },
  activityDetail: (id: number, task?: string) => get<{ detail: string }>(`/exploration/activity/${id}${tq(task)}`),
  // Reverse-paginated session history. session = "main" | "plan" | "intent:<id>".
  // before=0 → latest page; before=<id> → the older page ending before that id.
  // snapshotCursor is the TASK-level max id at query time — open the task SSE at
  // since=snapshotCursor so history (id≤cursor) and the live tail (id>cursor) meet
  // gap-free. hasMore = still-older steps exist (drives scroll-up loading).
  activityHistory: (task: string, session: string, before = 0, limit = 200) => {
    const q = new URLSearchParams({ session, limit: String(limit) });
    if (task) q.set("task", task);
    if (before > 0) q.set("before", String(before));
    return get<{ items: Activity[]; snapshot_cursor: number; earliest_cursor: number; has_more: boolean }>(
      `/exploration/activity/history?${q.toString()}`,
    ).then((r) => ({
      items: arr(r.items),
      snapshotCursor: r.snapshot_cursor ?? 0,
      earliestCursor: r.earliest_cursor ?? 0,
      hasMore: !!r.has_more,
    }));
  },
  // Paged worker (intent) session list — reaches past the legacy fixed 300 cap.
  // before=0 → newest page; before=<id> → older page. has_more = older intents exist.
  intentsPage: (task: string, before = 0, limit = 300) => {
    const q = new URLSearchParams({ limit: String(limit) });
    if (task) q.set("task", task);
    q.set("before", String(before > 0 ? before : 0));
    q.set("page", "1"); // marker so the backend returns the paged {items,has_more} shape
    return get<{ items: TaskNode[]; has_more: boolean }>(`/exploration/intents?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      hasMore: !!r.has_more,
    }));
  },

  // Main-agent conversation segments of a task. Each segment is a resettable session
  // (clean transcript/context) over the same task; `current` is the writable one.
  mainSessions: (task: string) =>
    get<{ sessions: { seq: number; created_at: string }[]; current: number }>(
      `/exploration/main-sessions${tq(task)}`,
    ).then((r) => ({ sessions: arr(r.sessions), current: r.current ?? 0 })),
  // Start a fresh main-agent session segment (does not touch the task's graph/assets/goal).
  newMainSession: (task: string) =>
    post<{ seq: number; created_at: string; current: number }>(`/exploration/main-session/new${tq(task)}`),

  // ---- audit / report / chat ----
  audit: (task?: string) => get<Audit>(`/audit${tq(task)}`),
  // ---- app settings (runtime toggles) ----
  settings: () => get<Settings>(`/settings`),
  setSettings: (patch: Partial<Settings>) => put<Settings>(`/settings`, patch),
  // Run a real "test" search with the given (or saved) config to verify it works.
  testWebSearch: (patch: {
    web_search_backend?: string;
    web_search_proxy?: string;
    brave_search_api_key?: string;
    tavily_search_api_key?: string;
  }) => post<{ ok: boolean; error?: string; count?: number; backend?: string }>(`/settings/web-search/test`, patch),

  // ---- 服务自检（仅 owner） ----
  selfCheck: () => get<SelfCheckResponse>(`/system/self-check`),
  // 手写探测只开放 docker 一种只读检查，kind 由后端白名单裁决。
  probeSelfCheck: (kind: "docker") =>
    post<SelfCheckProbeResult>(`/system/self-check/probe`, { kind }),

  // ---- 复习提醒渠道 ----
  // 渠道是多实例资源（同一类型可配多个机器人），因此独立成组，
  // 不塞进扁平的 settings 键值里。
  notifyMeta: () => get<NotificationMeta>(`/notify/meta`),
  notifyChannels: () => get<{ channels: NotificationChannel[] }>(`/notify/channels`).then((r) => arr(r.channels)),
  notifyCreateChannel: (payload: {
    name: string;
    kind: string;
    enabled?: boolean;
    mode?: string;
    config: Record<string, unknown>;
    filter?: NotificationFilter;
    rate_per_min?: number;
  }) => post<{ id: number }>(`/notify/channels`, payload),
  // PATCH 语义：只提交要改的字段。config 里的掩码值原样回传即表示「保持原值」。
  notifyUpdateChannel: (
    id: number,
    payload: {
      name?: string;
      kind?: string;
      enabled?: boolean;
      mode?: string;
      config?: Record<string, unknown>;
      filter?: NotificationFilter;
      rate_per_min?: number;
    },
  ) => patch<{ id: number }>(`/notify/channels/${id}`, payload),
  notifyDeleteChannel: (id: number) => del<{ ok: boolean }>(`/notify/channels/${id}`),
  // 同步发一条测试消息；失败时后端会把渠道的原始错误回传，供排查配置。
  notifyTestChannel: (id: number) => post<{ ok: boolean; latency_ms: number }>(`/notify/channels/${id}/test`),
  chatMentions: (kind: string, query: string, signal?: AbortSignal, cursor = "") =>
    http<{ items: ChatMention[]; next_cursor?: string }>(
      `/chat/mentions?${new URLSearchParams({ kind, q: query, cursor })}`,
      { signal },
    ),
  chat: (message: string, task?: string, attachments?: ChatAttachment[], seg?: number) =>
    post<{ reply: string; mode: string }>(`/chat${tq(task)}`, { message, attachments, seg }),
  chatStatus: (taskId: string) => get<{ running: boolean }>(`/tasks/${taskId}/chat/status`),
  // 方式1 文件上传:落到会话/任务工作目录 uploads/，返回可供 agent Read 的相对路径。
  chatUpload: async (scope: "task" | "session" | "staging", id: string, files: File[]) => {
    const fd = new FormData();
    for (const f of files) fd.append("file", f);
    const token = getToken();
    const r = await fetch(`/api/chat/upload?scope=${scope}&id=${encodeURIComponent(id)}`, {
      method: "POST",
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: fd,
    });
    if (!r.ok) throw new Error(`上传失败: ${r.status} ${await r.text()}`);
    return r.json() as Promise<{ attachments: ChatAttachment[] }>;
  },
  stopChat: (taskId: string) => post<{ status: string }>(`/tasks/${taskId}/chat/stop`, {}),
  gc: (ttl = 86400) => post<{ removed: number }>(`/gc?ttl=${ttl}`, {}),

  // ---- LLM ----
  getLLM: () =>
    get<{
      configured: boolean;
      provider: string;
      model: string;
      base_url: string;
      proxy?: string;
      key_set: boolean;
      rate_per_second?: number;
      rate_per_minute?: number;
      context_window_k?: number;
      thinking_type?: string;
      reasoning_effort?: string;
    }>("/llm"),
  setLLM: (
    provider: string,
    model: string,
    base_url: string,
    api_key: string,
    rate_per_second = 0,
    rate_per_minute = 0,
    proxy = "",
    context_window_k = 0,
  ) => post("/llm", { provider, model, base_url, proxy, api_key, rate_per_second, rate_per_minute, context_window_k }),
  testLLM: (
    provider: string,
    model: string,
    base_url: string,
    api_key: string,
    proxy = "",
    thinking_type = "",
    reasoning_effort = "",
    profile_id?: number,
    streaming = true, // 用该配置真实的收发模式来测，别让"流式能通、非流式不通"漏到会话里
    session_header_key = "", // 非空=测试请求也带该自定义会话头（值为一次性 session id）
  ) =>
    // reply = 模型实际回复(已截断);一个字都不回的配置后端直接判失败
    post<{ ok: boolean; error?: string; latency_ms?: number; model?: string; reply?: string }>("/llm/test", {
      provider,
      model,
      base_url,
      proxy,
      api_key,
      thinking_type,
      reasoning_effort,
      profile_id,
      streaming,
      session_header_key,
    }),
  llmProfiles: () => get<{ profiles: LLMProfile[] }>("/llm/profiles").then((r) => arr(r.profiles)),
  saveLLMProfile: (p: {
    id?: number; // omit/0 = create; set = update that profile
    name: string;
    format: string;
    model: string;
    base_url?: string;
    proxy?: string;
    api_key?: string; // blank on update keeps the existing key
    rate_per_second?: number;
    rate_per_minute?: number;
    context_window_k?: number;
    thinking_type?: string; // ""(不发送)|"disabled"|"enabled"
    reasoning_effort?: string; // ""(不发送)|"low"|"medium"|"high"|"xhigh"|"max"
    priority?: number; // 轮询顺位，越大越先用
    pool_exclude?: boolean; // true=不作为故障转移目标
    streaming?: boolean; // true(默认)=流式 | false=非流式
    max_tokens?: number; // 单次回复输出上限；0=不发送，由服务端默认值决定
    max_tokens_field?: string; // ""=max_tokens(默认) | "max_completion_tokens"（仅 openai 格式）
    session_header_key?: string; // 非空=每次请求带该 HTTP 头，头值=当前会话 session id；""=不发送
    retry?: LLMRetryOverride; // 本配置的重试覆盖；各项留 0 = 跟随全局重试策略
  }) => post<{ id: number }>("/llm/profiles", p),
  deleteLLMProfile: (id: string) => del<{ deleted: number }>(`/llm/profiles/${id}`),
  activateLLMProfile: (id: string) => post<{ ok: boolean }>("/llm/profiles/active", { id: Number(id) }),
  // 轮询链的实际顺序 + 各配置的熔断状态。
  llmPool: () => get<LLMPoolStatus>("/llm/pool"),
  // 清除熔断，让下一次调用立刻重试该配置；不传 id = 全部清除。
  resetLLMPool: (id?: string) => post<LLMPoolStatus>("/llm/pool/reset", { id: id ? Number(id) : 0 }),
  // 全局重试策略（五层各自的次数+间隔）。全 0 = 全部走内置默认。
  llmRetryPolicy: () => get<LLMRetryPolicy>("/llm/retry-policy"),
  saveLLMRetryPolicy: (p: LLMRetryPolicy) => post<LLMRetryPolicy>("/llm/retry-policy", p),
  fetchLLMModels: (provider: string, base_url: string, api_key: string, proxy = "", profile_id?: number) =>
    post<{ ok: boolean; error?: string; models?: string[] }>("/llm/models", {
      provider,
      base_url,
      api_key,
      proxy,
      profile_id,
    }),

  // ---- 知识库向量化（Embedding 混合检索，仅 owner）----
  kbEmbeddingStatus: () => get<KBEmbeddingStatus>("/system/kb-embeddings/status"),
  updateKBEmbeddingConfig: (body: KBEmbeddingConfigInput) =>
    put<KBEmbeddingStatus>("/system/kb-embeddings/config", body),
  syncKBEmbeddings: () => post<KBEmbeddingSyncStats>("/system/kb-embeddings/sync"),

  // ---- agents ----
  agents: () => get<{ agents: Agent[] }>("/agents").then((r) => arr(r.agents)),
  getAgent: (key: string) => get<AgentDetail>(`/agents/${key}`),
  createAgent: (key: string, name: string, description = "") => post<Agent>("/agents", { key, name, description }),
  updateAgent: (key: string, name: string, description = "") =>
    patch<{ ok: boolean }>(`/agents/${key}`, { name, description }),
  deleteAgent: (key: string) => del<{ deleted: string }>(`/agents/${key}`),

  // ---- conversations (chat page) ----
  conversations: () => get<{ conversations: Conversation[] }>("/conversations").then((r) => arr(r.conversations)),
  createConversation: (agent_key: string, title = "", llm_profile_id?: number | null) =>
    post<Conversation>("/conversations", { agent_key, title, llm_profile_id: llm_profile_id ?? null }),
  updateConversation: (id: number, input: { title?: string; pinned?: boolean }) =>
    patch<Conversation>(`/conversations/${id}`, input),
  renameConversation: (id: number, title: string) => patch<Conversation>(`/conversations/${id}`, { title }),
  pinConversation: (id: number, pinned: boolean) => patch<Conversation>(`/conversations/${id}`, { pinned }),
  updateConversationProfile: (id: number, llm_profile_id: number | null) =>
    patch<{ ok: boolean }>(`/conversations/${id}/profile`, { llm_profile_id }),
  deleteConversation: (id: number) => del<{ deleted: number }>(`/conversations/${id}`),
  deleteConversations: (ids: number[]) =>
    post<{ items: { id: number; ok: boolean; error?: string }[] }>("/conversations/delete/batch", { ids }),
  // Incremental tail: steps after `since` (id ASC) — live poll + post-send fetch.
  conversationMessages: (id: number, since = 0) =>
    get<{ items: Activity[]; cursor: number; running: boolean }>(`/conversations/${id}/messages?since=${since}`).then(
      (r) => ({ items: arr(r.items), cursor: r.cursor ?? 0, running: !!r.running }),
    ),
  // Reverse pagination: the latest `limit` steps (before=0) or the page of older
  // steps ending before id `before`. hasMore = still-older steps exist.
  conversationHistory: (id: number, before = 0, limit = 200) => {
    const q = new URLSearchParams({ limit: String(limit) });
    if (before > 0) q.set("before", String(before));
    return get<{ items: Activity[]; cursor: number; running: boolean; hasMore: boolean }>(
      `/conversations/${id}/messages?${q.toString()}`,
    ).then((r) => ({ items: arr(r.items), cursor: r.cursor ?? 0, running: !!r.running, hasMore: !!r.hasMore }));
  },
  conversationMsgDetail: (id: number, seq: number) =>
    get<{ detail: string }>(`/conversations/${id}/messages/${seq}`).then((r) => r.detail ?? ""),
  sendConversationMessage: (id: number, message: string, attachments?: ChatAttachment[]) =>
    post<{ status: string }>(`/conversations/${id}/messages`, { message, attachments }),
  stopConversation: (id: number) => post<{ status: string }>(`/conversations/${id}/stop`, {}),
  saveAgentPrompt: (key: string, template: string, note = "") =>
    put<{ version: number }>(`/agents/${key}/prompt`, { template, note }),
  resetAgentPrompt: (key: string) => post<{ version: number }>(`/agents/${key}/prompt/reset`, {}),
  // 收尾提示词(超时/步数耗尽的 settlement 提示);prompt 空串=清除覆盖、用内置默认;
  // max_turns 省略则不动、传 0=用内置默认轮数
  saveAgentWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup`, { prompt, max_turns: maxTurns }),
  resetAgentWrapup: (key: string) =>
    post<{ ok: boolean; wrapup_default: string; wrapup_max_turns_default: number }>(`/agents/${key}/wrapup/reset`, {}),
  // 任务级超时收尾词(仅 worker/planner);prompt 空=清除、用内置默认
  saveAgentTaskTimeoutWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup/task-timeout`, { prompt, max_turns: maxTurns }),
  resetAgentTaskTimeoutWrapup: (key: string) =>
    post<{ ok: boolean; task_timeout_wrapup_default: string; task_timeout_wrapup_max_turns_default: number }>(
      `/agents/${key}/wrapup/task-timeout/reset`,
      {},
    ),
  // P3 triggers (仅自定义 agent)
  agentTriggers: (key: string) =>
    get<{ triggers: AgentTrigger[] }>(`/agents/${key}/triggers`).then((r) => arr(r.triggers)),
  createTrigger: (key: string, t: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    post<AgentTrigger>(`/agents/${key}/triggers`, t),
  updateTrigger: (id: number, t: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    patch<{ ok: boolean }>(`/triggers/${id}`, t),
  deleteTrigger: (id: number) => del<{ deleted: number }>(`/triggers/${id}`),
  saveAgentConfig: (
    key: string,
    patch: {
      llm_profile_id?: number | null; // number=绑定；null=解绑(跟随任务/全局)；缺省=不动
      max_turns?: number;
      run_seconds?: number;
      web_search?: boolean;
      interactive_shell?: boolean;
      trigger_run_mode?: "serial" | "parallel";
      trigger_merge_mode?: "by_task" | "all" | "none";
      trigger_max_parallel?: number;
    },
  ) => put<{ ok: boolean }>(`/agents/${key}/config`, patch),
  agentPromptVersions: (key: string) =>
    get<{ versions: PromptVersion[] }>(`/agents/${key}/prompts`).then((r) => arr(r.versions)),
  agentVariables: (key: string) =>
    get<{ variables: PromptVar[] }>(`/agents/${key}/variables`).then((r) => arr(r.variables)),
  previewAgentPrompt: (key: string, template: string, sample?: Record<string, string>) =>
    post<{ rendered: string; error?: string }>(`/agents/${key}/prompt/preview`, { template, sample }),
  getAgentVisibility: (key: string) => get<{ mcp: number[]; skill: string[] }>(`/agents/${key}/visibility`),
  setAgentVisibility: (key: string, mcp: number[], skill: string[]) =>
    put<{ ok: boolean }>(`/agents/${key}/visibility`, { mcp, skill }),

  // ---- tools (内置工具目录) ----
  tools: () => get<{ tools: Tool[] }>("/tools").then((r) => arr(r.tools)),
  saveTool: (key: string, patch: Pick<Tool, "description" | "schema" | "agents" | "enabled">) =>
    put<{ ok: boolean }>(`/tools/${key}`, patch),
  resetTool: (key: string) => post<{ ok: boolean }>(`/tools/${key}/reset`, {}),
  // custom tools (自定义工具)
  createCustomTool: (
    t: Pick<Tool, "key" | "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => post<{ key: string }>("/tools/custom", t),
  updateCustomTool: (
    key: string,
    t: Pick<Tool, "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => put<{ ok: boolean }>(`/tools/custom/${key}`, t),
  deleteCustomTool: (key: string) => del<{ deleted: string }>(`/tools/custom/${key}`),
  testCustomTool: (body: { kind: string; exec: Record<string, unknown>; params: Record<string, unknown> }) =>
    post<{ output: string; is_error: boolean }>("/tools/custom/test", body),
  detectPython: () => post<{ python_interpreter: string }>("/settings/python/detect", {}),

  // ---- mcp ----
  mcpServers: () => get<{ servers: MCPServer[] }>("/mcp").then((r) => arr(r.servers)),
  saveMcpServer: (m: Partial<MCPServer>) => post<{ id: number }>("/mcp", m),
  deleteMcpServer: (id: number) => del<{ deleted: number }>(`/mcp/${id}`),
  mcpTools: (id: number) => get<{ tools: MCPTool[] }>(`/mcp/${id}/tools`).then((r) => arr(r.tools)),
  refreshMcpServer: (id: number) => post<{ tools: MCPTool[] }>(`/mcp/${id}/refresh`, {}).then((r) => arr(r.tools)),

  // ---- skills (文件系统) ----
  skills: () => get<{ skills: SkillItem[] }>("/skills").then((r) => arr(r.skills)),
  createSkill: (s: {
    name: string;
    description: string;
    license?: string;
    compatibility?: string;
    mcps?: string[];
    instructions?: string;
  }) => post<{ name: string }>("/skills", s),
  // uploadSkill installs a skill from a .zip (multipart). Surfaces the backend
  // error text (e.g. 已存在 / 缺少 SKILL.md) so the UI can show a precise message.
  uploadSkill: async (file: File, overwrite = false): Promise<{ name: string; files: number }> => {
    const fd = new FormData();
    fd.append("file", file);
    const token = getToken();
    const r = await fetch(`/api/skills/upload${overwrite ? "?overwrite=true" : ""}`, {
      method: "POST",
      body: fd,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error || `上传失败(${r.status})`);
    return body;
  },
  deleteSkill: (name: string) => del<{ deleted: string }>(`/skills/${name}`),
  updateSkillMeta: (
    name: string,
    meta: { mcps?: string[]; description?: string; license?: string; compatibility?: string },
  ) => put<{ ok: boolean }>(`/skills/${name}/meta`, meta),
  createSkillDir: (skill: string, path: string) => post<{ dir: string }>(`/skills/${skill}/dirs`, { path }),
  skillFiles: (name: string) => get<{ files: string[] }>(`/skills/${name}/files`).then((r) => r.files),
  readSkillFile: (name: string, file: string) =>
    get<{ content: string; file: string }>(`/skills/${name}/files/${file}`).then((r) => r.content),
  writeSkillFile: (name: string, file: string, content: string) =>
    put<{ ok: boolean }>(`/skills/${name}/files/${file}`, { content }),
  deleteSkillPath: (skill: string, path: string) => del<{ deleted: string }>(`/skills/${skill}/files/${path}`),
  skillUsage: (name: string, limit = 50) =>
    get<{ calls: SkillCall[] }>(`/skills/${name}/usage?limit=${limit}`).then((r) => arr(r.calls)),
  missingSkills: (limit = 20) =>
    get<{ missing: MissingSkill[] }>(`/skills/missing?limit=${limit}`).then((r) => arr(r.missing)),

  // ---- visibility (MCP resource side) ---- (agent ids are strings per spec)
  resourceVisibility: (kind: string, id: number) =>
    get<{ agents: string[] }>(`/visibility/${kind}/${id}`).then((r) => arr(r.agents)),
  toggleVisibility: (agentId: string, kind: string, resourceId: number, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/toggle", { agent_id: agentId, kind, resource_id: resourceId, visible }),

  // ---- visibility (Skill，按名称) ----
  skillVisibility: (name: string) => get<{ agents: string[] }>(`/visibility/skill/${name}`).then((r) => arr(r.agents)),
  toggleSkillVisibility: (agentId: string, skillName: string, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/skill/toggle", { agent_id: agentId, skill_name: skillName, visible }),

  // ---- intercept rules ----
  interceptRules: () => get<{ rules: InterceptRule[] }>("/intercept/rules").then((r) => arr(r.rules)),
  createInterceptRule: (rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    post<InterceptRule>("/intercept/rules", rule),
  updateInterceptRule: (id: number, rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    put<InterceptRule>(`/intercept/rules/${id}`, rule),
  deleteInterceptRule: (id: number) => del<{ deleted: number }>(`/intercept/rules/${id}`),
  toggleInterceptRule: (id: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/intercept/rules/${id}/toggle`, { enabled }),

  // ---- intercept pending (ask) ----
  interceptPending: () => get<{ pending: InterceptPending[] }>("/intercept/pending").then((r) => arr(r.pending)),
  interceptGetOne: (id: number) => get<InterceptPending>(`/intercept/pending/${id}`),
  interceptDecide: (id: number, decision: "allowed" | "denied") =>
    post<{ ok: boolean }>(`/intercept/pending/${id}/decide`, { decision }),
  interceptExecution: (id: number, conversationId?: number) =>
    get<import("@/lib/types").InterceptExecution>(
      `/intercept/history/${id}/execution${conversationId ? `?conversation=${conversationId}` : ""}`,
    ),
  interceptDetail: (id: number) => get<InterceptDetail>(`/intercept/history/${id}`),
  interceptHistory: () => get<{ items: InterceptApprovalRow[] }>("/intercept/history").then((r) => arr(r.items)),
  interceptHistoryPage: (page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/history?${interceptPageQuery(page, size, filter)}`,
    ).then((r) => ({
      items: arr(r.items),
      total: r.total ?? r.items?.length ?? 0,
    })),
  interceptTask: (taskId: string) =>
    get<{ items: InterceptApprovalRow[] }>(`/intercept/task/${taskId}`).then((r) => arr(r.items)),
  interceptTaskPage: (taskId: string, page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/task/${encodeURIComponent(taskId)}?${interceptPageQuery(page, size, filter)}`,
    ).then((r) => ({
      items: arr(r.items),
      total: r.total ?? r.items?.length ?? 0,
    })),

  // ---- intercept tool-config (全局工具拦截范围) ----
  interceptGetToolConfig: async (): Promise<{ enabled_tools: string[] }> => {
    const token = getToken();
    const r = await fetch("/api/intercept/tool-config", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(await r.text());
    return r.json();
  },
  interceptSetToolConfig: async (enabledTools: string[]): Promise<void> => {
    const token = getToken();
    const r = await fetch("/api/intercept/tool-config", {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify({ enabled_tools: enabledTools }),
    });
    if (!r.ok) throw new Error(await r.text());
  },

  // ---- intercept LLM judge (模型兜底审批,全局配置) ----
  interceptGetJudgeConfig: () => get<JudgeConfig>("/intercept/judge"),
  interceptSetJudgeConfig: (cfg: JudgeConfig) => put<{ ok: boolean }>("/intercept/judge", cfg),
  interceptJudgeUsage: (days = 30) => get<JudgeUsage>(`/intercept/judge/usage?days=${days}`),

  // ---- commands (tool execution history, any tool) ----
  commands: (params?: { task?: string; q?: string; page?: number; size?: number }) => {
    const sp = new URLSearchParams();
    if (params?.task) sp.set("task", params.task);
    if (params?.q) sp.set("q", params.q);
    sp.set("page", String(params?.page ?? 0));
    sp.set("size", String(params?.size ?? 50));
    return get<{ commands: CommandRecord[]; total: number }>(`/commands?${sp}`);
  },
  // 各工具调用次数；沿用列表的 task/q 筛选，统计的是整个结果集而非当前页。
  commandStats: (params?: { task?: string; q?: string }) => {
    const sp = new URLSearchParams();
    if (params?.task) sp.set("task", params.task);
    if (params?.q) sp.set("q", params.q);
    return get<{ stats: ToolStat[] }>(`/commands/stats?${sp}`);
  },

  // ---- LLM records ----
  llmRecords: (params?: { model?: string; session?: string; task?: string; page?: number; size?: number }) => {
    const sp = new URLSearchParams();
    if (params?.model) sp.set("model", params.model);
    if (params?.session) sp.set("session", params.session);
    if (params?.task) sp.set("task", params.task);
    if (params?.page !== undefined) sp.set("page", String(params.page));
    sp.set("size", String(params?.size ?? 50));
    return get<{ records: LLMRecordItem[]; total: number }>(`/llm/records?${sp}`);
  },
  llmRecordDetail: (id: number) => get<LLMRecordDetail>(`/llm/records/${id}`),
  llmTasks: () => get<{ tasks: LLMTask[] }>(`/llm/records/tasks`),
  llmRecordsDeleteTask: (task: string) => del<{ deleted: number }>(`/llm/records?task=${encodeURIComponent(task)}`),
  // 按模型聚合本任务的 token 用量（来自常开的 llm_usage 计量账本，逐次调用精确，
  // per-agent 绑定 / 轮询 / 中断消耗都覆盖）。
  tokensByModel: (task: string) =>
    get<{ models: ModelTokenStat[] }>(`/llm/records/by-model?task=${encodeURIComponent(task)}`),

  // ---- CTF 教学 ----
  // 题目 checkpoint 定义与最近一次探针状态。
  taskCheckpoints: (taskId: string) =>
    get<{ checkpoints: CtfCheckpoint[] }>(`/tasks/${taskId}/checkpoints`).then((r) => r.checkpoints ?? []),
  // 写入侧只接收纯定义；GET 视图混有 pass/evaluated，回传会丢字段。
  replaceTaskCheckpoints: (taskId: string, checkpoints: CtfCheckpointDef[]) =>
    post<{ ok: boolean; count: number }>(`/tasks/${taskId}/checkpoints`, { checkpoints }),
  // 删除单条 checkpoint 定义；后端同时清掉该探针历史。
  deleteTaskCheckpoint: (taskId: string, checkpointId: string) =>
    del<{ ok: boolean; remaining: number }>(`/tasks/${taskId}/checkpoints/${encodeURIComponent(checkpointId)}`),
  // 执行一条探针并落历史。
  runProbe: (taskId: string, probeId: string, value?: string) =>
    post<CtfProbeResult>(`/tasks/${taskId}/probes/${encodeURIComponent(probeId)}/run`, value ? { value } : {}),
  taskScore: (taskId: string) => get<CtfScoreResponse>(`/tasks/${taskId}/score`),
  taskDiagnosis: (taskId: string) =>
    get<{ diagnosis: CtfDiagnosis }>(`/tasks/${taskId}/diagnosis`).then((r) => r.diagnosis),
  // 仅对规则无法归类的卡点做一次 LLM 复核；输出不落库、不进 CCI。
  reviewDiagnosis: (taskId: string) =>
    post<{ reviewed: boolean; diagnosis: CtfDiagnosis; base: CtfDiagnosis }>(`/tasks/${taskId}/diagnosis/review`).then(
      (r) => r.diagnosis,
    ),
  taskReviewReport: (taskId: string) =>
    get<{ markdown: string; score: CtfScoreBreakdown }>(`/tasks/${taskId}/review-report`),
  taskWriteup: (taskId: string) => get<{ markdown: string; mode: string }>(`/tasks/${taskId}/writeup`),

  // hint ladder 闸门
  hintGate: (taskId: string) => get<CtfHintGate>(`/tasks/${taskId}/hint-gate`),
  requestHint: (taskId: string, body: CtfHintRequest) =>
    post<{ hint_id: number; gate: CtfHintGate }>(`/tasks/${taskId}/hint-gate/request`, body),

  // 题目附件
  challengeFiles: (taskId: string) =>
    get<{ files: CtfChallengeFile[] }>(`/tasks/${taskId}/files`).then((r) => r.files ?? []),
  challengeFileUrl: (taskId: string, fileId: number) => `/api/tasks/${taskId}/files/${fileId}/download`,
  deleteChallengeFile: (taskId: string, fileId: number) => del<{ ok: boolean }>(`/tasks/${taskId}/files/${fileId}`),
  // 题目详情聚合读取（包含脱敏后的 card、checkpoint、scope、提示历史）。
  taskChallengeCard: (taskId: string) => get<CtfChallengeAggregate>(`/tasks/${taskId}/challenge-card`),
  // 合并更新题目；flag 只传明文，后端负责哈希。
  // checkpoint 不从编辑表单提交：GET 视图混有 pass/evaluated，学员视图还没有
  // probe 原文，整块回传会让后端静默丢掉探针定义；改 checkpoint 走 replaceTaskCheckpoints。
  updateChallengeCard: (
    taskId: string,
    body: {
      challenge_card?: Partial<CtfChallengeCard>;
      mode?: "solve" | "coach";
      flag?: string;
    },
  ) =>
    post<{ challenge_card: CtfChallengeCard; mode: string; checkpoints?: CtfCheckpointDef[] | null }>(
      `/tasks/${taskId}/challenge-card`,
      body,
    ),
  // 唯一派发入口。coach + start_engine=false 只登记派发。
  startTask: (
    taskId: string,
    body: { start_engine?: boolean; target_authorized?: boolean; seed_first_intent?: boolean },
  ) =>
    post<{ started: boolean; dispatched: boolean; engine_started: boolean; mode: string }>(
      `/tasks/${taskId}/start`,
      body,
    ),
  // 由教练 agent 生成一条提示（受闸门约束）。
  generateHint: (taskId: string, body: { level: number; checkpoint_id?: string; confirm_l4?: boolean }) =>
    post<{ hint: CtfHint; gate: CtfHintGate }>(`/tasks/${taskId}/hints/generate`, body),
  uploadChallengeFile: async (
    taskId: string,
    file: File,
    role: "material" | "answer" | "solve_script" = "material",
  ) => {
    const fd = new FormData();
    fd.append("file", file);
    fd.append("role", role);
    const token = getToken();
    const r = await fetch(`/api/tasks/${taskId}/files`, {
      method: "POST",
      body: fd,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error || `上传失败(${r.status})`);
    return body.file as CtfChallengeFile;
  },

  // 两段式导入
  previewChallengeImport: (payload: unknown) =>
    post<{ previews: CtfImportPreview[]; count: number }>(`/challenges/import/preview`, payload),
  commitChallengeImport: (challenges: CtfImportPreview[], mode = "solve") =>
    post<{ created: { task_id: number; name: string }[]; count: number }>(`/challenges/import/commit`, {
      challenges,
      mode,
    }),

  // 知识节点与复习
  kbNodes: (category?: string) =>
    get<{ nodes: CtfKBNode[] }>(`/kb/nodes${category ? `?category=${encodeURIComponent(category)}` : ""}`).then(
      (r) => r.nodes ?? [],
    ),
  dueReviews: () => get<{ due: CtfDueReview[] }>("/review/due").then((r) => r.due ?? []),
  submitReviewResult: (nodeId: string, correct: boolean) =>
    post<{ next_due: string }>(`/review/${encodeURIComponent(nodeId)}/result`, { correct }),
  weaknessTop: () => get<{ weak: CtfWeakNode[] }>("/review/weakness").then((r) => r.weak ?? []),
  remindReviews: () => post<{ channels_sent: number }>("/review/remind"),

  // 选手进度与导出
  userProgress: (userId: number) => get<CtfUserProgress>(`/users/${userId}/progress`),
  usersOverview: () => get<{ users: CtfUserSummary[] }>("/users/overview").then((r) => r.users ?? []),
  exportReviewBatch: () => post<unknown>("/review/export/batch"),

  // ---- 题目草稿（统一建题工作区）----
  // 草稿读写只带 draft id；描述、图片与 token 一律不进 URL。
  createChallengeDraft: (input: ChallengeDraftInput) => post<ChallengeDraft>("/ctf/drafts", input),
  getChallengeDraft: (id: string) => get<ChallengeDraft>(`/ctf/drafts/${encodeURIComponent(id)}`),
  updateChallengeDraft: (
    id: string,
    body: { revision: number; input: ChallengeDraftInput; connection_id?: number | null },
  ) => put<ChallengeDraft>(`/ctf/drafts/${encodeURIComponent(id)}`, body),
  previewChallengeDraft: (id: string, revision: number) =>
    post<ChallengeDraftPreview>(`/ctf/drafts/${encodeURIComponent(id)}/preview`, { revision }),
  // 幂等建题：成功只返回 task_id，不派发；重复提交同一 revision 会 replay 同一个任务。
  commitChallengeDraft: (id: string, revision: number) =>
    post<{ task_id: number; replay: boolean; status: string }>(`/ctf/drafts/${encodeURIComponent(id)}/commit`, {
      revision,
    }),
  // 填题助手对话：user 与 assistant 消息按 id 升序，越权与不存在统一 404。
  draftMessages: (id: string) =>
    get<{ items: ChallengeDraftMessage[] }>(`/ctf/drafts/${encodeURIComponent(id)}/messages`).then((r) => arr(r.items)),
  // 发一条文字说明；revision>0 时服务端校验版本，过期返回 409（带 status）。
  sendDraftMessage: async (
    id: string,
    body: { text: string; revision?: number; imageIds?: string[]; llm_profile_id?: number },
  ) => {
    const path = `/ctf/drafts/${encodeURIComponent(id)}/messages`;
    const payload = {
      text: body.text,
      revision: body.revision ?? 0,
      image_ids: body.imageIds ?? [],
      llm_profile_id: body.llm_profile_id ?? 0,
    };
    const token = getToken();
    const response = await fetch(`/api${path}`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Accept: "text/event-stream",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify(payload),
    });
    return readDraftSSE<ChallengeDraftAssistantReply>(response);
  },
  // 题目截图：上传/删除都会推进草稿 revision，调用方要同步自己的草稿副本。
  draftImages: (id: string) =>
    get<{ items: ChallengeDraftImage[] }>(`/ctf/drafts/${encodeURIComponent(id)}/images`).then((r) => arr(r.items)),
  uploadDraftImage: async (id: string, file: File) => {
    const fd = new FormData();
    fd.append("file", file);
    const token = getToken();
    const r = await fetch(`/api/ctf/drafts/${encodeURIComponent(id)}/images`, {
      method: "POST",
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: fd,
    });
    if (!r.ok) {
      const body = (await r.json().catch(() => ({ error: `上传失败(${r.status})` }))) as { error?: string };
      throw new Error(body.error ?? `上传失败(${r.status})`);
    }
    return r.json() as Promise<{ image: ChallengeDraftImage; revision: number }>;
  },
  deleteDraftImage: (id: string, imageId: string) =>
    del<{ revision: number }>(`/ctf/drafts/${encodeURIComponent(id)}/images/${encodeURIComponent(imageId)}`),
  // <img> 带不了 Authorization，预览先用带头的 fetch 取 blob 再转 object URL。
  draftImageBlob: async (id: string, imageId: string) => {
    const token = getToken();
    const r = await fetch(`/api/ctf/drafts/${encodeURIComponent(id)}/images/${encodeURIComponent(imageId)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`读取图片失败(${r.status})`);
    return r.blob();
  },
  // ---- AI 解题情报图谱与人类节点级精准干预（solve 模式） ----
  intelGraph: (taskId: string | number) =>
    get<IntelGraphResponse>(`/tasks/${encodeURIComponent(String(taskId))}/intel/graph`),
  addIntelGuidance: (
    taskId: string | number,
    body: { text: string; target_node_ids?: number[]; pinned?: boolean; wake_planner?: boolean },
  ) =>
    post<{ node: TaskNode; edges: Edge[]; notify_requested: boolean }>(
      `/tasks/${encodeURIComponent(String(taskId))}/intel/guidance`,
      body,
    ),
  addIntelFact: (
    taskId: string | number,
    body: {
      summary: string;
      detail?: string;
      parent_node_ids?: number[];
      asset_ids?: number[];
      pinned?: boolean;
      wake_planner?: boolean;
    },
  ) =>
    post<{ node: TaskNode; edges: Edge[]; notify_requested: boolean }>(
      `/tasks/${encodeURIComponent(String(taskId))}/intel/facts`,
      body,
    ),
  patchIntelNode: (
    taskId: string | number,
    nodeId: string | number,
    body: {
      expected_state?: string;
      state?: string;
      dismiss_reason?: string;
      pinned?: boolean;
      wake_planner?: boolean;
    },
  ) =>
    http<{ node: TaskNode; notify_requested: boolean }>(
      `/tasks/${encodeURIComponent(String(taskId))}/intel/nodes/${encodeURIComponent(String(nodeId))}`,
      { method: "PATCH", body: JSON.stringify(body) },
    ),
  intelKBMatches: (taskId: string | number, q = "") =>
    get<IntelKBMatchesResponse>(
      `/tasks/${encodeURIComponent(String(taskId))}/intel/kb-matches${q ? `?q=${encodeURIComponent(q)}` : ""}`,
    ),
  // 任务无关的全局知识库检索（知识库查看页）：已发布节点 + 已发布步骤 + skills 命中。
  kbSearch: (params: { q?: string; category?: string; limit?: number } = {}) => {
    const qs = new URLSearchParams();
    if (params.q) qs.set("q", params.q);
    if (params.category) qs.set("category", params.category);
    if (params.limit) qs.set("limit", String(params.limit));
    const s = qs.toString();
    return get<KBGlobalSearchResponse>(`/kb/search${s ? `?${s}` : ""}`);
  },
  // 当前任务命中知识库统计（会话 tab）：命中技能 + 命中知识节点。
  taskKBHits: (taskId: string | number) =>
    get<TaskKBHitsResponse>(`/tasks/${encodeURIComponent(String(taskId))}/kb-hits`),
  taskRunStatus: (taskId: string | number) =>
    get<UnifiedRunStatusResponse>(`/tasks/${encodeURIComponent(String(taskId))}/runs/status`),
  agentConnSelfCheck: (connId: number | string) =>
    post<AgentConnSelfCheckResponse>(`/agenthub/connections/${encodeURIComponent(String(connId))}/self-check`, {}),
  getAgentConnRuntimeConfig: (connId: number | string) =>
    get<AgentConnRuntimeConfigResponse>(`/agenthub/connections/${encodeURIComponent(String(connId))}/runtime-config`),
  putAgentConnRuntimeConfig: (connId: number | string, body: { seed_id: string; enabled_skills: string[] }) =>
    http<{ ok: boolean; seed_id: string; enabled_skills: string[] }>(
      `/agenthub/connections/${encodeURIComponent(String(connId))}/runtime-config`,
      { method: "PUT", body: JSON.stringify(body) },
    ),

  // ---- Flag 人工平台验证与任务重试 ----
  taskFlagReview: (taskId: string | number) =>
    get<{
      latest: {
        id: number;
        state: "pending" | "accepted" | "rejected";
        candidate: string;
        source: string;
        feedback: string;
        created_at: string;
        reviewed_at?: string;
      } | null;
      history: {
        id: number;
        state: "pending" | "accepted" | "rejected";
        candidate: string;
        source: string;
        feedback: string;
        created_at: string;
        reviewed_at?: string;
      }[];
    }>(`/tasks/${encodeURIComponent(String(taskId))}/flag-review`),
  decideTaskFlagReview: (
    taskId: string | number,
    reviewId: number,
    body: { decision: "accepted" | "rejected"; feedback?: string },
  ) =>
    post<{ id: number; state: string; feedback?: string }>(
      `/tasks/${encodeURIComponent(String(taskId))}/flag-review/${reviewId}`,
      body,
    ),
  retryTask: (
    taskId: string | number,
    body: {
      llm_profile_id?: number;
      connection_info?: string;
      target_authorized?: boolean;
      reset_history: boolean;
    },
  ) =>
    post<{ ok: boolean; reset_history: boolean; status: string }>(
      `/tasks/${encodeURIComponent(String(taskId))}/retry`,
      body,
    ),

  // ---- 统一解题引擎：多策略赛马与显式预算 ----
  engineStrategies: () =>
    get<{
      max_branches: number;
      strategies: { id: string; name: string; description: string; allowed_tools: string[] }[];
    }>("/engine/strategies"),
  getTaskFlagPool: (taskId: string | number) =>
    get<any>(`/tasks/${encodeURIComponent(String(taskId))}/flag-pool`),
  updateTaskFlagPoolConfig: (
    taskId: string | number,
    body: { flag_mode: "single" | "multi"; expected_flag_count?: number; post_candidate_window_sec?: number },
  ) => post<any>(`/tasks/${encodeURIComponent(String(taskId))}/flag-pool/config`, body),

  // ---- 融合内置引擎 × 多路赛马 API ----
  listTaskRaceGroups: (taskId: string | number) =>
    get<{
      groups: Array<{
        id: string;
        task_id: number;
        challenge_key: string;
        title: string;
        status: "scouting" | "running" | "awaiting_decision" | "solved" | "exhausted" | "cancelled";
        scout_intent_id?: number;
        winner_intent_id?: number;
        winner_flag?: string;
        flag_mode: "single" | "multi";
        expected_flag_count: number;
        post_candidate_window_sec: number;
        window_expires_at?: string;
        flag_candidates: Array<{
          candidate: string;
          intent_id?: number;
          branch_id?: string;
          strategy?: string;
          status: "pending" | "accepted" | "kept" | "rejected";
          verified: boolean;
          feedback?: string;
          detail?: string;
          found_at: string;
          decided_at?: string;
        }>;
        branch_specs: Array<{
          branch_id: string;
          strategy: string;
          llm_profile_id?: number;
          prompt_hint?: string;
          intent_id?: number;
          source?: string;
        }>;
        live_branches: Array<{
          intent_id: number;
          branch_id: string;
          strategy: string;
          strategy_label: string;
          llm_profile_id?: number;
          state: string;
          turn_used: number;
          turn_budget: number;
          reflection_count: number;
          latest_action?: string;
          race_outcome?: string;
        }>;
        created_at: string;
        updated_at: string;
      }>;
      strategies: Array<{
        key: string;
        label: string;
        description: string;
        default_turns: number;
      }>;
    }>(`/tasks/${encodeURIComponent(String(taskId))}/race-groups`),
  dispatchFusedRace: (
    taskId: string | number,
    body: {
      mode: "single" | "race";
      branches?: number;
      branch_specs?: Array<{ strategy: string; llm_profile_id?: number; prompt_hint?: string; turn_budget?: number }>;
      scout_first?: boolean;
      flag_mode?: "single" | "multi";
      expected_flag_count?: number;
      post_candidate_window_sec?: number;
      target_authorized?: boolean;
      seed_first_intent?: boolean;
    },
  ) => post<any>(`/tasks/${encodeURIComponent(String(taskId))}/dispatch`, body),
  forkRaceGroupBranch: (
    taskId: string | number,
    groupId: string,
    body: { strategy: string; llm_profile_id?: number; prompt_hint: string; turn_budget?: number },
  ) => post<any>(`/tasks/${encodeURIComponent(String(taskId))}/race-groups/${encodeURIComponent(groupId)}/fork`, body),
  decideRaceGroupFlag: (
    taskId: string | number,
    groupId: string,
    body: { candidate: string; decision: "accept_stop" | "accept_continue" | "reject_continue"; feedback?: string },
  ) =>
    post<any>(
      `/tasks/${encodeURIComponent(String(taskId))}/race-groups/${encodeURIComponent(groupId)}/flag-decision`,
      body,
    ),
  steerTaskIntent: (
    taskId: string | number,
    intentId: number | string,
    body: { message: string; broadcast_group?: boolean },
  ) =>
    post<{ ok: boolean; steered_intent_ids: number[] }>(
      `/tasks/${encodeURIComponent(String(taskId))}/intents/${encodeURIComponent(String(intentId))}/steer`,
      body,
    ),
  getTaskStrategyConfig: (taskId: string | number) =>
    get<{
      strategy: {
        attitude_strategy: "easy_first" | "hard_first" | "score_ratio" | "balanced" | "custom";
        custom_directive?: string;
        scout_first: boolean;
        easy_concurrency: number;
        medium_concurrency: number;
        hard_concurrency: number;
        scout_slots: number;
        network_mode: "auto" | "local_online" | "remote_offline";
        multi_flag_turn_budget: number;
        max_continuation_depth: number;
        milestone_bonus_enabled: boolean;
        phase2_single_chain: boolean;
        hot_container_ttl_sec: number;
      };
      is_benchmark: boolean;
      effective_offline: boolean;
    }>(`/tasks/${encodeURIComponent(String(taskId))}/strategy-config`),
  updateTaskStrategyConfig: (
    taskId: string | number,
    patchBody: {
      attitude_strategy?: "easy_first" | "hard_first" | "score_ratio" | "balanced" | "custom";
      custom_directive?: string;
      scout_first?: boolean;
      easy_concurrency?: number;
      medium_concurrency?: number;
      hard_concurrency?: number;
      scout_slots?: number;
      network_mode?: "auto" | "local_online" | "remote_offline";
      multi_flag_turn_budget?: number;
      max_continuation_depth?: number;
      milestone_bonus_enabled?: boolean;
      phase2_single_chain?: boolean;
      hot_container_ttl_sec?: number;
    },
  ) =>
    patch<{
      ok: boolean;
      strategy: {
        attitude_strategy: "easy_first" | "hard_first" | "score_ratio" | "balanced" | "custom";
        custom_directive?: string;
        scout_first: boolean;
        easy_concurrency: number;
        medium_concurrency: number;
        hard_concurrency: number;
        scout_slots: number;
        network_mode: "auto" | "local_online" | "remote_offline";
        multi_flag_turn_budget: number;
        max_continuation_depth: number;
        milestone_bonus_enabled: boolean;
        phase2_single_chain: boolean;
        hot_container_ttl_sec: number;
      };
      is_benchmark: boolean;
      effective_offline: boolean;
    }>(`/tasks/${encodeURIComponent(String(taskId))}/strategy-config`, patchBody),

  // ---- 题目级「活态战果账本」与多阶段效能审计 (S4) ----
  getTaskChallengeStates: (taskId: string | number) =>
    get<import("./types").ChallengeStatesResponse>(
      `/tasks/${encodeURIComponent(String(taskId))}/challenge-states`,
    ),
  patchTaskChallengeState: (
    taskId: string | number,
    challengeKey: string,
    patchBody: import("./types").ChallengeStateManualPatch,
  ) =>
    patch<{ ok: boolean; state: import("./types").TaskChallengeState }>(
      `/tasks/${encodeURIComponent(String(taskId))}/challenge-states/${encodeURIComponent(challengeKey)}`,
      patchBody,
    ),
  activateChallengeProfile: (
    taskId: string | number,
    challengeKey: string,
    body: { profile: "pentest" | "binary" | "cloud"; reason?: string },
  ) =>
    post<{ ok: boolean; profile: string; state?: import("./types").TaskChallengeState }>(
      `/tasks/${taskId}/challenges/${encodeURIComponent(challengeKey)}/profile`,
      body,
    ),

  // ---- 固定评测指标与批次对比 ----
  // 指标只读；跨 owner 与不存在统一 404。
  evaluationMetrics: (id: number) => get<EvaluationMetrics>(`/ctf/evaluations/${id}/metrics`),
  // 两组批次逐题对账；base 与 cand 必须是不同批次（后端不拦同批次，前端不提供该选项）。
  evaluationCompare: (base: number, cand: number) =>
    get<EvaluationCompareResult>(`/ctf/evaluations/compare?base=${base}&cand=${cand}`),

  // ---- 题库页 Token 消耗总览仪表盘 ----
  ctfTokenOverview: () =>
    get<{
      total_input_tokens: number;
      total_output_tokens: number;
      total_cache_read_tokens: number;
      total_cache_write_tokens: number;
      total_tokens: number;
      uncached_input_tokens: number;
      cache_hit_pct: number;
      run_count: number;
      today_input_tokens: number;
      today_output_tokens: number;
      today_cache_read_tokens: number;
      today_total_tokens: number;
      running_tasks_tokens: number;
      task_count_with_usage: number;
      avg_tokens_per_task: number;
      solve_summary?: {
        single_total: number;
        single_solved: number;
        single_completion_pct: number;
        single_flags_solved: number;
        single_avg_solve_sec: number;
        benchmark_runs: number;
        benchmark_solved_challenges: number;
        benchmark_total_challenges: number;
        benchmark_flags_solved: number;
        benchmark_flags_total: number;
      };
      top_tasks: Array<{
        task_id: string;
        name: string;
        status: string;
        mode: string;
        task_kind?: "single" | "benchmark";
        category_name?: string;
        solved_challenges?: number;
        total_challenges?: number;
        flags_solved?: number;
        flags_total?: number;
        solve_duration_sec?: number;
        input_tokens: number;
        output_tokens: number;
        cache_read_tokens: number;
        total_tokens: number;
        cache_hit_pct: number;
        share_pct: number;
      }>;
      daily: Array<{
        day: string;
        input_tokens: number;
        output_tokens: number;
        cache_read_tokens: number;
        total_tokens: number;
        solved_count?: number;
        flags_count?: number;
      }>;
    }>("/ctf/tokens/overview"),
};
