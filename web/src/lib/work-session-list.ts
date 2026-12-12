export type WorkSessionView = "group" | "time";

type WorkSession = {
  id: string;
  createdAt?: string;
  status: string;
  challengeKey?: string;
  raceGroupId?: string;
  inherited?: boolean;
  source_task_id?: string;
};

function identifier(value: unknown) {
  if (typeof value !== "string") return;
  const key = value.trim();
  return /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$/.test(key) ? key : undefined;
}

export function workSessionLabels(payload: unknown) {
  const fields = payload as Record<string, unknown> | null | undefined;
  return { challengeKey: identifier(fields?.challenge_key), raceGroupId: identifier(fields?.race_group_id) };
}

function newestFirst(a: WorkSession, b: WorkSession) {
  const time = (Date.parse(b.createdAt ?? "") || 0) - (Date.parse(a.createdAt ?? "") || 0);
  if (time) return time;
  if (/^\d+$/.test(a.id) && /^\d+$/.test(b.id)) {
    const left = BigInt(a.id);
    const right = BigInt(b.id);
    if (left !== right) return right > left ? 1 : -1;
  }
  return b.id.localeCompare(a.id);
}

export function groupWorkSessions<T extends WorkSession>(rows: readonly T[], view: WorkSessionView) {
  const sorted = [...rows].sort(newestFirst);
  if (view === "time") return [{ key: "time", label: "", items: sorted }];
  const groups = new Map<string, { key: string; label: string; items: T[] }>();
  for (const row of sorted) {
    const challenge = row.inherited && !row.source_task_id ? undefined : row.challengeKey;
    const source = row.inherited ? row.source_task_id : undefined;
    const key = challenge ? JSON.stringify([source, challenge]) : "ungrouped";
    const label = challenge ? `${challenge}${source ? ` · 来源 #${source}` : ""}` : "未分组";
    const group = groups.get(key);
    if (group) group.items.push(row);
    else groups.set(key, { key, label, items: [row] });
  }
  const ungrouped = groups.get("ungrouped");
  groups.delete("ungrouped");
  return ungrouped ? [...groups.values(), ungrouped] : [...groups.values()];
}

const terminal = new Set(["done", "blocked", "exhausted", "stopped", "deleted"]);

export function visibleWorkSessions<T extends WorkSession>(rows: readonly T[], minimum: number, open: boolean, activeId?: string) {
  const remaining = Math.max(0, minimum - rows.filter((row) => !terminal.has(row.status)).length);
  let ended = 0;
  const collapsed = rows.filter((row) => !terminal.has(row.status) || ended++ < remaining);
  const expanded = open || (rows.some((row) => row.id === activeId) && !collapsed.some((row) => row.id === activeId));
  return { expanded, items: expanded ? rows : collapsed, hidden: rows.length - collapsed.length };
}
