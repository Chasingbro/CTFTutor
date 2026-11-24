// 协作运行态投影的纯归一化模块（计划 2026-11-23 U7 / R12）。
// 不引 React、不发请求：`node --test src/components/ctf/solve-run-state.test.mjs` 直接断言。
// 数据源是 GET /api/agenthub/sessions/{id}/run-state 的 allowlist 投影
// （server/collaborative_run_api.go）：这里只做形状收敛与排序，不补造后端没给的语义。

// 后端 run_model_calls.role 的 CHECK 集合。
export type SolveRole = "planner" | "worker";

// execution_environments.state 的 CHECK 集合。"unknown" 只是归一化兜底：后端新增状态或
// 投影被污染时用它占位，调用方必须按「不可派题」处理，不能当成已清理。
export type SolveEnvironmentState =
  | "preparing"
  | "starting"
  | "running"
  | "stopping"
  | "closed"
  | "blocked"
  | "cleanup_failed"
  | "unknown";

// worker_assignments.state 的 CHECK 集合。
export type SolveAssignmentState = "running" | "stopping" | "stopped";

// planner 的模型调用在 run_model_calls 里 worker_slot=-1（schema.sql 注释），
// 所以按 worker 槽位过滤不会连带选中 planner 轮次。
export const PLANNER_SLOT = -1;

export interface SolveRoleSnapshot {
  profile_id: number;
  format: string;
  model: string;
}

export interface SolveBudget {
  max_requests: number;
  max_tokens: number;
  max_output_tokens: number;
}

export interface SolveRun {
  strategy: string;
  worker_limit: number;
  planner: SolveRoleSnapshot;
  worker: SolveRoleSnapshot;
  planning_owner: string;
  // 后端 JSON 字段是 planning_expires_at（RFC3339），缺省为空串。
  planning_expires_at: string;
  budget: SolveBudget;
}

export interface SolveSession {
  id: number;
  task_id: number;
  status: string;
  runtime_kind: string;
  terminal_reason: string;
  created_at: string;
}

export interface SolveEnvironment {
  id: number;
  backend: string;
  state: SolveEnvironmentState;
  cleanup_evidence_ref: string;
}

export interface SolveAssignment {
  intent_id: number;
  slot: number;
  generation: number;
  state: SolveAssignmentState;
  control_seq: number;
  expiry: string;
}

export interface SolveRunEvent {
  seq: number;
  role: SolveRole;
  slot: number;
  intent_id: number;
  model: string;
  status: string;
  attempt: number;
  created_at: string;
}

export interface SolveRunState {
  session: SolveSession | null;
  run: SolveRun | null;
  environment: SolveEnvironment | null;
  assignments: SolveAssignment[];
  events: SolveRunEvent[];
}

const ENVIRONMENT_STATES: readonly string[] = [
  "preparing",
  "starting",
  "running",
  "stopping",
  "closed",
  "blocked",
  "cleanup_failed",
];

const ENVIRONMENT_LABEL: Record<SolveEnvironmentState, string> = {
  preparing: "准备中",
  starting: "启动中",
  running: "运行中",
  stopping: "停止中",
  closed: "已清理",
  blocked: "受阻",
  cleanup_failed: "清理失败，需管理员处理",
  unknown: "未知状态",
};

// 任务终态与活跃态（web/src/lib/status.ts 的 task 域）。终态 + 环境 closed 才恢复派题；
// 活跃态下派题会被任务锁拒绝（ErrTaskBusy），面板不能先放行再报错。
const TERMINAL_TASK_STATUS = new Set(["done", "failed", "timeout"]);
const ACTIVE_TASK_STATUS = new Set(["queued", "running", "paused"]);

function record(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

function asArray(value: unknown): unknown[] {
  return Array.isArray(value) ? value : [];
}

// 缺字段或类型不符一律回落 0/空串：投影的 omitempty 会让可选项直接缺席，
// 归一化后每个字段都有值，调用方不必区分 undefined 与 0。
function num(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function str(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function role(value: unknown): SolveRole | null {
  return value === "planner" || value === "worker" ? value : null;
}

function assignmentState(value: unknown): SolveAssignmentState | null {
  const state = str(value);
  return state === "running" || state === "stopping" || state === "stopped" ? state : null;
}

function environmentState(value: unknown): SolveEnvironmentState {
  const state = str(value);
  return ENVIRONMENT_STATES.includes(state) ? (state as SolveEnvironmentState) : "unknown";
}

function roleSnapshot(value: unknown): SolveRoleSnapshot {
  const raw = record(value) ?? {};
  return { profile_id: num(raw.profile_id), format: str(raw.format), model: str(raw.model) };
}

function normalizeSession(value: unknown): SolveSession | null {
  const raw = record(value);
  if (!raw) return null;
  return {
    id: num(raw.id),
    task_id: num(raw.task_id),
    status: str(raw.status),
    runtime_kind: str(raw.runtime_kind),
    terminal_reason: str(raw.terminal_reason),
    created_at: str(raw.created_at),
  };
}

function normalizeRun(value: unknown): SolveRun | null {
  const raw = record(value);
  if (!raw) return null;
  const budget = record(raw.budget) ?? {};
  return {
    strategy: str(raw.strategy),
    worker_limit: num(raw.worker_limit),
    planner: roleSnapshot(raw.planner),
    worker: roleSnapshot(raw.worker),
    planning_owner: str(raw.planning_owner),
    planning_expires_at: str(raw.planning_expires_at),
    budget: {
      max_requests: num(budget.max_requests),
      max_tokens: num(budget.max_tokens),
      max_output_tokens: num(budget.max_output_tokens),
    },
  };
}

function normalizeEnvironment(value: unknown): SolveEnvironment | null {
  const raw = record(value);
  if (!raw) return null;
  return {
    id: num(raw.id),
    backend: str(raw.backend),
    state: environmentState(raw.state),
    cleanup_evidence_ref: str(raw.cleanup_evidence_ref),
  };
}

// 后端 CHECK 已限定角色与领取状态；出现集合外的值说明投影异常，
// 丢弃该行而不是猜一个角色/状态，避免时间线出现张冠李戴的徽标。
function normalizeAssignment(value: unknown): SolveAssignment | null {
  const raw = record(value);
  if (!raw) return null;
  const state = assignmentState(raw.state);
  if (!state) return null;
  return {
    intent_id: num(raw.intent_id),
    slot: num(raw.slot),
    generation: num(raw.generation),
    state,
    control_seq: num(raw.control_seq),
    expiry: str(raw.expiry),
  };
}

function normalizeEvent(value: unknown): SolveRunEvent | null {
  const raw = record(value);
  if (!raw) return null;
  const eventRole = role(raw.role);
  if (!eventRole) return null;
  const seq = num(raw.seq);
  if (seq <= 0) return null;
  return {
    seq,
    role: eventRole,
    slot: num(raw.slot),
    intent_id: num(raw.intent_id),
    model: str(raw.model),
    status: str(raw.status),
    attempt: num(raw.attempt),
    created_at: str(raw.created_at),
  };
}

export function normalizeSolveRunState(raw: unknown): SolveRunState {
  const root = record(raw) ?? {};
  const assignments: SolveAssignment[] = [];
  for (const item of asArray(root.assignments)) {
    const assignment = normalizeAssignment(item);
    if (assignment) assignments.push(assignment);
  }
  const events: SolveRunEvent[] = [];
  for (const item of asArray(root.events)) {
    const event = normalizeEvent(item);
    if (event) events.push(event);
  }
  return {
    session: normalizeSession(root.session),
    run: normalizeRun(root.run),
    environment: normalizeEnvironment(root.environment),
    assignments,
    // 服务端已按 seq 升序返回；这里再排一次，面板不必信任传输顺序。
    events: mergeTimeline(events),
  };
}

// 单时间线：planner 轮次与 worker 回合按 seq（run_model_calls.id）交错。
// 轮询重叠或重放时同一 seq 只保留一份，后到的覆盖先到的（服务端可能补齐模型名/状态）。
export function mergeTimeline(events: SolveRunEvent[]): SolveRunEvent[] {
  const bySeq = new Map<number, SolveRunEvent>();
  for (const event of events) bySeq.set(event.seq, event);
  return [...bySeq.values()].sort((left, right) => left.seq - right.seq);
}

// slot 用 PLANNER_SLOT(-1) 取 planner 轮次，用 0..N-1 取对应 worker 的回合。
export function filterByWorker(events: SolveRunEvent[], slot: number): SolveRunEvent[] {
  return events.filter((event) => event.slot === slot);
}

// intent_id=0 表示投影里没有意图（planner 调用通常如此），调用方应传真实意图 id。
export function filterByIntent(events: SolveRunEvent[], intentID: number): SolveRunEvent[] {
  return events.filter((event) => event.intent_id === intentID);
}

// 空状态 = 还没有环境行（尚未派题，或 direct_cli 宿主运行本来就没有环境）。
export function environmentStatusLabel(state: SolveEnvironmentState | string | null | undefined): string {
  if (!state) return "无环境";
  return ENVIRONMENT_LABEL[state as SolveEnvironmentState] ?? state;
}

/**
 * 面板是否还能提交新的派题。
 * 终态（任务 done/failed/timeout 且环境 closed）恢复可派题：新一次派题走新 session/新环境（R2）。
 * cleanup_failed 一律阻断：后端已熔断，需要管理员处理残留实例。
 * 无环境行时按任务是否活跃判断；其余环境状态都说明上一次运行还没收尾。
 */
export function canDispatch(state: SolveEnvironmentState | string | null | undefined, taskStatus: string): boolean {
  if (state === "cleanup_failed") return false;
  if (state === "closed") return TERMINAL_TASK_STATUS.has(taskStatus);
  if (!state) return !ACTIVE_TASK_STATUS.has(taskStatus);
  return false;
}
