import { qualityCheck, qualityDifference } from "./quality-report.mjs";

// Shared by the local report viewer and the read-only CLI. No network or storage.
const digest = (x) => (typeof x === "string" && /^[a-f0-9]{64}$/.test(x) ? x : null);
const count = (n) => (Number.isSafeInteger(n) && n >= 0 ? n : null);
const id = (n) => (count(n) && n > 0 ? n : null);
const choice = (x, values) => (values.includes(x) ? x : null);
export const factors = ["image", "model", "template", "knowledge", "rules", "dataset", "skills", "settings"];
export const measures = ["coverage", "elapsed_ms", "tokens", "agreement", "score"];
export const variableNames = {
  image: "镜像",
  model: "模型",
  template: "模板",
  knowledge: "知识库",
  rules: "规则",
  dataset: "数据集",
  skills: "技能",
  settings: "运行设置",
  coverage: "覆盖率",
  elapsed_ms: "实际用时",
  tokens: "用量",
  agreement: "人机一致率",
  score: "平台得分",
};

export function experiment(input) {
  if (input == null) return null;
  const variable = choice(input.variable, factors);
  const primary = choice(input.primary, measures);
  if (
    !variable ||
    !primary ||
    !Array.isArray(input.controls) ||
    input.controls.some((k) => !factors.includes(k) || k === variable) ||
    (input.baseline != null && !id(input.baseline))
  )
    throw Error("实验变量或对照批次无效");
  return { variable, primary, controls: [...new Set(input.controls)].sort(), baseline: id(input.baseline) };
}

function rowKey(row) {
  if (id(row.source_task_id)) return `task-${row.source_task_id}`;
  if (id(row.challenge_id)) return `challenge-${row.challenge_id}`;
  return null;
}

export function inspectReport(report) {
  const batch = report?.batch;
  if (!batch || !Array.isArray(report.items)) throw Error("需要包含批次与题项的报告");
  const { metrics: m, manifest: v } = report;
  const checks = [];
  function check(ok, name, issue, blocking = false) {
    const severity = blocking ? "阻塞" : "提醒";
    checks.push({ level: ok ? "通过" : severity, name, detail: ok ? "已核对" : issue });
  }
  const aligned = !!id(batch.id) && [m?.batch_id, v?.batch_id].every((n) => n == null || n === batch.id);
  check(aligned, "批次关联", "批次编号缺失或关联不一致", true);
  const items = report.items;
  const ids = new Set(items.map((r) => id(r.item_id)));
  check(items.length > 0 && !ids.has(null) && ids.size === items.length, "题项编号", "编号缺失、重复或题单为空", true);
  const expected = report.corpus?.task_ids;
  const sources = new Set(items.map((r) => id(r.source_task_id)));
  const matched =
    Array.isArray(expected) &&
    expected.length === items.length &&
    sources.size === items.length &&
    new Set(expected).size === expected.length &&
    expected.every((n) => id(n) && sources.has(n));
  check(matched, "题单覆盖", "缺少原题单或来源编号不一致");
  const metricsIds = new Set(m?.items?.map((r) => id(r.item_id)) ?? []);
  const uniqueMetrics = !m?.items || (!metricsIds.has(null) && metricsIds.size === m.items.length);
  check(uniqueMetrics, "指标编号", "指标编号缺失或重复", true);
  const covered = [...ids].filter((n) => n && metricsIds.has(n)).length;
  check(covered === items.length && m?.items?.length === items.length, "指标覆盖", "存在未关联的指标或题项");
  const terminal = ["passed", "failed", "error", "timeout", "blocked", "interrupted", "canceled"];
  const rows = items.map((r) => ({
    key: rowKey(r),
    hash: digest(r.snapshot_sha256),
    item: id(r.item_id),
    status: choice(r.status, terminal),
  }));
  const pending = rows.filter((r) => !r.status).length;
  const complete = !pending && batch.status === "completed";
  check(complete, "运行终态", "批次未完成或有未决题项");
  const versions = Object.fromEntries(
    factors.map((k) => [k, digest(k === "settings" ? v?.settings_sha256 : v?.declared_sha256?.[k])]),
  );
  const missing = factors.filter((k) => !versions[k]);
  const frozen = v?.schema === 1 && id(v.batch_id) === batch.id && !!digest(v?.split_sha256);
  check(frozen, "输入清单", "缺少有效的冻结清单");
  check(!missing.length, "版本摘要", `${missing.map((k) => variableNames[k]).join("、")} 未记录`);
  check(v?.client_checkout?.dirty === false, "客户端版本", "工作区有改动或版本未知");
  const hosted = (m?.runtime_kind ?? batch.runtime_kind) === "arena";
  const strategy = hosted ? "arena" : choice(m?.strategy ?? batch.strategy, ["direct_cli", "planner_worker"]);
  const score = hosted && Number.isFinite(m?.arena?.score) ? m.arena.score : null;
  if (hosted) check(score !== null, "平台报告", "没有平台成绩，不能按零分统计");
  const calls = m?.calls;
  const total = count(calls?.total),
    measured = count(calls?.measured);
  const valid = measured !== null && total !== null && measured <= total;
  if (calls) check(valid, "调用计数", "已记录调用数与分母矛盾", true);
  const completeUsage = strategy === "planner_worker" && valid && total > 0 && measured === total;
  const missingUsage = { arena: "平台侧用量未核实", direct_cli: "无本地调用账本" };
  check(completeUsage, "调用用量", missingUsage[strategy] ?? "账本不完整或未采集");
  const rawTime = Date.parse(batch.ended_at) - Date.parse(batch.started_at);
  const elapsed = count(m?.elapsed_ms) ?? count(rawTime);
  const tokens =
    completeUsage && count(m?.totals?.input_tokens) !== null && count(m?.totals?.output_tokens) !== null
      ? count(m.totals.input_tokens + m.totals.output_tokens)
      : null;
  check(elapsed !== null, "实际用时", "缺少有效起止时间");
  const design = experiment(v?.experiment);
  check(!!design, "实验变量", "未声明自变量及主指标");
  const { quality, level, detail } = qualityCheck(report.runtime_quality);
  checks.push({ level, name: "运行质量", detail });
  return {
    runtime_quality: quality,
    batch: id(batch.id),
    checks,
    blocked: checks.some((c) => c.level === "阻塞"),
    versions,
    design,
    rows,
    hosted,
    score,
    elapsed,
    tokens,
    cumulative: count(m?.totals?.wall_ms),
    pending,
    covered,
    complete,
    frozen,
    strategy,
    split: digest(v?.split_sha256),
    total,
    measured,
    matched,
    passed: rows.filter((r) => r.status === "passed").length,
  };
}

// Diff requires unique identities on both sides. Unknowns never pair by title or position.
export function compareReports(base, current) {
  const index = (rows) => {
    const map = new Map();
    for (const r of rows) if (r.key) map.set(r.key, map.has(r.key) ? null : r);
    return map;
  };
  const left = index(base.rows),
    right = index(current.rows);
  const keys = new Set([...left.keys(), ...right.keys()]);
  const diff = {
    paired: 0,
    changed: 0,
    ambiguous: 0,
    oneSide: 0,
    unidentified: [...base.rows, ...current.rows].filter((r) => !r.key).length,
  };
  const same = (k) => !!base.versions[k] && base.versions[k] === current.versions[k];
  for (const key of keys) {
    const a = left.get(key),
      b = right.get(key);
    if (a === null || b === null) diff.ambiguous++;
    else if (!a || !b) diff.oneSide++;
    else if (!a.hash || !b.hash || (key.startsWith("challenge-") && !same("dataset"))) diff.ambiguous++;
    else if (a.hash !== b.hash) diff.changed++;
    else diff.paired++;
  }
  const design = current.design;
  const changed = factors.filter((k) => base.versions[k] && current.versions[k] && !same(k));
  const controls = factors.filter((k) => design?.controls.includes(k) && !same(k));
  const comparable =
    !base.blocked &&
    !current.blocked &&
    base.batch !== current.batch &&
    base.strategy &&
    base.strategy === current.strategy &&
    same("rules") &&
    same("dataset") &&
    base.split &&
    base.split === current.split &&
    design &&
    design.baseline === base.batch &&
    !controls.length &&
    changed.length === 1 &&
    changed[0] === design.variable &&
    factors.every((k) => base.versions[k] && current.versions[k]) &&
    diff.paired === base.rows.length &&
    diff.paired === current.rows.length &&
    [base, current].every(
      (r) =>
        r.complete &&
        r.frozen &&
        r.covered === r.rows.length &&
        (r.matched || r.rows.every((row) => row.key?.startsWith("challenge-"))),
    );
  const delta = (field) =>
    comparable && base[field] != null && current[field] != null ? current[field] - base[field] : null;
  return {
    ...diff,
    errorRateDelta: comparable ? qualityDifference(base.runtime_quality, current.runtime_quality) : null,
    changedFactors: changed,
    controls,
    comparable: Boolean(comparable),
    elapsedDelta: delta("elapsed"),
    tokenDelta: delta("tokens"),
    scoreDelta: delta("score"),
  };
}

export const dimensions = ["fact", "citation", "cause"];
export const labels = ["yes", "no", "unknown"];

// Fixed seed and ID-based ordering make selection independent of row order.
function rank(key) {
  let h = 2166136261;
  for (const ch of `review-v1/${key}`) h = Math.imul(h ^ ch.charCodeAt(0), 16777619);
  return h >>> 0;
}

export function sampleEvidence(summary, sheet) {
  if (summary.blocked || sheet?.batch_id !== summary.batch || !Array.isArray(sheet?.records))
    throw Error("抽检表与批次不匹配");
  const items = new Map(summary.rows.map((row) => [row.item, row.status]));
  const records = new Map();
  for (const row of sheet.records) {
    if (
      !items.has(row.item_id) ||
      records.has(row.item_id) ||
      !digest(row.report_sha256) ||
      !id(row.evidence_id) ||
      !row.evidence?.trim() ||
      row.evidence.length > 1500 ||
      !dimensions.every((k) => labels.includes(row.judge?.[k]))
    )
      throw Error("抽检记录重复、缺证或标签无效");
    records.set(row.item_id, row);
  }
  const strata = new Map();
  for (const [item, status] of items) {
    if (!status) continue;
    if (!strata.has(status)) strata.set(status, { status, population: 0, candidates: [] });
    const stratum = strata.get(status);
    stratum.population++;
    const row = records.get(item);
    if (!row) continue;
    const key = [summary.batch, item, row.report_sha256, row.evidence_id].join("/");
    stratum.candidates.push({ key, item, evidence: row.evidence, judge: row.judge, rank: rank(key) });
  }
  const groups = [],
    samples = [];
  for (const { status, population, candidates } of [...strata.values()].sort((a, b) =>
    a.status.localeCompare(b.status),
  )) {
    candidates.sort((a, b) => a.rank - b.rank || a.item - b.item);
    samples.push(...candidates.slice(0, 3));
    groups.push({
      status,
      population,
      missing: population - candidates.length,
      selected: Math.min(3, candidates.length),
    });
  }
  return { groups, samples };
}

export function agreement(samples, answers) {
  let matched = 0,
    paired = 0,
    unknown = 0,
    pending = 0;
  const decisions = [];
  for (const sample of samples)
    for (const dimension of dimensions) {
      const key = `${sample.key}/${dimension}`;
      const human = choice(answers[key], labels);
      const judge = choice(sample.judge[dimension], labels);
      if (!human) {
        pending++;
        continue;
      }
      if (!judge || human === "unknown" || judge === "unknown") unknown++;
      else {
        paired++;
        if (human === judge) matched++;
      }
      decisions.push({ key, human, judge });
    }
  return { matched, paired, unknown, pending, rate: paired > 0 ? matched / paired : null, decisions };
}

// No source names, free text, prompts, raw errors or evidence in the shared file.
export function reviewExport(summary, comparison, review) {
  if (summary.blocked) throw Error("关联异常，无法导出");
  const { rows, ...safe } = summary;
  return { schema: 1, ...safe, items: rows.length, comparison, review };
}
