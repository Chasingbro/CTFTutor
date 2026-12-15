// S1/S2 运行质量纯函数：报告、复盘和页面共用，不访问网络、文件或存储。
// 口径见 docs/plans/2026-12-14-runtime-quality-s1-s6.md §4、§5、§6。
// 事件只读取白名单字段：task_id、session_id、seq、ts、kind、is_error、reason、canceled、gap_before。

const RESULT_KIND = "result";
const SCOPES = ["task", "session", "attempt", "batch"];
const COVERAGES = ["complete", "partial", "unknown"];
const LIFECYCLE_STATES = ["consistent", "inconsistent", "insufficient", "not_applicable"];
// 只接受明确原因码；"unknown" 是已采集但未知，"canceled" 属于取消而不是错误。
const REASON_CODES = new Set([
  "timeout",
  "canceled",
  "stream_interrupted",
  "provider_error",
  "context_overflow",
  "output_incomplete",
  "persistence_error",
  "unknown",
]);
const CAUSE_REASONS = new Set([
  "timeout",
  "stream_interrupted",
  "provider_error",
  "context_overflow",
  "output_incomplete",
  "persistence_error",
]);
const TERMINAL_STATUSES = new Set([
  "done",
  "completed",
  "failed",
  "error",
  "timeout",
  "canceled",
  "interrupted",
  "blocked",
]);

function pick(value, allowed, fallback) {
  return typeof value === "string" && allowed.includes(value) ? value : fallback;
}

function count(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
}

// 消息完整性只接受 measured/total；分子不能超过分母。
function integrityOf(value) {
  if (!value || typeof value !== "object") return null;
  const measured = count(value.measured);
  const total = count(value.total);
  return measured !== null && total !== null && measured <= total ? { measured, total } : null;
}

function taskIdOf(value) {
  if (typeof value === "string") return value.trim() ? value : null;
  if (Number.isSafeInteger(value) && value > 0) return value;
  return null;
}

function sessionIdOf(value) {
  if (typeof value === "string") return value.trim() ? value : null;
  if (Number.isSafeInteger(value) && value > 0) return value;
  return null;
}

function seqOf(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
}

function kindOf(event) {
  return typeof event.kind === "string" && event.kind ? event.kind : null;
}

function errorFlagOf(event) {
  if (event.is_error === true) return true;
  if (event.is_error === false) return false;
  return null;
}

function reasonOf(event) {
  return typeof event.reason === "string" && REASON_CODES.has(event.reason) ? event.reason : null;
}

function timeOf(value) {
  if (typeof value !== "string" || !value) return null;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : null;
}

function signatureOf(event) {
  return JSON.stringify([
    sessionIdOf(event.session_id),
    timeOf(event.ts),
    kindOf(event),
    errorFlagOf(event),
    event.canceled === true,
    reasonOf(event),
  ]);
}

// 先识别有明确证据的主动取消，再区分错误、非错误和未知；冲突和缺失标记归未知。
export function outcomeOf(event) {
  const reason = reasonOf(event);
  if (event.canceled === true || reason === "canceled") {
    return event.canceled === false && reason === "canceled" ? "unknown" : "canceled";
  }
  const error = errorFlagOf(event);
  if (error === true) return "error";
  if (error === false) return "non_error";
  return "unknown";
}

function hasValue(value) {
  return value !== null && value !== undefined && value !== "";
}

// 单条事件的身份是 task_id + seq；同键结果标记一致时去重，不一致时单列冲突。
function collect(events) {
  const unique = new Map();
  const gapKeys = new Set();
  let duplicates = 0;
  let conflicts = 0;
  let invalid = 0;
  let sessionMissing = false;
  let recordGap = false;
  for (const raw of events) {
    if (!raw || typeof raw !== "object") {
      invalid += 1;
      continue;
    }
    const taskId = taskIdOf(raw.task_id);
    const seq = seqOf(raw.seq);
    if (taskId === null || seq === null) {
      invalid += 1;
      continue;
    }
    if (sessionIdOf(raw.session_id) === null) sessionMissing = true;
    const key = `${typeof taskId}:${taskId}\u0000${seq}`;
    if (raw.gap_before === true) {
      recordGap = true;
      gapKeys.add(key);
    }
    const signature = signatureOf(raw);
    const entry = unique.get(key);
    if (!entry) {
      unique.set(key, { key, event: raw, signature, conflict: false });
    } else if (entry.signature === signature) {
      duplicates += 1;
    } else if (!entry.conflict) {
      entry.conflict = true;
      conflicts += 1;
    }
  }
  return { unique, gapKeys, duplicates, conflicts, invalid, sessionMissing, recordGap };
}

export function buildRuntimeQuality(events, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const list = Array.isArray(events) ? events : [];
  const scope = pick(opts.scope, SCOPES, "session");
  const coverage = pick(opts.coverage, COVERAGES, "unknown");
  const lifecycle = pick(opts.lifecycle, LIFECYCLE_STATES, "insufficient");
  const messageIntegrity = integrityOf(opts.message_integrity);
  const { unique, gapKeys, duplicates, conflicts, invalid, sessionMissing, recordGap } = collect(list);

  const results = { total: 0, non_error: 0, error: 0, canceled: 0, unknown: 0 };
  const errorEvents = [];
  for (const { event, conflict } of unique.values()) {
    if (kindOf(event) !== RESULT_KIND) continue;
    results.total += 1;
    if (conflict) {
      results.unknown += 1;
      continue;
    }
    const outcome = outcomeOf(event);
    if (outcome === "error") {
      results.error += 1;
      errorEvents.push(event);
    } else if (outcome === "non_error") {
      results.non_error += 1;
    } else if (outcome === "canceled") {
      results.canceled += 1;
    } else {
      results.unknown += 1;
    }
  }

  // 跨层汇总按会话取最大值；非结果事件不打断结果序列，缺口、冲突、取消和会话切换会。
  const byTask = new Map();
  for (const entry of unique.values()) {
    const taskKey = `${typeof entry.event.task_id}:${entry.event.task_id}`;
    if (!byTask.has(taskKey)) byTask.set(taskKey, []);
    byTask.get(taskKey).push(entry);
  }
  const errorStreaks = [];
  for (const rows of byTask.values()) {
    rows.sort((left, right) => left.event.seq - right.event.seq);
    let streak = null;
    let currentSession;
    let started = false;
    const flush = () => {
      if (!streak) return;
      errorStreaks.push(streak);
      streak = null;
    };
    for (const entry of rows) {
      const session = sessionIdOf(entry.event.session_id);
      if (started && session !== currentSession) flush();
      started = true;
      currentSession = session;
      if (gapKeys.has(entry.key)) flush();
      if (kindOf(entry.event) !== RESULT_KIND) continue;
      if (entry.conflict) {
        flush();
        continue;
      }
      if (outcomeOf(entry.event) !== "error") {
        flush();
        continue;
      }
      streak ??= { session_id: session, start_seq: entry.event.seq, end_seq: entry.event.seq, count: 0 };
      streak.end_seq = entry.event.seq;
      streak.count += 1;
    }
    flush();
  }
  errorStreaks.sort(
    (left, right) =>
      left.start_seq - right.start_seq ||
      left.end_seq - right.end_seq ||
      String(left.session_id).localeCompare(String(right.session_id)),
  );
  const longestErrorStreak = errorStreaks.reduce((max, streak) => Math.max(max, streak.count), 0);

  // 只保留同任务、同会话且时间可算的相邻事件间隔；缺口/倒序/缺时间留空。
  const intervalMs = [];
  for (const rows of byTask.values()) {
    let lastAt = null;
    let currentSession;
    let started = false;
    for (const entry of rows) {
      const session = sessionIdOf(entry.event.session_id);
      if (started && session !== currentSession) lastAt = null;
      started = true;
      currentSession = session;
      if (gapKeys.has(entry.key)) lastAt = null;
      const at = timeOf(entry.event.ts);
      if (at === null) {
        lastAt = null;
        continue;
      }
      if (lastAt !== null && at >= lastAt) intervalMs.push(at - lastAt);
      lastAt = at;
    }
  }

  const reasonMissing = errorEvents.some((event) => !CAUSE_REASONS.has(event.reason));
  const reasonCollected = errorEvents.some((event) => REASON_CODES.has(event.reason));
  let classifiedErrors = 0;
  if (errorEvents.length > 0) {
    classifiedErrors = reasonCollected ? errorEvents.filter((event) => CAUSE_REASONS.has(event.reason)).length : null;
  }

  const limitations = [];
  if (!Array.isArray(events)) limitations.push("events_missing");
  if (invalid > 0) limitations.push("identity_missing");
  if (conflicts > 0) limitations.push("identity_conflict");
  if (sessionMissing) limitations.push("session_missing");
  if (recordGap) limitations.push("record_gap");
  if (reasonMissing) limitations.push("reason_missing");
  if (coverage === "partial") limitations.push("window_incomplete");
  // 事件契约没有连接/传输记录，无法据此判断断线或静默。
  limitations.push("transport_not_recorded");

  let start = Infinity;
  let end = -Infinity;
  for (const { event, conflict } of unique.values()) {
    const at = timeOf(event.ts);
    if (conflict || at === null) continue;
    start = Math.min(start, at);
    end = Math.max(end, at);
  }
  return {
    version: 1,
    source: "activity",
    window_start: Number.isFinite(start) ? new Date(start).toISOString() : null,
    window_end: Number.isFinite(end) ? new Date(end).toISOString() : null,
    scope,
    coverage,
    results,
    longest_error_streak: longestErrorStreak,
    classified_errors: classifiedErrors,
    lifecycle,
    message_integrity: messageIntegrity,
    limitations,
    error_streaks: errorStreaks,
    interval_ms: intervalMs,
    distinct: unique.size,
    duplicates,
    conflicts,
    invalid,
  };
}

// S2：只核对字段语义明确的同一事实源；暂停标记与原始 status 是并列展示的事实，不用于推断终止。
export function assessLifecycle(input) {
  if (!input || typeof input !== "object") {
    return { state: "insufficient", reasons: ["inputs_missing"] };
  }
  const requiresStart = typeof input.requires_start === "boolean" ? input.requires_start : null;
  const requiresEnd = typeof input.requires_end === "boolean" ? input.requires_end : null;
  const historyComplete = typeof input.history_complete === "boolean" ? input.history_complete : null;
  const hasRun = typeof input.has_run === "boolean" ? input.has_run : null;
  const status = typeof input.status === "string" && input.status.trim() ? input.status.trim() : null;
  const hasStart = hasValue(input.first_run_at);
  const hasEnd = hasValue(input.completed_at);
  const startMs = hasStart ? timeOf(input.first_run_at) : null;
  const endMs = hasEnd ? timeOf(input.completed_at) : null;

  if (requiresStart === false && requiresEnd === false) {
    return { state: "not_applicable", reasons: ["not_required"] };
  }
  if (requiresStart === null || requiresEnd === null) {
    return { state: "insufficient", reasons: ["requirement_unknown"] };
  }
  if ((hasStart && startMs === null) || (hasEnd && endMs === null)) {
    return { state: "insufficient", reasons: ["time_unparseable"] };
  }
  // 结束早于开始是同一事实源里的明确矛盾，优先于完整性判断。
  if (startMs !== null && endMs !== null && endMs < startMs) {
    return { state: "inconsistent", reasons: ["end_before_start"] };
  }
  // 历史模式字段未维护时不能把缺字段判成矛盾。
  if (historyComplete !== true) {
    return { state: "insufficient", reasons: ["history_incomplete"] };
  }
  if (requiresStart && hasRun === true && !hasStart) {
    return { state: "inconsistent", reasons: ["first_run_missing"] };
  }
  if (requiresStart && hasRun === null && !hasStart) {
    return { state: "insufficient", reasons: ["run_unknown"] };
  }
  if (requiresEnd && !hasEnd) {
    if (hasRun === null) return { state: "insufficient", reasons: ["run_unknown"] };
    if (hasRun === true) {
      if (status === null) return { state: "insufficient", reasons: ["status_missing"] };
      if (TERMINAL_STATUSES.has(status)) return { state: "inconsistent", reasons: ["completed_at_missing"] };
    }
  }
  if (status === null) {
    return { state: "insufficient", reasons: ["status_missing"] };
  }
  return { state: "consistent", reasons: [] };
}
