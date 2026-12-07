import type { Activity } from "./types";

export interface LogFocusRequest {
  taskId: string;
  requestId: number;
}

export interface LogFocusPage {
  items: Activity[];
  hasMore: boolean;
  earliestSeq: number;
  // 本轮定位是否已重取过 latest 页。SSE 断线时缓存可能落后于服务端，
  // 没有这个标记就无法区分「新记录还没载入」与「这条日志确实不存在」。
  latestRefreshed: boolean;
}

export type LogFocusResolution =
  | { status: "loaded"; record: Activity }
  | { status: "need-latest" }
  | { status: "need-older"; before: number }
  | { status: "missing"; message: string };

export const LOG_FOCUS_MISSING = "未找到对应日志（可能已归档或超出保留范围）";

export function sessionIdForKey(key: string): string | null {
  if (key === "plan") return "s-planner";
  if (key === "system") return "s-system";
  const main = /^main:(\d+)$/.exec(key);
  if (main) return `s-main-${main[1]}`;
  const intent = /^intent:(\d+)$/.exec(key);
  if (intent) return intent[1];
  return null;
}

export function recordBelongsToSession(record: Activity, key: string): boolean {
  const intent = /^intent:(\d+)$/.exec(key);
  if (intent) {
    return record.intent_id === intent[1] && !["planner", "mainagent", "system"].includes(record.worker);
  }
  const main = /^main:(\d+)$/.exec(key);
  if (main) return record.worker === "mainagent" && (record.main_seg ?? 0) === Number(main[1]);
  if (key === "plan") return record.worker === "planner";
  if (key === "system") {
    return record.worker === "system" || record.kind === "llm_switch" || record.kind === "llm_failover";
  }
  return false;
}

export function findLogRecord(records: Activity[], key: string, seq: number): Activity | undefined {
  return records.find((record) => record.seq === seq && recordBelongsToSession(record, key));
}

function newestSeq(records: Activity[]): number {
  let max = -1;
  for (const record of records) if (record.seq > max) max = record.seq;
  return max;
}

// 定位顺序：已载入 → 精准刷新一次 latest → 再向更早翻页 → 明确未找到。
// 目标 seq 比已载入的最新记录还新时，先重取 latest 页（断线期间新增的记录只在那里）；
// 刷新后仍未出现即判定不存在，既不无限重取，也不拿近邻记录顶替。
export function resolveLogFocus(key: string, seq: number, page: LogFocusPage): LogFocusResolution {
  const record = findLogRecord(page.items, key, seq);
  if (record) return { status: "loaded", record };
  const newest = newestSeq(page.items);
  if (seq > newest && !page.latestRefreshed) return { status: "need-latest" };
  if (seq > newest) return { status: "missing", message: LOG_FOCUS_MISSING };
  if (page.hasMore && page.earliestSeq > 0) return { status: "need-older", before: page.earliestSeq };
  return { status: "missing", message: LOG_FOCUS_MISSING };
}

export function logFocusResponseApplies(request: LogFocusRequest, current: LogFocusRequest | null): boolean {
  return !!current && current.taskId === request.taskId && current.requestId === request.requestId;
}
