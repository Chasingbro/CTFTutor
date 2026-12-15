// One closed projection for HTML, JSON, Markdown and the local file viewer.
// Never pass through raw metadata, activity payloads, arbitrary labels or identifiers.
const natural = (n) => Number.isSafeInteger(n) && n >= 0;
const lifecycle = ["consistent", "inconsistent", "insufficient", "not_applicable"];
const scopes = ["session", "task", "attempt", "batch"];
const coverage = ["complete", "partial", "unknown"];
const outcomes = ["non_error", "error", "canceled", "unknown"];
const reasons = [
  "record_gap",
  "session_missing",
  "events_missing",
  "reason_missing",
  "transport_not_recorded",
  "window_only",
  "identity_missing",
  "event_conflict",
  "integrity_unknown",
];
const pair = (x) => x == null || (natural(x.measured) && natural(x.total) && x.measured <= x.total);
const cleanPair = (x) => (x == null ? null : { measured: x.measured, total: x.total });

export function qualityCheck(raw) {
  if (raw == null) return { quality: null, level: "提醒", detail: "未采集运行质量" };
  if (raw.invalid === true) return { quality: null, level: "阻塞", detail: "运行质量计数或范围冲突" };
  if (raw.version !== 1) return { quality: null, level: "提醒", detail: "无法解释此版本的运行质量" };
  const r = raw.results;
  const instant = (v) =>
    typeof v === "string" && /^\d{4}-\d{2}-\d{2}T/.test(v) && Number.isFinite(Date.parse(v))
      ? new Date(v).toISOString()
      : null;
  const start = instant(raw.window_start);
  const end = instant(raw.window_end);
  const bad = { quality: null, level: "阻塞", detail: "运行质量计数或范围冲突" };
  if (
    (raw.window_start != null && !start) ||
    (raw.window_end != null && !end) ||
    (start && end && start > end) ||
    !scopes.includes(raw.scope) ||
    !coverage.includes(raw.coverage) ||
    !lifecycle.includes(raw.lifecycle) ||
    !natural(r?.total) ||
    !outcomes.every((k) => natural(r[k])) ||
    outcomes.reduce((n, k) => n + r[k], 0) !== r.total ||
    !(
      raw.longest_error_streak == null ||
      (natural(raw.longest_error_streak) &&
        raw.longest_error_streak <= r.error &&
        (r.error === 0) === (raw.longest_error_streak === 0))
    ) ||
    !(raw.classified_errors == null || (natural(raw.classified_errors) && raw.classified_errors <= r.error)) ||
    !pair(raw.message_integrity) ||
    !pair(raw.lifecycle_counts) ||
    (raw.limitations != null && !Array.isArray(raw.limitations))
  )
    return bad;
  if (raw.conflicts > 0 || raw.limitations?.includes("identity_conflict")) return bad;
  const limits = new Set((raw.limitations ?? []).filter((k) => reasons.includes(k)));
  if (raw.coverage !== "complete") limits.add("window_only");
  if (r.error && (raw.classified_errors ?? 0) < r.error) limits.add("reason_missing");
  if (!raw.message_integrity) limits.add("integrity_unknown");
  if (limits.has("event_conflict")) return bad;
  const quality = {
    version: 1,
    scope: raw.scope,
    source: ["activity", "ledger"].includes(raw.source) ? raw.source : null,
    window_start: start,
    window_end: end,
    coverage: raw.coverage,
    results: { total: r.total, non_error: r.non_error, error: r.error, canceled: r.canceled, unknown: r.unknown },
    longest_error_streak: r.total && r.error + r.non_error ? (raw.longest_error_streak ?? null) : null,
    classified_errors: raw.classified_errors ?? null,
    lifecycle: raw.lifecycle,
    message_integrity: cleanPair(raw.message_integrity),
    lifecycle_counts: cleanPair(raw.lifecycle_counts),
    limitations: [...limits],
  };
  const limited =
    limits.size ||
    r.unknown ||
    r.error ||
    !r.total ||
    raw.lifecycle === "insufficient" ||
    raw.lifecycle === "inconsistent";
  return {
    quality,
    level: limited ? "提醒" : "通过",
    detail: limited ? "存在错误或证据缺口，不据此判断模型能力" : "已核对",
  };
}

function ratio(n, d) {
  return n == null || !d ? "—" : `${n}/${d}（${((100 * n) / d).toFixed(1)}%）`;
}

export const lifecycleText = {
  consistent: "一致",
  inconsistent: "记录矛盾",
  insufficient: "证据不足",
  not_applicable: "不适用",
};

export function qualityRows(q) {
  if (!q) return [];
  const r = q.results;
  const n = r.error + r.non_error;
  const ranges = { session: "会话", task: "任务", attempt: "尝试", batch: "批次" };
  const coverageText = { complete: "记录齐全", partial: "仅当前窗口", unknown: "覆盖未知" };
  const prefix = q.coverage === "complete" ? "" : "至少 ";
  return [
    ["范围", `${ranges[q.scope]} · ${coverageText[q.coverage]}`],
    ["非错误结果", ratio(r.non_error, n)],
    ["错误结果", ratio(r.error, n)],
    ["取消 / 未知", `${r.canceled} / ${r.unknown}`],
    ["最长连续错误", q.longest_error_streak == null ? "—" : prefix + q.longest_error_streak],
    ["归因覆盖", ratio(q.classified_errors, r.error)],
    ["消息完整性覆盖", ratio(q.message_integrity?.measured, q.message_integrity?.total)],
    ["生命周期", lifecycleText[q.lifecycle]],
    ["生命周期一致率", ratio(q.lifecycle_counts?.measured, q.lifecycle_counts?.total)],
  ];
}

// Changes in window, sample denominator or reason coverage invalidate this
// comparison only. They do not modify official scores or other measurements.
export function qualityDifference(a, b) {
  if (
    !a ||
    !b ||
    a.version !== 1 ||
    b.version !== 1 ||
    [a, b].some((q) => q.limitations.some((l) => ["record_gap", "session_missing", "events_missing"].includes(l))) ||
    !a.source ||
    a.source !== b.source ||
    !a.window_start ||
    !a.window_end ||
    !b.window_start ||
    !b.window_end ||
    a.scope !== b.scope ||
    a.coverage !== "complete" ||
    b.coverage !== "complete"
  )
    return null;
  const n = a.results.error + a.results.non_error;
  if (
    !n ||
    n !== b.results.error + b.results.non_error ||
    a.results.unknown ||
    b.results.unknown ||
    a.results.canceled !== b.results.canceled ||
    a.limitations.includes("identity_missing") ||
    b.limitations.includes("identity_missing")
  )
    return null;
  return ((b.results.error - a.results.error) * 100) / n;
}

export function lengthDistribution(values) {
  const valid = values.filter(natural).sort((a, b) => a - b);
  const at = (p) => valid[Math.ceil(valid.length * p) - 1] ?? null;
  return {
    n: valid.length,
    missing: values.length - valid.length,
    p10: at(0.1),
    p50: at(0.5),
    p90: at(0.9),
    max: at(1),
  };
}

// Input is a single, sorted, deduplicated task-role projection. A round marker
// is consumed by at most one result. No reason is inferred from the interval.
export function roundIntervals(rows) {
  const times = [];
  let marker = null;
  for (const e of rows) {
    if (e.gap_before || e.session_id !== marker?.session_id || e.task_id !== marker?.task_id) marker = null;
    if (e.kind === "round") marker = e;
    if (e.kind !== "result") continue;
    if (marker && e.is_error === true && !e.canceled && e.reason !== "canceled") {
      const ms = Date.parse(e.ts) - Date.parse(marker.ts);
      if (natural(ms)) times.push(ms);
    }
    marker = null;
  }
  return times;
}
