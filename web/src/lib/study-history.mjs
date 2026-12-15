// Historical evidence consists of snapshots, not raw platform responses.
export function resolveBoard(value, names) {
  const clean = value?.trim().replace(/\s+/g, " ") || "";
  const existing = names.find((name) => name.toLowerCase() === clean.toLowerCase());
  return { name: existing || clean, existing: !!existing };
}
function namedBoard(r) {
  return resolveBoard(r.settings.board, []).name;
}
export function boardKey(r) {
  const name = namedBoard(r);
  return name ? JSON.stringify(["board", name.toLowerCase()]) : JSON.stringify(["task", r.task]);
}
export function boardSummaries(records) {
  const sets = new Map();
  for (const r of records) {
    if (!namedBoard(r)) continue;
    const key = boardKey(r);
    if (!sets.has(key)) sets.set(key, { key, name: namedBoard(r), tasks: 0, codes: new Set(), solved: new Set() });
    const group = sets.get(key);
    group.tasks++;
    for (const row of r.frame.rows) {
      const code = row.code?.trim().toLowerCase();
      if (!code) continue;
      group.codes.add(code);
      if (row.solved) group.solved.add(code);
    }
  }
  return Array.from(sets.values(), (g) => ({
    key: g.key,
    name: g.name,
    tasks: g.tasks,
    total: g.codes.size,
    solved: g.solved.size,
  }));
}
export function boardName(r) {
  return namedBoard(r) || "未绑定 #" + r.task;
}
export function scopeRows(r) {
  const s = r.settings;
  if (s.scope === "full") return r.frame.rows;
  if (s.scope !== "subset" || !s.codes?.length) return null;
  const ids = new Set(s.codes);
  const rows = r.frame.rows.filter((q) => ids.has(q.code));
  return rows.length === ids.size ? rows : null;
}
export function percent(n, d) {
  return d ? ((100 * n) / d).toFixed(1) + "%" : "—";
}
export function metrics(rows) {
  const final = rows.filter((q) => q.final).length,
    solved = rows.filter((q) => q.solved).length;
  const times = rows.filter((q) => q.included && Number.isFinite(q.known_ms)).map((q) => q.known_ms);
  const sum = times.reduce((a, b) => a + b, 0);
  return {
    total: rows.length,
    final,
    solved,
    participated: rows.filter((q) => q.records > 0).length,
    timed: times.length,
    mean: times.length ? Math.floor(sum / times.length) : null,
    max: times.length ? times.reduce((a, b) => Math.max(a, b)) : null,
    distribution: [0, 5, 15, 30, 60].map(
      (min, i, b) => times.filter((t) => t >= min * 60000 && t < (b[i + 1] ?? Infinity) * 60000).length,
    ),
  };
}
export function timeline(records) {
  const groups = new Map();
  const sorted = [...records].sort(
    (a, b) => Date.parse(a.created) - Date.parse(b.created) || Number(a.task) - Number(b.task),
  );
  for (const r of sorted) {
    const board = boardKey(r);
    const base = r.baseline;
    const valid =
      base &&
      base.digest &&
      base.digest === r.frame.digest &&
      base.source === r.frame.source &&
      base.competition === r.frame.competition &&
      Date.parse(base.at) < Date.parse(r.frame.at);
    const before = new Map(valid ? base.rows.map((q) => [q.code.trim().toLowerCase(), q]) : []);
    for (const row of r.frame.rows) {
      const code = row.code.trim().toLowerCase();
      const key = JSON.stringify([board, code || "#" + r.task + "/" + row.position]);
      const events = groups.get(key) ?? [];
      const initial = before.get(code);
      const prior = events.some(
        (e) => e.row.solved && Date.parse(e.record.frame.at || e.record.frozen_at) <= Date.parse(base?.at || r.created),
      );
      const confirmed = !!namedBoard(r);
      let attribution = "未判定";
      if (row.solved) {
        if (initial?.solved) attribution = "历史已解决";
        else if (confirmed && initial?.known && code) attribution = prior ? "再次解决" : "首次解决";
        else attribution = "归因未知";
      } else if (confirmed && (prior || initial?.solved)) attribution = "历史已解决";
      else if (row.final) attribution = "最终未解决";
      else if (!row.records) attribution = "未见参与";
      events.push({ record: r, row, attribution });
      groups.set(key, events);
    }
  }
  return [...groups.values()].map((events) => events.reverse());
}
export function comparison(a, b) {
  const reasons = [];
  if (boardKey(a) !== boardKey(b)) reasons.push("评测题单不同");
  if (!namedBoard(a) || !namedBoard(b)) reasons.push("评测题单待确认");
  if (!a.frame.digest || a.frame.digest !== b.frame.digest) reasons.push("题号集合不同或身份不完整");
  if (a.frame.source !== b.frame.source || a.frame.competition !== b.frame.competition) reasons.push("来源不同");
  const x = scopeRows(a),
    y = scopeRows(b);
  if (!x || !y) reasons.push("统计范围未知");
  else if (JSON.stringify(x.map((q) => q.code).sort()) !== JSON.stringify(y.map((q) => q.code).sort()))
    reasons.push("统计范围不同");
  if (!a.frozen_at || !b.frozen_at) reasons.push("有记录尚未冻结");
  if (!a.baseline || !b.baseline) reasons.push("缺少起始快照");
  else {
    const initial = (r) =>
      r.baseline.rows
        .filter((q) => q.solved)
        .map((q) => q.code.trim().toLowerCase())
        .sort();
    if (JSON.stringify(initial(a)) !== JSON.stringify(initial(b))) reasons.push("起始成绩不同");
    if (
      [a, b].some((r) => r.baseline.digest !== r.frame.digest || !(Date.parse(r.baseline.at) < Date.parse(r.frame.at)))
    )
      reasons.push("起始快照无法匹配");
  }
  if ([a, b].some((r) => r.frame.rows.some((q) => q.solved && !q.included))) reasons.push("计时覆盖不全");
  return reasons;
}
