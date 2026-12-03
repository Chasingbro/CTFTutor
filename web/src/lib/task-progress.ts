import type { Stats, Task, TaskNode } from "./types";

// 进度只来自 task / stats / intents 的当前结构化值；日志只用于解释 blocked，不回填其他阶段。

export const STAGE_ORDER = ["directive", "planning", "backlog", "execution", "output"] as const;

export type StageKey = (typeof STAGE_ORDER)[number];

export type StageState = "unknown" | "idle" | "active" | "paused" | "done" | "attention" | "failed";

export interface StageView {
  key: StageKey;
  label: string;
  state: StageState;
  detail: string;
  count?: number;
}

// 日志定位必须精确到会话与 seq；缺字段表示没有可跳转的日志，调用方不得退化为近邻。
export interface ProgressLogTarget {
  session: string;
  seq: number;
  intentId?: string;
}

export interface AgentView {
  intentId: string;
  state: string;
  label: string;
  reason: string;
  log: ProgressLogTarget | null;
}

export interface TaskProgressView {
  taskId: string;
  stages: StageView[];
  agents: AgentView[];
  // blocked 意图数；任务终态后不再计，避免历史 blocked 复写成「当前卡住」。
  stuck: number;
  // 只有明确的待审批拦截才算需要人工，blocked 与暂停都不算。
  needsHuman: boolean;
  pendingApprovals: number;
  paused: boolean;
  // stalled 只是状态待核实，不是确凿阻塞。
  stalled: boolean;
  terminal: boolean;
}

export interface TaskProgressSnapshot {
  taskId: string;
  task: Task;
  stats: Stats;
  intents: TaskNode[];
  fetchedAt: number;
}

export interface TaskProgressContext {
  pendingApprovals?: number;
  // 结构化规划信号。缺省/null 表示没有证据，不得用引擎态或最近日志补推。
  planning?: { running: boolean } | null;
  // 仅用于解释 blocked 的意图终态日志证据；其他意图状态不读取日志。
  blockedEvidence?: BlockedEvidenceCache | null;
}

export interface TaskProgressHealth {
  lastOkAt: number | null;
  stale: boolean;
  unknown: boolean;
  error?: string;
}

export interface ProgressPollState {
  snapshot: TaskProgressSnapshot | null;
  health: TaskProgressHealth;
  // 最近一次结束的同步属于哪个任务；页面据此区分「加载中」与「读取失败」。
  attemptedTaskId: string | null;
}

export type ProgressPollOutcome =
  | { taskId: string; at: number; error: string }
  | { taskId: string; at: number; task: Task; stats: Stats; intents: TaskNode[] };

const TERMINAL_STATUS = new Set(["done", "failed", "timeout"]);
const AGENT_STATES = new Set(["running", "blocked", "paused", "exhausted", "stopped"]);

const AGENT_REASON: Record<string, string> = {
  running: "执行中",
  blocked: "原因未确认（未找到对应日志）",
  paused: "已暂停",
  exhausted: "已耗尽结束 · 原因未确认",
  stopped: "已停止",
};

export const EMPTY_PROGRESS_POLL: ProgressPollState = {
  snapshot: null,
  health: { lastOkAt: null, stale: false, unknown: false },
  attemptedTaskId: null,
};

function freshHealth(): TaskProgressHealth {
  return { lastOkAt: null, stale: false, unknown: false };
}

function countIntentState(intents: TaskNode[], state: string): number {
  let count = 0;
  for (const intent of intents) if (intent.state === state) count += 1;
  return count;
}

export const BLOCKED_EVIDENCE_RETRY_MS = 15_000;

export interface BlockedEvidence {
  status: "error-result" | "no-error-result";
  seq?: number;
  ts?: string;
  text?: string;
}

export type BlockedEvidenceOutcome =
  | { status: "ready"; evidence: BlockedEvidence }
  | { status: "failed"; error: string };

export type BlockedEvidenceEntry = BlockedEvidenceOutcome & { episode: number; at: number };

export interface BlockedEvidenceCache {
  taskId: string;
  nextEpisode: number;
  episodes: Record<string, number>;
  entries: Record<string, BlockedEvidenceEntry>;
}

export interface BlockedEvidenceRequest {
  intentId: string;
  episode: number;
}

export const EMPTY_BLOCKED_EVIDENCE: BlockedEvidenceCache = {
  taskId: "",
  nextEpisode: 1,
  episodes: {},
  entries: {},
};

// 只认该意图最新的 result 终态；它若不是错误，旧错误不能解释当前 blocked。

// 每次进入 blocked 是一个新 episode；重跑或任务切换后旧 episode 的证据不再适用。
// 证据只对取回它的那次同步有效：快照前进后必须重取该意图自己的最新 result，
// 否则两次轮询之间的 open→blocked、或同一 episode 内的再次失败都会沿用旧证据。
export function planBlockedEvidence(
  cache: BlockedEvidenceCache,
  taskId: string,
  intents: TaskNode[],
  now: number,
  snapshotAt: number,
): { cache: BlockedEvidenceCache; requests: BlockedEvidenceRequest[] } {
  const base = cache.taskId === taskId ? cache : { taskId, nextEpisode: 1, episodes: {}, entries: {} };
  const episodes = { ...base.episodes };
  const entries = { ...base.entries };
  const requests: BlockedEvidenceRequest[] = [];
  let nextEpisode = base.nextEpisode;

  for (const intent of intents) {
    const blocked = intent.state === "blocked" && intent.inherited !== true;
    if (!blocked) {
      delete episodes[intent.id];
      delete entries[intent.id];
      continue;
    }
    if (episodes[intent.id] === undefined) {
      episodes[intent.id] = nextEpisode;
      nextEpisode += 1;
    }
    const episode = episodes[intent.id];
    const entry = entries[intent.id];
    if (!entry || entry.episode !== episode) {
      requests.push({ intentId: intent.id, episode });
      continue;
    }
    if (entry.status === "failed" && now - entry.at >= BLOCKED_EVIDENCE_RETRY_MS) {
      requests.push({ intentId: intent.id, episode });
      continue;
    }
    // 晚于本快照取回的证据才算新鲜；旧快照的证据不能继续解释当前 blocked。
    if (entry.at < snapshotAt) requests.push({ intentId: intent.id, episode });
  }

  return { cache: { taskId, nextEpisode, episodes, entries }, requests };
}

export function applyBlockedEvidence(
  cache: BlockedEvidenceCache,
  taskId: string,
  intentId: string,
  episode: number,
  at: number,
  outcome: BlockedEvidenceOutcome,
): BlockedEvidenceCache {
  if (cache.taskId !== taskId) return cache;
  if (cache.episodes[intentId] !== episode) return cache;
  return { ...cache, entries: { ...cache.entries, [intentId]: { ...outcome, episode, at } } };
}

function blockedEntry(
  cache: BlockedEvidenceCache | null | undefined,
  taskId: string,
  intentId: string,
): BlockedEvidenceEntry | undefined {
  if (!cache || cache.taskId !== taskId) return undefined;
  return cache.entries[intentId];
}

function blockedReason(entry: BlockedEvidenceEntry | undefined): string {
  if (!entry) return AGENT_REASON.blocked;
  if (entry.status === "failed") return "原因未确认（日志读取失败）";
  if (entry.evidence.status === "error-result" && entry.evidence.text) return `日志错误：${entry.evidence.text}`;
  return AGENT_REASON.blocked;
}

function blockedLog(entry: BlockedEvidenceEntry | undefined, intentId: string): ProgressLogTarget | null {
  if (entry?.status !== "ready") return null;
  if (entry.evidence.status !== "error-result" || entry.evidence.seq === undefined) return null;
  return { session: `intent:${intentId}`, seq: entry.evidence.seq, intentId };
}

// stats.active_task 只补全本任务自身的运行字段；跨任务的 active_task 一律忽略。
export function mergeActiveTask(task: Task, stats: Stats): Task {
  const active = stats.active_task;
  if (!active) return task;
  if (active.id && String(active.id) !== task.id) return task;
  const merged: Task = { ...task };
  if (active.in_flight !== undefined) merged.in_flight = active.in_flight;
  if (active.goals_total !== undefined) merged.goals_total = active.goals_total;
  if (active.goals_met !== undefined) merged.goals_met = active.goals_met;
  if (active.paused !== undefined) merged.paused = active.paused;
  merged.engine_mode = stats.engine_mode;
  return merged;
}

function compareIntentId(left: string, right: string): number {
  const a = Number(left);
  const b = Number(right);
  if (Number.isFinite(a) && Number.isFinite(b) && a !== b) return a - b;
  if (left === right) return 0;
  return left < right ? -1 : 1;
}

function engineDetail(mode: string): string {
  switch (mode) {
    case "exploring":
      return "引擎探索中";
    case "paused":
      return "引擎已暂停";
    case "stalled":
      return "引擎停滞，状态待核实";
    default:
      return "引擎空闲";
  }
}

function directiveStage(task: Task, paused: boolean, engineMode: string): StageView {
  const base = { key: "directive" as const, label: "主指令" };
  switch (task.status) {
    case "done":
      return { ...base, state: "done", detail: "任务已完成" };
    case "failed":
      return { ...base, state: "failed", detail: "任务失败结束" };
    case "timeout":
      return { ...base, state: "attention", detail: "任务超时结束" };
    case "queued":
      return { ...base, state: "idle", detail: "排队等待执行" };
    case "created":
      return { ...base, state: "idle", detail: "已创建，尚未启动" };
    default:
      break;
  }
  if (paused) return { ...base, state: "paused", detail: "探索已暂停" };
  return { ...base, state: "active", detail: engineDetail(engineMode) };
}

function planningStage(planning: TaskProgressContext["planning"]): StageView {
  const base = { key: "planning" as const, label: "规划" };
  if (!planning) return { ...base, state: "unknown", detail: "无结构化信号，暂不判断" };
  if (planning.running) return { ...base, state: "active", detail: "规划回合运行中" };
  return { ...base, state: "idle", detail: "当前没有规划回合" };
}

function backlogStage(open: number, terminal: boolean, paused: boolean): StageView {
  const base = { key: "backlog" as const, label: "待领意图", count: open };
  if (terminal) return { ...base, state: "idle", detail: `${open} 条待领，任务已结束` };
  if (paused) return { ...base, state: "paused", detail: `${open} 条待领，已暂停派发` };
  if (open > 0) return { ...base, state: "active", detail: `${open} 条意图等待领取` };
  return { ...base, state: "idle", detail: "没有待领意图" };
}

function executionStage(running: number, blocked: number, terminal: boolean, paused: boolean): StageView {
  const base = { key: "execution" as const, label: "执行", count: terminal ? 0 : running };
  if (terminal) return { ...base, state: "idle", detail: "任务已结束，没有执行中的循环" };
  if (running > 0) {
    if (paused) return { ...base, state: "paused", detail: `${running} 个循环停在执行中` };
    return { ...base, state: "active", detail: `${running} 个循环并发执行` };
  }
  if (paused) return { ...base, state: "paused", detail: "已暂停，没有执行中的循环" };
  if (blocked > 0) return { ...base, state: "attention", detail: `没有执行中的循环，${blocked} 条意图被拦` };
  return { ...base, state: "idle", detail: "没有执行中的循环" };
}

function findingCount(task: Task): number {
  const counts = task.findings;
  if (!counts) return 0;
  return counts.critical + counts.high + counts.medium + counts.low;
}

function outputStage(task: Task): StageView {
  const base = { key: "output" as const, label: "产出" };
  const goalsTotal = task.goals_total ?? 0;
  const goalsMet = task.goals_met ?? 0;
  const findings = findingCount(task);
  const parts: string[] = [];
  parts.push(goalsTotal > 0 ? `目标 ${goalsMet}/${goalsTotal}` : "未设目标");
  if (findings > 0) parts.push(`已登记发现 ${findings} 条`);
  const detail = parts.join(" · ");
  if (goalsTotal > 0 && goalsMet >= goalsTotal) return { ...base, state: "done", detail };
  if (findings > 0 || goalsMet > 0) return { ...base, state: "active", detail };
  return { ...base, state: "idle", detail };
}

export function projectProgress(snapshot: TaskProgressSnapshot, context: TaskProgressContext = {}): TaskProgressView {
  const { task, stats, intents } = snapshot;
  const terminal = TERMINAL_STATUS.has(task.status);
  const paused = task.paused === true || task.status === "paused";
  const engineMode = stats.engine_mode;
  const open = countIntentState(intents, "open");
  const running = countIntentState(intents, "running");
  const blocked = countIntentState(intents, "blocked");

  const agents: AgentView[] = terminal
    ? []
    : intents
        .filter((intent) => AGENT_STATES.has(intent.state))
        .map((intent) => {
          const evidence = blockedEntry(context.blockedEvidence, snapshot.taskId, intent.id);
          const blocked = intent.state === "blocked";
          return {
            intentId: intent.id,
            state: intent.state,
            label: intent.payload?.trim() || `意图 #${intent.id}`,
            reason: blocked ? blockedReason(evidence) : (AGENT_REASON[intent.state] ?? intent.state),
            log: blocked ? blockedLog(evidence, intent.id) : null,
          };
        })
        .sort((left, right) => compareIntentId(left.intentId, right.intentId));

  return {
    taskId: snapshot.taskId,
    stages: [
      directiveStage(task, paused, engineMode),
      planningStage(context.planning),
      backlogStage(open, terminal, paused),
      executionStage(running, blocked, terminal, paused),
      outputStage(task),
    ],
    agents,
    stuck: terminal ? 0 : blocked,
    needsHuman: (context.pendingApprovals ?? 0) > 0,
    pendingApprovals: context.pendingApprovals ?? 0,
    paused,
    stalled: task.stalled === true || engineMode === "stalled",
    terminal,
  };
}

// 任一关键源失败都算这次同步失败：保留整份最后成功快照，只翻 stale，
// 首次失败则明确未知。切换任务时旧任务快照立即作废。
export function applyTaskPoll(
  state: ProgressPollState,
  expectedTaskId: string,
  outcome: ProgressPollOutcome,
): ProgressPollState {
  let base = state;
  if (base.snapshot && base.snapshot.taskId !== expectedTaskId) {
    base = { snapshot: null, health: freshHealth(), attemptedTaskId: null };
  }
  if (outcome.taskId !== expectedTaskId) return base;
  if ("error" in outcome) {
    if (!base.snapshot) {
      return {
        snapshot: null,
        health: { lastOkAt: null, stale: false, unknown: true, error: outcome.error },
        attemptedTaskId: expectedTaskId,
      };
    }
    return {
      snapshot: base.snapshot,
      health: { lastOkAt: base.health.lastOkAt, stale: true, unknown: false, error: outcome.error },
      attemptedTaskId: expectedTaskId,
    };
  }
  return {
    snapshot: {
      taskId: expectedTaskId,
      task: mergeActiveTask(outcome.task, outcome.stats),
      stats: outcome.stats,
      intents: outcome.intents,
      fetchedAt: outcome.at,
    },
    health: { lastOkAt: outcome.at, stale: false, unknown: false },
    attemptedTaskId: expectedTaskId,
  };
}
